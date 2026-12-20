package install

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/viruslox/vlx_pathflow/internal/db"
)

func finalizeInstallation(etcDir, baseDir, chosenUser string, frontendInstalled bool) {
	fmt.Println("\nFinalizing installation...")

	varDir := filepath.Join(baseDir, "var")
	dbPath := filepath.Join(varDir, "pathflow.db")

	fmt.Println("Initializing SQLite database...")
	store, err := db.Open(dbPath)
	if err != nil {
		log.Printf("Warning: Failed to initialize database %s: %v", dbPath, err)
	} else {
		_ = store.Close()
		fmt.Println("Initialized database at", dbPath)
	}

	settingsPath := filepath.Join(etcDir, "pathflow.settings")
	if err := UpdateSettingIfDefault(settingsPath, "pathflow_USER", chosenUser, "pathflow"); err != nil {
		log.Printf("Warning: Failed to update pathflow_USER in %s: %v", settingsPath, err)
	}
	if err := UpdateSettingIfDefault(settingsPath, "database.path", dbPath, "/opt/VLX_PathFlow/var/pathflow.db"); err != nil {
		log.Printf("Warning: Failed to update database.path in %s: %v", settingsPath, err)
	}

	// Replace placeholder /changeme_key with a fresh cryptographically random secret prefix on first install
	if secretPrefix, err := generateSecretPrefix(); err == nil {
		if err := UpdateSettingIfDefault(settingsPath, "server.path_prefix", secretPrefix, "/changeme_key"); err != nil {
			log.Printf("Warning: Failed to set random server.path_prefix: %v", err)
		}
	}

	// Change ownership recursively
	fmt.Printf("Changing ownership of %s to user '%s'...\n", baseDir, chosenUser)
	if err := exec.Command("chown", "-R", fmt.Sprintf("%s:", chosenUser), baseDir).Run(); err != nil {
		log.Printf("Warning: Failed to change ownership of %s: %v", baseDir, err)
	} else {
		fmt.Println("Ownership changed successfully.")
	}

	// Best-effort: add chosenUser to the frameflow group if present on the host so
	// /opt/VLX_FrameFlow/etc/peers.yaml remains readable even under stricter permissions.
	if err := exec.Command("getent", "group", "frameflow").Run(); err == nil {
		if err := exec.Command("usermod", "-a", "-G", "frameflow", chosenUser).Run(); err != nil {
			log.Printf("Warning: Failed to add '%s' to 'frameflow' group: %v", chosenUser, err)
		} else {
			fmt.Printf("Added user '%s' to 'frameflow' group for peers.yaml access.\n", chosenUser)
		}
	}

	// Install & enable systemd services
	installSystemdUnit(
		"/etc/systemd/system/pathflow.service",
		"pathflow.service",
		GenerateBackendSystemdUnit(baseDir, settingsPath, chosenUser),
	)

	if frontendInstalled {
		frontendSettings := filepath.Join(etcDir, "frontend.settings")
		installSystemdUnit(
			"/etc/systemd/system/pathflow-frontend.service",
			"pathflow-frontend.service",
			GenerateFrontendSystemdUnit(baseDir, frontendSettings, chosenUser),
		)
	}

	fmt.Println("\nInstallation complete.")
	fmt.Printf("Review %s and %s before starting services:\n", settingsPath, filepath.Join(etcDir, "frontend.settings"))
	fmt.Println("  systemctl start pathflow.service")
	if frontendInstalled {
		fmt.Println("  systemctl start pathflow-frontend.service")
	}
}

