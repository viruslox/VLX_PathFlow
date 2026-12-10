package ws

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

func setupWSTest(t *testing.T, broadcastMs int) (*Hub, *ingest.Service, *db.Store, *config.Manager, *httptest.Server) {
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
server:
  path_prefix: "/secret"
  websocket_path: "/ws"
ingest:
  osmand_default_speed_unit: "knots"
  rate_limit_per_sec: 100.0
  rate_limit_burst: 50
fleet:
  trusted_cidrs:
    - "10.1.0.0/16"
    - "127.0.0.1/32"
privacy:
  global_stealth: false
  stale_timeout_seconds: 1
  zone_center_jitter: false
overlays:
  hud:
    event_type: "gps"
    default_device: "backpack-01"
  map:
    broadcast_interval_ms: ` + itoa(broadcastMs) + `
`
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0644); err != nil {
		t.Fatal(err)
	}
	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ingestSvc := ingest.NewService(cfgMgr, store)
	hub := NewHub(cfgMgr, store, ingestSvc)

	mux := http.NewServeMux()
	ingestSvc.RegisterRoutes(mux)
	mux.HandleFunc("/secret/ws", hub.ServeWS)
	mux.HandleFunc("/ops/ws", hub.ServeOpsWS)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return hub, ingestSvc, store, cfgMgr, srv
}

func dialWS(t *testing.T, srvURL, path string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + path
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("dial %s failed (status %d): %v", wsURL, code, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readJSONTimeout(t *testing.T, conn *websocket.Conn, dst any) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read ws message failed: %v", err)
	}
	if err := json.Unmarshal(msg, dst); err != nil {
		t.Fatalf("unmarshal ws message %q failed: %v", string(msg), err)
	}
}

func pushOsmAnd(t *testing.T, srvURL, query string) {
	t.Helper()
	resp, err := http.Get(srvURL + "/api/v1/ingest/osmand?" + query)
	if err != nil {
		t.Fatalf("push OsmAnd failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from ingest, got %d", resp.StatusCode)
	}
}

func TestHUDWebSocketAndImmediatePrivacyBlackout(t *testing.T) {
	_, _, store, _, srv := setupWSTest(t, 50)
	ctx := context.Background()

	dev, tok, err := store.CreateDevice(ctx, db.Device{
		Slug:         "backpack-01",
		DisplayName:  "Backpack 01",
		Kind:         db.DeviceKindFrameFlow,
		Enabled:      true,
		IncludeInAll: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label: "Home", CenterLat: 45.4642, CenterLon: 9.1900, RadiusKm: 1.0,
		EffectiveLat: 45.4642, EffectiveLon: 9.1900, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	hudConn := dialWS(t, srv.URL, "/secret/ws?mode=hud&device=backpack-01")

	// 1. Allowed fix outside privacy zone
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.6000&lon=9.3000&altitude=150&speed=10&speed_unit=ms")

	var env HUDEventEnvelope
	readJSONTimeout(t, hudConn, &env)
	if env.Type != "gps" || env.Device != "backpack-01" || env.Data.PrivacyHidden {
		t.Fatalf("unexpected HUD frame: %+v", env)
	}
	if env.Data.Lat == nil || *env.Data.Lat != 45.6000 || env.Data.Speed == nil || *env.Data.Speed != 10.0 {
		t.Fatalf("unexpected HUD coordinates/speed: %+v", env.Data)
	}

	// 2. Fix inside Home privacy zone -> immediate privacy_hidden=true with nil coordinates
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.4642&lon=9.1900&speed=5&speed_unit=ms")

	var masked HUDEventEnvelope
	readJSONTimeout(t, hudConn, &masked)
	if !masked.Data.PrivacyHidden || masked.Data.Lat != nil || masked.Data.Lon != nil || masked.Data.Speed != nil {
		t.Fatalf("PRIVACY VIOLATION on HUD WS: %+v", masked)
	}
}

func TestMapScopeIsolationDeviceTeamAndAllAuthorized(t *testing.T) {
	_, _, store, _, srv := setupWSTest(t, 50)
	ctx := context.Background()

	_, tokA, _ := store.CreateDevice(ctx, db.Device{Slug: "dev-a", Kind: db.DeviceKindExternal, Enabled: true, IncludeInAll: true})
	_, tokB, _ := store.CreateDevice(ctx, db.Device{Slug: "dev-b", Kind: db.DeviceKindExternal, Enabled: true, IncludeInAll: false})
	_, tokC, _ := store.CreateDevice(ctx, db.Device{Slug: "dev-c", Kind: db.DeviceKindExternal, Enabled: true, IncludeInAll: false})

	_, _ = store.CreateTeam(ctx, db.Team{Slug: "team-red", Name: "Team Red"})
	_, _ = store.SetTeamMembers(ctx, "team-red", []string{"dev-a", "dev-b"})

	// Connect three scoped map clients (each immediately receives an empty snapshot)
	connDevice := dialWS(t, srv.URL, "/secret/ws?mode=map&device=dev-a")
	connTeam := dialWS(t, srv.URL, "/secret/ws?mode=map&team=team-red")
	connAll := dialWS(t, srv.URL, "/secret/ws?mode=map&scope=all")

	var snap MapEventEnvelope
	readJSONTimeout(t, connDevice, &snap)
	readJSONTimeout(t, connTeam, &snap)
	readJSONTimeout(t, connAll, &snap)

	// Push dev-c (NOT in team-red, NOT include_in_all), dev-b (in team-red, NOT include_in_all), dev-a (in all three)
	pushOsmAnd(t, srv.URL, "id="+tokC+"&lat=45.10&lon=9.10")
	pushOsmAnd(t, srv.URL, "id="+tokB+"&lat=45.20&lon=9.20")
	pushOsmAnd(t, srv.URL, "id="+tokA+"&lat=45.30&lon=9.30")

	// connDevice must ONLY receive dev-a
	var mDev MapEventEnvelope
	readJSONTimeout(t, connDevice, &mDev)
	if mDev.Device == nil || mDev.Device.Slug != "dev-a" {
		t.Fatalf("device-scoped client received wrong device: %+v", mDev)
	}

	// connTeam must receive dev-b then dev-a (NEVER dev-c)
	var mTeam1, mTeam2 MapEventEnvelope
	readJSONTimeout(t, connTeam, &mTeam1)
	readJSONTimeout(t, connTeam, &mTeam2)
	if mTeam1.Device.Slug != "dev-b" || mTeam2.Device.Slug != "dev-a" {
		t.Fatalf("team-scoped client received unexpected sequence: %s, %s", mTeam1.Device.Slug, mTeam2.Device.Slug)
	}

	// connAll must ONLY receive dev-a (dev-b & dev-c have include_in_all=false!)
	var mAll MapEventEnvelope
	readJSONTimeout(t, connAll, &mAll)
	if mAll.Device == nil || mAll.Device.Slug != "dev-a" {
		t.Fatalf("scope=all client leaked non-opt-in device: %+v", mAll)
	}
}

func TestMapThrottlingBypassedByPrivacyBlackout(t *testing.T) {
	// Set a long 5-second throttle interval to prove normal updates are coalesced
	// while privacy_blackout bypasses throttling immediately.
	_, _, store, _, srv := setupWSTest(t, 5000)
	ctx := context.Background()

	dev, tok, _ := store.CreateDevice(ctx, db.Device{Slug: "fast-dev", Kind: db.DeviceKindExternal, Enabled: true, IncludeInAll: true})
	_, _ = store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label: "Home", CenterLat: 45.4642, CenterLon: 9.1900, RadiusKm: 1.0,
		EffectiveLat: 45.4642, EffectiveLon: 9.1900, Enabled: true,
	})

	conn := dialWS(t, srv.URL, "/secret/ws?mode=map&device=fast-dev")
	var snap MapEventEnvelope
	readJSONTimeout(t, conn, &snap)

	// 1st allowed update passes immediately
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.60&lon=9.30")
	var u1 MapEventEnvelope
	readJSONTimeout(t, conn, &u1)
	if u1.Type != "position_update" {
		t.Fatalf("expected position_update, got %+v", u1)
	}

	// 2nd allowed update 1ms later is throttled; 3rd fix enters privacy zone -> MUST arrive immediately!
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.61&lon=9.31")
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.4642&lon=9.1900")

	var blackout MapEventEnvelope
	readJSONTimeout(t, conn, &blackout)
	if blackout.Type != "privacy_blackout" || blackout.Device == nil || !blackout.Device.PrivacyHidden {
		t.Fatalf("expected immediate privacy_blackout bypassing throttle, got %+v", blackout)
	}
}

func TestModuleToggleDisconnectsClientsAndOpsModeBlockedOnOverlayEndpoint(t *testing.T) {
	hub, _, _, cfgMgr, srv := setupWSTest(t, 50)

	// Overlay WS endpoint must forbid mode=ops (403)
	resp, err := http.Get(srv.URL + "/secret/ws?mode=ops")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for mode=ops on overlay WS endpoint, got %d", resp.StatusCode)
	}

	// Connect one HUD client and one Map client
	hudConn := dialWS(t, srv.URL, "/secret/ws?mode=hud&device=backpack-01")
	mapConn := dialWS(t, srv.URL, "/secret/ws?mode=map&scope=all")
	var snap MapEventEnvelope
	readJSONTimeout(t, mapConn, &snap)

	if st := hub.Stats(); st.HUDClients != 1 || st.MapClients != 1 {
		t.Fatalf("unexpected hub stats: %+v", st)
	}

	// Disable map_overlay live -> mapConn gets module_state(false) and closes; HUD remains connected!
	if _, err := cfgMgr.SetScalar("modules.map_overlay_enabled", false); err != nil {
		t.Fatal(err)
	}

	var modMsg MapEventEnvelope
	readJSONTimeout(t, mapConn, &modMsg)
	if modMsg.Type != "module_state" || modMsg.Module != "map_overlay" || modMsg.Enabled == nil || *modMsg.Enabled {
		t.Fatalf("expected module_state disabled frame on mapConn, got %+v", modMsg)
	}

	// New map WS upgrade must be rejected with 503 Service Unavailable
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/secret/ws?mode=map&scope=all"
	_, upgradeResp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil || upgradeResp == nil || upgradeResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on disabled map overlay WS upgrade, err=%v resp=%v", err, upgradeResp)
	}

	// HUD connection still alive
	_ = hudConn.SetWriteDeadline(time.Now().Add(time.Second))
	if err := hudConn.WriteMessage(websocket.PingMessage, nil); err != nil {
		t.Fatalf("HUD connection should remain active when only map_overlay is disabled: %v", err)
	}
}

func TestStaleWatchdogEmitsDeviceStale(t *testing.T) {
	hub, _, store, _, srv := setupWSTest(t, 50)
	ctx := context.Background()

	_, tok, _ := store.CreateDevice(ctx, db.Device{Slug: "stale-dev", Kind: db.DeviceKindExternal, Enabled: true, IncludeInAll: true})

	opsConn := dialWS(t, srv.URL, "/ops/ws")
	var snap MapEventEnvelope
	readJSONTimeout(t, opsConn, &snap)

	// Push a fix timestamped 5 seconds ago (stale_timeout_seconds is 1 in test config)
	oldTS := time.Now().UTC().Unix() - 5
	pushOsmAnd(t, srv.URL, "id="+tok+"&lat=45.5&lon=9.2&timestamp="+itoa64(oldTS))

	var u MapEventEnvelope
	readJSONTimeout(t, opsConn, &u)
	if u.Type != "position_update" {
		t.Fatalf("expected position_update, got %+v", u)
	}

	hub.CheckStaleNow()

	var staleMsg MapEventEnvelope
	readJSONTimeout(t, opsConn, &staleMsg)
	if staleMsg.Type != "device_stale" || staleMsg.Device == nil || staleMsg.Device.Slug != "stale-dev" || staleMsg.Device.Status != ingest.StatusStale {
		t.Fatalf("expected device_stale event, got %+v", staleMsg)
	}
}

func TestScopeRevokedAndDeviceRemovedIsolation(t *testing.T) {
	hub, _, _, _, srv := setupWSTest(t, 50)

	connAll := dialWS(t, srv.URL, "/secret/ws?mode=map&scope=all")
	connDevA := dialWS(t, srv.URL, "/secret/ws?mode=map&device=dev-a")
	connHudB := dialWS(t, srv.URL, "/secret/ws?mode=hud&device=dev-b")

	var snap MapEventEnvelope
	readJSONTimeout(t, connAll, &snap)
	readJSONTimeout(t, connDevA, &snap)

	// Revoking include_in_all for dev-a notifies scope=all only
	hub.BroadcastScopeRevoked("dev-a", "", true)
	var rev MapEventEnvelope
	readJSONTimeout(t, connAll, &rev)
	if rev.Type != "device_removed" || rev.Slug != "dev-a" {
		t.Fatalf("expected device_removed for dev-a on scope=all, got %+v", rev)
	}

	// Deleting dev-b masks HUD for dev-b and does NOT leak dev-b to device=dev-a
	hub.BroadcastDeviceRemoved("dev-b")
	var hudMasked HUDEventEnvelope
	readJSONTimeout(t, connHudB, &hudMasked)
	if !hudMasked.Data.PrivacyHidden || hudMasked.Data.Lat != nil {
		t.Fatalf("expected masked HUD frame on device removal, got %+v", hudMasked)
	}

	// Send a real update for dev-a to verify connDevA did NOT receive dev-b removal ahead of it
	lat, lon := 45.5, 9.2
	hub.OnPositionUpdate(ingest.LiveDeviceState{
		Slug: "dev-a", Status: ingest.StatusLive, IncludeInAll: false, Lat: &lat, Lon: &lon, UpdatedAt: time.Now().Unix(),
	})
	var devAMsg MapEventEnvelope
	readJSONTimeout(t, connDevA, &devAMsg)
	if devAMsg.Type != "position_update" || devAMsg.Device == nil || devAMsg.Device.Slug != "dev-a" {
		t.Fatalf("device=dev-a received leaked/unexpected frame: %+v", devAMsg)
	}
}

func TestConcurrentBroadcastAndDisconnectNoPanic(t *testing.T) {
	hub, _, _, _, srv := setupWSTest(t, 50)

	var wg sync.WaitGroup
	// Rapidly connect/disconnect clients while broadcasting concurrently under -race
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/secret/ws?mode=map&scope=all"
			conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			if err != nil {
				return
			}
			time.Sleep(15 * time.Millisecond)
			_ = conn.Close()
		}()
	}

	lat, lon := 45.46, 9.19
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			hub.OnPositionUpdate(ingest.LiveDeviceState{
				Slug: "stress-dev", Status: ingest.StatusLive, IncludeInAll: true,
				Lat: &lat, Lon: &lon, UpdatedAt: time.Now().Unix() + int64(idx),
			})
			if idx%10 == 0 {
				hub.DisconnectOverlayMode(ModeMap, "map_overlay")
			}
		}(i)
	}
	wg.Wait()
}

func itoa(v int) string {
	return itoa64(int64(v))
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
