package ingest

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

type recordingSink struct {
	mu        sync.Mutex
	updates   []LiveDeviceState
	blackouts []struct {
		state  LiveDeviceState
		reason privacy.Reason
	}
}

func (s *recordingSink) OnPositionUpdate(st LiveDeviceState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, st)
}

func (s *recordingSink) OnPrivacyBlackout(st LiveDeviceState, reason privacy.Reason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blackouts = append(s.blackouts, struct {
		state  LiveDeviceState
		reason privacy.Reason
	}{state: st, reason: reason})
}

func setupIngestTest(t *testing.T) (*Service, *db.Store, *config.Manager, *recordingSink) {
	t.Helper()
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")
	dbPath := filepath.Join(tmpDir, "pathflow.db")

	rawCfg := `database:
  path: "` + dbPath + `"
modules:
  ingest_enabled: true
  hud_overlay_enabled: true
  map_overlay_enabled: true
  history_enabled: true
ingest:
  osmand_default_speed_unit: "knots"
  owntracks_enabled: true
  rate_limit_per_sec: 100.0
  rate_limit_burst: 50
  max_clock_skew_seconds: 300
fleet:
  trusted_cidrs:
    - "10.1.0.0/16"
    - "127.0.0.1/32"
  require_token_on_trusted_cidr: false
privacy:
  global_stealth: false
  stale_timeout_seconds: 120
  zone_center_jitter: true
  max_jitter_ratio: 0.25
  history_retention_hours: 24
`
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0644); err != nil {
		t.Fatal(err)
	}
	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	svc := NewService(cfgMgr, store)
	sink := &recordingSink{}
	svc.SetEventSink(sink)
	return svc, store, cfgMgr, sink
}

