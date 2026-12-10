package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "pathflow_test.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%s) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store
}

func TestOpenWALAndSchema(t *testing.T) {
	store := openTestStore(t)
	var mode string
	if err := store.DB().QueryRow(`PRAGMA journal_mode;`).Scan(&mode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q", mode)
	}
}

func TestDeviceCRUDTokensAndFleetUpsert(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	// Invalid slug rejected
	if _, _, err := store.CreateDevice(ctx, Device{Slug: "Bad_Slug!", Kind: DeviceKindExternal}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad slug, got %v", err)
	}

	// Create external send-only device
	dev, token1, err := store.CreateDevice(ctx, Device{
		Slug:         "runner-01",
		DisplayName:  "Runner 01",
		Kind:         DeviceKindExternal,
		Enabled:      true,
		IncludeInAll: true,
	})
	if err != nil {
		t.Fatalf("CreateDevice failed: %v", err)
	}
	if token1 == "" || dev.ID == 0 {
		t.Fatalf("expected generated token and ID, got id=%d token=%q", dev.ID, token1)
	}

	// Duplicate slug rejected
	if _, _, err := store.CreateDevice(ctx, Device{Slug: "runner-01", Kind: DeviceKindExternal}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for duplicate slug, got %v", err)
	}

	// Lookup by plaintext token succeeds
	found, err := store.GetDeviceByToken(ctx, token1)
	if err != nil || found.Slug != "runner-01" {
		t.Fatalf("GetDeviceByToken failed: found=%+v err=%v", found, err)
	}

	// Token rotation invalidates old token immediately
	token2, err := store.RotateDeviceToken(ctx, "runner-01")
	if err != nil || token2 == token1 {
		t.Fatalf("RotateDeviceToken failed: err=%v", err)
	}
	if _, err := store.GetDeviceByToken(ctx, token1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token should be invalid after rotation, got %v", err)
	}
	if found2, err := store.GetDeviceByToken(ctx, token2); err != nil || found2.Slug != "runner-01" {
		t.Fatalf("new token should resolve device, got %v", err)
	}

	// Fleet upsert creates then updates IP without clobbering stealth
	fleet, created, err := store.UpsertFleetDevice(ctx, "backpack-01", "Backpack 01", "10.1.10.2")
	if err != nil || !created || fleet.Kind != DeviceKindFrameFlow {
		t.Fatalf("UpsertFleetDevice create failed: fleet=%+v created=%v err=%v", fleet, created, err)
	}
	stealth := true
	if _, err := store.UpdateDevice(ctx, "backpack-01", DeviceUpdate{Stealth: &stealth}); err != nil {
		t.Fatalf("UpdateDevice stealth failed: %v", err)
	}
	fleet2, created2, err := store.UpsertFleetDevice(ctx, "backpack-01", "Backpack 01", "10.1.11.2")
	if err != nil || created2 || fleet2.MLVPNIP != "10.1.11.2" || !fleet2.Stealth {
		t.Fatalf("UpsertFleetDevice update clobbered state: fleet=%+v created=%v err=%v", fleet2, created2, err)
	}
}

