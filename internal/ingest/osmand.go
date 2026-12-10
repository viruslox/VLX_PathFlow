package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

// ParseOsmAndRequest decodes all three official Traccar OsmAnd HTTP wire formats
// from the same endpoint:
//  1. Classic OsmAnd Query / Form-URLEncoded (GET or POST)
//  2. Modern Traccar Client v9+ Nested JSON (device_id + location.coords, single or batched array)
//  3. Flat OsmAnd JSON (single object or JSON array)
func ParseOsmAndRequest(r *http.Request, defaultSpeedUnit string, now time.Time) ([]Fix, error) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return nil, fmt.Errorf("%w: unsupported method %s", ErrBadPayload, r.Method)
	}

	headerToken := strings.TrimSpace(r.Header.Get("X-PathFlow-Token"))
	queryVals := r.URL.Query()
	queryID := firstNonEmpty(queryVals.Get("id"), queryVals.Get("deviceid"), queryVals.Get("device_id"))
	queryToken := firstNonEmpty(queryVals.Get("token"), headerToken)

	if r.Method == http.MethodPost && r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxIngestBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("%w: read body: %v", ErrBadPayload, err)
		}
		if len(body) > maxIngestBodyBytes {
			return nil, fmt.Errorf("%w: payload exceeds %d bytes", ErrBadPayload, maxIngestBodyBytes)
		}

		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			return parseOsmAndJSON(trimmed, queryID, queryToken, defaultSpeedUnit, now)
		}

		// Form-urlencoded body merged with query parameters (query fills missing keys, body takes precedence)
		if len(trimmed) > 0 {
			formVals, err := url.ParseQuery(string(trimmed))
			if err != nil {
				return nil, fmt.Errorf("%w: parse form body: %v", ErrBadPayload, err)
			}
			merged := make(url.Values, len(queryVals)+len(formVals))
			for k, v := range queryVals {
				merged[k] = append([]string(nil), v...)
			}
			for k, v := range formVals {
				merged[k] = append([]string(nil), v...)
			}
			fix, err := parseOsmAndValues(merged, headerToken, defaultSpeedUnit, now)
			if err != nil {
				return nil, err
			}
			return []Fix{fix}, nil
		}
	}

	fix, err := parseOsmAndValues(queryVals, headerToken, defaultSpeedUnit, now)
	if err != nil {
		return nil, err
	}
	return []Fix{fix}, nil
}

func parseOsmAndValues(vals url.Values, headerToken, defaultSpeedUnit string, now time.Time) (Fix, error) {
	kv := make(map[string]any, len(vals))
	for k, v := range vals {
		if len(v) > 0 {
			kv[k] = v[0]
		}
	}
	return parseFlatOsmAndMap(kv, "", headerToken, defaultSpeedUnit, now)
}

func parseOsmAndJSON(body []byte, fallbackID, fallbackToken, defaultSpeedUnit string, now time.Time) ([]Fix, error) {
	if body[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, fmt.Errorf("%w: decode json array: %v", ErrBadPayload, err)
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("%w: empty json array", ErrBadPayload)
		}
		var out []Fix
		for _, item := range items {
			fixes, err := parseOsmAndJSONObject(bytes.TrimSpace(item), fallbackID, fallbackToken, defaultSpeedUnit, now)
			if err != nil {
				return nil, err
			}
			out = append(out, fixes...)
		}
		return out, nil
	}
	return parseOsmAndJSONObject(body, fallbackID, fallbackToken, defaultSpeedUnit, now)
}

func parseOsmAndJSONObject(raw []byte, fallbackID, fallbackToken, defaultSpeedUnit string, now time.Time) ([]Fix, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("%w: decode json object: %v", ErrBadPayload, err)
	}

	// Format 2: Modern Traccar Client v9+ Nested JSON ("location" object or array)
	if _, hasLoc := probe["location"]; hasLoc {
		return parseTraccarV9NestedJSON(probe, fallbackID, fallbackToken, now)
	}

	// Format 3: Flat OsmAnd JSON
	var flat map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&flat); err != nil {
		return nil, fmt.Errorf("%w: decode flat osmand json: %v", ErrBadPayload, err)
	}
	fix, err := parseFlatOsmAndMap(flat, fallbackID, fallbackToken, defaultSpeedUnit, now)
	if err != nil {
		return nil, err
	}
	return []Fix{fix}, nil
}

// Format 2: Modern Traccar Client v9+ (Flutter / flutter_background_geolocation)
type traccarV9Location struct {
	Timestamp any              `json:"timestamp"`
	Coords    traccarV9Coords  `json:"coords"`
	Battery   *traccarV9Batt   `json:"battery"`
	IsMoving  *bool            `json:"is_moving"`
	Odometer  *float64         `json:"odometer"`
	Activity  map[string]any   `json:"activity"`
	Extras    map[string]any   `json:"extras"`
}

type traccarV9Coords struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
	Altitude  *float64 `json:"altitude"`
	Speed     *float64 `json:"speed"`
	Heading   *float64 `json:"heading"`
	Accuracy  *float64 `json:"accuracy"`
}

