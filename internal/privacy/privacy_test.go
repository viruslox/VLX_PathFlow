package privacy

import (
	"math"
	"testing"
)

func TestHaversineKnownDistances(t *testing.T) {
	// Milan (45.4642, 9.1900) -> Rome (41.9028, 12.4964) is ~477 km
	d := HaversineKm(45.4642, 9.1900, 41.9028, 12.4964)
	if math.Abs(d-477.0) > 3.0 {
		t.Fatalf("expected Milan-Rome ~477 km, got %.2f km", d)
	}

	// 1 degree along equator is ~111.195 km
	eq := HaversineKm(0, 0, 0, 1)
	if math.Abs(eq-111.195) > 0.2 {
		t.Fatalf("expected 1 deg equator ~111.195 km, got %.3f km", eq)
	}

	// Antimeridian crossing: (0, 179.9) -> (0, -179.9) = 0.2 deg (~22.24 km)
	anti := HaversineKm(0, 179.9, 0, -179.9)
	if math.Abs(anti-22.239) > 0.2 {
		t.Fatalf("expected antimeridian 0.2 deg ~22.24 km, got %.3f km", anti)
	}

	// Identical points -> 0
	if zero := HaversineKm(45.4642, 9.1900, 45.4642, 9.1900); zero != 0 {
		t.Fatalf("expected 0 for identical points, got %f", zero)
	}
}

func TestComputeEffectiveCenterJitterGuarantees(t *testing.T) {
	centerLat, centerLon := 45.4642, 9.1900
	radiusKm := 2.0
	maxRatio := 0.25

	// Disabled jitter returns exact center
	eLat, eLon, err := ComputeEffectiveCenter(centerLat, centerLon, radiusKm, false, maxRatio)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eLat != centerLat || eLon != centerLon {
		t.Fatalf("expected exact center when jitter disabled, got (%f, %f)", eLat, eLon)
	}

	// Enabled jitter: run 200 trials to guarantee center coverage and shift bounds
	for i := 0; i < 200; i++ {
		eLat, eLon, err := ComputeEffectiveCenter(centerLat, centerLon, radiusKm, true, maxRatio)
		if err != nil {
			t.Fatalf("trial %d failed: %v", i, err)
		}
		if !ValidCoords(eLat, eLon) {
			t.Fatalf("trial %d produced invalid coords (%f, %f)", i, eLat, eLon)
		}
		shift := HaversineKm(centerLat, centerLon, eLat, eLon)
		if shift <= 0 || shift > radiusKm*maxRatio+1e-6 {
			t.Fatalf("trial %d shift %.6f out of expected (0, %.6f]", i, shift, radiusKm*maxRatio)
		}

		z := Zone{
			ID:           1,
			Label:        "Home",
			CenterLat:    centerLat,
			CenterLon:    centerLon,
			RadiusKm:     radiusKm,
			EffectiveLat: eLat,
			EffectiveLon: eLon,
			Enabled:      true,
		}
		if !z.Contains(centerLat, centerLon) {
			t.Fatalf("trial %d failed invariant: sensitive center not covered by jittered zone", i)
		}
	}
}

func TestComputeEffectiveCenterEdgePoints(t *testing.T) {
	// Near North/South Poles and Antimeridian jitter must remain valid WGS84 and cover center
	for _, pt := range [][2]float64{{89.95, 10.0}, {-89.95, -170.0}, {0.0, 179.99}, {0.0, -179.99}} {
		eLat, eLon, err := ComputeEffectiveCenter(pt[0], pt[1], 5.0, true, 0.25)
		if err != nil {
			t.Fatalf("edge point %v failed: %v", pt, err)
		}
		if !ValidCoords(eLat, eLon) {
			t.Fatalf("edge point %v produced invalid coords (%f, %f)", pt, eLat, eLon)
		}
		z := Zone{CenterLat: pt[0], CenterLon: pt[1], RadiusKm: 5.0, EffectiveLat: eLat, EffectiveLon: eLon, Enabled: true}
		if !z.Contains(pt[0], pt[1]) {
			t.Fatalf("edge point %v not covered by jittered zone", pt)
		}
	}
}

func TestComputeEffectiveCenterValidation(t *testing.T) {
	if _, _, err := ComputeEffectiveCenter(95, 0, 1, true, 0.25); err == nil {
		t.Error("expected error for lat > 90")
	}
	if _, _, err := ComputeEffectiveCenter(45, 9, 0, true, 0.25); err == nil {
		t.Error("expected error for radius_km == 0")
	}
	if _, _, err := ComputeEffectiveCenter(45, 9, -1, true, 0.25); err == nil {
		t.Error("expected error for negative radius_km")
	}
	if _, _, err := ComputeEffectiveCenter(45, 9, 1, true, 0.95); err == nil {
		t.Error("expected error for jitter ratio > 0.9")
	}
}

func TestEvaluatePrivacyGate(t *testing.T) {
	homeZone := Zone{
		ID:           42,
		Label:        "Home",
		CenterLat:    45.4642,
		CenterLon:    9.1900,
		RadiusKm:     1.0,
		EffectiveLat: 45.4642,
		EffectiveLon: 9.1900,
		Enabled:      true,
	}
	disabledZone := Zone{
		ID:           43,
		Label:        "DisabledOffice",
		CenterLat:    45.5000,
		CenterLon:    9.2000,
		RadiusKm:     5.0,
		EffectiveLat: 45.5000,
		EffectiveLon: 9.2000,
		Enabled:      false,
	}
	zones := []Zone{homeZone, disabledZone}

	// 1. Invalid coords fail closed
	res := Evaluate(false, false, zones, math.NaN(), 9.19)
	if res.Allowed || res.Reason != ReasonInvalidCoords {
		t.Fatalf("expected invalid_coords rejection, got %+v", res)
	}

	// 2. Global stealth overrides everything
	res = Evaluate(true, false, nil, 41.9028, 12.4964)
	if res.Allowed || res.Reason != ReasonGlobalStealth {
		t.Fatalf("expected global_stealth rejection, got %+v", res)
	}

	// 3. Per-device stealth overrides everything else
	res = Evaluate(false, true, nil, 41.9028, 12.4964)
	if res.Allowed || res.Reason != ReasonDeviceStealth {
		t.Fatalf("expected device_stealth rejection, got %+v", res)
	}

	// 4. Inside enabled exclusion zone -> masked with zone metadata
	inLat, inLon := DestinationPoint(45.4642, 9.1900, 90, 0.5)
	res = Evaluate(false, false, zones, inLat, inLon)
	if res.Allowed || res.Reason != ReasonExclusionZone || res.MatchedZoneID != 42 || res.MatchedZoneLabel != "Home" {
		t.Fatalf("expected privacy_zone match for Home, got %+v", res)
	}

	// 5. Just outside enabled exclusion zone (and inside disabled zone) -> allowed
	outLat, outLon := DestinationPoint(45.4642, 9.1900, 0, 1.05)
	res = Evaluate(false, false, zones, outLat, outLon)
	if !res.Allowed || res.Reason != ReasonAllowed {
		t.Fatalf("expected allowed outside enabled zone, got %+v", res)
	}
}
