package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viruslox/vlx_pathflow/internal/config"
)

func TestMergeYamlConfigPreservesUserEditsAndPrunesObsolete(t *testing.T) {
	t.Setenv("MY_SECRET_PASS", "from-env")
	tmpDir := t.TempDir()
	templatePath := filepath.Join("..", "..", "config", "pathflow.settings.template")
	existingPath := filepath.Join(tmpDir, "pathflow.settings")

	existing := `pathflow_USER: "customuser"
obsolete_top_key: "should-be-pruned"
modules:
  ingest_enabled: true
  map_overlay_enabled: false
  old_removed_module: true
server:
  port: 8015
  path_prefix: "/my-existing-secret"
control_api:
  pass: "${MY_SECRET_PASS}"
`
	if err := os.WriteFile(existingPath, []byte(existing), 0640); err != nil {
		t.Fatal(err)
	}

	if err := MergeConfigFile(existingPath, templatePath); err != nil {
		t.Fatalf("MergeConfigFile(YAML) failed: %v", err)
	}
	if info, err := os.Stat(existingPath); err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("expected merged pathflow.settings mode 0600, got %v err=%v", info.Mode().Perm(), err)
	}

	mergedRaw, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	mergedStr := string(mergedRaw)

	if strings.Contains(mergedStr, "obsolete_top_key") || strings.Contains(mergedStr, "old_removed_module") {
		t.Errorf("obsolete keys were not pruned:\n%s", mergedStr)
	}
	if !strings.Contains(mergedStr, "${MY_SECRET_PASS}") {
		t.Errorf("expected ${MY_SECRET_PASS} preserved verbatim:\n%s", mergedStr)
	}

	// Merged file must load and validate cleanly with config.LoadConfig
	cfg, err := config.LoadConfig(existingPath)
	if err != nil {
		t.Fatalf("LoadConfig on merged settings failed: %v", err)
	}
	if cfg.PathFlowUser != "customuser" || cfg.Server.Port != 8015 || cfg.Server.PathPrefix != "/my-existing-secret" {
		t.Errorf("user customizations were lost: user=%q port=%d prefix=%q", cfg.PathFlowUser, cfg.Server.Port, cfg.Server.PathPrefix)
	}
	if bool(cfg.Modules.MapOverlayEnabled) {
		t.Errorf("expected map_overlay_enabled=false preserved")
	}
	if cfg.ControlAPI.Pass != "from-env" {
		t.Errorf("expected env expansion after merge, got %q", cfg.ControlAPI.Pass)
	}
	// Missing keys from template should now be present with defaults
	if cfg.Ingest.OsmAndDefaultSpeedUnit != "knots" || cfg.ControlAPI.Port != 8780 {
		t.Errorf("missing template defaults were not inserted: speed=%q ctrl_port=%d", cfg.Ingest.OsmAndDefaultSpeedUnit, cfg.ControlAPI.Port)
	}
}

func TestMergeKeyValueFrontendSettings(t *testing.T) {
	tmpDir := t.TempDir()
	templatePath := filepath.Join("..", "..", "config", "frontend.settings.template")
	existingPath := filepath.Join(tmpDir, "frontend.settings")

	existing := `bind_port=9092
PF_GUI_USER=viruslox
PF_GUI_PASS=supersecret
OBSOLETE_KEY=dropme
`
	if err := os.WriteFile(existingPath, []byte(existing), 0640); err != nil {
		t.Fatal(err)
	}

	if err := MergeConfigFile(existingPath, templatePath); err != nil {
		t.Fatalf("MergeConfigFile(KEY=VALUE) failed: %v", err)
	}

	out, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	str := string(out)
	if !strings.Contains(str, "bind_port=9092") || !strings.Contains(str, "PF_GUI_USER=viruslox") || !strings.Contains(str, "PF_GUI_PASS=supersecret") {
		t.Errorf("user values lost in KEY=VALUE merge:\n%s", str)
	}
	if !strings.Contains(str, "backend_port=8780") {
		t.Errorf("missing template key backend_port not inserted:\n%s", str)
	}
	if strings.Contains(str, "OBSOLETE_KEY") {
		t.Errorf("obsolete key not pruned:\n%s", str)
	}
}

