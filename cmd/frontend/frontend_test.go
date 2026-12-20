package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/controlapi"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/ws"
)

func TestLoadFrontendConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "frontend.settings")
	raw := `# comment
bind_address=127.0.0.1
bind_port=8099
PF_GUI_USER="ops"
PF_GUI_PASS="gui_pass"
backend_address=127.0.0.1
backend_port=8789
backend_user=pathflow
backend_pass=ctrl_pass
`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := loadFrontendConfig(p)
	if cfg.BindAddr != "127.0.0.1" || cfg.BindPort != "8099" || cfg.GUIUser != "ops" || cfg.GUIPass != "gui_pass" {
		t.Fatalf("unexpected GUI config: %+v", cfg)
	}
	if cfg.BackendPort != "8789" || cfg.BackendUser != "pathflow" || cfg.BackendPass != "ctrl_pass" {
		t.Fatalf("unexpected backend config: %+v", cfg)
	}

	// Empty / missing bind_address must default strictly to 127.0.0.1 (never 0.0.0.0)
	defCfg := loadFrontendConfig(filepath.Join(t.TempDir(), "nonexistent.settings"))
	if defCfg.BindAddr != "127.0.0.1" {
		t.Fatalf("expected default BindAddr 127.0.0.1, got %q", defCfg.BindAddr)
	}
}

func TestFrontendAuthAndBackendProxyHeaderInjection(t *testing.T) {
	var gotBackendUser, gotBackendPass string
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBackendUser, gotBackendPass, _ = r.BasicAuth()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(backendSrv.Close)

	u, err := url.Parse(backendSrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	cfg := frontendConfig{
		GUIUser:     "ops",
		GUIPass:     "guisecret",
		BackendAddr: u.Hostname(),
		BackendPort: u.Port(),
		BackendUser: "ctrluser",
		BackendPass: "ctrlsecret",
	}

	spa := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("SPA_INDEX"))
	})

	h, err := buildFrontendHandler(cfg, spa)
	if err != nil {
		t.Fatal(err)
	}

	// /health unauthenticated -> 200
	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", hRec.Code)
	}

	// / without creds -> 401
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without GUI auth, got %d", unauthRec.Code)
	}

	// /api/status with GUI creds -> proxies to backend with backend Basic Auth injected!
	apiReq := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	apiReq.SetBasicAuth("ops", "guisecret")
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on proxied /api/status, got %d", apiRec.Code)
	}
	if gotBackendUser != "ctrluser" || gotBackendPass != "ctrlsecret" {
		t.Fatalf("expected injected backend creds (ctrluser/ctrlsecret), got (%q/%q)", gotBackendUser, gotBackendPass)
	}
}

func TestFrontendWebSocketProxySameOriginAndCSRFBlock(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")
	dbPath := filepath.Join(tmpDir, "pathflow.db")

	rawCfg := `database:
  path: "` + dbPath + `"
control_api:
  enable: true
  user: "ctrluser"
  pass: "ctrlsecret"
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
	ctrlSrv := httptest.NewServer(controlapi.NewServer(cfgMgr, store, ingestSvc, hub, nil).Handler())
	t.Cleanup(ctrlSrv.Close)

	bu, _ := url.Parse(ctrlSrv.URL)
	fHandler, err := buildFrontendHandler(frontendConfig{
		GUIUser:     "ops",
		GUIPass:     "guisecret",
		BackendAddr: bu.Hostname(),
		BackendPort: bu.Port(),
		BackendUser: "ctrluser",
		BackendPass: "ctrlsecret",
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	frontSrv := httptest.NewServer(fHandler)
	t.Cleanup(frontSrv.Close)

	wsURL := "ws" + strings.TrimPrefix(frontSrv.URL, "http") + "/api/ws"
	authHdr := "Basic " + base64.StdEncoding.EncodeToString([]byte("ops:guisecret"))

	// 1. Cross-origin WS hijack attempt -> 403 Forbidden
	evilHdr := http.Header{
		"Authorization": []string{authHdr},
		"Origin":        []string{"https://evil.example.com"},
	}
	_, evilResp, err := websocket.DefaultDialer.Dial(wsURL, evilHdr)
	if err == nil || evilResp == nil || evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin WS, err=%v resp=%v", err, evilResp)
	}

	// 2. Same-origin WS via Apache X-Forwarded-Host -> succeeds and receives ops snapshot!
	okHdr := http.Header{
		"Authorization":    []string{authHdr},
		"X-Forwarded-Host": []string{"ops.example.com"},
		"Origin":           []string{"https://ops.example.com"},
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, okHdr)
	if err != nil {
		t.Fatalf("expected proxied same-origin WS to succeed, got: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(msg), `"type":"snapshot"`) {
		t.Fatalf("expected ops snapshot through frontend WS proxy, got msg=%q err=%v", string(msg), err)
	}
}
