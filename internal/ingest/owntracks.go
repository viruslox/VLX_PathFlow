package ingest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

type ownTracksPayload struct {
	Type string   `json:"_type"`
	Lat  *float64 `json:"lat"`
	Lon  *float64 `json:"lon"`
	Alt  *float64 `json:"alt"`
	Vel  *float64 `json:"vel"` // OwnTracks reports velocity in km/h
	Cog  *float64 `json:"cog"` // Course over ground in degrees
	Acc  *float64 `json:"acc"` // Horizontal accuracy in meters
	Batt *float64 `json:"batt"`
	Tst  *int64   `json:"tst"` // Unix epoch seconds
	TID  string   `json:"tid"`
	BS   *int     `json:"bs"` // Battery status: 2 = charging, 3 = full
}

// ParseOwnTracksRequest decodes an OwnTracks HTTP POST JSON payload.
// Non-location control messages (_type != "location", e.g. transition/lwt/status)
// return (nil, true, nil) so the HTTP handler can acknowledge with "200 OK []" per spec.
func ParseOwnTracksRequest(r *http.Request, now time.Time) ([]Fix, bool, error) {
	if r.Method != http.MethodPost {
		return nil, false, fmt.Errorf("%w: owntracks requires POST", ErrBadPayload)
	}
	if r.Body == nil {
		return nil, false, fmt.Errorf("%w: empty body", ErrBadPayload)
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxIngestBodyBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("%w: read body: %v", ErrBadPayload, err)
	}
	if len(body) > maxIngestBodyBytes {
		return nil, false, fmt.Errorf("%w: payload exceeds %d bytes", ErrBadPayload, maxIngestBodyBytes)
	}

	var p ownTracksPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, false, fmt.Errorf("%w: decode owntracks json: %v", ErrBadPayload, err)
	}

	if p.Type != "" && p.Type != "location" {
		return nil, true, nil
	}

	if p.Lat == nil || p.Lon == nil {
		return nil, false, fmt.Errorf("%w: missing lat or lon", ErrBadPayload)
	}
	if !privacy.ValidCoords(*p.Lat, *p.Lon) {
		return nil, false, fmt.Errorf("%w: coordinates out of range (%f, %f)", ErrBadPayload, *p.Lat, *p.Lon)
	}

	// Token resolution priority: ?token= -> X-PathFlow-Token -> BasicAuth pass/user -> X-Limit-U -> ?id=
	q := r.URL.Query()
	basicUser, basicPass, hasBasic := r.BasicAuth()
	token := firstNonEmpty(
		q.Get("token"),
		r.Header.Get("X-PathFlow-Token"),
		func() string {
			if hasBasic {
				return firstNonEmpty(basicPass, basicUser)
			}
			return ""
		}(),
		r.Header.Get("X-Limit-U"),
		q.Get("id"),
	)
	deviceKey := firstNonEmpty(q.Get("id"), r.Header.Get("X-Limit-U"), basicUser, p.TID)
	if token == "" && deviceKey == "" {
		return nil, false, fmt.Errorf("%w: missing device identifier or token", ErrBadPayload)
	}

	ts := now.UTC()
	if p.Tst != nil && *p.Tst > 0 {
		ts = time.Unix(*p.Tst, 0).UTC()
	}

	fix := Fix{
		DeviceKey:  strings.TrimSpace(deviceKey),
		Token:      strings.TrimSpace(token),
		Lat:        *p.Lat,
		Lon:        *p.Lon,
		Valid:      true,
		RecordedAt: ts,
	}
	if p.Alt != nil {
		fix.Alt = NormalizeFinite(*p.Alt)
	}
	if p.Vel != nil {
		// OwnTracks vel is in km/h
		ms, err := ConvertSpeedToMS(*p.Vel, "kmh")
		if err != nil {
			return nil, false, err
		}
		fix.SpeedMS = ms
	}
	if p.Cog != nil {
		fix.Bearing = NormalizeBearing(*p.Cog)
	}
	if p.Acc != nil {
		fix.Accuracy = NormalizeNonNegative(*p.Acc)
	}
	if p.Batt != nil {
		fix.Battery = NormalizeBattery(*p.Batt, false)
	}
	if p.BS != nil {
		charging := *p.BS == 2 || *p.BS == 3
		fix.Charging = &charging
	}

	return []Fix{fix}, false, nil
}