func TestUpdateSettingIfDefaultAndSecretPrefix(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "pathflow.settings")
	raw := `server:
  path_prefix: "/changeme_key"
pathflow_USER: "customops"
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0640); err != nil {
		t.Fatal(err)
	}

	p1, err := generateSecretPrefix()
	if err != nil || !strings.HasPrefix(p1, "/") || len(p1) < 20 {
		t.Fatalf("unexpected generated prefix: %q err=%v", p1, err)
	}
	p2, _ := generateSecretPrefix()
	if p1 == p2 {
		t.Fatalf("expected distinct random prefixes, got identical %q", p1)
	}

	// Default placeholder MUST be replaced
	if err := UpdateSettingIfDefault(cfgPath, "server.path_prefix", p1, "/changeme_key"); err != nil {
		t.Fatal(err)
	}
	// Customized user value MUST be preserved
	if err := UpdateSettingIfDefault(cfgPath, "pathflow_USER", "pathflow", "pathflow"); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.PathPrefix != p1 {
		t.Errorf("expected replaced path_prefix %q, got %q", p1, cfg.Server.PathPrefix)
	}
	if cfg.PathFlowUser != "customops" {
		t.Errorf("expected preserved pathflow_USER customops, got %q", cfg.PathFlowUser)
	}
}

func TestGenerateSystemdUnitsAndInstallStaticAssets(t *testing.T) {
	backendUnit := GenerateBackendSystemdUnit("/opt/VLX_PathFlow", "/opt/VLX_PathFlow/etc/pathflow.settings", "pathflow")
	for _, want := range []string{
		"User=pathflow",
		"Group=pathflow",
		"ExecStart=/opt/VLX_PathFlow/bin/VLX_PathFlow -config /opt/VLX_PathFlow/etc/pathflow.settings",
		"ProtectSystem=strict",
		"ReadWritePaths=/opt/VLX_PathFlow/var /opt/VLX_PathFlow/etc",
		"ProtectHome=true",
		"PrivateTmp=true",
		"NoNewPrivileges=true",
		"MemoryDenyWriteExecute=true",
		"UMask=0077",
	} {
		if !strings.Contains(backendUnit, want) {
			t.Errorf("backend systemd unit missing %q:\n%s", want, backendUnit)
		}
	}

	frontendUnit := GenerateFrontendSystemdUnit("/opt/VLX_PathFlow", "/opt/VLX_PathFlow/etc/frontend.settings", "pathflow")
	for _, want := range []string{
		"After=network-online.target pathflow.service",
		"ExecStart=/opt/VLX_PathFlow/bin/VLX_PathFlow_frontend -config /opt/VLX_PathFlow/etc/frontend.settings",
		"ProtectSystem=strict",
		"ProtectHome=true",
		"PrivateTmp=true",
		"NoNewPrivileges=true",
		"MemoryDenyWriteExecute=true",
	} {
		if !strings.Contains(frontendUnit, want) {
			t.Errorf("frontend systemd unit missing %q:\n%s", want, frontendUnit)
		}
	}
	if strings.Contains(frontendUnit, "ReadWritePaths=") {
		t.Errorf("frontend unit should remain strictly read-only, got:\n%s", frontendUnit)
	}

	// Verify SyncSystemdUnitFile lifecycle: created -> unchanged -> updated
	unitPath := filepath.Join(t.TempDir(), "pathflow.service")
	st, ch, err := SyncSystemdUnitFile(unitPath, backendUnit)
	if err != nil || st != "created" || !ch {
		t.Fatalf("expected created/true, got %q/%v err=%v", st, ch, err)
	}
	st, ch, err = SyncSystemdUnitFile(unitPath, backendUnit)
	if err != nil || st != "unchanged" || ch {
		t.Fatalf("expected unchanged/false, got %q/%v err=%v", st, ch, err)
	}
	st, ch, err = SyncSystemdUnitFile(unitPath, backendUnit+"\n# updated\n")
	if err != nil || st != "updated" || !ch {
		t.Fatalf("expected updated/true, got %q/%v err=%v", st, ch, err)
	}

	// installStaticAssets must copy .html/.js/.css and strictly skip embed.go
	destStatic := filepath.Join(t.TempDir(), "static")
	if err := os.MkdirAll(destStatic, 0755); err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Join("..", "..")
	installStaticAssets(repoRoot, repoRoot, destStatic)

	if _, err := os.Stat(filepath.Join(destStatic, "hud_overlay.html")); err != nil {
		t.Errorf("expected hud_overlay.html copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destStatic, "map_overlay.js")); err != nil {
		t.Errorf("expected map_overlay.js copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destStatic, "embed.go")); !os.IsNotExist(err) {
		t.Errorf("embed.go must NOT be copied into runtime static directory")
	}
}

func TestValidateUsernameAndAtomicCopyFile(t *testing.T) {
	for _, valid := range []string{"pathflow", "vlx_user", "ops-1"} {
		if err := validateUsername(valid); err != nil {
			t.Errorf("expected valid username %q, got %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "Root", "--flag", "bad user", "user;rm"} {
		if err := validateUsername(invalid); err == nil {
			t.Errorf("expected error for invalid username %q", invalid)
		}
	}

	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "src.bin")
	dst := filepath.Join(tmpDir, "dst.bin")
	if err := os.WriteFile(src, []byte("v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst, 0755); err != nil {
		t.Fatalf("copyFile failed: %v", err)
	}
	// Copying onto itself must succeed without truncating
	if err := copyFile(src, src, 0755); err != nil {
		t.Fatalf("same-file copyFile failed: %v", err)
	}
	got, err := os.ReadFile(src)
	if err != nil || string(got) != "v1" {
		t.Fatalf("same-file copyFile corrupted content: %q err=%v", string(got), err)
	}
}
