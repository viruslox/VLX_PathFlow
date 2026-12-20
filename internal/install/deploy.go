package install

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/config"
)

// Severity classifies a pre-flight or post-flight diagnostic finding.
type Severity string

const (
	SeverityOK    Severity = "OK"
	SeverityWarn  Severity = "WARN"
	SeverityError Severity = "ERROR"
)

// Finding describes a single check result produced by the deploy doctor.
type Finding struct {
	Severity Severity
	Area     string
	Message  string
	Hint     string
}

// DeployOptions controls the execution of the standalone ./deploy binary.
type DeployOptions struct {
	CheckOnly  bool
	AutoYes    bool
	NoStart    bool
	SourceDir  string
	BaseDir    string
	SystemdDir string
}

// DefaultDeployOptions returns production defaults rooted at the executable's directory.
func DefaultDeployOptions() DeployOptions {
	srcDir := "."
	if exe, err := os.Executable(); err == nil {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil {
			exe = resolved
		}
		srcDir = filepath.Dir(exe)
	}
	return DeployOptions{
		SourceDir:  srcDir,
		BaseDir:    DefaultBaseDir,
		SystemdDir: "/etc/systemd/system",
	}
}

// DetectInstallMode reports whether VLX_PathFlow is already installed on this host
// and extracts the configured service User= from the existing systemd unit if present.
func DetectInstallMode(baseDir, systemdDir string) (isUpdate bool, existingUser string) {
	unitPath := filepath.Join(systemdDir, "pathflow.service")
	if raw, err := os.ReadFile(unitPath); err == nil {
		isUpdate = true
		existingUser = parseSystemdUnitField(string(raw), "User")
	}
	if _, err := os.Stat(filepath.Join(baseDir, "bin", "VLX_PathFlow")); err == nil {
		isUpdate = true
	}
	if _, err := os.Stat(filepath.Join(baseDir, "etc", "pathflow.settings")); err == nil {
		isUpdate = true
	}
	return isUpdate, existingUser
}

func parseSystemdUnitField(content, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}

