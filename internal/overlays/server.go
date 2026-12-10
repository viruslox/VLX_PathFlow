package overlays

import (
	"bytes"
	"crypto/subtle"
	"fmt"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/ws"
	staticassets "github.com/viruslox/vlx_pathflow/static"
)

const blankOverlayHTML = `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><title>VLX PathFlow Overlay Disabled</title></head><body style="margin:0;background:transparent;overflow:hidden;"></body></html>`

type templateData struct {
	WebsocketPath    string
	AssetPrefix      string
	GPSEventType     string
	DefaultDevice    string
	DefaultSpeedUnit string
	MapStyleURL      string
	MapAttribution   string
	DefaultLat       float64
	DefaultLon       float64
	DefaultZoom      int
	MaxTrailPoints   int
}

// OverlayURLBundle holds ready-to-paste VisionBridge Z-layer URLs.
type OverlayURLBundle struct {
	HUDEnabled bool              `json:"hud_enabled"`
	MapEnabled bool              `json:"map_enabled"`
	AllMapURL  string            `json:"all_map_url"`
	Devices    map[string]DevURL `json:"devices"`
	Teams      map[string]string `json:"teams"`
}

type DevURL struct {
	HUD string `json:"hud"`
	Map string `json:"map"`
}

// Server serves the secret-prefixed HUD and Map overlays, static overlay assets,
// and the scoped WebSocket endpoint for VisionBridge / OBS Browser Sources.
type Server struct {
	cfgMgr    *config.Manager
	hub       *ws.Hub
	staticDir string
}

// NewServer creates an overlay Server. staticDir may be empty to auto-resolve
// <pathflow_DIR>/static -> ./static -> embedded staticassets.FS.
func NewServer(cfgMgr *config.Manager, hub *ws.Hub, staticDir string) *Server {
	return &Server{
		cfgMgr:    cfgMgr,
		hub:       hub,
		staticDir: staticDir,
	}
}

// Handler returns an http.Handler routing overlay HTML pages, static JS/CSS assets,
// and WebSocket upgrades strictly under server.path_prefix (no public map routes).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Current()
	prefix := cfg.Server.PathPrefix // normalized: "" or "/secret"

	relPath := r.URL.Path
	if prefix != "" {
		// Require exact prefix boundary so "/secret2" cannot match "/secret"
		if !strings.HasPrefix(relPath, prefix+"/") && relPath != prefix {
			http.NotFound(w, r)
			return
		}
		gotPrefix := relPath[:len(prefix)]
		if subtle.ConstantTimeCompare([]byte(gotPrefix), []byte(prefix)) != 1 {
			http.NotFound(w, r)
			return
		}
		relPath = strings.TrimPrefix(relPath, prefix)
	}

	wsPath := cfg.Server.WebsocketPath
	if wsPath == "" {
		wsPath = "/ws"
	}

	switch {
	case relPath == wsPath:
		if s.hub == nil {
			http.Error(w, "websocket hub unavailable", http.StatusServiceUnavailable)
			return
		}
		s.hub.ServeWS(w, r)
		return

	case relPath == "/overlay/hud" || relPath == "/gps_overlay.html":
		s.handleHUDOverlay(w, r, cfg)
		return

	case relPath == "/overlay/map":
		s.handleMapOverlay(w, r, cfg)
		return

	case strings.HasPrefix(relPath, "/static/"):
		s.handleStaticAsset(w, r, cfg, strings.TrimPrefix(relPath, "/static/"))
		return

	default:
		http.NotFound(w, r)
		return
	}
}

func (s *Server) handleHUDOverlay(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if !bool(cfg.Modules.HUDOverlayEnabled) {
		w.Header().Set("X-PathFlow-Module", "disabled")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(blankOverlayHTML))
		return
	}

	s.renderTemplate(w, cfg, "hud_overlay.html")
}

func (s *Server) handleMapOverlay(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if !bool(cfg.Modules.MapOverlayEnabled) {
		w.Header().Set("X-PathFlow-Module", "disabled")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(blankOverlayHTML))
		return
	}

	s.renderTemplate(w, cfg, "map_overlay.html")
}

