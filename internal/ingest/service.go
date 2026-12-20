package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

// DeviceStatus represents the public-safe runtime status of a tracked device.
type DeviceStatus string

const (
	StatusLive        DeviceStatus = "live"
	StatusPrivacyZone DeviceStatus = "privacy_zone"
	StatusStealth     DeviceStatus = "stealth"
	StatusStale       DeviceStatus = "stale"
	StatusOffline     DeviceStatus = "offline"
)

// LiveDeviceState holds the latest sanitized telemetry snapshot for a device.
// Whenever PrivacyHidden is true, Lat/Lon/Alt/SpeedMS/Bearing are guaranteed nil.
type LiveDeviceState struct {
	DeviceID      int64          `json:"-"`
	Slug          string         `json:"slug"`
	DisplayName   string         `json:"display_name"`
	Kind          db.DeviceKind  `json:"kind"`
	Color         string         `json:"color"`
	IncludeInAll  bool           `json:"include_in_all"`
	Status        DeviceStatus   `json:"status"`
	PrivacyHidden bool           `json:"privacy_hidden"`
	Lat           *float64       `json:"lat,omitempty"`
	Lon           *float64       `json:"lon,omitempty"`
	Alt           *float64       `json:"alt,omitempty"`
	SpeedMS       *float64       `json:"speed_ms,omitempty"`
	Bearing       *float64       `json:"bearing,omitempty"`
	Accuracy      *float64       `json:"accuracy,omitempty"`
	Battery       *float64       `json:"battery,omitempty"`
	Charging      *bool          `json:"charging,omitempty"`
	UpdatedAt     int64          `json:"updated_at"`
	Extras        map[string]any `json:"extras,omitempty"`
}

// EventSink receives sanitized live updates and privacy blackout transitions
// (implemented by the Milestone 3 WebSocket hub).
type EventSink interface {
	OnPositionUpdate(state LiveDeviceState)
	OnPrivacyBlackout(state LiveDeviceState, reason privacy.Reason)
}

// Service implements standard telemetry ingestion, authentication, rate limiting,
// server-side privacy enforcement, sanitized persistence, and in-RAM live state.
type Service struct {
	cfgMgr *config.Manager
	store  *db.Store
	nowFn  func() time.Time

	sinkMu sync.RWMutex
	sink   EventSink

	liveMu sync.RWMutex
	live   map[int64]LiveDeviceState

	// privacyMu serializes privacy/stealth/zone/device-removal mutations (Lock)
	// against concurrent fix evaluation + persistence + live update (RLock) so an
	// in-flight GPS fix can never write or unmask coordinates after a blackout.
	privacyMu sync.RWMutex

	limMu    sync.Mutex
	limiters map[int64]*deviceLimiter
}

type deviceLimiter struct {
	limiter *rate.Limiter
	rps     float64
	burst   int
}

// NewService creates an ingest Service wired to the config manager and SQLite store.
func NewService(cfgMgr *config.Manager, store *db.Store) *Service {
	return &Service{
		cfgMgr:   cfgMgr,
		store:    store,
		nowFn:    func() time.Time { return time.Now().UTC() },
		live:     make(map[int64]LiveDeviceState),
		limiters: make(map[int64]*deviceLimiter),
	}
}

// SetEventSink attaches (or clears) a downstream listener for live updates and blackouts.
func (s *Service) SetEventSink(sink EventSink) {
	s.sinkMu.Lock()
	s.sink = sink
	s.sinkMu.Unlock()
}

func (s *Service) getEventSink() EventSink {
	s.sinkMu.RLock()
	defer s.sinkMu.RUnlock()
	return s.sink
}

// RegisterRoutes attaches the standard ingest endpoints to mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/ingest/osmand", s.HandleOsmAnd)
	mux.HandleFunc("/api/v1/ingest/owntracks", s.HandleOwnTracks)
}

// Snapshot returns a copy of all currently tracked live device states in RAM,
// adjusting live entries past stale_timeout_seconds to StatusStale.
func (s *Service) Snapshot() map[string]LiveDeviceState {
	cfg := s.cfgMgr.Current()
	nowUnix := s.nowFn().Unix()
	staleAfter := int64(cfg.Privacy.StaleTimeoutSeconds)

	s.liveMu.RLock()
	defer s.liveMu.RUnlock()

	out := make(map[string]LiveDeviceState, len(s.live))
	for _, st := range s.live {
		if st.Status == StatusLive && staleAfter > 0 && nowUnix-st.UpdatedAt > staleAfter {
			st.Status = StatusStale
		}
		if len(st.Extras) > 0 {
			cp := make(map[string]any, len(st.Extras))
			for k, v := range st.Extras {
				cp[k] = v
			}
			st.Extras = cp
		}
		out[st.Slug] = st
	}
	return out
}

