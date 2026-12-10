package privacy

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
)

const earthRadiusKm = 6371.0088

// Reason explains why a coordinate fix was allowed or masked by the server-side privacy gate.
type Reason string

const (
	ReasonAllowed       Reason = ""
	ReasonGlobalStealth Reason = "global_stealth"
	ReasonDeviceStealth Reason = "device_stealth"
	ReasonExclusionZone Reason = "privacy_zone"
	ReasonInvalidCoords Reason = "invalid_coords"
)

// Zone represents one circular automatic exclusion zone configured for a device.
type Zone struct {
	ID           int64
	Label        string
	CenterLat    float64
	CenterLon    float64
	RadiusKm     float64
	EffectiveLat float64
	EffectiveLon float64
	Enabled      bool
}

// Result is the server-side privacy gate decision for a single GPS fix.
type Result struct {
	Allowed          bool
	Reason           Reason
	MatchedZoneID    int64
	MatchedZoneLabel string
}

// ValidCoords reports whether (lat, lon) are finite WGS84 coordinates.
func ValidCoords(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsInf(lat, 0) || math.IsNaN(lon) || math.IsInf(lon, 0) {
		return false
	}
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

// HaversineKm returns the great-circle distance in kilometers between two WGS84 points.
func HaversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	const degToRad = math.Pi / 180.0
	phi1 := lat1 * degToRad
	phi2 := lat2 * degToRad
	dPhi := (lat2 - lat1) * degToRad
	dLambda := (lon2 - lon1) * degToRad

	sinDPhi := math.Sin(dPhi / 2)
	sinDLambda := math.Sin(dLambda / 2)
	a := sinDPhi*sinDPhi + math.Cos(phi1)*math.Cos(phi2)*sinDLambda*sinDLambda
	if a < 0 {
		a = 0
	} else if a > 1 {
		a = 1
	}
	return 2 * earthRadiusKm * math.Asin(math.Sqrt(a))
}

// DestinationPoint computes the WGS84 point reached by traveling distanceKm along
// initial bearingDeg (clockwise from true North) from (lat, lon).
func DestinationPoint(lat, lon, bearingDeg, distanceKm float64) (float64, float64) {
	if distanceKm <= 0 {
		return lat, lon
	}
	const degToRad = math.Pi / 180.0
	const radToDeg = 180.0 / math.Pi

	phi1 := lat * degToRad
	lambda1 := lon * degToRad
	theta := bearingDeg * degToRad
	delta := distanceKm / earthRadiusKm

	sinPhi2 := math.Sin(phi1)*math.Cos(delta) + math.Cos(phi1)*math.Sin(delta)*math.Cos(theta)
	if sinPhi2 > 1 {
		sinPhi2 = 1
	} else if sinPhi2 < -1 {
		sinPhi2 = -1
	}
	phi2 := math.Asin(sinPhi2)

	y := math.Sin(theta) * math.Sin(delta) * math.Cos(phi1)
	x := math.Cos(delta) - math.Sin(phi1)*math.Sin(phi2)
	lambda2 := lambda1 + math.Atan2(y, x)

	outLat := phi2 * radToDeg
	outLon := normalizeLon(lambda2 * radToDeg)
	return outLat, outLon
}

func normalizeLon(lon float64) float64 {
	lon = math.Mod(lon+540.0, 360.0) - 180.0
	if lon == -180.0 {
		return 180.0
	}
	return lon
}

// ComputeEffectiveCenter returns the circle center actually used for exclusion checks.
// When enableJitter is true and maxJitterRatio > 0, the center is randomly shifted using
// crypto/rand by up to (maxJitterRatio * radiusKm), preventing viewers from triangulating
// the exact protected address from the circle perimeter while guaranteeing the configured
// center remains strictly inside the exclusion circle.
func ComputeEffectiveCenter(centerLat, centerLon, radiusKm float64, enableJitter bool, maxJitterRatio float64) (float64, float64, error) {
	if !ValidCoords(centerLat, centerLon) {
		return 0, 0, fmt.Errorf("invalid zone center coordinates (%f, %f)", centerLat, centerLon)
	}
	if math.IsNaN(radiusKm) || math.IsInf(radiusKm, 0) || radiusKm <= 0 {
		return 0, 0, fmt.Errorf("radius_km must be > 0, got %f", radiusKm)
	}
	if maxJitterRatio < 0 || maxJitterRatio > 0.9 {
		return 0, 0, fmt.Errorf("max_jitter_ratio must be in [0, 0.9], got %f", maxJitterRatio)
	}
	if !enableJitter || maxJitterRatio == 0 {
		return centerLat, centerLon, nil
	}

	uBearing, err := cryptoRandUnitFloat()
	if err != nil {
		return 0, 0, fmt.Errorf("generate jitter bearing: %w", err)
	}
	uDist, err := cryptoRandUnitFloat()
	if err != nil {
		return 0, 0, fmt.Errorf("generate jitter distance: %w", err)
	}

	// Keep the shift within [0.15, 1.0] * maxJitterRatio * radiusKm so the
	// effective center never accidentally lands directly on the sensitive address.
	frac := 0.15 + 0.85*math.Sqrt(uDist)
	shiftKm := frac * maxJitterRatio * radiusKm
	bearingDeg := uBearing * 360.0

	effLat, effLon := DestinationPoint(centerLat, centerLon, bearingDeg, shiftKm)
	return effLat, effLon, nil
}

func cryptoRandUnitFloat() (float64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	// Use top 53 bits for uniform float64 in [0, 1).
	v := binary.BigEndian.Uint64(b[:]) >> 11
	return float64(v) / (1 << 53), nil
}

// EffectiveCenter returns the active center coordinates for distance comparison,
// falling back to CenterLat/CenterLon if EffectiveLat/EffectiveLon were not initialized.
func (z Zone) EffectiveCenter() (float64, float64) {
	if z.EffectiveLat == 0 && z.EffectiveLon == 0 && (z.CenterLat != 0 || z.CenterLon != 0) {
		return z.CenterLat, z.CenterLon
	}
	return z.EffectiveLat, z.EffectiveLon
}

// Contains reports whether (lat, lon) lies inside or on the boundary of this exclusion zone.
func (z Zone) Contains(lat, lon float64) bool {
	if !z.Enabled || z.RadiusKm <= 0 || !ValidCoords(lat, lon) {
		return false
	}
	cLat, cLon := z.EffectiveCenter()
	if !ValidCoords(cLat, cLon) {
		return false
	}
	return HaversineKm(lat, lon, cLat, cLon) <= z.RadiusKm
}

// Evaluate applies the non-bypassable server-side privacy gate in strict fail-closed order:
// invalid coordinates -> global stealth -> per-device stealth -> per-device exclusion zones.
func Evaluate(globalStealth, deviceStealth bool, zones []Zone, lat, lon float64) Result {
	if !ValidCoords(lat, lon) {
		return Result{Allowed: false, Reason: ReasonInvalidCoords}
	}
	if globalStealth {
		return Result{Allowed: false, Reason: ReasonGlobalStealth}
	}
	if deviceStealth {
		return Result{Allowed: false, Reason: ReasonDeviceStealth}
	}
	for _, z := range zones {
		if z.Contains(lat, lon) {
			return Result{
				Allowed:          false,
				Reason:           ReasonExclusionZone,
				MatchedZoneID:    z.ID,
				MatchedZoneLabel: z.Label,
			}
		}
	}
	return Result{Allowed: true, Reason: ReasonAllowed}
}
