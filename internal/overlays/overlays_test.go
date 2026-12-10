package overlays

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/ws"
)

func setupOverlaysTest(t *testing.T) (*Server, *config.Manager) {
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
  port: 8010
  path_prefix: "/mysecret"
  websocket_path: "/ws"
overlays:
  hud:
    event_type: "gps"
    default_device: "backpack-01"
    default_speed_unit: "kmh"
  map:
    style_url: "https://tiles.openfreemap.org/styles/liberty"
    default_center: [45.4642, 9.1900]
    default_zoom: 15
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
	srv := NewServer(cfgMgr, hub, "")
	return srv, cfgMgr
}

func TestSecretPathPrefixEnforced(t *testing.T) {
	srv, _ := setupOverlaysTest(t)
	h := srv.Handler()

	// No public map or overlay routes allowed without exact path_prefix
	for _, path := range []string{"/", "/overlay/hud", "/overlay/map", "/wrong/overlay/map", "/mysecret2/overlay/map"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("path %q should return 404, got %d", path, rec.Code)
		}
	}
}

func TestHUDAndMapOverlaysRenderAndRespectModuleToggles(t *testing.T) {
	srv, cfgMgr := setupOverlaysTest(t)
	h := srv.Handler()

	// 1. HUD overlay renders with injected VLX_CONFIG (and legacy gps_overlay.html alias works)
	for _, path := range []string{"/mysecret/overlay/hud?device=backpack-01&speed=1", "/mysecret/gps_overlay.html"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d", path, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `WEBSOCKET_PATH: "\/mysecret\/ws"`) || !strings.Contains(body, `/mysecret/static/hud_overlay.js`) {
			t.Fatalf("%s missing injected VLX_CONFIG/script:\n%s", path, body)
		}
	}

	// 2. Map overlay renders MapLibre GL JS + map_overlay.js
	recMap := httptest.NewRecorder()
	h.ServeHTTP(recMap, httptest.NewRequest(http.MethodGet, "/mysecret/overlay/map?team=team-red", nil))
	if recMap.Code != http.StatusOK {
		t.Fatalf("map overlay expected 200, got %d", recMap.Code)
	}
	if !strings.Contains(recMap.Body.String(), "maplibre-gl") || !strings.Contains(recMap.Body.String(), "/mysecret/static/map_overlay.js") {
		t.Fatalf("map overlay missing MapLibre or script:\n%s", recMap.Body.String())
	}

	// 3. Disable map_overlay -> returns blank zero-overhead HTML with NO MapLibre / NO JS, while HUD stays active!
	if _, err := cfgMgr.SetScalar("modules.map_overlay_enabled", false); err != nil {
		t.Fatal(err)
	}
	recMapOff := httptest.NewRecorder()
	h.ServeHTTP(recMapOff, httptest.NewRequest(http.MethodGet, "/mysecret/overlay/map?scope=all", nil))
	if recMapOff.Code != http.StatusOK || recMapOff.Header().Get("X-PathFlow-Module") != "disabled" {
		t.Fatalf("expected disabled map header, got code=%d hdr=%q", recMapOff.Code, recMapOff.Header().Get("X-PathFlow-Module"))
	}
	if strings.Contains(recMapOff.Body.String(), "maplibre") || strings.Contains(recMapOff.Body.String(), "<script") {
		t.Fatalf("disabled map overlay must not load scripts/tiles:\n%s", recMapOff.Body.String())
	}

	// HUD still active
	recHudStillOn := httptest.NewRecorder()
	h.ServeHTTP(recHudStillOn, httptest.NewRequest(http.MethodGet, "/mysecret/overlay/hud", nil))
	if recHudStillOn.Header().Get("X-PathFlow-Module") == "disabled" || !strings.Contains(recHudStillOn.Body.String(), "hud_overlay.js") {
		t.Fatalf("HUD should remain active when only map is disabled")
	}

	// 4. Disable hud_overlay -> returns blank transparent HTML
	if _, err := cfgMgr.SetScalar("modules.hud_overlay_enabled", false); err != nil {
		t.Fatal(err)
	}
	recHudOff := httptest.NewRecorder()
	h.ServeHTTP(recHudOff, httptest.NewRequest(http.MethodGet, "/mysecret/overlay/hud", nil))
	if recHudOff.Header().Get("X-PathFlow-Module") != "disabled" || strings.Contains(recHudOff.Body.String(), "<script") {
		t.Fatalf("disabled HUD overlay must not load scripts:\n%s", recHudOff.Body.String())
	}
}

func TestStaticAssetsAndTraversalProtection(t *testing.T) {
	srv, _ := setupOverlaysTest(t)
	h := srv.Handler()

	// Allowed JS and CSS assets
	for _, asset := range []string{"/mysecret/static/hud_overlay.js", "/mysecret/static/map_overlay.js", "/mysecret/static/overlay.css"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, asset, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("expected 200 non-empty for %s, got %d len=%d", asset, rec.Code, rec.Body.Len())
		}
	}

	// Raw HTML templates and path traversal must return 404
	for _, blocked := range []string{"/mysecret/static/hud_overlay.html", "/mysecret/static/../go.mod", "/mysecret/static/embed.go"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, blocked, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404 for %s, got %d", blocked, rec.Code)
		}
	}
}

func TestBuildOverlayURLs(t *testing.T) {
	_, cfgMgr := setupOverlaysTest(t)
	bundle := BuildOverlayURLs("", cfgMgr.Current(), []string{"backpack-01"}, []string{"team-red"})

	if bundle.AllMapURL != "http://127.0.0.1:8010/mysecret/overlay/map?scope=all" {
		t.Errorf("unexpected AllMapURL: %q", bundle.AllMapURL)
	}
	if bundle.Devices["backpack-01"].HUD != "http://127.0.0.1:8010/mysecret/overlay/hud?device=backpack-01&speed=1&alt=1&pos=1" {
		t.Errorf("unexpected device HUD URL: %q", bundle.Devices["backpack-01"].HUD)
	}
	if bundle.Teams["team-red"] != "http://127.0.0.1:8010/mysecret/overlay/map?team=team-red&trail=1" {
		t.Errorf("unexpected team map URL: %q", bundle.Teams["team-red"])
	}
}