// RunDoctor inspects binaries, permissions, YAML configuration, group memberships,
// and systemd unit drift without mutating the system.
func RunDoctor(opts DeployOptions, serviceUser string, isUpdate bool) []Finding {
	var findings []Finding

	// 1. Check built binaries in source directory (only required when deploying)
	backendBin := filepath.Join(opts.SourceDir, "VLX_PathFlow")
	if info, err := os.Stat(backendBin); err != nil || info.IsDir() {
		sev := SeverityError
		if opts.CheckOnly && isUpdate {
			sev = SeverityWarn
		}
		findings = append(findings, Finding{
			Severity: sev,
			Area:     "build",
			Message:  fmt.Sprintf("Backend binary not found at %s", backendBin),
			Hint:     "Run ./build.sh as a non-root user before running ./deploy as root",
		})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "build", Message: "Backend binary VLX_PathFlow ready"})
	}

	frontendBin := filepath.Join(opts.SourceDir, "VLX_PathFlow_frontend")
	if info, err := os.Stat(frontendBin); err != nil || info.IsDir() {
		findings = append(findings, Finding{
			Severity: SeverityWarn,
			Area:     "build",
			Message:  fmt.Sprintf("Frontend binary not found at %s (frontend will be skipped)", frontendBin),
			Hint:     "Run ./build.sh to compile VLX_PathFlow_frontend",
		})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "build", Message: "Frontend binary VLX_PathFlow_frontend ready"})
	}

	// 2. Check systemd availability
	if _, err := exec.LookPath("systemctl"); err != nil {
		findings = append(findings, Finding{
			Severity: SeverityError,
			Area:     "env",
			Message:  "systemctl not found in PATH",
			Hint:     "VLX_PathFlow requires a systemd-based Linux host",
		})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "env", Message: "systemd available"})
	}

	if !isUpdate {
		return findings
	}

	// 3. Check directory permissions (etc/ and var/ should be 0750, never world-accessible)
	for _, sub := range []string{"etc", "var"} {
		dirPath := filepath.Join(opts.BaseDir, sub)
		if info, err := os.Stat(dirPath); err == nil {
			if info.Mode().Perm()&0007 != 0 {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "perms",
					Message:  fmt.Sprintf("%s has world-accessible permissions %04o (expected 0750)", dirPath, info.Mode().Perm()),
					Hint:     "Will be tightened to 0750 during deploy",
				})
			} else {
				findings = append(findings, Finding{Severity: SeverityOK, Area: "perms", Message: fmt.Sprintf("%s mode %04o", dirPath, info.Mode().Perm())})
			}
		}
	}

	// 4. Check live settings files permissions & YAML validity
	settingsPath := filepath.Join(opts.BaseDir, "etc", "pathflow.settings")
	if info, err := os.Stat(settingsPath); err == nil {
		if info.Mode().Perm()&0077 != 0 {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "perms",
				Message:  fmt.Sprintf("%s has mode %04o (expected 0600)", settingsPath, info.Mode().Perm()),
				Hint:     "Will be tightened to 0600 during deploy",
			})
		}
		cfg, cfgErr := config.LoadConfig(settingsPath)
		if cfgErr != nil {
			findings = append(findings, Finding{
				Severity: SeverityError,
				Area:     "config",
				Message:  fmt.Sprintf("Invalid pathflow.settings: %v", cfgErr),
				Hint:     "Fix YAML syntax or invalid values in " + settingsPath,
			})
		} else {
			findings = append(findings, Finding{Severity: SeverityOK, Area: "config", Message: "pathflow.settings parses cleanly"})
			if cfg.Server.PathPrefix == "/changeme_key" || strings.TrimSpace(cfg.Server.PathPrefix) == "" {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "config",
					Message:  "server.path_prefix is still empty or set to placeholder /changeme_key",
					Hint:     "Will be auto-rotated to a random prefix during deploy if still /changeme_key",
				})
			}
			if cfg.ControlAPI.BindAddress == "0.0.0.0" || cfg.ControlAPI.BindAddress == "::" {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "security",
					Message:  fmt.Sprintf("control_api.bind_address is %s (recommended: 127.0.0.1)", cfg.ControlAPI.BindAddress),
					Hint:     "Bind Control API to 127.0.0.1 and expose via Apache reverse proxy",
				})
			}
			if peersPath := cfg.Fleet.FrameFlowPeersFile; peersPath != "" {
				if pInfo, pErr := os.Stat(peersPath); pErr == nil {
					if pInfo.Mode().Perm()&0007 != 0 {
						findings = append(findings, Finding{
							Severity: SeverityWarn,
							Area:     "perms",
							Message:  fmt.Sprintf("%s is world-readable (%04o); expected 0640 frameflow:frameflow", peersPath, pInfo.Mode().Perm()),
							Hint:     "Run VLX_FrameFlow ./deploy as root to tighten peers.yaml",
						})
					}
				}
			}
		}
	}

	frontendSettings := filepath.Join(opts.BaseDir, "etc", "frontend.settings")
	if info, err := os.Stat(frontendSettings); err == nil {
		if info.Mode().Perm()&0077 != 0 {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "perms",
				Message:  fmt.Sprintf("%s has mode %04o (expected 0600)", frontendSettings, info.Mode().Perm()),
				Hint:     "Will be tightened to 0600 during deploy",
			})
		}
		if raw, rErr := os.ReadFile(frontendSettings); rErr == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				t := strings.TrimSpace(line)
				if idx := strings.IndexByte(t, '='); idx > 0 && !strings.HasPrefix(t, "#") {
					k := strings.TrimSpace(t[:idx])
					v := strings.Trim(strings.TrimSpace(t[idx+1:]), "\"'")
					if k == "bind_address" && (v == "0.0.0.0" || v == "::") {
						findings = append(findings, Finding{
							Severity: SeverityWarn,
							Area:     "security",
							Message:  "frontend.settings binds to 0.0.0.0/:: (recommended: 127.0.0.1)",
							Hint:     "Set bind_address=127.0.0.1 in " + frontendSettings,
						})
					}
				}
			}
		}
	}

	// 5. Check group membership (effectiveUser in frameflow group if group exists)
	effectiveUser := serviceUser
	if effectiveUser == "" {
		effectiveUser = "pathflow"
	}
	if fg, err := user.LookupGroup("frameflow"); err == nil && fg != nil {
		if _, uErr := user.Lookup(effectiveUser); uErr == nil {
			if !userInGroup(effectiveUser, "frameflow") {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "groups",
					Message:  fmt.Sprintf("User '%s' is not in 'frameflow' group (needed to read peers.yaml)", effectiveUser),
					Hint:     "Will run usermod -a -G frameflow " + effectiveUser + " during deploy",
				})
			} else {
				findings = append(findings, Finding{Severity: SeverityOK, Area: "groups", Message: fmt.Sprintf("User '%s' belongs to 'frameflow' group", effectiveUser)})
			}
		}
	}

	// 6. Check systemd unit drift
	checkUnitDrift(&findings, filepath.Join(opts.SystemdDir, "pathflow.service"),
		GenerateBackendSystemdUnit(opts.BaseDir, settingsPath, effectiveUser))
	if _, err := os.Stat(filepath.Join(opts.SystemdDir, "pathflow-frontend.service")); err == nil {
		checkUnitDrift(&findings, filepath.Join(opts.SystemdDir, "pathflow-frontend.service"),
			GenerateFrontendSystemdUnit(opts.BaseDir, frontendSettings, effectiveUser))
	}

	return findings
}