func TestOsmAndClassicQueryAndFormNormalization(t *testing.T) {
	svc, store, _, sink := setupIngestTest(t)
	ctx := context.Background()

	_, token, err := store.CreateDevice(ctx, db.Device{
		Slug:         "android-01",
		DisplayName:  "Android 01",
		Kind:         db.DeviceKindExternal,
		Enabled:      true,
		IncludeInAll: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Classic GET with default speed in knots (10 knots = 5.14444 m/s)
	ts := time.Now().UTC().Unix() - 10
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/ingest/osmand?id="+token+"&lat=45.4642&lon=9.1900&speed=10&altitude=120.5&bearing=370&accuracy=6.5&batt=82&charge=true&timestamp="+itoa(ts),
		nil)
	req.RemoteAddr = "203.0.113.10:54321"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	st, ok := svc.GetLiveState("android-01")
	if !ok || st.Lat == nil || st.SpeedMS == nil || st.Bearing == nil || st.Battery == nil {
		t.Fatalf("missing normalized fields in live state: %+v", st)
	}
	if math.Abs(*st.SpeedMS-5.144444) > 1e-4 {
		t.Errorf("expected 10 knots -> 5.1444 m/s, got %f", *st.SpeedMS)
	}
	if math.Abs(*st.Bearing-10.0) > 1e-6 {
		t.Errorf("expected bearing 370 normalized to 10, got %f", *st.Bearing)
	}
	if *st.Battery != 82 {
		t.Errorf("expected battery 82, got %f", *st.Battery)
	}

	// 2. Classic POST form-urlencoded with speed_unit=ms and custom vlx_* extra
	form := url.Values{
		"id":         {token},
		"lat":        {"45.4700"},
		"lon":        {"9.1950"},
		"speed":      {"12.5"},
		"speed_unit": {"ms"},
		"timestamp":  {itoa(ts + 5)},
		"vlx_camera": {"active"},
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/osmand", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.RemoteAddr = "203.0.113.10:54322"
	rec2 := httptest.NewRecorder()
	svc.HandleOsmAnd(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on form POST, got %d: %s", rec2.Code, rec2.Body.String())
	}
	st2, _ := svc.GetLiveState("android-01")
	if st2.SpeedMS == nil || *st2.SpeedMS != 12.5 {
		t.Errorf("expected speed_unit=ms 12.5, got %v", st2.SpeedMS)
	}
	if st2.Extras["vlx_camera"] != "active" {
		t.Errorf("expected vlx_camera extra preserved, got %+v", st2.Extras)
	}

	// 3. valid=false returns 200 OK silently without overwriting live position
	req3 := httptest.NewRequest(http.MethodGet,
		"/api/v1/ingest/osmand?id="+token+"&lat=0&lon=0&valid=false&timestamp="+itoa(ts+10),
		nil)
	req3.RemoteAddr = "203.0.113.10:54323"
	rec3 := httptest.NewRecorder()
	svc.HandleOsmAnd(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for valid=false, got %d", rec3.Code)
	}
	st3, _ := svc.GetLiveState("android-01")
	if *st3.Lat != 45.4700 {
		t.Errorf("valid=false must not overwrite live position, got lat=%f", *st3.Lat)
	}
	if len(sink.updates) != 2 {
		t.Errorf("expected 2 sink updates, got %d", len(sink.updates))
	}
}

func TestTraccarV9NestedJSONSingleBatchAndOutOfOrderGuard(t *testing.T) {
	svc, store, _, _ := setupIngestTest(t)
	ctx := context.Background()

	dev, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "traccar9-phone",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	tNew := now.Add(-10 * time.Second).Format(time.RFC3339)
	tOld := now.Add(-60 * time.Second).Format(time.RFC3339)

	// Send a Traccar Client v9 batched JSON where the second fix is OLDER than the first
	// and carries negative sentinels (-1) for speed/heading.
	payload := `{
		"device_id": "` + token + `",
		"location": [
			{
				"timestamp": "` + tNew + `",
				"coords": {
					"latitude": 45.5000,
					"longitude": 9.2000,
					"altitude": 130.0,
					"speed": 8.4,
					"heading": 180.0,
					"accuracy": 4.5
				},
				"is_moving": true,
				"battery": { "level": 0.85, "is_charging": false }
			},
			{
				"timestamp": "` + tOld + `",
				"coords": {
					"latitude": 45.4000,
					"longitude": 9.1000,
					"altitude": 110.0,
					"speed": -1,
					"heading": -1,
					"accuracy": 12.0
				},
				"battery": { "level": -1, "is_charging": false }
			}
		]
	}`

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/osmand", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:4444"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for Traccar v9 batch, got %d: %s", rec.Code, rec.Body.String())
	}

	// Live position must stay at the NEWER fix (45.5000), never jumping backwards to 45.4000!
	st, ok := svc.GetLiveState("traccar9-phone")
	if !ok || st.Lat == nil || *st.Lat != 45.5000 {
		t.Fatalf("expected live marker at newer fix 45.5000, got %+v", st)
	}
	// Speed in Traccar v9 JSON is already m/s (NOT knots!)
	if st.SpeedMS == nil || *st.SpeedMS != 8.4 {
		t.Errorf("expected speed 8.4 m/s without knots scaling, got %v", st.SpeedMS)
	}
	// Battery 0.85 scaled to 85%
	if st.Battery == nil || *st.Battery != 85.0 {
		t.Errorf("expected battery 85.0, got %v", st.Battery)
	}

	// Both valid points were stored chronologically in history, and the older one has nil speed/bearing/battery
	hist, err := store.GetRecentPositions(ctx, dev.ID, 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("expected 2 history points, got %d err=%v", len(hist), err)
	}
	if hist[0].Lat != 45.4000 || hist[0].SpeedMS != nil || hist[0].Bearing != nil || hist[0].Battery != nil {
		t.Errorf("expected negative sentinels normalized to nil on older fix, got %+v", hist[0])
	}
}

func TestFlatOsmAndJSONAndOwnTracksHTTP(t *testing.T) {
	svc, store, _, _ := setupIngestTest(t)
	ctx := context.Background()

	_, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "owntracks-01",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Flat OsmAnd JSON with string-encoded numbers
	flatBody := `{"id":"` + token + `","lat":"45.46","lon":"9.19","speed":"36","speed_unit":"kmh"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/osmand", strings.NewReader(flatBody))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.20:1000"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("flat OsmAnd JSON failed: %d %s", rec.Code, rec.Body.String())
	}
	st, _ := svc.GetLiveState("owntracks-01")
	if st.SpeedMS == nil || math.Abs(*st.SpeedMS-10.0) > 1e-6 {
		t.Errorf("expected 36 km/h -> 10 m/s, got %v", st.SpeedMS)
	}

	// 2. OwnTracks control message (_type: transition) -> 200 OK []
	ctrlReq := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/owntracks?token="+token, strings.NewReader(`{"_type":"transition","event":"enter"}`))
	ctrlReq.Header.Set("Content-Type", "application/json")
	ctrlRec := httptest.NewRecorder()
	svc.HandleOwnTracks(ctrlRec, ctrlReq)
	if ctrlRec.Code != http.StatusOK || strings.TrimSpace(ctrlRec.Body.String()) != "[]" {
		t.Fatalf("expected 200 OK [] for OwnTracks transition, got %d %q", ctrlRec.Code, ctrlRec.Body.String())
	}

	// 3. OwnTracks location (_type: location, vel in km/h -> m/s)
	nowSec := time.Now().UTC().Unix()
	otBody := `{"_type":"location","lat":45.48,"lon":9.21,"alt":150,"vel":72,"cog":270,"acc":8,"batt":91,"tst":` + itoa(nowSec+5) + `}`
	otReq := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/owntracks?token="+token, strings.NewReader(otBody))
	otReq.Header.Set("Content-Type", "application/json")
	otReq.RemoteAddr = "203.0.113.20:1001"
	otRec := httptest.NewRecorder()
	svc.HandleOwnTracks(otRec, otReq)
	if otRec.Code != http.StatusOK {
		t.Fatalf("OwnTracks location failed: %d %s", otRec.Code, otRec.Body.String())
	}
	st2, _ := svc.GetLiveState("owntracks-01")
	if st2.SpeedMS == nil || math.Abs(*st2.SpeedMS-20.0) > 1e-6 {
		t.Errorf("expected OwnTracks 72 km/h -> 20 m/s, got %v", st2.SpeedMS)
	}
}

func TestMLVPNFleetFastLaneAndSpoofProtection(t *testing.T) {
	svc, store, _, _ := setupIngestTest(t)
	ctx := context.Background()

	if _, _, err := store.UpsertFleetDevice(ctx, "backpack-01", "Backpack 01", "10.1.10.2"); err != nil {
		t.Fatal(err)
	}

	// 1. Legitimate FrameFlow SBC push from MLVPN IP 10.1.10.2 (no token needed)
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/ingest/osmand?id=backpack-01&lat=45.4642&lon=9.1900&speed=5.0&speed_unit=ms",
		nil)
	req.RemoteAddr = "10.1.10.2:41234"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected MLVPN fleet fast-lane 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Spoofing attempt via local Apache proxy: attacker sends X-Forwarded-For: 10.1.10.2,
	//    Apache appends real client IP -> "10.1.10.2, 203.0.113.99" -> MUST be rejected (401)!
	spoofReq := httptest.NewRequest(http.MethodPost,
		"/api/v1/ingest/osmand?id=backpack-01&lat=45.4642&lon=9.1900",
		nil)
	spoofReq.RemoteAddr = "127.0.0.1:50000"
	spoofReq.Header.Set("X-Forwarded-For", "10.1.10.2, 203.0.113.99")
	spoofRec := httptest.NewRecorder()
	svc.HandleOsmAnd(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on spoofed X-Forwarded-For, got %d", spoofRec.Code)
	}

	// 3. Direct external IP attempting to use fleet slug without token -> 401
	extReq := httptest.NewRequest(http.MethodPost,
		"/api/v1/ingest/osmand?id=backpack-01&lat=45.4642&lon=9.1900",
		nil)
	extReq.RemoteAddr = "198.51.100.55:12345"
	extRec := httptest.NewRecorder()
	svc.HandleOsmAnd(extRec, extReq)
	if extRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for untrusted external IP using fleet slug, got %d", extRec.Code)
	}
}

func TestServerSidePrivacyZoneGateZeroLeakage(t *testing.T) {
	svc, store, _, sink := setupIngestTest(t)
	ctx := context.Background()

	dev, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "streamer-01",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Add 2 km exclusion zone centered on (45.4642, 9.1900)
	effLat, effLon, err := privacy.ComputeEffectiveCenter(45.4642, 9.1900, 2.0, true, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label:        "Home",
		CenterLat:    45.4642,
		CenterLon:    9.1900,
		RadiusKm:     2.0,
		EffectiveLat: effLat,
		EffectiveLon: effLon,
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	// Send fix directly inside the exclusion zone
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/ingest/osmand?id="+token+"&lat=45.4642&lon=9.1900&speed=5&speed_unit=ms",
		nil)
	req.RemoteAddr = "203.0.113.44:9999"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)

	// Must return 200 OK (no boundary oracle)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK even when masked, got %d", rec.Code)
	}

	// HARD INVARIANT: zero rows persisted in SQLite positions!
	hist, err := store.GetRecentPositions(ctx, dev.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 0 {
		t.Fatalf("PRIVACY VIOLATION: excluded position was stored in DB: %+v", hist)
	}

	// Live state must be masked with nil coordinates
	st, ok := svc.GetLiveState("streamer-01")
	if !ok || !st.PrivacyHidden || st.Status != StatusPrivacyZone || st.Lat != nil || st.Lon != nil {
		t.Fatalf("PRIVACY VIOLATION: expected masked live state with nil coords, got %+v", st)
	}

	// Blackout event emitted, zero position updates emitted
	if len(sink.updates) != 0 || len(sink.blackouts) != 1 || sink.blackouts[0].reason != privacy.ReasonExclusionZone {
		t.Fatalf("expected 0 updates and 1 exclusion blackout, got updates=%d blackouts=%+v", len(sink.updates), sink.blackouts)
	}
}

func TestRateLimitDisabledDeviceAndModuleToggle(t *testing.T) {
	svc, store, cfgMgr, _ := setupIngestTest(t)
	ctx := context.Background()

	// Tighten rate limit to burst=1
	if _, err := cfgMgr.SetScalar("ingest.rate_limit_per_sec", 0.01); err != nil {
		t.Fatal(err)
	}
	if _, err := cfgMgr.SetScalar("ingest.rate_limit_burst", 1); err != nil {
		t.Fatal(err)
	}

	_, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "ext-limited",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	send := func() int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/ingest/osmand?id="+token+"&lat=45.1&lon=9.1", nil)
		req.RemoteAddr = "203.0.113.80:1111"
		rec := httptest.NewRecorder()
		svc.HandleOsmAnd(rec, req)
		return rec.Code
	}

	if code := send(); code != http.StatusOK {
		t.Fatalf("first request should succeed, got %d", code)
	}
	if code := send(); code != http.StatusTooManyRequests {
		t.Fatalf("second immediate request should be rate limited (429), got %d", code)
	}

	// Disabled device -> 403 Forbidden
	disabled := false
	if _, err := store.UpdateDevice(ctx, "ext-limited", db.DeviceUpdate{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if code := send(); code != http.StatusForbidden {
		t.Fatalf("disabled device should return 403, got %d", code)
	}

	// Disabling ingest module -> 503 Service Unavailable
	if _, err := cfgMgr.SetScalar("modules.ingest_enabled", false); err != nil {
		t.Fatal(err)
	}
	if code := send(); code != http.StatusServiceUnavailable {
		t.Fatalf("disabled ingest module should return 503, got %d", code)
	}
}

func TestSyncFleetPeersFromFrameFlowYAML(t *testing.T) {
	_, store, _, _ := setupIngestTest(t)
	ctx := context.Background()

	peersPath := filepath.Join(t.TempDir(), "peers.yaml")
	yamlContent := `peers:
  - slot: 0
    name: "backpack-01"
    key: "secret0"
  - slot: 2
    name: "backpack-02"
    key: "secret2"
  - slot: 5
    name: "van-alpha"
    client_tun_ip: "10.1.99.2"
`
	if err := os.WriteFile(peersPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := SyncFleetPeers(ctx, store, peersPath)
	if err != nil {
		t.Fatalf("SyncFleetPeers failed: %v", err)
	}
	if res.Total != 3 || res.Created != 3 || res.Updated != 0 {
		t.Fatalf("unexpected sync result: %+v", res)
	}

	d0, err := store.GetDeviceBySlug(ctx, "backpack-01")
	if err != nil || d0.MLVPNIP != "10.1.10.2" {
		t.Fatalf("expected slot 0 -> 10.1.10.2, got %+v err=%v", d0, err)
	}
	d2, err := store.GetDeviceBySlug(ctx, "backpack-02")
	if err != nil || d2.MLVPNIP != "10.1.12.2" {
		t.Fatalf("expected slot 2 -> 10.1.12.2, got %+v err=%v", d2, err)
	}
	d5, err := store.GetDeviceBySlug(ctx, "van-alpha")
	if err != nil || d5.MLVPNIP != "10.1.99.2" {
		t.Fatalf("expected explicit override 10.1.99.2, got %+v err=%v", d5, err)
	}

	// Second sync is idempotent (0 created, 0 updated when unchanged)
	res2, err := SyncFleetPeers(ctx, store, peersPath)
	if err != nil || res2.Created != 0 || res2.Updated != 0 {
		t.Fatalf("expected idempotent second sync (0 created, 0 updated), got %+v err=%v", res2, err)
	}
}

func TestClockSkewZeroTimestampBatchCapAndReevaluatePrivacy(t *testing.T) {
	svc, store, _, sink := setupIngestTest(t)
	ctx := context.Background()

	dev, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "audit-dev",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. timestamp=0 and far-future timestamp (year 2099) must clamp to server now
	now := time.Now().UTC().Unix()
	for _, tsVal := range []string{"0", "4102444800"} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/ingest/osmand?id="+token+"&lat=45.4642&lon=9.1900&timestamp="+tsVal, nil)
		req.RemoteAddr = "203.0.113.50:1234"
		rec := httptest.NewRecorder()
		svc.HandleOsmAnd(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for ts=%s, got %d", tsVal, rec.Code)
		}
	}
	st, ok := svc.GetLiveState("audit-dev")
	if !ok || st.UpdatedAt < now-5 || st.UpdatedAt > now+5 {
		t.Fatalf("expected clamped UpdatedAt near %d, got %+v", now, st)
	}
	latest, err := store.GetLatestPosition(ctx, dev.ID)
	if err != nil || latest.RecordedAt < now-5 || latest.RecordedAt > now+5 {
		t.Fatalf("expected clamped DB RecordedAt near %d, got %+v err=%v", now, latest, err)
	}

	// 2. Adding a privacy zone while device is stationary + ReevaluateDevicePrivacy masks RAM immediately
	if _, err := store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label: "NewZone", CenterLat: 45.4642, CenterLon: 9.1900, RadiusKm: 1.0,
		EffectiveLat: 45.4642, EffectiveLon: 9.1900, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReevaluateDevicePrivacy(ctx, dev.ID); err != nil {
		t.Fatalf("ReevaluateDevicePrivacy failed: %v", err)
	}
	stMasked, ok := svc.GetLiveState("audit-dev")
	if !ok || !stMasked.PrivacyHidden || stMasked.Lat != nil || len(sink.blackouts) != 1 {
		t.Fatalf("expected immediate privacy blackout on stationary device, got st=%+v blackouts=%d", stMasked, len(sink.blackouts))
	}

	// 3. RemoveDevice evicts from live cache cleanly
	svc.RemoveDevice(dev.ID)
	if _, exists := svc.GetLiveState("audit-dev"); exists {
		t.Fatalf("expected deleted device evicted from live cache")
	}

	// 4. Oversized batch (> maxBatchFixes) rejected with 400 Bad Request
	var sb strings.Builder
	sb.WriteString(`[`)
	for i := 0; i < maxBatchFixes+1; i++ {
		if i > 0 {
			sb.WriteString(`,`)
		}
		sb.WriteString(`{"id":"` + token + `","lat":45.1,"lon":9.1}`)
	}
	sb.WriteString(`]`)
	bigReq := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/osmand", strings.NewReader(sb.String()))
	bigReq.Header.Set("Content-Type", "application/json")
	bigRec := httptest.NewRecorder()
	svc.HandleOsmAnd(bigRec, bigReq)
	if bigRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for batch exceeding maxBatchFixes, got %d", bigRec.Code)
	}
}

func TestStaleFixBeyondClockSkewStoredInHistoryWithoutMutatingLive(t *testing.T) {
	svc, store, _, sink := setupIngestTest(t)
	ctx := context.Background()

	dev, token, err := store.CreateDevice(ctx, db.Device{
		Slug:    "buffered-dev",
		Kind:    db.DeviceKindExternal,
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Send a fix 2 hours old (exceeds max_clock_skew_seconds=300)
	oldTS := time.Now().UTC().Unix() - 7200
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/ingest/osmand?id="+token+"&lat=45.4642&lon=9.1900&timestamp="+itoa(oldTS), nil)
	req.RemoteAddr = "203.0.113.55:4444"
	rec := httptest.NewRecorder()
	svc.HandleOsmAnd(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for old buffered fix, got %d", rec.Code)
	}

	// Live state must NOT be populated and WS sink must NOT fire
	if _, exists := svc.GetLiveState("buffered-dev"); exists {
		t.Fatalf("expected fix older than max_clock_skew_seconds not to mutate live marker")
	}
	if len(sink.updates) != 0 {
		t.Fatalf("expected 0 live broadcasts for old buffered fix, got %d", len(sink.updates))
	}

	// History table MUST still record the valid fix
	hist, err := store.GetRecentPositions(ctx, dev.ID, 10)
	if err != nil || len(hist) != 1 || hist[0].RecordedAt != oldTS {
		t.Fatalf("expected old fix persisted in history with RecordedAt=%d, got %+v err=%v", oldTS, hist, err)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
