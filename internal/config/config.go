package config

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// envRefPattern matches only explicit ${VAR_NAME} placeholders so literal '$'
// characters inside passwords or tokens are never silently stripped.
var envRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandExplicitEnv(input string) string {
	return envRefPattern.ReplaceAllStringFunc(input, func(match string) string {
		name := match[2 : len(match)-1]
		return os.Getenv(name)
	})
}

// FlexBool unmarshals unquoted YAML booleans accepting both standard true/false
// and ChatBridge-style yes/no, marshaling canonically as true/false.
type FlexBool bool

func (b *FlexBool) UnmarshalYAML(value *yaml.Node) error {
	if value.Style == yaml.DoubleQuotedStyle || value.Style == yaml.SingleQuotedStyle {
		return fmt.Errorf("quotes are not allowed for boolean values: %q", value.Value)
	}
	switch strings.ToLower(strings.TrimSpace(value.Value)) {
	case "true", "yes":
		*b = true
	case "false", "no":
		*b = false
	default:
		return fmt.Errorf("invalid boolean value %q (allowed: true, false, yes, no)", value.Value)
	}
	return nil
}

func (b FlexBool) MarshalYAML() (any, error) {
	return bool(b), nil
}

// Config is the root configuration loaded from pathflow.settings.
type Config struct {
	PathFlowUser string           `yaml:"pathflow_USER"`
	PathFlowDir  string           `yaml:"pathflow_DIR"`
	Database     DatabaseConfig   `yaml:"database"`
	Modules      ModulesConfig    `yaml:"modules"`
	Server       ServerConfig     `yaml:"server"`
	Ingest       IngestConfig     `yaml:"ingest"`
	Fleet        FleetConfig      `yaml:"fleet"`
	Privacy      PrivacyConfig    `yaml:"privacy"`
	Overlays     OverlaysConfig   `yaml:"overlays"`
	ControlAPI   ControlAPIConfig `yaml:"control_api"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type ModulesConfig struct {
	IngestEnabled     FlexBool `yaml:"ingest_enabled"`
	HUDOverlayEnabled FlexBool `yaml:"hud_overlay_enabled"`
	MapOverlayEnabled FlexBool `yaml:"map_overlay_enabled"`
	HistoryEnabled    FlexBool `yaml:"history_enabled"`
}

type ServerConfig struct {
	BindAddress    string   `yaml:"bind_address"`
	Port           int      `yaml:"port"`
	BaseURL        string   `yaml:"base_url"`
	PathPrefix     string   `yaml:"path_prefix"`
	WebsocketPath  string   `yaml:"websocket_path"`
	AllowedOrigins []string `yaml:"allowed_origins"`
}

type IngestConfig struct {
	OsmAndDefaultSpeedUnit string  `yaml:"osmand_default_speed_unit"`
	OwnTracksEnabled       FlexBool `yaml:"owntracks_enabled"`
	RateLimitPerSec        float64 `yaml:"rate_limit_per_sec"`
	RateLimitBurst         int     `yaml:"rate_limit_burst"`
	MaxClockSkewSeconds    int     `yaml:"max_clock_skew_seconds"`
}

type FleetConfig struct {
	FrameFlowPeersFile        string   `yaml:"frameflow_peers_file"`
	TrustedCIDRs              []string `yaml:"trusted_cidrs"`
	RequireTokenOnTrustedCIDR FlexBool `yaml:"require_token_on_trusted_cidr"`
}

type PrivacyConfig struct {
	GlobalStealth         FlexBool `yaml:"global_stealth"`
	StaleTimeoutSeconds   int      `yaml:"stale_timeout_seconds"`
	ZoneCenterJitter      FlexBool `yaml:"zone_center_jitter"`
	MaxJitterRatio        float64  `yaml:"max_jitter_ratio"`
	HistoryRetentionHours int      `yaml:"history_retention_hours"`
}

type OverlaysConfig struct {
	HUD HUDOverlayConfig `yaml:"hud"`
	Map MapOverlayConfig `yaml:"map"`
}

type HUDOverlayConfig struct {
	EventType        string `yaml:"event_type"`
	DefaultDevice    string `yaml:"default_device"`
	DefaultSpeedUnit string `yaml:"default_speed_unit"`
}

type MapOverlayConfig struct {
	StyleURL            string    `yaml:"style_url"`
	Attribution         string    `yaml:"attribution"`
	DefaultCenter       []float64 `yaml:"default_center"`
	DefaultZoom         int       `yaml:"default_zoom"`
	MaxBreadcrumbPoints int       `yaml:"max_breadcrumb_points"`
	BroadcastIntervalMs int       `yaml:"broadcast_interval_ms"`
}

type ControlAPIConfig struct {
	Enable      FlexBool `yaml:"enable"`
	BindAddress string   `yaml:"bind_address"`
	Port        int      `yaml:"port"`
	User        string   `yaml:"user"`
	Pass        string   `yaml:"pass"`
}

// DefaultConfig returns a Config pre-populated with canonical VLX PathFlow defaults.
func DefaultConfig() *Config {
	return &Config{
		PathFlowUser: "pathflow",
		PathFlowDir:  "/opt/VLX_PathFlow",
		Database: DatabaseConfig{
			Path: "/opt/VLX_PathFlow/var/pathflow.db",
		},
		Modules: ModulesConfig{
			IngestEnabled:     true,
			HUDOverlayEnabled: true,
			MapOverlayEnabled: true,
			HistoryEnabled:    true,
		},
		Server: ServerConfig{
			BindAddress:   "0.0.0.0",
			Port:          8010,
			PathPrefix:    "",
			WebsocketPath: "/ws",
		},
		Ingest: IngestConfig{
			OsmAndDefaultSpeedUnit: "knots",
			OwnTracksEnabled:       true,
			RateLimitPerSec:        1.0,
			RateLimitBurst:         10,
			MaxClockSkewSeconds:    300,
		},
		Fleet: FleetConfig{
			FrameFlowPeersFile:        "/opt/VLX_FrameFlow/etc/peers.yaml",
			TrustedCIDRs:              []string{"10.1.0.0/16", "127.0.0.1/32", "::1/128"},
			RequireTokenOnTrustedCIDR: false,
		},
		Privacy: PrivacyConfig{
			GlobalStealth:         false,
			StaleTimeoutSeconds:   120,
			ZoneCenterJitter:      true,
			MaxJitterRatio:        0.25,
			HistoryRetentionHours: 24,
		},
		Overlays: OverlaysConfig{
			HUD: HUDOverlayConfig{
				EventType:        "gps",
				DefaultSpeedUnit: "kmh",
			},
			Map: MapOverlayConfig{
				StyleURL:            "https://tiles.openfreemap.org/styles/liberty",
				Attribution:         "© OpenFreeMap © OpenStreetMap contributors",
				DefaultCenter:       []float64{45.4642, 9.1900},
				DefaultZoom:         15,
				MaxBreadcrumbPoints: 300,
				BroadcastIntervalMs: 1000,
			},
		},
		ControlAPI: ControlAPIConfig{
			Enable:      true,
			BindAddress: "127.0.0.1",
			Port:        8780,
			User:        "pathflow",
			Pass:        "changeme",
		},
	}
}

// ResolveConfigPath determines the configuration file path using the canonical
// VLX Stream Flow priority:
// 1. Explicit CLI flag/argument
// 2. CONFIG_PATH environment variable
// 3. Local config/pathflow.settings
// 4. Installed /opt/VLX_PathFlow/etc/pathflow.settings
// 5. Fallback config/pathflow.settings.template
func ResolveConfigPath(explicitPath, envPath string) string {
	if explicitPath != "" {
		return explicitPath
	}
	if envPath != "" {
		return envPath
	}
	if _, err := os.Stat("config/pathflow.settings"); err == nil {
		return "config/pathflow.settings"
	}
	if _, err := os.Stat("/opt/VLX_PathFlow/etc/pathflow.settings"); err == nil {
		return "/opt/VLX_PathFlow/etc/pathflow.settings"
	}
	return "config/pathflow.settings.template"
}

// LoadConfig reads, env-expands, parses, normalizes, and validates a YAML config file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %s: %w", path, err)
	}

	expanded := expandExplicitEnv(string(data))
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config %s: %w", path, err)
	}

	cfg.normalize()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) normalize() {
	c.Ingest.OsmAndDefaultSpeedUnit = strings.ToLower(strings.TrimSpace(c.Ingest.OsmAndDefaultSpeedUnit))
	if c.Ingest.OsmAndDefaultSpeedUnit == "" {
		c.Ingest.OsmAndDefaultSpeedUnit = "knots"
	}
	c.Overlays.HUD.DefaultSpeedUnit = strings.ToLower(strings.TrimSpace(c.Overlays.HUD.DefaultSpeedUnit))
	if c.Overlays.HUD.DefaultSpeedUnit == "" {
		c.Overlays.HUD.DefaultSpeedUnit = "kmh"
	}
	if c.Overlays.HUD.EventType == "" {
		c.Overlays.HUD.EventType = "gps"
	}
	if c.Server.WebsocketPath == "" {
		c.Server.WebsocketPath = "/ws"
	} else if !strings.HasPrefix(c.Server.WebsocketPath, "/") {
		c.Server.WebsocketPath = "/" + c.Server.WebsocketPath
	}
	if c.Server.PathPrefix != "" {
		trimmed := strings.Trim(c.Server.PathPrefix, "/")
		if trimmed == "" {
			c.Server.PathPrefix = ""
		} else {
			c.Server.PathPrefix = "/" + trimmed
		}
	}
}

// Validate checks structural and domain constraints of the configuration.
func (c *Config) Validate() error {
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port must be between 1 and 65535, got %d", c.Server.Port)
	}
	if c.ControlAPI.Port < 1 || c.ControlAPI.Port > 65535 {
		return fmt.Errorf("control_api.port must be between 1 and 65535, got %d", c.ControlAPI.Port)
	}
	if c.Database.Path == "" {
		return fmt.Errorf("database.path must not be empty")
	}

	switch c.Ingest.OsmAndDefaultSpeedUnit {
	case "knots", "ms", "kmh":
	default:
		return fmt.Errorf("ingest.osmand_default_speed_unit must be knots, ms, or kmh, got %q", c.Ingest.OsmAndDefaultSpeedUnit)
	}
	if c.Ingest.RateLimitPerSec < 0 {
		return fmt.Errorf("ingest.rate_limit_per_sec must be >= 0")
	}
	if c.Ingest.RateLimitBurst < 0 {
		return fmt.Errorf("ingest.rate_limit_burst must be >= 0")
	}

	for _, cidr := range c.Fleet.TrustedCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("invalid CIDR in fleet.trusted_cidrs %q: %w", cidr, err)
		}
	}

	if c.Privacy.StaleTimeoutSeconds < 1 {
		return fmt.Errorf("privacy.stale_timeout_seconds must be >= 1, got %d", c.Privacy.StaleTimeoutSeconds)
	}
	if c.Privacy.MaxJitterRatio < 0 || c.Privacy.MaxJitterRatio > 0.9 {
		return fmt.Errorf("privacy.max_jitter_ratio must be in [0, 0.9], got %f", c.Privacy.MaxJitterRatio)
	}
	if c.Privacy.HistoryRetentionHours < 0 {
		return fmt.Errorf("privacy.history_retention_hours must be >= 0, got %d", c.Privacy.HistoryRetentionHours)
	}

	switch c.Overlays.HUD.DefaultSpeedUnit {
	case "kmh", "mph":
	default:
		return fmt.Errorf("overlays.hud.default_speed_unit must be kmh or mph, got %q", c.Overlays.HUD.DefaultSpeedUnit)
	}
	if len(c.Overlays.Map.DefaultCenter) != 0 && len(c.Overlays.Map.DefaultCenter) != 2 {
		return fmt.Errorf("overlays.map.default_center must have 2 elements [lat, lon]")
	}
	if len(c.Overlays.Map.DefaultCenter) == 2 {
		lat, lon := c.Overlays.Map.DefaultCenter[0], c.Overlays.Map.DefaultCenter[1]
		if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			return fmt.Errorf("overlays.map.default_center out of WGS84 bounds: [%f, %f]", lat, lon)
		}
	}
	if c.Overlays.Map.BroadcastIntervalMs < 50 {
		return fmt.Errorf("overlays.map.broadcast_interval_ms must be >= 50, got %d", c.Overlays.Map.BroadcastIntervalMs)
	}

	return nil
}

// ParseTrustedCIDRs parses all configured fleet.trusted_cidrs into []*net.IPNet.
func (c *Config) ParseTrustedCIDRs() ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(c.Fleet.TrustedCIDRs))
	for _, raw := range c.Fleet.TrustedCIDRs {
		_, ipNet, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q: %w", raw, err)
		}
		nets = append(nets, ipNet)
	}
	return nets, nil
}