func checkUnitDrift(findings *[]Finding, unitPath, expected string) {
	raw, err := os.ReadFile(unitPath)
	name := filepath.Base(unitPath)
	if err != nil {
		*findings = append(*findings, Finding{
			Severity: SeverityWarn,
			Area:     "systemd",
			Message:  fmt.Sprintf("%s missing (will be created)", name),
		})
		return
	}
	if string(raw) != expected {
		*findings = append(*findings, Finding{
			Severity: SeverityWarn,
			Area:     "systemd",
			Message:  fmt.Sprintf("%s differs from hardened template (will be updated)", name),
		})
	} else {
		*findings = append(*findings, Finding{Severity: SeverityOK, Area: "systemd", Message: fmt.Sprintf("%s up to date", name)})
	}
}

func userInGroup(username, groupName string) bool {
	out, err := exec.Command("id", "-nG", username).Output()
	if err != nil {
		return false
	}
	for _, g := range strings.Fields(string(out)) {
		if g == groupName {
			return true
		}
	}
	return false
}

func printFindings(findings []Finding) (errorsCount, warnsCount int) {
	fmt.Println("\n--- Environment & Inconsistency Check (Doctor) ---")
	for _, f := range findings {
		switch f.Severity {
		case SeverityError:
			errorsCount++
		case SeverityWarn:
			warnsCount++
		}
		fmt.Printf("  [%-5s] [%-8s] %s\n", f.Severity, f.Area, f.Message)
		if f.Hint != "" && f.Severity != SeverityOK {
			fmt.Printf("                     -> %s\n", f.Hint)
		}
	}
	fmt.Printf("Summary: %d error(s), %d warning(s)\n", errorsCount, warnsCount)
	return errorsCount, warnsCount
}

