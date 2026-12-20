package ws

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

const (
	writeWait      = 5 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = 25 * time.Second
	maxMessageSize = 4096
	sendBufSize    = 64
)

type Mode string

const (
	ModeHUD Mode = "hud"
	ModeMap Mode = "map"
	ModeOps Mode = "ops"
)

// HubStats reports live WebSocket client counts for the Control API status endpoint.
type HubStats struct {
	HUDClients   int `json:"hud_clients"`
	MapClients   int `json:"map_clients"`
	OpsClients   int `json:"ops_clients"`
	TotalClients int `json:"total_clients"`
}

// HUDEventEnvelope reproduces the legacy VLX_ChatBridge gps_overlay.js WebSocket contract
// while adding device slug and privacy_hidden blackout semantics.
type HUDEventEnvelope struct {
	Type   string       `json:"type"`
	Device string       `json:"device"`
	Data   HUDTelemetry `json:"data"`
}

type HUDTelemetry struct {
	Lat           *float64 `json:"lat"`
	Lon           *float64 `json:"lon"`
	Alt           *float64 `json:"alt"`
	PosError      *float64 `json:"pos_error,omitempty"`
	Speed         *float64 `json:"speed"`
	Bearing       *float64 `json:"bearing,omitempty"`
	PrivacyHidden bool     `json:"privacy_hidden"`
	Timestamp     int64    `json:"timestamp"`
}

type TrailPoint struct {
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	RecordedAt int64   `json:"recorded_at"`
}

type MapEventEnvelope struct {
	Type    string                   `json:"type"`
	Device  *ingest.LiveDeviceState  `json:"device,omitempty"`
	Devices []ingest.LiveDeviceState `json:"devices,omitempty"`
	Trails  map[string][]TrailPoint  `json:"trails,omitempty"`
	Slug    string                   `json:"slug,omitempty"`
	Reason  string                   `json:"reason,omitempty"`
	Module  string                   `json:"module,omitempty"`
	Enabled *bool                    `json:"enabled,omitempty"`
}

type client struct {
	hub        *Hub
	conn       *websocket.Conn
	send       chan []byte
	mode       Mode
	deviceSlug string // non-empty for single-device mode
	teamSlug   string // non-empty for team mode
	scopeAll   bool   // true for scope=all (include_in_all opt-in)
	wantTrail  bool

	mu         sync.Mutex
	closed     bool
	knownSlugs map[string]bool
}

func (c *client) markKnownSlug(slug string) {
	c.mu.Lock()
	if c.knownSlugs == nil {
		c.knownSlugs = make(map[string]bool)
	}
	c.knownSlugs[slug] = true
	c.mu.Unlock()
}

func (c *client) hasKnownSlug(slug string) bool {
	c.mu.Lock()
	ok := c.knownSlugs[slug]
	c.mu.Unlock()
	return ok
}

func (c *client) forgetKnownSlug(slug string) {
	c.mu.Lock()
	delete(c.knownSlugs, slug)
	c.mu.Unlock()
}

func (c *client) enqueue(payload []byte) {
	c.mu.Lock()
	if !c.closed {
		select {
		case c.send <- payload:
		default:
			// Slow client: drop frame to protect server memory
		}
	}
	c.mu.Unlock()
}

func (c *client) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.send)
	}
	c.mu.Unlock()
}

// Hub fans out sanitized live telemetry from ingest.Service to scoped WebSocket clients
// (Telemetry HUD overlays, Live Map overlays, and the private Operator GUI).
// It implements ingest.EventSink.
type Hub struct {
	cfgMgr    *config.Manager
	store     *db.Store
	ingestSvc *ingest.Service

	mu       sync.RWMutex
	clients  map[*client]struct{}
	lastSent map[string]time.Time // per-device last throttled map broadcast
	staleSet map[string]bool      // tracks devices already announced as stale

	nowFn func() time.Time
}

// NewHub creates a scoped WebSocket hub and attaches it to ingestSvc as EventSink
// and to cfgMgr for live module toggle enforcement.
func NewHub(cfgMgr *config.Manager, store *db.Store, ingestSvc *ingest.Service) *Hub {
	h := &Hub{
		cfgMgr:    cfgMgr,
		store:     store,
		ingestSvc: ingestSvc,
		clients:   make(map[*client]struct{}),
		lastSent:  make(map[string]time.Time),
		staleSet:  make(map[string]bool),
		nowFn:     func() time.Time { return time.Now().UTC() },
	}
	if ingestSvc != nil {
		ingestSvc.SetEventSink(h)
	}
	if cfgMgr != nil {
		cfgMgr.OnChange(h.handleConfigChange)
	}
	return h
}

