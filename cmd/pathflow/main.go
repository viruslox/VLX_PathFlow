package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/controlapi"
	"github.com/viruslox/vlx_pathflow/internal/db"
	"github.com/viruslox/vlx_pathflow/internal/ingest"
	"github.com/viruslox/vlx_pathflow/internal/overlays"
	"github.com/viruslox/vlx_pathflow/internal/ws"
)

const version = "0.5.0-dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version", "-v", "version":
			fmt.Printf("VLX_PathFlow %s — Geospatial & Telemetry tier (VLX Stream Flow ecosystem)\n", version)
			return
		case "install":
			fmt.Println("VLX_PathFlow installer is scheduled for Milestone 6 (internal/install).")
			os.Exit(1)
		}
	}

	configFlag := flag.String("config", "", "Path to pathflow.settings YAML configuration file")
	flag.Parse()

	explicitPath := *configFlag
	if explicitPath == "" && flag.NArg() > 0 {
		explicitPath = flag.Arg(0)
	}
	cfgPath := config.ResolveConfigPath(explicitPath, os.Getenv("CONFIG_PATH"))

	log.Printf("Starting VLX_PathFlow %s...", version)
	log.Printf("Loading configuration from %s", cfgPath)

	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}
	cfg := cfgMgr.Current()

	log.Println("--- VLX PathFlow Configuration Status ---")
	log.Printf("Database:            %s", cfg.Database.Path)
	log.Printf("Ingest/Overlay Bind: %s:%d (prefix=%v)", cfg.Server.BindAddress, cfg.Server.Port, cfg.Server.PathPrefix != "")
	log.Printf("Module Ingest:       %v (osmand default=%s, owntracks=%v)", cfg.Modules.IngestEnabled, cfg.Ingest.OsmAndDefaultSpeedUnit, cfg.Ingest.OwnTracksEnabled)
	log.Printf("Module HUD Overlay:  %v", cfg.Modules.HUDOverlayEnabled)
	log.Printf("Module Map Overlay:  %v", cfg.Modules.MapOverlayEnabled)
	log.Printf("Module History:      %v (retention=%dh)", cfg.Modules.HistoryEnabled, cfg.Privacy.HistoryRetentionHours)
	log.Printf("Global Stealth:      %v (zone_jitter=%v)", cfg.Privacy.GlobalStealth, cfg.Privacy.ZoneCenterJitter)
	log.Printf("Control API:         %v (%s:%d)", cfg.ControlAPI.Enable, cfg.ControlAPI.BindAddress, cfg.ControlAPI.Port)
	log.Println("-----------------------------------------")

	store, err := db.Open(cfg.Database.Path)
	if err != nil {
		log.Fatalf("Failed to initialize SQLite database: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("Warning: error closing database: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Best-effort startup fleet sync when FrameFlow's peers.yaml is present on this host
	if peersPath := cfg.Fleet.FrameFlowPeersFile; peersPath != "" {
		if _, err := os.Stat(peersPath); err == nil {
			if res, err := ingest.SyncFleetPeers(ctx, store, peersPath); err != nil {
				log.Printf("Warning: startup FrameFlow fleet sync failed (%s): %v", peersPath, err)
			} else {
				log.Printf("Synced %d FrameFlow fleet unit(s) from %s (created=%d, updated=%d)", res.Total, peersPath, res.Created, res.Updated)
			}
		}
	}

	ingestSvc := ingest.NewService(cfgMgr, store)
	hub := ws.NewHub(cfgMgr, store, ingestSvc)
	overlaySrv := overlays.NewServer(cfgMgr, hub, "")

	var shutdownOnce sync.Once
	triggerShutdown := func() {
		shutdownOnce.Do(func() {
			log.Println("Graceful shutdown requested...")
			cancel()
		})
	}

	ctrlSrv := controlapi.NewServer(cfgMgr, store, ingestSvc, hub, triggerShutdown)

	// Main Ingest + Overlay HTTP Server (:8010)
	mainMux := http.NewServeMux()
	ingestSvc.RegisterRoutes(mainMux)
	mainMux.Handle("/", overlaySrv.Handler())

	mainHTTP := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Server.BindAddress, cfg.Server.Port),
		Handler:           mainMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Always-on Control API HTTP Server (127.0.0.1:8780)
	var ctrlHTTP *http.Server
	if bool(cfg.ControlAPI.Enable) {
		ctrlHTTP = &http.Server{
			Addr:              fmt.Sprintf("%s:%d", cfg.ControlAPI.BindAddress, cfg.ControlAPI.Port),
			Handler:           ctrlSrv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	// Background supervisors
	go func() {
		if err := cfgMgr.Watch(ctx); err != nil {
			log.Printf("Warning: config watcher stopped: %v", err)
		}
	}()
	go store.StartRetentionPruner(ctx, 15*time.Minute, func() int {
		return cfgMgr.Current().Privacy.HistoryRetentionHours
	})
	go hub.StartStaleWatchdog(ctx, 10*time.Second)

	// Start HTTP listeners
	errCh := make(chan error, 2)
	go func() {
		log.Printf("Ingest & Overlay server listening on http://%s", mainHTTP.Addr)
		if err := mainHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("ingest/overlay server: %w", err)
		}
	}()

	if ctrlHTTP != nil {
		go func() {
			log.Printf("Control API listening on http://%s", ctrlHTTP.Addr)
			if err := ctrlHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("control api server: %w", err)
			}
		}()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	exitCode := 0
	select {
	case sig := <-sigCh:
		log.Printf("Received signal %s, shutting down...", sig)
		triggerShutdown()
	case srvErr := <-errCh:
		log.Printf("Fatal server error: %v", srvErr)
		exitCode = 1
		triggerShutdown()
	case <-ctx.Done():
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()

	if ctrlHTTP != nil {
		if err := ctrlHTTP.Shutdown(shutCtx); err != nil {
			log.Printf("Warning: control API shutdown error: %v", err)
		}
	}
	if err := mainHTTP.Shutdown(shutCtx); err != nil {
		log.Printf("Warning: main HTTP shutdown error: %v", err)
	}
	if exitCode != 0 {
		os.Exit(exitCode)
	}
	log.Println("VLX_PathFlow stopped cleanly.")
}