func askConfirm(prompt string, autoYes bool) bool {
	if autoYes {
		fmt.Printf("%s [auto-yes]\n", prompt)
		return true
	}
	reader := bufio.NewReader(os.Stdin)
	fmt.Printf("%s [y/N]: ", prompt)
	line, err := reader.ReadString('\n')
	if err != nil {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes" || ans == "s" || ans == "si"
}

func isServiceActive(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

func stopServices(units []string) []string {
	var stopped []string
	for _, u := range units {
		if isServiceActive(u) {
			fmt.Printf("Stopping %s...\n", u)
			if err := exec.Command("systemctl", "stop", u).Run(); err != nil {
				fmt.Printf("  Warning: failed to stop %s: %v\n", u, err)
			} else {
				stopped = append(stopped, u)
			}
		}
	}
	return stopped
}

func startAndVerifyServices(units []string, healthURL string) error {
	var failed []string
	for _, u := range units {
		fmt.Printf("Starting %s...\n", u)
		if err := exec.Command("systemctl", "start", u).Run(); err != nil {
			fmt.Printf("  [ERROR] Failed to start %s: %v\n", u, err)
			failed = append(failed, u)
		}
	}
	if len(units) > 0 {
		time.Sleep(2 * time.Second)
	}
	for _, u := range units {
		if !isServiceActive(u) {
			fmt.Printf("  [ERROR] %s is NOT active after start! Last journal lines:\n", u)
			out, _ := exec.Command("journalctl", "-u", u, "-n", "20", "--no-pager").CombinedOutput()
			fmt.Println(string(out))
			failed = append(failed, u)
		} else {
			fmt.Printf("  [OK] %s is active.\n", u)
		}
	}
	if healthURL != "" && len(failed) == 0 {
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get(healthURL)
		if err != nil {
			fmt.Printf("  [WARN] Health probe %s failed: %v\n", healthURL, err)
		} else {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				fmt.Printf("  [OK] Health probe %s -> 200 OK\n", healthURL)
			} else {
				fmt.Printf("  [WARN] Health probe %s returned HTTP %d\n", healthURL, resp.StatusCode)
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("one or more services failed to start cleanly")
	}
	return nil
}

// RunDeploy executes the full unified 5-stage deploy workflow for VLX_PathFlow.
func RunDeploy(opts DeployOptions) error {
	fmt.Println("====================================================")
	fmt.Println("  VLX_PathFlow — Unified Deploy & Doctor")
	fmt.Println("====================================================")

	// Stage 1: Root check
	if os.Geteuid() != 0 {
		return fmt.Errorf("deploy must be run as root (switch to root with 'su -' and run /path/to/VLX_PathFlow/deploy)")
	}

	isUpdate, existingUser := DetectInstallMode(opts.BaseDir, opts.SystemdDir)
	modeLabel := "INSTALL"
	if isUpdate {
		modeLabel = "UPDATE"
	}
	fmt.Printf("Detected mode: %s (target: %s)\n", modeLabel, opts.BaseDir)
	if existingUser != "" {
		fmt.Printf("Detected service user: %s\n", existingUser)
	}

	// Stage 2: Pre-flight Doctor
	preFindings := RunDoctor(opts, existingUser, isUpdate)
	errCount, _ := printFindings(preFindings)

	if opts.CheckOnly {
		if errCount > 0 {
			return fmt.Errorf("doctor found %d error(s)", errCount)
		}
		return nil
	}

	if errCount > 0 {
		return fmt.Errorf("cannot proceed: resolve the %d [ERROR] item(s) above first", errCount)
	}

	// Managed services: stop order is frontend -> backend; start order is backend -> frontend
	stopOrder := []string{"pathflow-frontend.service", "pathflow.service"}
	activeBefore := []string{}
	for _, u := range stopOrder {
		if isServiceActive(u) {
			activeBefore = append(activeBefore, u)
		}
	}

	fmt.Println("\n--- Deployment Plan ---")
	fmt.Printf("  Action:          %s into %s\n", modeLabel, opts.BaseDir)
	if len(activeBefore) > 0 {
		fmt.Printf("  Stop before:     %s\n", strings.Join(activeBefore, ", "))
	}
	fmt.Println("  Update/Install:  binaries, static assets, merged *.settings (0600), hardened systemd units")
	if !opts.NoStart {
		fmt.Println("  After deploy:    reload systemd, start services & verify health")
	}

	if !askConfirm(fmt.Sprintf("\nProceed with VLX_PathFlow %s?", modeLabel), opts.AutoYes) {
		fmt.Println("Aborted by user.")
		return nil
	}

	// Stage 3: Stop running services BEFORE overwriting binaries/configs
	wasActive := map[string]bool{}
	if isUpdate {
		fmt.Println("\n--- Stopping Active Services ---")
		stopped := stopServices(stopOrder)
		for _, u := range stopped {
			wasActive[u] = true
		}
	}

	// Stage 4: Atomic install/update
	fmt.Println("\n--- Installing / Updating Files ---")
	baseDir := opts.BaseDir
	binDir := filepath.Join(baseDir, "bin")
	etcDir := filepath.Join(baseDir, "etc")
	varDir := filepath.Join(baseDir, "var")
	staticDir := filepath.Join(baseDir, "static")

	for _, dir := range []string{baseDir, binDir, staticDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}
	for _, dir := range []string{etcDir, varDir} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0750)
	}

	backendSrc := filepath.Join(opts.SourceDir, "VLX_PathFlow")
	backendDst := filepath.Join(binDir, "VLX_PathFlow")
	if err := copyFile(backendSrc, backendDst, 0755); err != nil {
		return fmt.Errorf("copy backend binary: %w", err)
	}
	fmt.Println("Installed binary:", backendDst)

	frontendInstalled := false
	frontendSrc := filepath.Join(opts.SourceDir, "VLX_PathFlow_frontend")
	if _, err := os.Stat(frontendSrc); err == nil {
		frontendDst := filepath.Join(binDir, "VLX_PathFlow_frontend")
		if err := copyFile(frontendSrc, frontendDst, 0755); err != nil {
			fmt.Printf("Warning: failed to copy frontend binary: %v\n", err)
		} else {
			fmt.Println("Installed binary:", frontendDst)
			frontendInstalled = true
		}
	}

	installStaticAssets(filepath.Dir(opts.SourceDir), opts.SourceDir, staticDir)
	handleConfigurationFiles(findConfigDir(filepath.Dir(opts.SourceDir), opts.SourceDir), etcDir)

	chosenUser := existingUser
	if chosenUser == "" {
		if opts.AutoYes {
			var uErr error
			chosenUser, uErr = ensureUserNonInteractive("pathflow")
			if uErr != nil {
				return uErr
			}
		} else {
			var uErr error
			chosenUser, uErr = promptAndManageUser()
			if uErr != nil {
				return uErr
			}
		}
	} else {
		fmt.Printf("Preserving existing service user: %s\n", chosenUser)
	}

	finalizeInstallation(etcDir, baseDir, opts.SystemdDir, chosenUser, frontendInstalled)

	// Stage 5: Post-flight Doctor + Start Services
	fmt.Println("\n--- Post-Deploy Verification ---")
	postFindings := RunDoctor(opts, chosenUser, true)
	postErrors, _ := printFindings(postFindings)
	if postErrors > 0 {
		return fmt.Errorf("post-deploy verification found %d error(s)", postErrors)
	}

	if opts.NoStart {
		fmt.Println("\nSkipping service start (--no-start).")
		return nil
	}

	var toStart []string
	if isUpdate && len(wasActive) > 0 {
		if wasActive["pathflow.service"] {
			toStart = append(toStart, "pathflow.service")
		}
		if frontendInstalled && wasActive["pathflow-frontend.service"] {
			toStart = append(toStart, "pathflow-frontend.service")
		}
	} else {
		toStart = append(toStart, "pathflow.service")
		if frontendInstalled {
			toStart = append(toStart, "pathflow-frontend.service")
		}
	}

	if len(toStart) > 0 {
		fmt.Println("\n--- Starting Services ---")
		healthURL := ""
		if cfg, err := config.LoadConfig(filepath.Join(etcDir, "pathflow.settings")); err == nil && bool(cfg.ControlAPI.Enable) {
			bind := cfg.ControlAPI.BindAddress
			if bind == "" || bind == "0.0.0.0" {
				bind = "127.0.0.1"
			} else if bind == "::" {
				bind = "::1"
			}
			healthURL = fmt.Sprintf("http://%s/health", net.JoinHostPort(bind, strconv.Itoa(cfg.ControlAPI.Port)))
		}
		if err := startAndVerifyServices(toStart, healthURL); err != nil {
			return err
		}
	}

	fmt.Printf("\nVLX_PathFlow %s completed successfully!\n", modeLabel)
	return nil
}

func ensureUserNonInteractive(username string) (string, error) {
	if err := exec.Command("id", "-u", username).Run(); err != nil {
		if addErr := exec.Command("useradd", "-r", "-m", "-s", "/bin/bash", username).Run(); addErr != nil {
			return "", fmt.Errorf("failed to create user %s: %w", username, addErr)
		}
	}
	return username, nil
}