// GetLiveState returns the latest sanitized state for a single device slug.
func (s *Service) GetLiveState(slug string) (LiveDeviceState, bool) {
	snap := s.Snapshot()
	st, ok := snap[slug]
	return st, ok
}

// MaskAllGlobalStealth immediately clears live coordinates for all currently unmasked
// devices in RAM and emits privacy blackout events idempotently (no duplicate frames
// for devices already masked in stealth).
func (s *Service) MaskAllGlobalStealth() {
	s.privacyMu.Lock()
	nowUnix := s.nowFn().Unix()
	var masked []LiveDeviceState

	s.liveMu.Lock()
	for id, st := range s.live {
		if st.PrivacyHidden && st.Status == StatusStealth && st.Lat == nil && st.Lon == nil {
			continue
		}
		st.Status = StatusStealth
		st.PrivacyHidden = true
		st.Lat = nil
		st.Lon = nil
		st.Alt = nil
		st.SpeedMS = nil
		st.Bearing = nil
		st.Accuracy = nil
		st.UpdatedAt = nowUnix
		s.live[id] = st
		masked = append(masked, st)
	}
	s.liveMu.Unlock()
	s.privacyMu.Unlock()

	if sink := s.getEventSink(); sink != nil {
		for _, st := range masked {
			sink.OnPrivacyBlackout(st, privacy.ReasonGlobalStealth)
		}
	}
}

// MaskDeviceStealth immediately clears live coordinates for a single device in RAM
// idempotently when not already masked in stealth.
func (s *Service) MaskDeviceStealth(deviceID int64) {
	s.privacyMu.Lock()
	nowUnix := s.nowFn().Unix()
	var maskedState LiveDeviceState
	shouldEmit := false

	s.liveMu.Lock()
	st, ok := s.live[deviceID]
	if ok && !(st.PrivacyHidden && st.Status == StatusStealth && st.Lat == nil && st.Lon == nil) {
		st.Status = StatusStealth
		st.PrivacyHidden = true
		st.Lat = nil
		st.Lon = nil
		st.Alt = nil
		st.SpeedMS = nil
		st.Bearing = nil
		st.Accuracy = nil
		st.UpdatedAt = nowUnix
		s.live[deviceID] = st
		maskedState = st
		shouldEmit = true
	}
	s.liveMu.Unlock()
	s.privacyMu.Unlock()

	if shouldEmit {
		if sink := s.getEventSink(); sink != nil {
			sink.OnPrivacyBlackout(maskedState, privacy.ReasonDeviceStealth)
		}
	}
}

// RemoveDevice evicts a deleted device from the in-RAM live cache and rate-limiter table.
func (s *Service) RemoveDevice(deviceID int64) {
	s.privacyMu.Lock()
	s.liveMu.Lock()
	delete(s.live, deviceID)
	s.liveMu.Unlock()
	s.privacyMu.Unlock()

	s.limMu.Lock()
	delete(s.limiters, deviceID)
	s.limMu.Unlock()
}

// SyncDeviceMetadata updates mutable operator metadata (display_name, color, include_in_all)
// in the in-RAM live cache immediately without waiting for the next GPS fix.
func (s *Service) SyncDeviceMetadata(dev db.Device) {
	s.liveMu.Lock()
	st, ok := s.live[dev.ID]
	if ok {
		st.Slug = dev.Slug
		st.DisplayName = dev.DisplayName
		st.Color = dev.Color
		st.IncludeInAll = dev.IncludeInAll
		s.live[dev.ID] = st
	}
	s.liveMu.Unlock()
}

