package ingest

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	knotsToMS = 0.5144444444444445
	kmhToMS   = 1.0 / 3.6
	mphToMS   = 0.44704

	maxIngestBodyBytes = 1 << 20 // 1 MiB cap to protect against oversized payloads
	maxBatchFixes      = 250     // Maximum fixes accepted in a single batched HTTP request
)

var (
	ErrBadPayload = errors.New("invalid telemetry payload")
)

// Fix is the canonical normalized GPS telemetry record produced by every ingest decoder
// (OsmAnd query/form, Traccar Client v9 nested JSON, flat OsmAnd JSON, and OwnTracks HTTP).
//
// Canonical internal units:
//   - Lat, Lon:   WGS84 decimal degrees
//   - Alt:        meters MSL
//   - SpeedMS:    meters per second (m/s); negative sentinels normalized to nil
//   - Bearing:    degrees in [0, 360); negative sentinels normalized to nil
//   - Accuracy:   meters horizontal error; negative sentinels normalized to nil
//   - Battery:    percentage in [0, 100]; negative sentinels normalized to nil
//   - RecordedAt: UTC timestamp
type Fix struct {
	DeviceKey  string
	Token      string
	Lat        float64
	Lon        float64
	Alt        *float64
	SpeedMS    *float64
	Bearing    *float64
	Accuracy   *float64
	HDOP       *float64
	Battery    *float64
	Charging   *bool
	Valid      bool
	RecordedAt time.Time
	Extras     map[string]any
}

// ConvertSpeedToMS converts a non-negative speed value in the given unit to m/s.
// Negative sentinel values (e.g. Android/iOS -1 when speed is unavailable) return (nil, nil).
func ConvertSpeedToMS(val float64, unit string) (*float64, error) {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return nil, fmt.Errorf("%w: non-finite speed", ErrBadPayload)
	}
	if val < 0 {
		return nil, nil
	}
	var ms float64
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "", "knots", "kn", "kt":
		ms = val * knotsToMS
	case "ms", "mps", "m/s":
		ms = val
	case "kmh", "kph", "km/h":
		ms = val * kmhToMS
	case "mph":
		ms = val * mphToMS
	default:
		return nil, fmt.Errorf("%w: unsupported speed_unit %q", ErrBadPayload, unit)
	}
	return &ms, nil
}

// NormalizeBearing maps a bearing/heading in degrees into [0, 360).
// Negative sentinel values (e.g. -1 from Android/iOS) return nil.
func NormalizeBearing(deg float64) *float64 {
	if math.IsNaN(deg) || math.IsInf(deg, 0) || deg < 0 {
		return nil
	}
	norm := math.Mod(deg, 360.0)
	if norm < 0 {
		norm += 360.0
	}
	return &norm
}

// NormalizeBattery maps a battery value into [0, 100].
// When scaleUnitInterval is true (e.g. Traccar Client v9 battery.level in 0.0..1.0),
// values in [0, 1] are multiplied by 100. Negative sentinels return nil.
func NormalizeBattery(val float64, scaleUnitInterval bool) *float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return nil
	}
	if scaleUnitInterval && val <= 1.0 {
		val *= 100.0
	}
	if val > 100.0 {
		val = 100.0
	}
	return &val
}

// NormalizeNonNegative returns a pointer to val if finite and >= 0, else nil.
func NormalizeNonNegative(val float64) *float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return nil
	}
	return &val
}

// NormalizeFinite returns a pointer to val if finite, else nil.
func NormalizeFinite(val float64) *float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return nil
	}
	return &val
}

// ParseTimestamp parses Unix seconds, Unix milliseconds (> 1e12), RFC3339/ISO-8601,
// or "2006-01-02 15:04:05" timestamps into UTC. Empty input defaults to fallbackNow.
func ParseTimestamp(raw string, fallbackNow time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallbackNow.UTC(), nil
	}

	// Numeric Unix epoch (seconds or milliseconds). Non-positive values (e.g. timestamp=0
	// before RTC sync) fall back to server UTC reception time.
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		if f <= 0 {
			return fallbackNow.UTC(), nil
		}
		return unixFloatToTime(f), nil
	}

	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%w: unrecognized timestamp %q", ErrBadPayload, s)
}

func unixFloatToTime(v float64) time.Time {
	if v > 1e12 {
		// Milliseconds
		ms := int64(v)
		return time.UnixMilli(ms).UTC()
	}
	sec := int64(v)
	nsec := int64((v - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC()
}

func parseFlexibleBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	default:
		return false, false
	}
}
