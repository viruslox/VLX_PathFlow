package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectInstallModeAndUserExtraction(t *testing.T) {
	baseDir := t.TempDir()
	systemdDir := t.TempDir()

	if isUpdate, u := DetectInstallMode(baseDir, systemdDir); isUpdate || u != "" {
		t.Fatalf("expected fresh install on empty dirs, got isUpdate=%v user=%q", isUpdate, u)
	}

	unit := "[Unit]\nDescription=Test\n[Service]\nUser=opsuser\nExecStart=/opt/VLX_PathFlow/bin/VLX_PathFlow\n"
	if err := os.WriteFile(filepath.Join(systemdDir, "pathflow.service"), []byte(unit), 0644); err != nil {
		t.Fatal(err)
	}

	isUpdate, u := DetectInstallMode(baseDir, systemdDir)
	if !isUpdate || u != "opsuser" {
		t.Fatalf("expected update with user 'opsuser', got isUpdate=%v user=%q", isUpdate, u)
	}
}

func TestRunDoctor_DetectsMissingBinariesAndConfigIssues(t *testing.T) {
	srcDir := t.TempDir()
	baseDir := t.TempDir()
	systemdDir := t.TempDir()

	// Create loose etc/ and var/ dirs + loose settings with placeholder & 0.0.0.0 bind
	etcDir := filepath.Join(baseDir, "etc")
	varDir := filepath.Join(baseDir, "var")
	_ = os.MkdirAll(etcDir, 0755)
	_ = os.MkdirAll(varDir, 0755)
	_ = os.Chmod(etcDir, 0755)
	_ = os.Chmod(varDir, 0755)

	settings := `pathflow_USER: "pathflow"
server:
  port: 8010
  path_prefix: "/changeme_key"
control_api:
  enable: true
  bind_address: "0.0.0.0"
  port: 8780
`
	if err := os.WriteFile(filepath.Join(etcDir, "pathflow.settings"), []byte(settings), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "frontend.settings"), []byte("bind_address=0.0.0.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(systemdDir, "pathflow.service"), []byte("[Service]\nUser=pathflow\n"), 0644); err != nil {
		t.Fatal(err)
	}

	opts := DeployOptions{
		SourceDir:  srcDir,
		BaseDir:    baseDir,
		SystemdDir: systemdDir,
	}
	findings := RunDoctor(opts, "pathflow", true)

	wantSubstrings := []string{
		"Backend binary not found",
		"world-accessible permissions",
		"expected 0600",
		"placeholder /changeme_key",
		"control_api.bind_address is 0.0.0.0",
		"frontend.settings binds to 0.0.0.0",
		"differs from hardened template",
	}

	var allMsgs []string
	for _, f := range findings {
		allMsgs = append(allMsgs, string(f.Severity)+":"+f.Message)
	}
	joined := strings.Join(allMsgs, "\n")

	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Errorf("expected doctor findings to contain %q, got:\n%s", want, joined)
		}
	}
}

func TestRunDoctor_CleanInstallationHasNoErrors(t *testing.T) {
	srcDir := t.TempDir()
	baseDir := t.TempDir()
	systemdDir := t.TempDir()

	// Provide built binaries
	_ = os.WriteFile(filepath.Join(srcDir, "VLX_PathFlow"), []byte("bin"), 0755)
	_ = os.WriteFile(filepath.Join(srcDir, "VLX_PathFlow_frontend"), []byte("bin"), 0755)

	etcDir := filepath.Join(baseDir, "etc")
	varDir := filepath.Join(baseDir, "var")
	_ = os.MkdirAll(etcDir, 0750)
	_ = os.MkdirAll(varDir, 0750)
	_ = os.Chmod(etcDir, 0750)
	_ = os.Chmod(varDir, 0750)

	settingsPath := filepath.Join(etcDir, "pathflow.settings")
	settings := `pathflow_USER: "pathflow"
server:
  port: 8010
  path_prefix: "/real_random_secret_prefix"
control_api:
  enable: true
  bind_address: "127.0.0.1"
  port: 8780
`
	_ = os.WriteFile(settingsPath, []byte(settings), 0600)
	_ = os.WriteFile(filepath.Join(etcDir, "frontend.settings"), []byte("bind_address=127.0.0.1\n"), 0600)
	_ = os.WriteFile(
		filepath.Join(systemdDir, "pathflow.service"),
		[]byte(GenerateBackendSystemdUnit(baseDir, settingsPath, "pathflow")),
		0644,
	)

	findings := RunDoctor(DeployOptions{
		SourceDir:  srcDir,
		BaseDir:    baseDir,
		SystemdDir: systemdDir,
	}, "pathflow", true)

	for _, f := range findings {
		if f.Severity == SeverityError {
			t.Errorf("unexpected doctor ERROR: %+v", f)
		}
	}
}