// ReevaluateDevicePrivacy re-runs the server-side privacy gate against a device's current
// live position in RAM (e.g. immediately after an operator adds or edits an exclusion zone).
// If the current live position now falls inside an exclusion zone or stealth, it is masked
// and OnPrivacyBlackout is emitted immediately.
func (s *Service) ReevaluateDevicePrivacy(ctx context.Context, deviceID int64) error {
	s.privacyMu.Lock()
	dev, err := s.store.GetDeviceByID(ctx, deviceID)
	if err != nil {
		s.privacyMu.Unlock()
		return err
	}
	zones, err := s.store.ListPrivacyZones(ctx, deviceID)
	if err != nil {
		s.privacyMu.Unlock()
		return err
	}
	cfg := s.cfgMgr.Current()

	var maskedState LiveDeviceState
	var matchedReason privacy.Reason
	shouldEmit := false

	s.liveMu.Lock()
	st, ok := s.live[deviceID]
	if ok && !st.PrivacyHidden && st.Lat != nil && st.Lon != nil {
		gate := privacy.Evaluate(bool(cfg.Privacy.GlobalStealth), dev.Stealth, zones, *st.Lat, *st.Lon)
		if !gate.Allowed {
			status := StatusPrivacyZone
			if gate.Reason == privacy.ReasonGlobalStealth || gate.Reason == privacy.ReasonDeviceStealth {
				status = StatusStealth
			}
			st.Status = status
			st.PrivacyHidden = true
			st.Lat = nil
			st.Lon = nil
			st.Alt = nil
			st.SpeedMS = nil
			st.Bearing = nil
			st.Accuracy = nil
			st.UpdatedAt = s.nowFn().Unix()
			s.live[deviceID] = st
			maskedState = st
			matchedReason = gate.Reason
			shouldEmit = true
		}
	}
	s.liveMu.Unlock()
	s.privacyMu.Unlock()

	if shouldEmit {
		if sink := s.getEventSink(); sink != nil {
			sink.OnPrivacyBlackout(maskedState, matchedReason)
		}
	}
	return nil
}

// HandleOsmAnd handles GET/POST /api/v1/ingest/osmand (Formats 1, 2, and 3).
func (s *Service) HandleOsmAnd(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Current()
	if !bool(cfg.Modules.IngestEnabled) {
		http.Error(w, "ingest module disabled", http.StatusServiceUnavailable)
		return
	}

	fixes, err := ParseOsmAndRequest(r, cfg.Ingest.OsmAndDefaultSpeedUnit, s.nowFn())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	status, msg := s.processBatch(r.Context(), r, cfg, fixes)
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// HandleOwnTracks handles POST /api/v1/ingest/owntracks.
func (s *Service) HandleOwnTracks(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Current()
	if !bool(cfg.Modules.IngestEnabled) || !bool(cfg.Ingest.OwnTracksEnabled) {
		http.Error(w, "owntracks ingest disabled", http.StatusServiceUnavailable)
		return
	}

	fixes, isControl, err := ParseOwnTracksRequest(r, s.nowFn())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if isControl {
		// Per OwnTracks HTTP spec, non-location control messages return 200 OK with empty JSON array.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("[]"))
		return
	}

	status, msg := s.processBatch(r.Context(), r, cfg, fixes)
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("[]"))
}

func (s *Service) processBatch(ctx context.Context, r *http.Request, cfg *config.Config, fixes []Fix) (int, string) {
	if len(fixes) == 0 {
		return http.StatusBadRequest, "no fixes in payload"
	}
	if len(fixes) > maxBatchFixes {
		return http.StatusBadRequest, "batch exceeds maximum allowed fixes"
	}

	clientIP := extractClientIP(r)
	trustedNets, _ := cfg.ParseTrustedCIDRs()
	isTrustedSource := ipInAnyCIDR(clientIP, trustedNets)

	// Authenticate once per unique (DeviceKey, Token) in the batch
	devCache := make(map[string]*db.Device)
	zonesCache := make(map[int64][]privacy.Zone)
	rateChecked := make(map[int64]bool)

	for _, fix := range fixes {
		authKey := fix.DeviceKey + "\x00" + fix.Token
		dev, ok := devCache[authKey]
		if !ok {
			var status int
			var msg string
			dev, status, msg = s.authenticate(ctx, cfg, fix, clientIP, isTrustedSource)
			if status != http.StatusOK {
				return status, msg
			}
			devCache[authKey] = dev
		}

		if !dev.Enabled {
			return http.StatusForbidden, "device disabled"
		}

		if !rateChecked[dev.ID] {
			if !s.allowRate(dev, cfg) {
				return http.StatusTooManyRequests, "rate limit exceeded"
			}
			rateChecked[dev.ID] = true
		}

		// Invalid GPS fix flag (valid=false): return 200 OK silently without updating state
		if !fix.Valid {
			continue
		}

		zones, hasZones := zonesCache[dev.ID]
		if !hasZones {
			var err error
			zones, err = s.store.ListPrivacyZones(ctx, dev.ID)
			if err != nil {
				return http.StatusInternalServerError, "failed to load privacy zones"
			}
			zonesCache[dev.ID] = zones
		}

		s.applyFix(ctx, cfg, dev, zones, fix)
	}

	return http.StatusOK, "ok"
}