type traccarV9Batt struct {
	Level      *float64 `json:"level"`
	IsCharging *bool    `json:"is_charging"`
}

func parseTraccarV9NestedJSON(probe map[string]json.RawMessage, fallbackID, fallbackToken string, now time.Time) ([]Fix, error) {
	deviceID := fallbackID
	for _, key := range []string{"device_id", "id", "deviceid"} {
		if rawID, ok := probe[key]; ok {
			if s := jsonRawToString(rawID); s != "" {
				deviceID = s
				break
			}
		}
	}
	token := fallbackToken
	if rawTok, ok := probe["token"]; ok {
		if s := jsonRawToString(rawTok); s != "" {
			token = s
		}
	}
	if deviceID == "" && token == "" {
		return nil, fmt.Errorf("%w: missing device_id", ErrBadPayload)
	}

	locRaw := bytes.TrimSpace(probe["location"])
	var locs []traccarV9Location
	if len(locRaw) > 0 && locRaw[0] == '[' {
		if err := json.Unmarshal(locRaw, &locs); err != nil {
			return nil, fmt.Errorf("%w: decode location array: %v", ErrBadPayload, err)
		}
	} else {
		var single traccarV9Location
		if err := json.Unmarshal(locRaw, &single); err != nil {
			return nil, fmt.Errorf("%w: decode location object: %v", ErrBadPayload, err)
		}
		locs = []traccarV9Location{single}
	}

	if len(locs) == 0 {
		return nil, fmt.Errorf("%w: empty location array", ErrBadPayload)
	}

	fixes := make([]Fix, 0, len(locs))
	for _, loc := range locs {
		if loc.Coords.Latitude == nil || loc.Coords.Longitude == nil {
			return nil, fmt.Errorf("%w: missing coords.latitude or coords.longitude", ErrBadPayload)
		}
		lat := *loc.Coords.Latitude
		lon := *loc.Coords.Longitude
		if !privacy.ValidCoords(lat, lon) {
			return nil, fmt.Errorf("%w: coordinates out of range (%f, %f)", ErrBadPayload, lat, lon)
		}

		ts, err := parseAnyTimestamp(loc.Timestamp, now)
		if err != nil {
			return nil, err
		}

		fix := Fix{
			DeviceKey:  deviceID,
			Token:      token,
			Lat:        lat,
			Lon:        lon,
			Valid:      true,
			RecordedAt: ts,
		}
		if loc.Coords.Altitude != nil {
			fix.Alt = NormalizeFinite(*loc.Coords.Altitude)
		}
		if loc.Coords.Speed != nil {
			// Traccar Client v9 nested JSON coords.speed is always in m/s; -1 means unavailable.
			speedMS, err := ConvertSpeedToMS(*loc.Coords.Speed, "ms")
			if err != nil {
				return nil, err
			}
			fix.SpeedMS = speedMS
		}
		if loc.Coords.Heading != nil {
			fix.Bearing = NormalizeBearing(*loc.Coords.Heading)
		}
		if loc.Coords.Accuracy != nil {
			fix.Accuracy = NormalizeNonNegative(*loc.Coords.Accuracy)
		}
		if loc.Battery != nil {
			if loc.Battery.Level != nil {
				// Traccar Client v9 battery.level is in 0.0..1.0; -1 means unavailable.
				fix.Battery = NormalizeBattery(*loc.Battery.Level, true)
			}
			if loc.Battery.IsCharging != nil {
				v := *loc.Battery.IsCharging
				fix.Charging = &v
			}
		}

		if loc.IsMoving != nil || loc.Odometer != nil || len(loc.Extras) > 0 {
			fix.Extras = make(map[string]any)
			for k, v := range loc.Extras {
				fix.Extras[k] = v
			}
			if loc.IsMoving != nil {
				fix.Extras["is_moving"] = *loc.IsMoving
			}
			if loc.Odometer != nil {
				fix.Extras["odometer"] = *loc.Odometer
			}
		}

		fixes = append(fixes, fix)
	}
	return fixes, nil
}

