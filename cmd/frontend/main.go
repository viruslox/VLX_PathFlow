package main

import (
	"crypto/subtle"
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/ui"
)

const version = "0.6.0-dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v" || os.Args[1] == "version") {
		fmt.Printf("VLX_PathFlow_frontend %s — Private Operations Map & Admin GUI\n", version)
		return
	}

	cfgFlag := flag.String("config", "", "Path to frontend.settings configuration file")
	flag.Parse()

	cfgPath := *cfgFlag
	if cfgPath == "" && flag.NArg() > 0 {
		cfgPath = flag.Arg(0)
	}
	cfg := loadFrontendConfig(cfgPath)

	backend := "http://" + net.JoinHostPort(cfg.BackendAddr, cfg.BackendPort)
	handler, err := buildFrontendHandler(cfg, ui.Handler())
	if err != nil {
		log.Fatalf("invalid backend configuration %q: %v", backend, err)
	}

	bind := net.JoinHostPort(cfg.BindAddr, cfg.BindPort)
	srv := &http.Server{
		Addr:              bind,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Printf("VLX_PathFlow_frontend %s listening on http://%s -> backend %s", version, bind, backend)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("frontend server failed: %v", err)
	}
}

func buildFrontendHandler(cfg frontendConfig, spaHandler http.Handler) (http.Handler, error) {
	backend := "http://" + net.JoinHostPort(cfg.BackendAddr, cfg.BackendPort)
	target, err := url.Parse(backend)
	if err != nil {
		return nil, err
	}

	proxy := httputil.NewSingleHostReverseProxy(target)

	// Inject backend Control API Basic Auth so the browser only ever needs GUI credentials.
	// ReverseProxy transparently forwards both REST (/api/*) and Operator WebSocket (/api/ws).
	backendAuth := ""
	if cfg.BackendUser != "" {
		backendAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(cfg.BackendUser+":"+cfg.BackendPass))
	}
	origDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		origDirector(r)
		r.Host = target.Host
		if backendAuth != "" {
			r.Header.Set("Authorization", backendAuth)
		} else {
			r.Header.Del("Authorization")
		}
		// Keep WebSocket Origin aligned with the local Control API target after the
		// frontend has already verified Basic Auth and same-origin for browser requests.
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && r.Header.Get("Origin") != "" {
			r.Header.Set("Origin", target.Scheme+"://"+target.Host)
		}
	}

	apiHandler := withSameOriginWSCheck(proxy)

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.Handle("/api/", apiHandler)
	mux.Handle("/", spaHandler)

	return withGUIAuth(cfg.GUIUser, cfg.GUIPass, mux), nil
}

// withSameOriginWSCheck verifies that browser WebSocket upgrade requests originate
// from the frontend's own Host (or Apache X-Forwarded-Host) to prevent cross-site WS hijacking.
func withSameOriginWSCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
				u, err := url.Parse(origin)
				if err != nil {
					http.Error(w, "invalid origin", http.StatusForbidden)
					return
				}
				expectedHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
				if expectedHost == "" {
					expectedHost = r.Host
				} else if idx := strings.IndexByte(expectedHost, ','); idx >= 0 {
					expectedHost = strings.TrimSpace(expectedHost[:idx])
				}
				if !strings.EqualFold(u.Host, expectedHost) && !strings.EqualFold(u.Host, r.Host) {
					http.Error(w, "cross-origin websocket forbidden", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// withGUIAuth enforces Basic Auth across the private operations GUI (no public map),
// exempting only /health. Fails closed when credentials are unconfigured.
func withGUIAuth(user, pass string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		if strings.TrimSpace(user) == "" || pass == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="VLX_PathFlow GUI"`)
			http.Error(w, "gui credentials not configured", http.StatusUnauthorized)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok ||
			subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="VLX_PathFlow GUI"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