func (s *Service) authenticate(
	ctx context.Context,
	cfg *config.Config,
	fix Fix,
	clientIP net.IP,
	isTrustedSource bool,
) (*db.Device, int, string) {
	// 1. Try explicit write-only token lookup first (works on any network)
	for _, candidate := range []string{fix.Token, fix.DeviceKey} {
		if candidate == "" {
			continue
		}
		dev, err := s.store.GetDeviceByToken(ctx, candidate)
		if err == nil {
			return dev, http.StatusOK, ""
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusInternalServerError, "auth lookup error"
		}
	}

	// 2. Fleet fast-lane: trusted MLVPN CIDR + registered FrameFlow slug (when token not forced)
	if isTrustedSource && !bool(cfg.Fleet.RequireTokenOnTrustedCIDR) && fix.DeviceKey != "" {
		dev, err := s.store.GetDeviceBySlug(ctx, fix.DeviceKey)
		if err == nil && dev.Kind == db.DeviceKindFrameFlow {
			// If mlvpn_ip is pinned on the device, allow either exact MLVPN IP match or loopback (local relay/test)
			if dev.MLVPNIP == "" || clientIP == nil || clientIP.IsLoopback() || clientIP.String() == dev.MLVPNIP {
				return dev, http.StatusOK, ""
			}
		}
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusInternalServerError, "fleet lookup error"
		}
	}

	return nil, http.StatusUnauthorized, "unauthorized device"
}

func (s *Service) applyFix(ctx context.Context, cfg *config.Config, dev *db.Device, zones []privacy.Zone, fix Fix) {
	// Hold privacyMu.RLock across fresh privacy/device verification, SQLite persistence,
	// and live state update so concurrent stealth/zone/disable mutations cannot be raced
	// by an in-flight fix.
	s.privacyMu.RLock()
	cfg = s.cfgMgr.Current()
	freshDev, devErr := s.store.GetDeviceByID(ctx, dev.ID)
	if devErr != nil || !freshDev.Enabled {
		s.privacyMu.RUnlock()
		return
	}
	dev = freshDev
	if freshZones, zErr := s.store.ListPrivacyZones(ctx, dev.ID); zErr == nil {
		zones = freshZones
	}

	nowUnix := s.nowFn().Unix()
	recUnix := fix.RecordedAt.UTC().Unix()
	if recUnix <= 0 {
		recUnix = nowUnix
	}
	maxFuture := nowUnix + int64(cfg.Ingest.MaxClockSkewSeconds)
	if cfg.Ingest.MaxClockSkewSeconds > 0 && recUnix > maxFuture {
		recUnix = nowUnix
	}
	// Reject fixes older than max_clock_skew_seconds from mutating the live marker
	// (they are still allowed into position history after passing the privacy gate).
	tooOldForLive := cfg.Ingest.MaxClockSkewSeconds > 0 && (nowUnix-recUnix) > int64(cfg.Ingest.MaxClockSkewSeconds)
	_ = s.store.TouchDeviceLastSeen(ctx, dev.ID, nowUnix)

	// Strictly non-bypassable server-side privacy gate BEFORE storage and broadcast
	gate := privacy.Evaluate(bool(cfg.Privacy.GlobalStealth), dev.Stealth, zones, fix.Lat, fix.Lon)
	if !gate.Allowed {
		status := StatusPrivacyZone
		if gate.Reason == privacy.ReasonGlobalStealth || gate.Reason == privacy.ReasonDeviceStealth {
			status = StatusStealth
		}

		// Update live state to masked only if this fix is within the live window and at least as recent as the current live fix
		shouldEmit := false
		var blackoutState LiveDeviceState

		if !tooOldForLive {
			s.liveMu.Lock()
			prev, exists := s.live[dev.ID]
			if !exists || recUnix >= prev.UpdatedAt {
				blackoutState = LiveDeviceState{
					DeviceID:      dev.ID,
					Slug:          dev.Slug,
					DisplayName:   dev.DisplayName,
					Kind:          dev.Kind,
					Color:         dev.Color,
					IncludeInAll:  dev.IncludeInAll,
					Status:        status,
					PrivacyHidden: true,
					Battery:       fix.Battery,
					Charging:      fix.Charging,
					UpdatedAt:     recUnix,
				}
				s.live[dev.ID] = blackoutState
				shouldEmit = true
			}
			s.liveMu.Unlock()
		}
		s.privacyMu.RUnlock()

		if shouldEmit {
			if sink := s.getEventSink(); sink != nil {
				sink.OnPrivacyBlackout(blackoutState, gate.Reason)
			}
		}
		return
	}

	// Sanitized fix is allowed: optionally persist to history
	if bool(cfg.Modules.HistoryEnabled) {
		_ = s.store.InsertPosition(ctx, db.Position{
			DeviceID:   dev.ID,
			Lat:        fix.Lat,
			Lon:        fix.Lon,
			Alt:        fix.Alt,
			SpeedMS:    fix.SpeedMS,
			Bearing:    fix.Bearing,
			Accuracy:   fix.Accuracy,
			Battery:    fix.Battery,
			RecordedAt: recUnix,
		})
	}

	if tooOldForLive {
		s.privacyMu.RUnlock()
		return
	}

	// Guard live marker against out-of-order offline buffered fixes
	var updatedState LiveDeviceState
	shouldEmit := false

	s.liveMu.Lock()
	prev, exists := s.live[dev.ID]
	if !exists || recUnix >= prev.UpdatedAt {
		lat := fix.Lat
		lon := fix.Lon
		updatedState = LiveDeviceState{
			DeviceID:      dev.ID,
			Slug:          dev.Slug,
			DisplayName:   dev.DisplayName,
			Kind:          dev.Kind,
			Color:         dev.Color,
			IncludeInAll:  dev.IncludeInAll,
			Status:        StatusLive,
			PrivacyHidden: false,
			Lat:           &lat,
			Lon:           &lon,
			Alt:           fix.Alt,
			SpeedMS:       fix.SpeedMS,
			Bearing:       fix.Bearing,
			Accuracy:      fix.Accuracy,
			Battery:       fix.Battery,
			Charging:      fix.Charging,
			UpdatedAt:     recUnix,
			Extras:        fix.Extras,
		}
		s.live[dev.ID] = updatedState
		shouldEmit = true
	}
	s.liveMu.Unlock()
	s.privacyMu.RUnlock()

	if shouldEmit {
		if sink := s.getEventSink(); sink != nil {
			sink.OnPositionUpdate(updatedState)
		}
	}
}

