package controlapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/overlays"
	"github.com/viruslox/vlx_pathflow/internal/privacy"
	"github.com/viruslox/vlx_pathflow/internal/ws"
)

const maxControlBodyBytes = 256 << 10 // 256 KiB cap for JSON management requests

// Server exposes the always-on Basic-Auth management REST API on 127.0.0.1:8780
// (consumed by VLX_PathFlow_frontend and optional VLX_ChatBridge webhooks).
type Server struct {
	cfgMgr     *config.Manager
	store      *db.Store
	ingestSvc  *ingest.Service
	hub        *ws.Hub
	onShutdown func()
}

// NewServer constructs the Control API server.
func NewServer(
	cfgMgr *config.Manager,
	store *db.Store,
	ingestSvc *ingest.Service,
	hub *ws.Hub,
	onShutdown func(),
) *Server {
	return &Server{
		cfgMgr:     cfgMgr,
		store:      store,
		ingestSvc:  ingestSvc,
		hub:        hub,
		onShutdown: onShutdown,
	}
}

// Handler returns the configured HTTP handler with Basic Auth protecting all /api/* routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated health probe
	mux.HandleFunc("GET /health", s.handleHealth)

	// Authenticated Operator WebSocket (mode=ops forced)
	mux.HandleFunc("GET /api/ws", s.handleOpsWS)

	// Service status, live toggles & shutdown
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("POST /api/module", s.handleModuleToggle)
	mux.HandleFunc("POST /api/stealth", s.handleStealthToggle)
	mux.HandleFunc("POST /api/shutdown", s.handleShutdown)

	// Devices & Fleet sync
	mux.HandleFunc("GET /api/devices", s.handleListDevices)
	mux.HandleFunc("POST /api/devices", s.handleCreateDevice)
	mux.HandleFunc("POST /api/devices/sync-fleet", s.handleSyncFleet)
	mux.HandleFunc("PATCH /api/devices/{slug}", s.handleUpdateDevice)
	mux.HandleFunc("DELETE /api/devices/{slug}", s.handleDeleteDevice)
	mux.HandleFunc("POST /api/devices/{slug}/rotate-token", s.handleRotateToken)

	// Per-device circular Exclusion Zones
	mux.HandleFunc("GET /api/devices/{slug}/zones", s.handleListZones)
	mux.HandleFunc("POST /api/devices/{slug}/zones", s.handleCreateZone)
	mux.HandleFunc("PATCH /api/devices/{slug}/zones/{zone_id}", s.handleUpdateZone)
	mux.HandleFunc("DELETE /api/devices/{slug}/zones/{zone_id}", s.handleDeleteZone)

	// Teams & memberships
	mux.HandleFunc("GET /api/teams", s.handleListTeams)
	mux.HandleFunc("POST /api/teams", s.handleCreateTeam)
	mux.HandleFunc("PATCH /api/teams/{slug}", s.handleUpdateTeam)
	mux.HandleFunc("DELETE /api/teams/{slug}", s.handleDeleteTeam)
	mux.HandleFunc("PUT /api/teams/{slug}/members", s.handleSetTeamMembers)

	// Live sanitized positions & VisionBridge overlay URL builder
	mux.HandleFunc("GET /api/positions", s.handlePositions)
	mux.HandleFunc("GET /api/overlays/urls", s.handleOverlayURLs)

	return s.withBasicAuth(mux)
}

