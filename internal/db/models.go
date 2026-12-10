package db

import "errors"

var (
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record already exists")
	ErrInvalid  = errors.New("invalid input")
)

type DeviceKind string

const (
	DeviceKindFrameFlow DeviceKind = "frameflow"
	DeviceKindExternal  DeviceKind = "external"
)

// Device represents either a native FrameFlow SBC fleet unit or an external send-only tracker.
type Device struct {
	ID              int64      `json:"id"`
	Slug            string     `json:"slug"`
	DisplayName     string     `json:"display_name"`
	Kind            DeviceKind `json:"kind"`
	IngestTokenHash string     `json:"-"`
	Color           string     `json:"color"`
	MLVPNIP         string     `json:"mlvpn_ip,omitempty"`
	Enabled         bool       `json:"enabled"`
	Stealth         bool       `json:"stealth"`
	IncludeInAll    bool       `json:"include_in_all"`
	LastSeenAt      *int64     `json:"last_seen_at,omitempty"`
	CreatedAt       int64      `json:"created_at"`
}

// DeviceUpdate carries optional partial updates for a Device.
type DeviceUpdate struct {
	DisplayName  *string
	Color        *string
	MLVPNIP      *string
	Enabled      *bool
	Stealth      *bool
	IncludeInAll *bool
}

// PrivacyZoneUpdate carries optional partial updates for a circular exclusion zone.
type PrivacyZoneUpdate struct {
	Label        *string
	CenterLat    *float64
	CenterLon    *float64
	RadiusKm     *float64
	EffectiveLat *float64
	EffectiveLon *float64
	Enabled      *bool
}

// Team groups devices for events, races, or multi-crew broadcast views.
type Team struct {
	ID          int64    `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Color       string   `json:"color"`
	Description string   `json:"description"`
	Members     []string `json:"members,omitempty"`
	CreatedAt   int64    `json:"created_at"`
}

// TeamUpdate carries optional partial updates for a Team.
type TeamUpdate struct {
	Name        *string
	Color       *string
	Description *string
}

// Position represents one sanitized historical GPS fix stored in SQLite.
// Coordinates rejected by the privacy gate must never be inserted here.
type Position struct {
	ID         int64    `json:"id"`
	DeviceID   int64    `json:"device_id"`
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	Alt        *float64 `json:"alt,omitempty"`
	SpeedMS    *float64 `json:"speed_ms,omitempty"`
	Bearing    *float64 `json:"bearing,omitempty"`
	Accuracy   *float64 `json:"accuracy,omitempty"`
	Battery    *float64 `json:"battery,omitempty"`
	RecordedAt int64    `json:"recorded_at"`
}
