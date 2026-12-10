package controlapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/overlays"
	"github.com/viruslox/vlx_pathflow/internal/ws"
)

type testEnv struct {
	ctrlHandler http.Handler
	ingestSvc   *ingest.Service
	cfgMgr      *config.Manager
	store       *db.Store
	hub         *ws.Hub
	shutdownHit atomic.Bool
	peersPath   string
}

func setupControlTest(t *testing.T) *testEnv {
	t.Helper()
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")
	dbPath := filepath.Join(tmpDir, "pathflow.db")
	peersPath := filepath.Join(tmpDir, "peers.yaml")

	peersYAML := `peers:
  - slot: 0
    name: "backpack-01"
    key: "k0"
  - slot: 1
    name: "backpack-02"
    key: "k1"
`
	if err := os.WriteFile(peersPath, []byte(peersYAML), 0644); err != nil {
		t.Fatal(err)
	}

	rawCfg := `database:
  path: "` + dbPath + `"
modules:
  ingest_enabled: true
  hud_overlay_enabled: true
  map_overlay_enabled: true
  history_enabled: true
server:
  port: 8010
  base_url: "https://track.example.com"
  path_prefix: "/secprefix"
  websocket_path: "/ws"
fleet:
  frameflow_peers_file: "` + peersPath + `"
  trusted_cidrs:
    - "10.1.0.0/16"
    - "127.0.0.1/32"
privacy:
  global_stealth: false
  stale_timeout_seconds: 120
  zone_center_jitter: true
  max_jitter_ratio: 0.25
control_api:
  enable: true
  bind_address: "127.0.0.1"
  port: 8780
  user: "admin"
  pass: "s3cr3t"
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
	hub := ws.NewHub(cfgMgr, store, ingestSvc)

	env := &testEnv{
		ingestSvc: ingestSvc,
		cfgMgr:    cfgMgr,
		store:     store,
		hub:       hub,
		peersPath: peersPath,
	}
	srv := NewServer(cfgMgr, store, ingestSvc, hub, func() {
		env.shutdownHit.Store(true)
	})
	env.ctrlHandler = srv.Handler()
	return env
}

func (e *testEnv) doAuthReq(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.SetBasicAuth("admin", "s3cr3t")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	e.ctrlHandler.ServeHTTP(rec, req)
	return rec
}

func TestBasicAuthAndHealth(t *testing.T) {
	env := setupControlTest(t)

	// /health is unauthenticated
	hRec := httptest.NewRecorder()
	env.ctrlHandler.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", hRec.Code)
	}

	// /api/status without auth -> 401
	uRec := httptest.NewRecorder()
	env.ctrlHandler.ServeHTTP(uRec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if uRec.Code != http.StatusUnauthorized || uRec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("expected 401 with WWW-Authenticate, got %d", uRec.Code)
	}

	// /api/status with wrong password -> 401
	wReq := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	wReq.SetBasicAuth("admin", "wrong")
	wRec := httptest.NewRecorder()
	env.ctrlHandler.ServeHTTP(wRec, wReq)
	if wRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", wRec.Code)
	}

	// /api/status with valid auth -> 200
	okRec := env.doAuthReq(t, http.MethodGet, "/api/status", "")
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/status, got %d: %s", okRec.Code, okRec.Body.String())
	}
}

func TestModulesStealthAndShutdown(t *testing.T) {
	env := setupControlTest(t)

	// Toggle map_overlay off -> persists to disk and updates live config
	rec := env.doAuthReq(t, http.MethodPost, "/api/module", `{"name":"map_overlay","enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("module toggle failed: %d %s", rec.Code, rec.Body.String())
	}
	if bool(env.cfgMgr.Current().Modules.MapOverlayEnabled) {
		t.Fatalf("expected map_overlay_enabled=false after toggle")
	}

	// Unknown module -> 400
	bad := env.doAuthReq(t, http.MethodPost, "/api/module", `{"name":"bogus","enabled":true}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bogus module, got %d", bad.Code)
	}

	// Global stealth toggle
	sRec := env.doAuthReq(t, http.MethodPost, "/api/stealth", `{"scope":"global","enabled":true}`)
	if sRec.Code != http.StatusOK || !bool(env.cfgMgr.Current().Privacy.GlobalStealth) {
		t.Fatalf("global stealth toggle failed: %d %s", sRec.Code, sRec.Body.String())
	}

	// Shutdown triggers callback
	shRec := env.doAuthReq(t, http.MethodPost, "/api/shutdown", "")
	if shRec.Code != http.StatusOK {
		t.Fatalf("shutdown expected 200, got %d", shRec.Code)
	}
}

func TestDevicesZonesTeamsFleetSyncAndImmediateReevaluation(t *testing.T) {
	env := setupControlTest(t)

	// 1. Sync FrameFlow fleet from peers.yaml
	syncRec := env.doAuthReq(t, http.MethodPost, "/api/devices/sync-fleet", "")
	if syncRec.Code != http.StatusOK {
		t.Fatalf("sync-fleet failed: %d %s", syncRec.Code, syncRec.Body.String())
	}
	var syncRes ingest.FleetSyncResult
	_ = json.Unmarshal(syncRec.Body.Bytes(), &syncRes)
	if syncRes.Total != 2 || syncRes.Created != 2 {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}

	// 2. Create external send-only device
	cRec := env.doAuthReq(t, http.MethodPost, "/api/devices",
		`{"slug":"runner-01","display_name":"Runner 01","kind":"external","color":"#e03131","include_in_all":true}`)
	if cRec.Code != http.StatusCreated {
		t.Fatalf("create device failed: %d %s", cRec.Code, cRec.Body.String())
	}
	var createdResp struct {
		Device       db.Device `json:"device"`
		IngestToken  string    `json:"ingest_token"`
		OsmAndURL    string    `json:"osmand_url"`
		OwnTracksURL string    `json:"owntracks_url"`
	}
	if err := json.Unmarshal(cRec.Body.Bytes(), &createdResp); err != nil {
		t.Fatal(err)
	}
	if createdResp.IngestToken == "" || !strings.Contains(createdResp.OsmAndURL, "/api/v1/ingest/osmand") {
		t.Fatalf("unexpected create device response: %+v", createdResp)
	}

	// 3. Push a live position for runner-01 via ingest
	inReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/ingest/osmand?id="+createdResp.IngestToken+"&lat=45.4642&lon=9.1900&speed=5&speed_unit=ms", nil)
	inReq.RemoteAddr = "203.0.113.10:1234"
	inRec := httptest.NewRecorder()
	env.ingestSvc.HandleOsmAnd(inRec, inReq)
	if inRec.Code != http.StatusOK {
		t.Fatalf("ingest failed: %d", inRec.Code)
	}

	// Verify GET /api/positions returns live unmasked coordinates
	pRec := env.doAuthReq(t, http.MethodGet, "/api/positions?device=runner-01&trail=1", "")
	if pRec.Code != http.StatusOK || !strings.Contains(pRec.Body.String(), "45.4642") {
		t.Fatalf("expected live coordinates in /api/positions, got %d %s", pRec.Code, pRec.Body.String())
	}

	// 4. Add circular exclusion zone covering runner-01's CURRENT stationary position
	//    -> MUST immediately re-evaluate and mask RAM without waiting for another GPS ping!
	zRec := env.doAuthReq(t, http.MethodPost, "/api/devices/runner-01/zones",
		`{"label":"Home","center_lat":45.4642,"center_lon":9.1900,"radius_km":1.5,"enabled":true}`)
	if zRec.Code != http.StatusCreated {
		t.Fatalf("create zone failed: %d %s", zRec.Code, zRec.Body.String())
	}
	var zCreated struct {
		Zone zoneResponse `json:"zone"`
	}
	_ = json.Unmarshal(zRec.Body.Bytes(), &zCreated)

	pMaskedRec := env.doAuthReq(t, http.MethodGet, "/api/positions?device=runner-01", "")
	if !strings.Contains(pMaskedRec.Body.String(), `"privacy_hidden":true`) || strings.Contains(pMaskedRec.Body.String(), "45.4642") {
		t.Fatalf("PRIVACY VIOLATION: newly added exclusion zone did not immediately mask live position: %s", pMaskedRec.Body.String())
	}

	// Update & Delete zone
	zIDStr := strconv.FormatInt(zCreated.Zone.ID, 10)
	zuRec := env.doAuthReq(t, http.MethodPatch, "/api/devices/runner-01/zones/"+zIDStr, `{"radius_km":2.0,"label":"Home 2km"}`)
	if zuRec.Code != http.StatusOK {
		t.Fatalf("update zone failed: %d %s", zuRec.Code, zuRec.Body.String())
	}
	zlRec := env.doAuthReq(t, http.MethodGet, "/api/devices/runner-01/zones", "")
	if zlRec.Code != http.StatusOK || !strings.Contains(zlRec.Body.String(), "Home 2km") {
		t.Fatalf("list zones failed: %d %s", zlRec.Code, zlRec.Body.String())
	}
	zdRec := env.doAuthReq(t, http.MethodDelete, "/api/devices/runner-01/zones/"+zIDStr, "")
	if zdRec.Code != http.StatusOK {
		t.Fatalf("delete zone failed: %d %s", zdRec.Code, zdRec.Body.String())
	}

	// 5. Teams CRUD + membership + Overlay URLs builder
	tRec := env.doAuthReq(t, http.MethodPost, "/api/teams", `{"slug":"team-alpha","name":"Team Alpha","color":"#3b5bdb"}`)
	if tRec.Code != http.StatusCreated {
		t.Fatalf("create team failed: %d %s", tRec.Code, tRec.Body.String())
	}
	tmRec := env.doAuthReq(t, http.MethodPut, "/api/teams/team-alpha/members", `{"devices":["backpack-01","runner-01"]}`)
	if tmRec.Code != http.StatusOK || !strings.Contains(tmRec.Body.String(), "backpack-01") {
		t.Fatalf("set team members failed: %d %s", tmRec.Code, tmRec.Body.String())
	}

	urlRec := env.doAuthReq(t, http.MethodGet, "/api/overlays/urls", "")
	if urlRec.Code != http.StatusOK {
		t.Fatalf("overlays/urls failed: %d %s", urlRec.Code, urlRec.Body.String())
	}
	var bundle overlays.OverlayURLBundle
	_ = json.Unmarshal(urlRec.Body.Bytes(), &bundle)
	if bundle.Teams["team-alpha"] != "http://127.0.0.1:8010/secprefix/overlay/map?team=team-alpha&trail=1" {
		t.Fatalf("unexpected team overlay URL: %+v", bundle)
	}

	// 6. Rotate token invalidates old token immediately
	rotRec := env.doAuthReq(t, http.MethodPost, "/api/devices/runner-01/rotate-token", "")
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate token failed: %d %s", rotRec.Code, rotRec.Body.String())
	}
	oldReq := httptest.NewRequest(http.MethodGet, "/api/v1/ingest/osmand?id="+createdResp.IngestToken+"&lat=45.1&lon=9.1", nil)
	oldReq.RemoteAddr = "203.0.113.10:1235"
	oldRec := httptest.NewRecorder()
	env.ingestSvc.HandleOsmAnd(oldRec, oldReq)
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for rotated-out token, got %d", oldRec.Code)
	}

	// 7. List devices never leaks ingest_token_hash
	ldRec := env.doAuthReq(t, http.MethodGet, "/api/devices", "")
	if ldRec.Code != http.StatusOK || strings.Contains(ldRec.Body.String(), "ingest_token_hash") {
		t.Fatalf("list devices failed or leaked hash: %d %s", ldRec.Code, ldRec.Body.String())
	}

	// 8. Delete device evicts it cleanly
	delRec := env.doAuthReq(t, http.MethodDelete, "/api/devices/runner-01", "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete device failed: %d %s", delRec.Code, delRec.Body.String())
	}
	if _, ok := env.ingestSvc.GetLiveState("runner-01"); ok {
		t.Fatalf("deleted device should be evicted from live state")
	}

	// Delete team
	dtRec := env.doAuthReq(t, http.MethodDelete, "/api/teams/team-alpha", "")
	if dtRec.Code != http.StatusOK {
		t.Fatalf("delete team failed: %d %s", dtRec.Code, dtRec.Body.String())
	}
}

func TestOpsWSIdempotentStealthDisableEvictionAndDeterministicPositions(t *testing.T) {
	env := setupControlTest(t)

	// Create two devices in reverse alphabetical order
	cZ := env.doAuthReq(t, http.MethodPost, "/api/devices", `{"slug":"z-dev","display_name":"Zeta","kind":"external","include_in_all":true}`)
	cA := env.doAuthReq(t, http.MethodPost, "/api/devices", `{"slug":"a-dev","display_name":"Alpha","kind":"external","include_in_all":true}`)
	var rZ, rA struct {
		IngestToken string `json:"ingest_token"`
	}
	_ = json.Unmarshal(cZ.Body.Bytes(), &rZ)
	_ = json.Unmarshal(cA.Body.Bytes(), &rA)

	// Push live fixes for both
	for _, tok := range []string{rZ.IngestToken, rA.IngestToken} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/ingest/osmand?id="+tok+"&lat=45.4&lon=9.1", nil)
		req.RemoteAddr = "203.0.113.10:1234"
		rec := httptest.NewRecorder()
		env.ingestSvc.HandleOsmAnd(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ingest failed: %d", rec.Code)
		}
	}

	// Deterministic alphabetical sorting on GET /api/positions
	pRec := env.doAuthReq(t, http.MethodGet, "/api/positions", "")
	var pResp struct {
		Positions []ingest.LiveDeviceState `json:"positions"`
	}
	_ = json.Unmarshal(pRec.Body.Bytes(), &pResp)
	if len(pResp.Positions) != 2 || pResp.Positions[0].Slug != "a-dev" || pResp.Positions[1].Slug != "z-dev" {
		t.Fatalf("expected deterministic alphabetical positions [a-dev, z-dev], got %+v", pResp.Positions)
	}

	// Dial authenticated operator WebSocket (/api/ws)
	srv := httptest.NewServer(env.ctrlHandler)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/ws"
	hdr := http.Header{"Authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("admin:s3cr3t"))}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial /api/ws failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Read initial snapshot
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn.ReadMessage()
	if err != nil {
		t.Fatalf("read initial ops snapshot failed: %v", err)
	}

	// Disabling z-dev via PATCH immediately evicts from RAM and pushes device_removed
	disRec := env.doAuthReq(t, http.MethodPatch, "/api/devices/z-dev", `{"enabled":false}`)
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable z-dev failed: %d", disRec.Code)
	}
	if _, ok := env.ingestSvc.GetLiveState("z-dev"); ok {
		t.Fatalf("disabled device must be evicted from live RAM")
	}
	var rem ws.MapEventEnvelope
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read device_removed failed: %v", err)
	}
	_ = json.Unmarshal(raw, &rem)
	if rem.Type != "device_removed" || rem.Slug != "z-dev" {
		t.Fatalf("expected device_removed for z-dev, got %+v", rem)
	}

	// Global stealth toggle must emit EXACTLY ONE privacy_blackout for a-dev (no duplicate!)
	sRec := env.doAuthReq(t, http.MethodPost, "/api/stealth", `{"scope":"global","enabled":true}`)
	if sRec.Code != http.StatusOK {
		t.Fatalf("global stealth failed: %d", sRec.Code)
	}
	var b1 ws.MapEventEnvelope
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, raw1, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read privacy_blackout failed: %v", err)
	}
	_ = json.Unmarshal(raw1, &b1)
	if b1.Type != "privacy_blackout" || b1.Device == nil || b1.Device.Slug != "a-dev" {
		t.Fatalf("expected privacy_blackout for a-dev, got %+v", b1)
	}

	// Verify NO duplicate frame arrives within 150ms
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, dup, err := conn.ReadMessage(); err == nil {
		t.Fatalf("unexpected duplicate frame after global stealth: %s", string(dup))
	}

	// 4. Create a brand-new offline device while global_stealth is active: GET /api/devices must report privacy_hidden=true
	cRec := env.doAuthReq(t, http.MethodPost, "/api/devices", `{"slug":"offline-dev","display_name":"Offline Dev","kind":"external"}`)
	if cRec.Code != http.StatusCreated {
		t.Fatalf("create offline-dev failed: %d", cRec.Code)
	}
	listRec := env.doAuthReq(t, http.MethodGet, "/api/devices", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list devices failed: %d", listRec.Code)
	}
	var listResp struct {
		Devices []struct {
			Slug          string `json:"slug"`
			LiveStatus    string `json:"live_status"`
			PrivacyHidden bool   `json:"privacy_hidden"`
		} `json:"devices"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	foundOffline := false
	for _, d := range listResp.Devices {
		if d.Slug == "offline-dev" {
			foundOffline = true
			if !d.PrivacyHidden || d.LiveStatus != "stealth" {
				t.Fatalf("expected offline-dev under global stealth to have privacy_hidden=true and live_status=stealth, got %+v", d)
			}
		}
	}
	if !foundOffline {
		t.Fatalf("offline-dev not found in /api/devices")
	}

	// 5. Deleting a team must broadcast scope_revoked to team-scoped WebSocket overlays
	tRec := env.doAuthReq(t, http.MethodPost, "/api/teams", `{"slug":"alpha","name":"Alpha"}`)
	if tRec.Code != http.StatusCreated {
		t.Fatalf("create team alpha failed: %d", tRec.Code)
	}
	mRec := env.doAuthReq(t, http.MethodPut, "/api/teams/alpha/members", `{"devices":["a-dev"]}`)
	if mRec.Code != http.StatusOK {
		t.Fatalf("set team members failed: %d", mRec.Code)
	}
	wsSrv := httptest.NewServer(http.HandlerFunc(env.hub.ServeWS))
	t.Cleanup(wsSrv.Close)
	teamWSURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/ws?team=alpha"
	teamConn, _, err := websocket.DefaultDialer.Dial(teamWSURL, nil)
	if err != nil {
		t.Fatalf("team ws dial failed: %v", err)
	}
	defer func() { _ = teamConn.Close() }()
	_, _, _ = teamConn.ReadMessage() // initial snapshot

	delRec := env.doAuthReq(t, http.MethodDelete, "/api/teams/alpha", "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete team alpha failed: %d", delRec.Code)
	}
	var revMsg ws.MapEventEnvelope
	_ = teamConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, revRaw, err := teamConn.ReadMessage()
	if err != nil {
		t.Fatalf("expected scope_revoked on team deletion: %v", err)
	}
	_ = json.Unmarshal(revRaw, &revMsg)
	if revMsg.Type != "device_removed" || revMsg.Slug != "a-dev" {
		t.Fatalf("unexpected team deletion WS event: %+v", revMsg)
	}
}