func (s *Server) renderTemplate(w http.ResponseWriter, cfg *config.Config, filename string) {
	raw, err := s.readStaticFile(cfg, filename)
	if err != nil {
		http.Error(w, "overlay template not found", http.StatusInternalServerError)
		return
	}

	tmpl, err := template.New(filename).Parse(string(raw))
	if err != nil {
		http.Error(w, "overlay template parse error", http.StatusInternalServerError)
		return
	}

	defLat, defLon := 45.4642, 9.1900
	if len(cfg.Overlays.Map.DefaultCenter) == 2 {
		defLat = cfg.Overlays.Map.DefaultCenter[0]
		defLon = cfg.Overlays.Map.DefaultCenter[1]
	}

	assetPrefix := cfg.Server.PathPrefix
	wsFullPath := assetPrefix + cfg.Server.WebsocketPath

	data := templateData{
		WebsocketPath:    wsFullPath,
		AssetPrefix:      assetPrefix,
		GPSEventType:     cfg.Overlays.HUD.EventType,
		DefaultDevice:    cfg.Overlays.HUD.DefaultDevice,
		DefaultSpeedUnit: cfg.Overlays.HUD.DefaultSpeedUnit,
		MapStyleURL:      cfg.Overlays.Map.StyleURL,
		MapAttribution:   cfg.Overlays.Map.Attribution,
		DefaultLat:       defLat,
		DefaultLon:       defLon,
		DefaultZoom:      cfg.Overlays.Map.DefaultZoom,
		MaxTrailPoints:   cfg.Overlays.Map.MaxBreadcrumbPoints,
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		http.Error(w, "overlay template render error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleStaticAsset(w http.ResponseWriter, r *http.Request, cfg *config.Config, rel string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Strictly allow flat filenames with .js or .css extensions (prevent traversal or raw template leakage)
	clean := filepath.Clean(rel)
	if clean == "." || strings.Contains(clean, "/") || strings.Contains(clean, "\\") || strings.Contains(clean, "..") {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(clean))
	if ext != ".js" && ext != ".css" {
		http.NotFound(w, r)
		return
	}

	raw, err := s.readStaticFile(cfg, clean)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ct := mime.TypeByExtension(ext)
	if ct == "" {
		if ext == ".js" {
			ct = "application/javascript; charset=utf-8"
		} else {
			ct = "text/css; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) readStaticFile(cfg *config.Config, filename string) ([]byte, error) {
	candidates := make([]string, 0, 3)
	if s.staticDir != "" {
		candidates = append(candidates, filepath.Join(s.staticDir, filename))
	}
	if cfg != nil && cfg.PathFlowDir != "" {
		candidates = append(candidates, filepath.Join(cfg.PathFlowDir, "static", filename))
	}
	candidates = append(candidates, filepath.Join("static", filename))

	for _, p := range candidates {
		if b, err := os.ReadFile(p); err == nil {
			return b, nil
		}
	}
	return fs.ReadFile(staticassets.FS, filename)
}

// BuildOverlayURLs generates ready-to-paste VisionBridge Z-layer URLs for every device,
// team, and the "all authorized" view.
func BuildOverlayURLs(baseURL string, cfg *config.Config, deviceSlugs, teamSlugs []string) OverlayURLBundle {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = fmt.Sprintf("http://127.0.0.1:%d", cfg.Server.Port)
	}
	root := base + cfg.Server.PathPrefix

	bundle := OverlayURLBundle{
		HUDEnabled: bool(cfg.Modules.HUDOverlayEnabled),
		MapEnabled: bool(cfg.Modules.MapOverlayEnabled),
		AllMapURL:  root + "/overlay/map?scope=all",
		Devices:    make(map[string]DevURL, len(deviceSlugs)),
		Teams:      make(map[string]string, len(teamSlugs)),
	}

	for _, slug := range deviceSlugs {
		escaped := url.QueryEscape(slug)
		bundle.Devices[slug] = DevURL{
			HUD: root + "/overlay/hud?device=" + escaped + "&speed=1&alt=1&pos=1",
			Map: root + "/overlay/map?device=" + escaped + "&trail=1",
		}
	}
	for _, slug := range teamSlugs {
		escaped := url.QueryEscape(slug)
		bundle.Teams[slug] = root + "/overlay/map?team=" + escaped + "&trail=1"
	}
	return bundle
}