func generateSecretPrefix() (string, error) {
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "/" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// GenerateBackendSystemdUnit renders the hardened systemd unit file for the main VLX_PathFlow daemon.
func GenerateBackendSystemdUnit(baseDir, settingsPath, chosenUser string) string {
	return fmt.Sprintf(`[Unit]
Description=VLX PathFlow Geospatial & Telemetry Daemon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
WorkingDirectory=%s
ExecStart=%s/bin/VLX_PathFlow -config %s
Restart=always
RestartSec=3

# Systemd sandboxing (pure Go + SQLite profile)
ProtectSystem=strict
ReadWritePaths=%s/var %s/etc
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
UMask=0077
NoNewPrivileges=true
CapabilityBoundingSet=
AmbientCapabilities=
MemoryDenyWriteExecute=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
RestrictNamespaces=true
RestrictRealtime=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources

[Install]
WantedBy=multi-user.target
`, chosenUser, chosenUser, baseDir, baseDir, settingsPath, baseDir, baseDir)
}

// GenerateFrontendSystemdUnit renders the hardened systemd unit file for the VLX_PathFlow_frontend GUI server.
func GenerateFrontendSystemdUnit(baseDir, frontendSettingsPath, chosenUser string) string {
	return fmt.Sprintf(`[Unit]
Description=VLX PathFlow Private Operations Web GUI
After=network-online.target pathflow.service
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
WorkingDirectory=%s
ExecStart=%s/bin/VLX_PathFlow_frontend -config %s
Restart=always
RestartSec=3

# Systemd sandboxing (read-only pure Go reverse proxy)
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
UMask=0077
NoNewPrivileges=true
CapabilityBoundingSet=
AmbientCapabilities=
MemoryDenyWriteExecute=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
RestrictNamespaces=true
RestrictRealtime=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources

[Install]
WantedBy=multi-user.target
`, chosenUser, chosenUser, baseDir, baseDir, frontendSettingsPath)
}

func installSystemdUnit(unitPath, unitName, content string) {
	if err := os.WriteFile(unitPath, []byte(content), 0644); err != nil {
		log.Printf("Warning: Failed to write systemd unit %s: %v", unitPath, err)
		return
	}
	fmt.Println("Installed systemd service at", unitPath)
	_ = exec.Command("systemctl", "daemon-reload").Run()
	if err := exec.Command("systemctl", "enable", unitName).Run(); err != nil {
		log.Printf("Warning: Failed to enable %s: %v", unitName, err)
	}
}

// UpdateSettingIfDefault updates a dot-delimited YAML key in settingsPath only if
// the current value is empty or still equal to defaultVal, preserving user customizations.
func UpdateSettingIfDefault(settingsPath, key, value, defaultVal string) error {
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return err
	}

	if len(root.Content) > 0 && root.Content[0].Kind == yaml.MappingNode {
		mapping := root.Content[0]
		keys := strings.Split(key, ".")
		cur := retrieveScalarValue(mapping, keys)
		if cur != "" && cur != defaultVal {
			return nil // preserve user-customized setting
		}
		updateNested(mapping, keys, value)
	}

	out, err := yaml.Marshal(&root)
	if err != nil {
		return err
	}
	return writeFileAtomic(settingsPath, out, 0600)
}

func retrieveScalarValue(mapping *yaml.Node, keys []string) string {
	cur := mapping
	for _, k := range keys {
		if cur.Kind != yaml.MappingNode {
			return ""
		}
		var next *yaml.Node
		for i := 0; i+1 < len(cur.Content); i += 2 {
			if cur.Content[i].Value == k {
				next = cur.Content[i+1]
				break
			}
		}
		if next == nil {
			return ""
		}
		cur = next
	}
	if cur.Kind == yaml.ScalarNode {
		return cur.Value
	}
	return ""
}

func updateNested(mapping *yaml.Node, keys []string, value string) {
	if len(keys) == 0 {
		return
	}
	currentKey := keys[0]
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == currentKey {
			if len(keys) == 1 {
				mapping.Content[i+1].Value = value
				mapping.Content[i+1].Style = yaml.DoubleQuotedStyle
			} else if mapping.Content[i+1].Kind == yaml.MappingNode {
				updateNested(mapping.Content[i+1], keys[1:], value)
			}
			return
		}
	}

	if len(keys) == 1 {
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Value: currentKey}
		valNode := &yaml.Node{Kind: yaml.ScalarNode, Value: value, Style: yaml.DoubleQuotedStyle}
		mapping.Content = append(mapping.Content, keyNode, valNode)
	} else {
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Value: currentKey}
		valNode := &yaml.Node{Kind: yaml.MappingNode}
		mapping.Content = append(mapping.Content, keyNode, valNode)
		updateNested(valNode, keys[1:], value)
	}
}