func (s *Server) withBasicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		cfg := s.cfgMgr.Current()
		user := strings.TrimSpace(cfg.ControlAPI.User)
		pass := cfg.ControlAPI.Pass
		if user == "" || pass == "" {
			// Fail closed: Control API requires non-empty Basic Auth credentials.
			w.Header().Set("WWW-Authenticate", `Basic realm="VLX_PathFlow Control API"`)
			writeError(w, http.StatusUnauthorized, "control_api credentials not configured")
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok ||
			subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="VLX_PathFlow Control API"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleOpsWS(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		writeError(w, http.StatusServiceUnavailable, "websocket hub unavailable")
		return
	}
	s.hub.ServeOpsWS(w, r)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Current()
	ctx := r.Context()

	devices, err := s.store.ListDevices(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	teams, err := s.store.ListTeams(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list teams")
		return
	}

	snap := map[string]ingest.LiveDeviceState{}
	if s.ingestSvc != nil {
		snap = s.ingestSvc.Snapshot()
	}
	liveCount, maskedCount := 0, 0
	for _, st := range snap {
		switch st.Status {
		case ingest.StatusLive:
			liveCount++
		case ingest.StatusPrivacyZone, ingest.StatusStealth:
			maskedCount++
		}
	}

	var wsStats ws.HubStats
	if s.hub != nil {
		wsStats = s.hub.Stats()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"modules": map[string]bool{
			"ingest":      bool(cfg.Modules.IngestEnabled),
			"hud_overlay": bool(cfg.Modules.HUDOverlayEnabled),
			"map_overlay": bool(cfg.Modules.MapOverlayEnabled),
			"history":     bool(cfg.Modules.HistoryEnabled),
		},
		"global_stealth": bool(cfg.Privacy.GlobalStealth),
		"ws":             wsStats,
		"counts": map[string]int{
			"devices_total":  len(devices),
			"devices_live":   liveCount,
			"devices_masked": maskedCount,
			"teams_total":    len(teams),
		},
		"server": map[string]any{
			"port":            cfg.Server.Port,
			"base_url":        cfg.Server.BaseURL,
			"path_prefix_set": cfg.Server.PathPrefix != "",
		},
		"map": map[string]any{
			"style_url":      cfg.Overlays.Map.StyleURL,
			"attribution":    cfg.Overlays.Map.Attribution,
			"default_center": cfg.Overlays.Map.DefaultCenter,
			"default_zoom":   cfg.Overlays.Map.DefaultZoom,
		},
	})
}

func (s *Server) handleModuleToggle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string `json:"name"`
		Enabled *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "missing required field: enabled")
		return
	}

	dotKeyMap := map[string]string{
		"ingest":      "modules.ingest_enabled",
		"hud_overlay": "modules.hud_overlay_enabled",
		"map_overlay": "modules.map_overlay_enabled",
		"history":     "modules.history_enabled",
	}
	dotKey, ok := dotKeyMap[strings.ToLower(strings.TrimSpace(body.Name))]
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown module name (allowed: ingest, hud_overlay, map_overlay, history)")
		return
	}

	cfg, err := s.cfgMgr.SetScalar(dotKey, *body.Enabled)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to persist module toggle: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"name":    body.Name,
		"enabled": *body.Enabled,
		"modules": map[string]bool{
			"ingest":      bool(cfg.Modules.IngestEnabled),
			"hud_overlay": bool(cfg.Modules.HUDOverlayEnabled),
			"map_overlay": bool(cfg.Modules.MapOverlayEnabled),
			"history":     bool(cfg.Modules.HistoryEnabled),
		},
	})
}

func (s *Server) handleStealthToggle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scope   string `json:"scope"`
		Device  string `json:"device"`
		Enabled *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "missing required field: enabled")
		return
	}

	if strings.EqualFold(strings.TrimSpace(body.Scope), "global") || (body.Scope == "" && body.Device == "") {
		if _, err := s.cfgMgr.SetScalar("privacy.global_stealth", *body.Enabled); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to persist global stealth: %v", err))
			return
		}
		if *body.Enabled && s.ingestSvc != nil {
			s.ingestSvc.MaskAllGlobalStealth()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"scope":   "global",
			"enabled": *body.Enabled,
		})
		return
	}

	slug := strings.TrimSpace(body.Device)
	if slug == "" {
		writeError(w, http.StatusBadRequest, "specify scope='global' or device='<slug>'")
		return
	}

	updated, err := s.store.UpdateDevice(r.Context(), slug, db.DeviceUpdate{Stealth: body.Enabled})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if *body.Enabled && s.ingestSvc != nil {
		s.ingestSvc.MaskDeviceStealth(updated.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device":  updated.Slug,
		"enabled": updated.Stealth,
	})
}

func (s *Server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "shutting_down"})
	if s.onShutdown != nil {
		go func() {
			time.Sleep(100 * time.Millisecond)
			s.onShutdown()
		}()
	}
}

// ---------- Devices ----------

