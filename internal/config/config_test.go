package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadTemplateConfig(t *testing.T) {
	templatePath := filepath.Join("..", "..", "config", "pathflow.settings.template")
	cfg, err := LoadConfig(templatePath)
	if err != nil {
		t.Fatalf("LoadConfig(%s) failed: %v", templatePath, err)
	}

	if cfg.Server.Port != 8010 {
		t.Errorf("expected server.port 8010, got %d", cfg.Server.Port)
	}
	if cfg.ControlAPI.Port != 8780 {
		t.Errorf("expected control_api.port 8780, got %d", cfg.ControlAPI.Port)
	}
	if !bool(cfg.Modules.IngestEnabled) || !bool(cfg.Modules.HUDOverlayEnabled) || !bool(cfg.Modules.MapOverlayEnabled) {
		t.Errorf("expected default modules enabled in template")
	}
	if cfg.Ingest.OsmAndDefaultSpeedUnit != "knots" {
		t.Errorf("expected osmand default speed unit knots, got %q", cfg.Ingest.OsmAndDefaultSpeedUnit)
	}
	if !bool(cfg.Privacy.ZoneCenterJitter) || cfg.Privacy.MaxJitterRatio != 0.25 {
		t.Errorf("unexpected privacy jitter settings: jitter=%v ratio=%v", cfg.Privacy.ZoneCenterJitter, cfg.Privacy.MaxJitterRatio)
	}
	if cfg.Overlays.HUD.EventType != "gps" {
		t.Errorf("expected hud event_type gps, got %q", cfg.Overlays.HUD.EventType)
	}
}

func TestFlexBoolAndEnvExpansion(t *testing.T) {
	t.Setenv("PF_TEST_SECRET", "s3cr3t_val")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")

	raw := `# Top comment
modules:
  ingest_enabled: yes
  hud_overlay_enabled: no
  map_overlay_enabled: true
  history_enabled: false
control_api:
  pass: "${PF_TEST_SECRET}"
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if !bool(cfg.Modules.IngestEnabled) || bool(cfg.Modules.HUDOverlayEnabled) || !bool(cfg.Modules.MapOverlayEnabled) || bool(cfg.Modules.HistoryEnabled) {
		t.Fatalf("unexpected FlexBool values: %+v", cfg.Modules)
	}
	if cfg.ControlAPI.Pass != "s3cr3t_val" {
		t.Fatalf("expected env expanded password, got %q", cfg.ControlAPI.Pass)
	}

	// Literal '$' without braces must NOT be stripped from passwords
	litPath := filepath.Join(tmpDir, "literal.settings")
	if err := os.WriteFile(litPath, []byte("control_api:\n  pass: \"my$ecret!Pass\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	litCfg, err := LoadConfig(litPath)
	if err != nil {
		t.Fatalf("LoadConfig literal failed: %v", err)
	}
	if litCfg.ControlAPI.Pass != "my$ecret!Pass" {
		t.Fatalf("literal '$' in password was corrupted: got %q", litCfg.ControlAPI.Pass)
	}

	// Reject quoted booleans
	badPath := filepath.Join(tmpDir, "bad.settings")
	if err := os.WriteFile(badPath, []byte("modules:\n  ingest_enabled: \"yes\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(badPath); err == nil {
		t.Fatalf("expected error for quoted boolean")
	}
}

func TestUpdateScalarPreservesCommentsAndEnvRefs(t *testing.T) {
	t.Setenv("PF_PASS", "expanded-pass")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")

	raw := `# Header comment must survive
modules:
  map_overlay_enabled: true # inline comment
privacy:
  global_stealth: false
control_api:
  pass: "${PF_PASS}"
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}

	if err := UpdateScalar(cfgPath, "modules.map_overlay_enabled", false); err != nil {
		t.Fatalf("UpdateScalar failed: %v", err)
	}
	if err := UpdateScalar(cfgPath, "privacy.global_stealth", true); err != nil {
		t.Fatalf("UpdateScalar failed: %v", err)
	}

	updatedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedStr := string(updatedBytes)

	if !strings.Contains(updatedStr, "# Header comment must survive") {
		t.Errorf("header comment was lost:\n%s", updatedStr)
	}
	if !strings.Contains(updatedStr, "# inline comment") {
		t.Errorf("inline comment was lost:\n%s", updatedStr)
	}
	if !strings.Contains(updatedStr, "${PF_PASS}") {
		t.Errorf("${PF_PASS} reference was clobbered:\n%s", updatedStr)
	}

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("reload after UpdateScalar failed: %v", err)
	}
	if bool(cfg.Modules.MapOverlayEnabled) {
		t.Errorf("expected map_overlay_enabled=false")
	}
	if !bool(cfg.Privacy.GlobalStealth) {
		t.Errorf("expected global_stealth=true")
	}
	if cfg.ControlAPI.Pass != "expanded-pass" {
		t.Errorf("expected env expansion to still work, got %q", cfg.ControlAPI.Pass)
	}
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"invalid server port", func(c *Config) { c.Server.Port = 0 }},
		{"invalid control port", func(c *Config) { c.ControlAPI.Port = 70000 }},
		{"invalid speed unit", func(c *Config) { c.Ingest.OsmAndDefaultSpeedUnit = "furlongs" }},
		{"invalid CIDR", func(c *Config) { c.Fleet.TrustedCIDRs = []string{"not-a-cidr"} }},
		{"jitter ratio too high", func(c *Config) { c.Privacy.MaxJitterRatio = 0.95 }},
		{"invalid HUD unit", func(c *Config) { c.Overlays.HUD.DefaultSpeedUnit = "knots" }},
		{"default center out of bounds", func(c *Config) { c.Overlays.Map.DefaultCenter = []float64{95, 0} }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Errorf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestResolveConfigPathPriority(t *testing.T) {
	if got := ResolveConfigPath("/custom/file.settings", "/env/file.settings"); got != "/custom/file.settings" {
		t.Errorf("explicit path should win, got %q", got)
	}
	if got := ResolveConfigPath("", "/env/file.settings"); got != "/env/file.settings" {
		t.Errorf("env path should win when explicit empty, got %q", got)
	}
}

func TestManagerHotReloadWatch(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")
	if err := os.WriteFile(cfgPath, []byte("privacy:\n  global_stealth: false\n"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(cfgPath)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	reloaded := make(chan bool, 2)
	mgr.OnChange(func(_, next *Config) {
		reloaded <- bool(next.Privacy.GlobalStealth)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = mgr.Watch(ctx)
	}()

	// Give watcher a moment to attach
	time.Sleep(50 * time.Millisecond)

	if err := UpdateScalar(cfgPath, "privacy.global_stealth", true); err != nil {
		t.Fatalf("UpdateScalar failed: %v", err)
	}

	select {
	case stealth := <-reloaded:
		if !stealth {
			t.Fatalf("expected reloaded global_stealth=true")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for fsnotify hot-reload")
	}
}
