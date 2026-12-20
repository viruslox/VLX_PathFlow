package install

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/viruslox/vlx_pathflow/internal/config"
	"github.com/viruslox/vlx_pathflow/internal/db"
)

func resolvePrimaryGroup(username string) string {
	if u, err := user.Lookup(username); err == nil && u.Gid != "" {
		if g, gErr := user.LookupGroupId(u.Gid); gErr == nil && g.Name != "" {
			return g.Name
		}
	}
	return username
}

func finalizeInstallation(etcDir, baseDir, systemdDir, chosenUser string, frontendInstalled bool) {
	if systemdDir == "" {
		systemdDir = "/etc/systemd/system"
	}
	fmt.Println("\nFinalizing installation...")

	varDir := filepath.Join(baseDir, "var")
	dbPath := filepath.Join(varDir, "pathflow.db")
	settingsPath := filepath.Join(etcDir, "pathflow.settings")

	if err := UpdateSettingIfDefault(settingsPath, "pathflow_USER", chosenUser, "pathflow"); err != nil {
		log.Printf("Warning: Failed to update pathflow_USER in %s: %v", settingsPath, err)
	}
	if err := UpdateSettingIfDefault(settingsPath, "pathflow_DIR", baseDir, "/opt/VLX_PathFlow"); err != nil {
		log.Printf("Warning: Failed to update pathflow_DIR in %s: %v", settingsPath, err)
	}
	if err := UpdateSettingIfDefault(settingsPath, "database.path", dbPath, "/opt/VLX_PathFlow/var/pathflow.db"); err != nil {
		log.Printf("Warning: Failed to update database.path in %s: %v", settingsPath, err)
	}

	// Honor custom database.path if the operator configured one in pathflow.settings
	if cfg, cfgErr := config.LoadConfig(settingsPath); cfgErr == nil && strings.TrimSpace(cfg.Database.Path) != "" {
		dbPath = strings.TrimSpace(cfg.Database.Path)
	}

	fmt.Println("Initializing SQLite database...")
	store, err := db.Open(dbPath)
	if err != nil {
		log.Printf("Warning: Failed to initialize database %s: %v", dbPath, err)
	} else {
		_ = store.Close()
		fmt.Println("Initialized database at", dbPath)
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

	// Sync & enable systemd services (creates missing units and updates existing ones on upgrades)
	updatedUnits := make([]string, 0, 2)
	if changed := syncSystemdUnit(
		filepath.Join(systemdDir, "pathflow.service"),
		"pathflow.service",
		GenerateBackendSystemdUnit(baseDir, settingsPath, chosenUser),
	); changed {
		updatedUnits = append(updatedUnits, "pathflow.service")
	}

	if frontendInstalled {
		frontendSettings := filepath.Join(etcDir, "frontend.settings")
		if changed := syncSystemdUnit(
			filepath.Join(systemdDir, "pathflow-frontend.service"),
			"pathflow-frontend.service",
			GenerateFrontendSystemdUnit(baseDir, frontendSettings, chosenUser),
		); changed {
			updatedUnits = append(updatedUnits, "pathflow-frontend.service")
		}
	}

	if len(updatedUnits) > 0 {
		_ = exec.Command("systemctl", "daemon-reload").Run()
		for _, u := range updatedUnits {
			if err := exec.Command("systemctl", "enable", u).Run(); err != nil {
				log.Printf("Warning: Failed to enable %s: %v", u, err)
			}
		}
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
	chosenGroup := resolvePrimaryGroup(chosenUser)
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
`, chosenUser, chosenGroup, baseDir, baseDir, settingsPath, baseDir, baseDir)
}

// GenerateFrontendSystemdUnit renders the hardened systemd unit file for the VLX_PathFlow_frontend GUI server.
func GenerateFrontendSystemdUnit(baseDir, frontendSettingsPath, chosenUser string) string {
	chosenGroup := resolvePrimaryGroup(chosenUser)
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
`, chosenUser, chosenGroup, baseDir, baseDir, frontendSettingsPath)
}

// SyncSystemdUnitFile compares content against unitPath and atomically writes
// the unit file (0644) only if missing or changed, returning ("created"|"updated"|"unchanged", changed, err).
func SyncSystemdUnitFile(unitPath, content string) (string, bool, error) {
	existing, err := os.ReadFile(unitPath)
	if err == nil {
		if string(existing) == content {
			return "unchanged", false, nil
		}
		if writeErr := writeFileAtomic(unitPath, []byte(content), 0644); writeErr != nil {
			return "", false, writeErr
		}
		_ = os.Chmod(unitPath, 0644)
		return "updated", true, nil
	}
	if !os.IsNotExist(err) {
		return "", false, err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0755); err != nil {
		return "", false, err
	}
	if writeErr := writeFileAtomic(unitPath, []byte(content), 0644); writeErr != nil {
		return "", false, writeErr
	}
	_ = os.Chmod(unitPath, 0644)
	return "created", true, nil
}

func syncSystemdUnit(unitPath, unitName, content string) bool {
	status, changed, err := SyncSystemdUnitFile(unitPath, content)
	if err != nil {
		log.Printf("Warning: Failed to sync systemd unit %s: %v", unitPath, err)
		return false
	}
	fmt.Printf("Systemd unit %s (%s): %s\n", unitName, unitPath, status)
	return changed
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