type deviceResponse struct {
	db.Device
	ZoneCount     int                 `json:"zone_count"`
	LiveStatus    ingest.DeviceStatus `json:"live_status"`
	PrivacyHidden bool                `json:"privacy_hidden"`
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devices, err := s.store.ListDevices(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	zoneCounts, err := s.store.CountPrivacyZonesByDevice(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to count device zones")
		return
	}
	snap := map[string]ingest.LiveDeviceState{}
	if s.ingestSvc != nil {
		snap = s.ingestSvc.Snapshot()
	}

	globalStealth := false
	if s.cfgMgr != nil {
		globalStealth = bool(s.cfgMgr.Current().Privacy.GlobalStealth)
	}

	out := make([]deviceResponse, 0, len(devices))
	for _, d := range devices {
		status := ingest.StatusOffline
		hidden := globalStealth || d.Stealth
		if st, ok := snap[d.Slug]; ok {
			status = st.Status
			hidden = st.PrivacyHidden || globalStealth || d.Stealth
		} else if hidden {
			status = ingest.StatusStealth
		}
		out = append(out, deviceResponse{
			Device:        d,
			ZoneCount:     zoneCounts[d.ID],
			LiveStatus:    status,
			PrivacyHidden: hidden,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug         string        `json:"slug"`
		DisplayName  string        `json:"display_name"`
		Kind         db.DeviceKind `json:"kind"`
		Color        string        `json:"color"`
		MLVPNIP      string        `json:"mlvpn_ip"`
		Enabled      *bool         `json:"enabled"`
		Stealth      bool          `json:"stealth"`
		IncludeInAll bool          `json:"include_in_all"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Kind == "" {
		body.Kind = db.DeviceKindExternal
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}

	created, plainToken, err := s.store.CreateDevice(r.Context(), db.Device{
		Slug:         strings.TrimSpace(body.Slug),
		DisplayName:  strings.TrimSpace(body.DisplayName),
		Kind:         body.Kind,
		Color:        strings.TrimSpace(body.Color),
		MLVPNIP:      strings.TrimSpace(body.MLVPNIP),
		Enabled:      enabled,
		Stealth:      body.Stealth,
		IncludeInAll: body.IncludeInAll,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}

	cfg := s.cfgMgr.Current()
	writeJSON(w, http.StatusCreated, map[string]any{
		"device":        created,
		"ingest_token":  plainToken,
		"osmand_url":    buildIngestURL(cfg, "/api/v1/ingest/osmand"),
		"owntracks_url": buildIngestURL(cfg, "/api/v1/ingest/owntracks") + "?token=" + url.QueryEscape(plainToken),
	})
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var body struct {
		DisplayName  *string `json:"display_name"`
		Color        *string `json:"color"`
		MLVPNIP      *string `json:"mlvpn_ip"`
		Enabled      *bool   `json:"enabled"`
		Stealth      *bool   `json:"stealth"`
		IncludeInAll *bool   `json:"include_in_all"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx := r.Context()
	prev, err := s.store.GetDeviceBySlug(ctx, slug)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	updated, err := s.store.UpdateDevice(ctx, slug, db.DeviceUpdate{
		DisplayName:  body.DisplayName,
		Color:        body.Color,
		MLVPNIP:      body.MLVPNIP,
		Enabled:      body.Enabled,
		Stealth:      body.Stealth,
		IncludeInAll: body.IncludeInAll,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}

	if prev.Enabled && !updated.Enabled {
		if s.ingestSvc != nil {
			s.ingestSvc.RemoveDevice(updated.ID)
		}
		if s.hub != nil {
			s.hub.BroadcastDeviceRemoved(updated.Slug)
		}
	} else {
		if s.ingestSvc != nil {
			s.ingestSvc.SyncDeviceMetadata(*updated)
			if updated.Stealth && !prev.Stealth {
				s.ingestSvc.MaskDeviceStealth(updated.ID)
			} else if (updated.DisplayName != prev.DisplayName || updated.Color != prev.Color || (!prev.IncludeInAll && updated.IncludeInAll)) && s.hub != nil {
				if st, ok := s.ingestSvc.GetLiveState(updated.Slug); ok && !st.PrivacyHidden {
					s.hub.BroadcastMetadataUpdate(st)
				}
			}
		}
		if prev.IncludeInAll && !updated.IncludeInAll && s.hub != nil {
			s.hub.BroadcastScopeRevoked(updated.Slug, "", true)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"device": updated})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	ctx := r.Context()

	dev, err := s.store.GetDeviceBySlug(ctx, slug)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := s.store.DeleteDevice(ctx, slug); err != nil {
		writeStoreError(w, err)
		return
	}
	if s.ingestSvc != nil {
		s.ingestSvc.RemoveDevice(dev.ID)
	}
	if s.hub != nil {
		s.hub.BroadcastDeviceRemoved(slug)
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": slug})
}

func (s *Server) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	plainToken, err := s.store.RotateDeviceToken(r.Context(), slug)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	cfg := s.cfgMgr.Current()
	writeJSON(w, http.StatusOK, map[string]any{
		"slug":          slug,
		"ingest_token":  plainToken,
		"osmand_url":    buildIngestURL(cfg, "/api/v1/ingest/osmand"),
		"owntracks_url": buildIngestURL(cfg, "/api/v1/ingest/owntracks") + "?token=" + url.QueryEscape(plainToken),
	})
}

func (s *Server) handleSyncFleet(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Current()
	peersPath := strings.TrimSpace(cfg.Fleet.FrameFlowPeersFile)
	if peersPath == "" {
		writeError(w, http.StatusBadRequest, "fleet.frameflow_peers_file is not configured")
		return
	}
	res, err := ingest.SyncFleetPeers(r.Context(), s.store, peersPath)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("fleet sync failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------- Privacy Zones ----------

type zoneResponse struct {
	ID        int64   `json:"id"`
	Label     string  `json:"label"`
	CenterLat float64 `json:"center_lat"`
	CenterLon float64 `json:"center_lon"`
	RadiusKm  float64 `json:"radius_km"`
	Enabled   bool    `json:"enabled"`
}

func toZoneResponse(z privacy.Zone) zoneResponse {
	return zoneResponse{
		ID:        z.ID,
		Label:     z.Label,
		CenterLat: z.CenterLat,
		CenterLon: z.CenterLon,
		RadiusKm:  z.RadiusKm,
		Enabled:   z.Enabled,
	}
}

func (s *Server) handleListZones(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev, err := s.store.GetDeviceBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	zones, err := s.store.ListPrivacyZones(ctx, dev.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list privacy zones")
		return
	}
	out := make([]zoneResponse, 0, len(zones))
	for _, z := range zones {
		out = append(out, toZoneResponse(z))
	}
	writeJSON(w, http.StatusOK, map[string]any{"device": dev.Slug, "zones": out})
}

func (s *Server) handleCreateZone(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev, err := s.store.GetDeviceBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		writeStoreError(w, err)
		return
	}

	var body struct {
		Label     string   `json:"label"`
		CenterLat *float64 `json:"center_lat"`
		CenterLon *float64 `json:"center_lon"`
		RadiusKm  *float64 `json:"radius_km"`
		Enabled   *bool    `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.CenterLat == nil || body.CenterLon == nil || body.RadiusKm == nil {
		writeError(w, http.StatusBadRequest, "center_lat, center_lon, and radius_km are required")
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}

	cfg := s.cfgMgr.Current()
	effLat, effLon, err := privacy.ComputeEffectiveCenter(
		*body.CenterLat, *body.CenterLon, *body.RadiusKm,
		bool(cfg.Privacy.ZoneCenterJitter), cfg.Privacy.MaxJitterRatio,
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	created, err := s.store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label:        body.Label,
		CenterLat:    *body.CenterLat,
		CenterLon:    *body.CenterLon,
		RadiusKm:     *body.RadiusKm,
		EffectiveLat: effLat,
		EffectiveLon: effLon,
		Enabled:      enabled,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}

	if s.ingestSvc != nil {
		_ = s.ingestSvc.ReevaluateDevicePrivacy(ctx, dev.ID)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"zone": toZoneResponse(*created)})
}

func (s *Server) handleUpdateZone(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev, err := s.store.GetDeviceBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	zoneID, err := strconv.ParseInt(r.PathValue("zone_id"), 10, 64)
	if err != nil || zoneID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid zone_id")
		return
	}

	var body struct {
		Label     *string  `json:"label"`
		CenterLat *float64 `json:"center_lat"`
		CenterLon *float64 `json:"center_lon"`
		RadiusKm  *float64 `json:"radius_km"`
		Enabled   *bool    `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	upd := db.PrivacyZoneUpdate{
		Label:     body.Label,
		CenterLat: body.CenterLat,
		CenterLon: body.CenterLon,
		RadiusKm:  body.RadiusKm,
		Enabled:   body.Enabled,
	}

	// Recompute effective jittered center whenever geometry changes
	if body.CenterLat != nil || body.CenterLon != nil || body.RadiusKm != nil {
		zones, err := s.store.ListPrivacyZones(ctx, dev.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load zones")
			return
		}
		var cur *privacy.Zone
		for i := range zones {
			if zones[i].ID == zoneID {
				cur = &zones[i]
				break
			}
		}
		if cur == nil {
			writeError(w, http.StatusNotFound, "zone not found")
			return
		}
		cLat := cur.CenterLat
		cLon := cur.CenterLon
		rad := cur.RadiusKm
		if body.CenterLat != nil {
			cLat = *body.CenterLat
		}
		if body.CenterLon != nil {
			cLon = *body.CenterLon
		}
		if body.RadiusKm != nil {
			rad = *body.RadiusKm
		}
		cfg := s.cfgMgr.Current()
		effLat, effLon, err := privacy.ComputeEffectiveCenter(
			cLat, cLon, rad,
			bool(cfg.Privacy.ZoneCenterJitter), cfg.Privacy.MaxJitterRatio,
		)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		upd.EffectiveLat = &effLat
		upd.EffectiveLon = &effLon
	}

	updated, err := s.store.UpdatePrivacyZone(ctx, dev.ID, zoneID, upd)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	if s.ingestSvc != nil {
		_ = s.ingestSvc.ReevaluateDevicePrivacy(ctx, dev.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"zone": toZoneResponse(*updated)})
}

func (s *Server) handleDeleteZone(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev, err := s.store.GetDeviceBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	zoneID, err := strconv.ParseInt(r.PathValue("zone_id"), 10, 64)
	if err != nil || zoneID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid zone_id")
		return
	}
	if err := s.store.DeletePrivacyZone(ctx, dev.ID, zoneID); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted_zone_id": zoneID})
}

// ---------- Teams ----------

func (s *Server) handleListTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := s.store.ListTeams(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list teams")
		return
	}
	if teams == nil {
		teams = []db.Team{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": teams})
}

func (s *Server) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.store.CreateTeam(r.Context(), db.Team{
		Slug:        strings.TrimSpace(body.Slug),
		Name:        strings.TrimSpace(body.Name),
		Color:       strings.TrimSpace(body.Color),
		Description: body.Description,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"team": created})
}

func (s *Server) handleUpdateTeam(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var body struct {
		Name        *string `json:"name"`
		Color       *string `json:"color"`
		Description *string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := s.store.UpdateTeam(r.Context(), slug, db.TeamUpdate{
		Name:        body.Name,
		Color:       body.Color,
		Description: body.Description,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"team": updated})
}

func (s *Server) handleDeleteTeam(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	ctx := r.Context()
	prevTeam, err := s.store.GetTeamBySlug(ctx, slug)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := s.store.DeleteTeam(ctx, slug); err != nil {
		writeStoreError(w, err)
		return
	}
	if s.hub != nil {
		for _, member := range prevTeam.Members {
			s.hub.BroadcastScopeRevoked(member, slug, false)
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": slug})
}

func (s *Server) handleSetTeamMembers(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var body struct {
		Devices []string `json:"devices"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx := r.Context()
	prevTeam, err := s.store.GetTeamBySlug(ctx, slug)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	members, err := s.store.SetTeamMembers(ctx, slug, body.Devices)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// Notify team map overlays immediately for removed and newly added devices
	if s.hub != nil {
		oldSet := make(map[string]struct{}, len(prevTeam.Members))
		for _, m := range prevTeam.Members {
			oldSet[m] = struct{}{}
		}
		newSet := make(map[string]struct{}, len(members))
		for _, m := range members {
			newSet[m] = struct{}{}
		}
		for _, oldMember := range prevTeam.Members {
			if _, stillIn := newSet[oldMember]; !stillIn {
				s.hub.BroadcastScopeRevoked(oldMember, slug, false)
			}
		}
		if s.ingestSvc != nil {
			for _, newMember := range members {
				if _, wasIn := oldSet[newMember]; !wasIn {
					if st, ok := s.ingestSvc.GetLiveState(newMember); ok && !st.PrivacyHidden {
						s.hub.BroadcastMetadataUpdate(st)
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"team":    slug,
		"members": members,
	})
}

// ---------- Positions & Overlay URLs ----------

func (s *Server) handlePositions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	deviceFilter := strings.TrimSpace(q.Get("device"))
	teamFilter := strings.TrimSpace(q.Get("team"))
	scopeAll := strings.EqualFold(strings.TrimSpace(q.Get("scope")), "all")
	wantTrail := q.Get("trail") == "1" || strings.EqualFold(q.Get("trail"), "true")

	snap := map[string]ingest.LiveDeviceState{}
	if s.ingestSvc != nil {
		snap = s.ingestSvc.Snapshot()
	}

	var teamSet map[string]struct{}
	if teamFilter != "" {
		team, err := s.store.GetTeamBySlug(ctx, teamFilter)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		teamSet = make(map[string]struct{}, len(team.Members))
		for _, m := range team.Members {
			teamSet[m] = struct{}{}
		}
	}

	cfg := s.cfgMgr.Current()
	positions := make([]ingest.LiveDeviceState, 0, len(snap))
	var trails map[string][]ws.TrailPoint
	if wantTrail && bool(cfg.Modules.HistoryEnabled) {
		trails = make(map[string][]ws.TrailPoint)
	}

	for _, st := range snap {
		if deviceFilter != "" && st.Slug != deviceFilter {
			continue
		}
		if teamSet != nil {
			if _, ok := teamSet[st.Slug]; !ok {
				continue
			}
		}
		if scopeAll && !st.IncludeInAll {
			continue
		}
		if st.PrivacyHidden {
			st.Lat = nil
			st.Lon = nil
			st.Alt = nil
			st.SpeedMS = nil
			st.Bearing = nil
			st.Accuracy = nil
		} else if trails != nil && st.DeviceID > 0 {
			pts, err := s.store.GetRecentPositions(ctx, st.DeviceID, cfg.Overlays.Map.MaxBreadcrumbPoints)
			if err == nil && len(pts) > 0 {
				tp := make([]ws.TrailPoint, 0, len(pts))
				for _, p := range pts {
					tp = append(tp, ws.TrailPoint{Lat: p.Lat, Lon: p.Lon, RecordedAt: p.RecordedAt})
				}
				trails[st.Slug] = tp
			}
		}
		positions = append(positions, st)
	}

	sort.Slice(positions, func(i, j int) bool {
		return positions[i].Slug < positions[j].Slug
	})

	resp := map[string]any{"positions": positions}
	if trails != nil {
		resp["trails"] = trails
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOverlayURLs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devices, err := s.store.ListDevices(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	teams, err := s.store.ListTeams(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list teams")
		return
	}

	devSlugs := make([]string, 0, len(devices))
	for _, d := range devices {
		devSlugs = append(devSlugs, d.Slug)
	}
	teamSlugs := make([]string, 0, len(teams))
	for _, t := range teams {
		teamSlugs = append(teamSlugs, t.Slug)
	}

	baseURL := strings.TrimSpace(r.URL.Query().Get("base_url"))
	bundle := overlays.BuildOverlayURLs(baseURL, s.cfgMgr.Current(), devSlugs, teamSlugs)
	writeJSON(w, http.StatusOK, bundle)
}

// ---------- Helpers ----------

func buildIngestURL(cfg *config.Config, path string) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.Server.BaseURL), "/")
	if base == "" {
		base = fmt.Sprintf("http://127.0.0.1:%d", cfg.Server.Port)
	}
	return base + path
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("empty request body")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxControlBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(raw) > maxControlBodyBytes {
		return errors.New("request body too large")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, db.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}