func (h *Hub) handleConfigChange(oldCfg, newCfg *config.Config) {
	if oldCfg == nil || newCfg == nil {
		return
	}
	if bool(oldCfg.Modules.HUDOverlayEnabled) && !bool(newCfg.Modules.HUDOverlayEnabled) {
		h.DisconnectOverlayMode(ModeHUD, "hud_overlay")
	}
	if bool(oldCfg.Modules.MapOverlayEnabled) && !bool(newCfg.Modules.MapOverlayEnabled) {
		h.DisconnectOverlayMode(ModeMap, "map_overlay")
	}
	if !bool(oldCfg.Privacy.GlobalStealth) && bool(newCfg.Privacy.GlobalStealth) && h.ingestSvc != nil {
		h.ingestSvc.MaskAllGlobalStealth()
	}
}

// DisconnectOverlayMode notifies and disconnects active overlay clients of the given mode
// immediately when the operator disables that module to reclaim Chromium/VPS resources.
func (h *Hub) DisconnectOverlayMode(mode Mode, moduleName string) {
	disabled := false
	frame, _ := json.Marshal(MapEventEnvelope{
		Type:    "module_state",
		Module:  moduleName,
		Enabled: &disabled,
	})

	h.mu.Lock()
	var targets []*client
	for c := range h.clients {
		if c.mode == mode {
			targets = append(targets, c)
			delete(h.clients, c)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		c.enqueue(frame)
		c.close()
	}
}

// BroadcastDeviceRemoved informs relevant map, ops, and HUD clients that a device
// was deleted, and cleans up internal per-device throttle/stale state.
func (h *Hub) BroadcastDeviceRemoved(slug string) {
	cfg := h.cfgMgr.Current()
	frame, err := json.Marshal(MapEventEnvelope{
		Type: "device_removed",
		Slug: slug,
	})
	if err != nil {
		return
	}
	hudMask := marshalHUDFrame(cfg, ingest.LiveDeviceState{
		Slug:          slug,
		PrivacyHidden: true,
		UpdatedAt:     h.nowFn().Unix(),
	})

	h.mu.Lock()
	delete(h.lastSent, slug)
	delete(h.staleSet, slug)
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	for _, c := range clients {
		switch c.mode {
		case ModeOps:
			c.enqueue(frame)
		case ModeMap:
			// Never leak unrelated slugs to single-device, team, or scope=all clients.
			if c.deviceSlug != "" {
				if c.deviceSlug != slug {
					continue
				}
			} else if !c.hasKnownSlug(slug) {
				continue
			}
			c.forgetKnownSlug(slug)
			c.enqueue(frame)
		case ModeHUD:
			if h.matchesHUD(cfg, c, slug) {
				c.enqueue(hudMask)
			}
		}
	}
}

// BroadcastScopeRevoked removes a device marker from scope=all map clients (when
// include_in_all is turned off) or from a specific team's map clients (when a device
// is removed from that team) without affecting single-device or ops feeds.
func (h *Hub) BroadcastScopeRevoked(slug, revokedTeamSlug string, revokedAll bool) {
	frame, err := json.Marshal(MapEventEnvelope{
		Type: "device_removed",
		Slug: slug,
	})
	if err != nil {
		return
	}

	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		if c.mode != ModeMap {
			continue
		}
		if (revokedAll && c.scopeAll) || (revokedTeamSlug != "" && c.teamSlug == revokedTeamSlug) {
			clients = append(clients, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range clients {
		c.enqueue(frame)
	}
}

// Stats returns active WebSocket connection counts by mode.
func (h *Hub) Stats() HubStats {
	h.mu.RLock()
	defer h.mu.RUnlock()

	var st HubStats
	for c := range h.clients {
		switch c.mode {
		case ModeHUD:
			st.HUDClients++
		case ModeMap:
			st.MapClients++
		case ModeOps:
			st.OpsClients++
		}
		st.TotalClients++
	}
	return st
}

// OnPositionUpdate implements ingest.EventSink for sanitized, allowed positions.
func (h *Hub) OnPositionUpdate(state ingest.LiveDeviceState) {
	cfg := h.cfgMgr.Current()

	h.mu.Lock()
	delete(h.staleSet, state.Slug)
	minInterval := time.Duration(cfg.Overlays.Map.BroadcastIntervalMs) * time.Millisecond
	now := h.nowFn()
	allowMapPush := minInterval <= 0 || now.Sub(h.lastSent[state.Slug]) >= minInterval
	if allowMapPush {
		h.lastSent[state.Slug] = now
	}
	h.mu.Unlock()

	h.broadcastState(cfg, state, "position_update", "", allowMapPush)
}

// OnPrivacyBlackout implements ingest.EventSink. Privacy blackouts ALWAYS bypass
// map throttling so sensitive coordinates disappear from every overlay immediately.
func (h *Hub) OnPrivacyBlackout(state ingest.LiveDeviceState, reason privacy.Reason) {
	cfg := h.cfgMgr.Current()

	h.mu.Lock()
	delete(h.staleSet, state.Slug)
	h.lastSent[state.Slug] = h.nowFn()
	h.mu.Unlock()

	h.broadcastState(cfg, state, "privacy_blackout", string(reason), true)
}

// BroadcastMetadataUpdate pushes operator metadata or scope additions immediately
// (bypassing map broadcast throttling) without disturbing staleSet or emitting
// spurious HUD GPS frames for stale devices.
func (h *Hub) BroadcastMetadataUpdate(state ingest.LiveDeviceState) {
	cfg := h.cfgMgr.Current()
	evType := "position_update"
	reason := ""
	if state.Status == ingest.StatusStale {
		evType = "device_stale"
		reason = "stale"
	}
	h.broadcastState(cfg, state, evType, reason, true)
}

func (h *Hub) broadcastState(cfg *config.Config, state ingest.LiveDeviceState, mapEventType, reason string, allowMapPush bool) {
	hudEnabled := bool(cfg.Modules.HUDOverlayEnabled)
	mapEnabled := bool(cfg.Modules.MapOverlayEnabled)

	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	if len(clients) == 0 {
		return
	}

	var hudPayload []byte
	var mapPayload []byte
	teamCache := make(map[string]map[string]struct{})

	for _, c := range clients {
		switch c.mode {
		case ModeHUD:
			if !hudEnabled || mapEventType == "device_stale" {
				continue
			}
			if !h.matchesHUD(cfg, c, state.Slug) {
				continue
			}
			if hudPayload == nil {
				hudPayload = marshalHUDFrame(cfg, state)
			}
			c.enqueue(hudPayload)

		case ModeMap:
			if !mapEnabled || !allowMapPush {
				continue
			}
			if !h.matchesMapScope(c, state, teamCache) {
				continue
			}
			if mapPayload == nil {
				mapPayload = marshalMapFrame(mapEventType, state, reason)
			}
			c.markKnownSlug(state.Slug)
			c.enqueue(mapPayload)

		case ModeOps:
			if !allowMapPush && mapEventType == "position_update" {
				// Ops GUI gets immediate blackout and at least throttled live updates
				continue
			}
			if mapPayload == nil {
				mapPayload = marshalMapFrame(mapEventType, state, reason)
			}
			c.enqueue(mapPayload)
		}
	}
}

func (h *Hub) matchesHUD(cfg *config.Config, c *client, slug string) bool {
	target := c.deviceSlug
	if target == "" {
		target = strings.TrimSpace(cfg.Overlays.HUD.DefaultDevice)
	}
	return target != "" && target == slug
}

func (h *Hub) matchesMapScope(c *client, state ingest.LiveDeviceState, teamCache map[string]map[string]struct{}) bool {
	if c.deviceSlug != "" {
		return state.Slug == c.deviceSlug
	}
	if c.teamSlug != "" {
		members, ok := teamCache[c.teamSlug]
		if !ok {
			members = h.loadTeamMemberSet(c.teamSlug)
			teamCache[c.teamSlug] = members
		}
		_, inTeam := members[state.Slug]
		return inTeam
	}
	if c.scopeAll {
		return state.IncludeInAll
	}
	return false
}

func (h *Hub) loadTeamMemberSet(teamSlug string) map[string]struct{} {
	set := make(map[string]struct{})
	if h.store == nil || teamSlug == "" {
		return set
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	team, err := h.store.GetTeamBySlug(ctx, teamSlug)
	if err != nil {
		return set
	}
	for _, slug := range team.Members {
		set[slug] = struct{}{}
	}
	return set
}

func marshalHUDFrame(cfg *config.Config, state ingest.LiveDeviceState) []byte {
	eventType := cfg.Overlays.HUD.EventType
	if eventType == "" {
		eventType = "gps"
	}
	env := HUDEventEnvelope{
		Type:   eventType,
		Device: state.Slug,
		Data: HUDTelemetry{
			PrivacyHidden: state.PrivacyHidden,
			Timestamp:     state.UpdatedAt,
		},
	}
	if !state.PrivacyHidden {
		env.Data.Lat = state.Lat
		env.Data.Lon = state.Lon
		env.Data.Alt = state.Alt
		env.Data.PosError = state.Accuracy
		env.Data.Speed = state.SpeedMS
		env.Data.Bearing = state.Bearing
	}
	b, _ := json.Marshal(env)
	return b
}

func marshalMapFrame(eventType string, state ingest.LiveDeviceState, reason string) []byte {
	stCopy := state
	if stCopy.PrivacyHidden {
		stCopy.Lat = nil
		stCopy.Lon = nil
		stCopy.Alt = nil
		stCopy.SpeedMS = nil
		stCopy.Bearing = nil
		stCopy.Accuracy = nil
	}
	b, _ := json.Marshal(MapEventEnvelope{
		Type:   eventType,
		Device: &stCopy,
		Reason: reason,
	})
	return b
}

// ServeWS upgrades an HTTP connection to a scoped WebSocket stream.
// Query parameters:
//   - mode=hud|map|ops (default "map")
//   - device=<slug> | team=<slug> | scope=all
//   - trail=1 (include sanitized breadcrumb history in initial map/ops snapshot)
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	h.serveWS(w, r, false)
}

// ServeOpsWS upgrades an authenticated operator WebSocket connection (forced mode=ops).
func (h *Hub) ServeOpsWS(w http.ResponseWriter, r *http.Request) {
	h.serveWS(w, r, true)
}

func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request, forceOps bool) {
	cfg := h.cfgMgr.Current()
	q := r.URL.Query()

	mode := Mode(strings.ToLower(strings.TrimSpace(q.Get("mode"))))
	if forceOps {
		mode = ModeOps
	} else if mode == "" {
		mode = ModeMap
	}

	switch mode {
	case ModeHUD:
		if !bool(cfg.Modules.HUDOverlayEnabled) {
			http.Error(w, "hud overlay module disabled", http.StatusServiceUnavailable)
			return
		}
	case ModeMap:
		if !bool(cfg.Modules.MapOverlayEnabled) {
			http.Error(w, "map overlay module disabled", http.StatusServiceUnavailable)
			return
		}
	case ModeOps:
		if !forceOps {
			http.Error(w, "ops mode requires authenticated operator endpoint", http.StatusForbidden)
			return
		}
	default:
		http.Error(w, "invalid ws mode", http.StatusBadRequest)
		return
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 4096,
		CheckOrigin: func(req *http.Request) bool {
			return isOriginAllowed(req, cfg.Server.AllowedOrigins)
		},
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	deviceSlug := strings.TrimSpace(q.Get("device"))
	teamSlug := strings.TrimSpace(q.Get("team"))
	scopeAll := strings.EqualFold(strings.TrimSpace(q.Get("scope")), "all")
	wantTrail := q.Get("trail") == "1" || strings.EqualFold(q.Get("trail"), "true")

	c := &client{
		hub:        h,
		conn:       conn,
		send:       make(chan []byte, sendBufSize),
		mode:       mode,
		deviceSlug: deviceSlug,
		teamSlug:   teamSlug,
		scopeAll:   scopeAll,
		wantTrail:  wantTrail,
		knownSlugs: make(map[string]bool),
	}

	// Pre-fetch trails outside h.mu, then atomically re-validate against the latest
	// in-memory live snapshot, enqueue the initial snapshot first, and register the
	// client under h.mu.Lock() so a concurrent privacy_blackout can NEVER overtake
	// or be overwritten by a stale unmasked initial snapshot.
	prefetchedTrails := h.prefetchSnapshotTrails(cfg, c)

	h.mu.Lock()
	h.enqueueInitialSnapshotLocked(cfg, c, prefetchedTrails)
	h.clients[c] = struct{}{}
	h.mu.Unlock()

	go c.writePump()
	go c.readPump()
}

func (h *Hub) prefetchSnapshotTrails(cfg *config.Config, c *client) map[string][]TrailPoint {
	if h.ingestSvc == nil || c.mode == ModeHUD || !c.wantTrail || !bool(cfg.Modules.HistoryEnabled) || h.store == nil {
		return nil
	}
	snap := h.ingestSvc.Snapshot()
	teamCache := make(map[string]map[string]struct{})
	trails := make(map[string][]TrailPoint)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for _, st := range snap {
		if c.mode == ModeMap && !h.matchesMapScope(c, st, teamCache) {
			continue
		}
		if st.PrivacyHidden || st.DeviceID <= 0 {
			continue
		}
		pts, err := h.store.GetRecentPositions(ctx, st.DeviceID, cfg.Overlays.Map.MaxBreadcrumbPoints)
		if err == nil && len(pts) > 0 {
			tp := make([]TrailPoint, 0, len(pts))
			for _, p := range pts {
				tp = append(tp, TrailPoint{Lat: p.Lat, Lon: p.Lon, RecordedAt: p.RecordedAt})
			}
			trails[st.Slug] = tp
		}
	}
	return trails
}

func (h *Hub) enqueueInitialSnapshotLocked(cfg *config.Config, c *client, prefetchedTrails map[string][]TrailPoint) {
	if h.ingestSvc == nil {
		return
	}
	snap := h.ingestSvc.Snapshot()

	if c.mode == ModeHUD {
		target := c.deviceSlug
		if target == "" {
			target = strings.TrimSpace(cfg.Overlays.HUD.DefaultDevice)
		}
		if st, ok := snap[target]; ok {
			c.enqueue(marshalHUDFrame(cfg, st))
		}
		return
	}

	teamCache := make(map[string]map[string]struct{})
	devices := make([]ingest.LiveDeviceState, 0, len(snap))
	var trails map[string][]TrailPoint
	if prefetchedTrails != nil {
		trails = make(map[string][]TrailPoint)
	}

	for _, st := range snap {
		if c.mode == ModeMap && !h.matchesMapScope(c, st, teamCache) {
			continue
		}
		if st.PrivacyHidden {
			st.Lat = nil
			st.Lon = nil
			st.Alt = nil
			st.SpeedMS = nil
			st.Bearing = nil
			st.Accuracy = nil
		} else if trails != nil {
			if tp, ok := prefetchedTrails[st.Slug]; ok {
				trails[st.Slug] = tp
			}
		}
		if c.mode == ModeMap {
			c.markKnownSlug(st.Slug)
		}
		devices = append(devices, st)
	}

	frame, err := json.Marshal(MapEventEnvelope{
		Type:    "snapshot",
		Devices: devices,
		Trails:  trails,
	})
	if err == nil {
		c.enqueue(frame)
	}
}

func (c *client) readPump() {
	defer func() {
		c.hub.unregister(c)
		_ = c.conn.Close()
	}()
	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		if _, _, err := c.conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (c *client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()
	for {
		select {
		case msg, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		c.close()
	}
	h.mu.Unlock()
}

// StartStaleWatchdog periodically scans live devices and emits a single "device_stale"
// event whenever a live device crosses privacy.stale_timeout_seconds without updates.
func (h *Hub) StartStaleWatchdog(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.CheckStaleNow()
		}
	}
}

// CheckStaleNow performs one stale-device check pass (exported for deterministic testing).
func (h *Hub) CheckStaleNow() {
	if h.ingestSvc == nil {
		return
	}
	cfg := h.cfgMgr.Current()
	snap := h.ingestSvc.Snapshot()

	var newlyStale []ingest.LiveDeviceState
	h.mu.Lock()
	for slug, st := range snap {
		if st.Status == ingest.StatusStale && !h.staleSet[slug] {
			h.staleSet[slug] = true
			newlyStale = append(newlyStale, st)
		}
	}
	h.mu.Unlock()

	for _, st := range newlyStale {
		h.broadcastState(cfg, st, "device_stale", "stale", true)
	}
}

func isOriginAllowed(r *http.Request, allowed []string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if entry == "*" || strings.EqualFold(entry, origin) {
			return true
		}
	}
	log.Printf("[ws] rejected origin %q (host=%q)", origin, r.Host)
	return false
}