// Formats 1 & 3: Classic OsmAnd query/form & Flat OsmAnd JSON
func parseFlatOsmAndMap(kv map[string]any, fallbackID, fallbackToken, defaultSpeedUnit string, now time.Time) (Fix, error) {
	// Case-insensitive lookup helper while preserving original extra keys
	lower := make(map[string]any, len(kv))
	for k, v := range kv {
		lower[strings.ToLower(k)] = v
	}

	deviceKey := firstNonEmpty(
		anyToString(lower["id"]),
		anyToString(lower["deviceid"]),
		anyToString(lower["device_id"]),
		fallbackID,
	)
	token := firstNonEmpty(anyToString(lower["token"]), fallbackToken)
	if deviceKey == "" && token == "" {
		return Fix{}, fmt.Errorf("%w: missing device id", ErrBadPayload)
	}

	lat, hasLat, err := anyToFloat(lower["lat"])
	if err != nil || !hasLat {
		return Fix{}, fmt.Errorf("%w: missing or invalid lat", ErrBadPayload)
	}
	lon, hasLon, err := anyToFloat(lower["lon"])
	if err != nil || !hasLon {
		return Fix{}, fmt.Errorf("%w: missing or invalid lon", ErrBadPayload)
	}
	if !privacy.ValidCoords(lat, lon) {
		return Fix{}, fmt.Errorf("%w: coordinates out of range (%f, %f)", ErrBadPayload, lat, lon)
	}

	ts, err := parseAnyTimestamp(lower["timestamp"], now)
	if err != nil {
		return Fix{}, err
	}

	valid := true
	if rawValid, exists := lower["valid"]; exists {
		if b, ok := anyToBool(rawValid); ok {
			valid = b
		} else {
			return Fix{}, fmt.Errorf("%w: invalid valid flag %v", ErrBadPayload, rawValid)
		}
	}

	speedUnit := defaultSpeedUnit
	if rawUnit := anyToString(lower["speed_unit"]); rawUnit != "" {
		speedUnit = rawUnit
	}

	fix := Fix{
		DeviceKey:  deviceKey,
		Token:      token,
		Lat:        lat,
		Lon:        lon,
		Valid:      valid,
		RecordedAt: ts,
	}

	if v, ok, err := anyToFloat(lower["altitude"]); err != nil {
		return Fix{}, fmt.Errorf("%w: invalid altitude", ErrBadPayload)
	} else if ok {
		fix.Alt = NormalizeFinite(v)
	}

	if v, ok, err := anyToFloat(lower["speed"]); err != nil {
		return Fix{}, fmt.Errorf("%w: invalid speed", ErrBadPayload)
	} else if ok {
		ms, err := ConvertSpeedToMS(v, speedUnit)
		if err != nil {
			return Fix{}, err
		}
		fix.SpeedMS = ms
	}

	bearingRaw, hasBearing := lower["bearing"]
	if !hasBearing {
		bearingRaw, hasBearing = lower["heading"]
	}
	if hasBearing {
		if v, ok, err := anyToFloat(bearingRaw); err != nil {
			return Fix{}, fmt.Errorf("%w: invalid bearing", ErrBadPayload)
		} else if ok {
			fix.Bearing = NormalizeBearing(v)
		}
	}

	if v, ok, err := anyToFloat(lower["accuracy"]); err != nil {
		return Fix{}, fmt.Errorf("%w: invalid accuracy", ErrBadPayload)
	} else if ok {
		fix.Accuracy = NormalizeNonNegative(v)
	}

	if v, ok, err := anyToFloat(lower["hdop"]); err != nil {
		return Fix{}, fmt.Errorf("%w: invalid hdop", ErrBadPayload)
	} else if ok {
		fix.HDOP = NormalizeNonNegative(v)
	}

	if v, ok, err := anyToFloat(lower["batt"]); err != nil {
		return Fix{}, fmt.Errorf("%w: invalid batt", ErrBadPayload)
	} else if ok {
		fix.Battery = NormalizeBattery(v, false)
	}

	if rawCharge, exists := lower["charge"]; exists {
		if b, ok := anyToBool(rawCharge); ok {
			fix.Charging = &b
		}
	}

	known := map[string]struct{}{
		"id": {}, "deviceid": {}, "device_id": {}, "token": {},
		"lat": {}, "lon": {}, "timestamp": {}, "valid": {},
		"speed": {}, "speed_unit": {}, "altitude": {}, "bearing": {}, "heading": {},
		"accuracy": {}, "hdop": {}, "batt": {}, "charge": {},
	}
	for k, v := range kv {
		if _, isKnown := known[strings.ToLower(k)]; !isKnown {
			if fix.Extras == nil {
				fix.Extras = make(map[string]any)
			}
			fix.Extras[k] = v
		}
	}

	return fix, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func jsonRawToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return strings.TrimSpace(str)
	}
	return strings.Trim(s, `"`)
}

func anyToString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	case bool:
		return strconv.FormatBool(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func anyToFloat(v any) (float64, bool, error) {
	if v == nil {
		return 0, false, nil
	}
	switch t := v.(type) {
	case float64:
		return t, true, nil
	case int:
		return float64(t), true, nil
	case int64:
		return float64(t), true, nil
	case json.Number:
		f, err := t.Float64()
		return f, true, err
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, true, err
	default:
		return 0, false, fmt.Errorf("unexpected type %T", v)
	}
}

func anyToBool(v any) (bool, bool) {
	if v == nil {
		return false, false
	}
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		return parseFlexibleBool(t)
	case json.Number:
		return parseFlexibleBool(t.String())
	case float64:
		if t == 1 {
			return true, true
		}
		if t == 0 {
			return false, true
		}
		return false, false
	default:
		return false, false
	}
}

func parseAnyTimestamp(v any, fallbackNow time.Time) (time.Time, error) {
	if v == nil {
		return fallbackNow.UTC(), nil
	}
	return ParseTimestamp(anyToString(v), fallbackNow)
}