func TestPrivacyZonesTeamsPositionsAndCascadeDelete(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	dev, _, err := store.CreateDevice(ctx, Device{
		Slug:        "backpack-01",
		DisplayName: "Backpack 01",
		Kind:        DeviceKindFrameFlow,
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("CreateDevice failed: %v", err)
	}

	// Create privacy zone with jittered effective center
	effLat, effLon, err := privacy.ComputeEffectiveCenter(45.4642, 9.1900, 1.5, true, 0.25)
	if err != nil {
		t.Fatalf("ComputeEffectiveCenter failed: %v", err)
	}
	zone, err := store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label:        "Home",
		CenterLat:    45.4642,
		CenterLon:    9.1900,
		RadiusKm:     1.5,
		EffectiveLat: effLat,
		EffectiveLon: effLon,
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("CreatePrivacyZone failed: %v", err)
	}

	zones, err := store.ListPrivacyZones(ctx, dev.ID)
	if err != nil || len(zones) != 1 || zones[0].ID != zone.ID {
		t.Fatalf("ListPrivacyZones unexpected: %+v err=%v", zones, err)
	}

	// Verify loaded zone works directly with privacy.Evaluate
	eval := privacy.Evaluate(false, false, zones, 45.4642, 9.1900)
	if eval.Allowed || eval.Reason != privacy.ReasonExclusionZone {
		t.Fatalf("expected Home center to be excluded, got %+v", eval)
	}

	// UpdatePrivacyZone & DeletePrivacyZone
	newLabel := "Home Updated"
	newRad := 2.5
	updZone, err := store.UpdatePrivacyZone(ctx, dev.ID, zone.ID, PrivacyZoneUpdate{Label: &newLabel, RadiusKm: &newRad})
	if err != nil || updZone.Label != "Home Updated" || updZone.RadiusKm != 2.5 {
		t.Fatalf("UpdatePrivacyZone failed: %+v err=%v", updZone, err)
	}
	z2, err := store.CreatePrivacyZone(ctx, dev.ID, privacy.Zone{
		Label: "Temp", CenterLat: 45.0, CenterLon: 9.0, RadiusKm: 0.5, EffectiveLat: 45.0, EffectiveLon: 9.0, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreatePrivacyZone 2 failed: %v", err)
	}
	if err := store.DeletePrivacyZone(ctx, dev.ID, z2.ID); err != nil {
		t.Fatalf("DeletePrivacyZone failed: %v", err)
	}

	// ListDevices check
	allDevs, err := store.ListDevices(ctx)
	if err != nil || len(allDevs) != 1 {
		t.Fatalf("ListDevices unexpected: %+v err=%v", allDevs, err)
	}

	// Teams CRUD + UpdateTeam + ListTeams + membership
	if _, err := store.CreateTeam(ctx, Team{Slug: "team-red", Name: "Team Red", Color: "#e03131"}); err != nil {
		t.Fatalf("CreateTeam failed: %v", err)
	}
	newTeamName := "Team Crimson"
	if updTeam, err := store.UpdateTeam(ctx, "team-red", TeamUpdate{Name: &newTeamName}); err != nil || updTeam.Name != "Team Crimson" {
		t.Fatalf("UpdateTeam failed: %+v err=%v", updTeam, err)
	}
	members, err := store.SetTeamMembers(ctx, "team-red", []string{"backpack-01"})
	if err != nil || len(members) != 1 || members[0] != "backpack-01" {
		t.Fatalf("SetTeamMembers unexpected: %+v err=%v", members, err)
	}
	allTeams, err := store.ListTeams(ctx)
	if err != nil || len(allTeams) != 1 || len(allTeams[0].Members) != 1 {
		t.Fatalf("ListTeams unexpected: %+v err=%v", allTeams, err)
	}

	// Positions insert, chronological order, GetLatestPosition, and pruning
	now := time.Now().UTC().Unix()
	speed := 10.5
	if err := store.InsertPosition(ctx, Position{DeviceID: dev.ID, Lat: 45.0, Lon: 9.0, SpeedMS: &speed, RecordedAt: now - 3600}); err != nil {
		t.Fatalf("InsertPosition 1 failed: %v", err)
	}
	if err := store.InsertPosition(ctx, Position{DeviceID: dev.ID, Lat: 45.1, Lon: 9.1, SpeedMS: &speed, RecordedAt: now - 60}); err != nil {
		t.Fatalf("InsertPosition 2 failed: %v", err)
	}

	latest, err := store.GetLatestPosition(ctx, dev.ID)
	if err != nil || latest.Lat != 45.1 {
		t.Fatalf("GetLatestPosition unexpected: %+v err=%v", latest, err)
	}

	recent, err := store.GetRecentPositions(ctx, dev.ID, 10)
	if err != nil || len(recent) != 2 || recent[0].Lat != 45.0 || recent[1].Lat != 45.1 {
		t.Fatalf("GetRecentPositions chronological order failed: %+v err=%v", recent, err)
	}

	pruned, err := store.PrunePositionsOlderThan(ctx, now-1800)
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned position, got %d err=%v", pruned, err)
	}

	// Cascade delete: deleting device removes zones, positions, and team_members, keeping team intact
	if err := store.DeleteDevice(ctx, "backpack-01"); err != nil {
		t.Fatalf("DeleteDevice failed: %v", err)
	}
	zonesAfter, err := store.ListPrivacyZones(ctx, dev.ID)
	if err != nil || len(zonesAfter) != 0 {
		t.Fatalf("expected cascaded privacy zone deletion, got %+v", zonesAfter)
	}
	posAfter, err := store.GetRecentPositions(ctx, dev.ID, 10)
	if err != nil || len(posAfter) != 0 {
		t.Fatalf("expected cascaded position deletion, got %+v", posAfter)
	}
	teamAfter, err := store.GetTeamBySlug(ctx, "team-red")
	if err != nil || len(teamAfter.Members) != 0 {
		t.Fatalf("expected team intact with 0 members after device delete, got %+v err=%v", teamAfter, err)
	}
	if err := store.DeleteTeam(ctx, "team-red"); err != nil {
		t.Fatalf("DeleteTeam failed: %v", err)
	}
	if _, err := store.GetTeamBySlug(ctx, "team-red"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteTeam, got %v", err)
	}
}