func (s *Service) allowRate(dev *db.Device, cfg *config.Config) bool {
	rps := cfg.Ingest.RateLimitPerSec
	burst := cfg.Ingest.RateLimitBurst
	if rps <= 0 || burst <= 0 {
		return true
	}
	// Fleet devices on MLVPN are operator-controlled; apply rate limit strictly to external send-only trackers
	if dev.Kind == db.DeviceKindFrameFlow {
		return true
	}

	s.limMu.Lock()
	defer s.limMu.Unlock()

	dl, ok := s.limiters[dev.ID]
	if !ok || dl.rps != rps || dl.burst != burst {
		dl = &deviceLimiter{
			limiter: rate.NewLimiter(rate.Limit(rps), burst),
			rps:     rps,
			burst:   burst,
		}
		s.limiters[dev.ID] = dl
	}
	return dl.limiter.Allow()
}

// extractClientIP resolves the caller IP safely. Proxy headers (X-Forwarded-For / X-Real-IP)
// are honored ONLY when the direct TCP peer is loopback (e.g. local Apache reverse proxy),
// preventing external callers from spoofing MLVPN tunnel IPs.
func extractClientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	directIP := net.ParseIP(host)
	if directIP == nil {
		return nil
	}
	if directIP.IsLoopback() {
		// Standard reverse proxies (e.g. local Apache ProxyPass) append the real client IP
		// to the right of X-Forwarded-For, so the rightmost entry cannot be spoofed by the caller.
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if ip := net.ParseIP(strings.TrimSpace(parts[i])); ip != nil {
					return ip
				}
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip
			}
		}
	}
	return directIP
}

func ipInAnyCIDR(ip net.IP, nets []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// MarshalExtrasJSON is a helper to serialize Extras cleanly when needed.
func (st LiveDeviceState) MarshalExtrasJSON() []byte {
	if len(st.Extras) == 0 {
		return nil
	}
	b, _ := json.Marshal(st.Extras)
	return b
}
