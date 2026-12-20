package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/viruslox/vlx_pathflow/internal/privacy"
)

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

// ---------- Devices ----------

// CreateDevice inserts a new device. If d.IngestTokenHash is empty, a fresh random
// write-only ingest token is generated and returned as plainToken (shown once).
func (s *Store) CreateDevice(ctx context.Context, d Device) (*Device, string, error) {
	if err := ValidateSlug(d.Slug); err != nil {
		return nil, "", err
	}
	if d.Kind != DeviceKindFrameFlow && d.Kind != DeviceKindExternal {
		return nil, "", fmt.Errorf("%w: invalid device kind %q", ErrInvalid, d.Kind)
	}
	d.MLVPNIP = strings.TrimSpace(d.MLVPNIP)
	if d.MLVPNIP != "" && net.ParseIP(d.MLVPNIP) == nil {
		return nil, "", fmt.Errorf("%w: invalid mlvpn_ip %q (expected plain IP without CIDR suffix)", ErrInvalid, d.MLVPNIP)
	}
	if strings.TrimSpace(d.DisplayName) == "" {
		d.DisplayName = d.Slug
	}
	if strings.TrimSpace(d.Color) == "" {
		if d.Kind == DeviceKindFrameFlow {
			d.Color = "#1f6f5c"
		} else {
			d.Color = "#c2410c"
		}
	}

	plainToken := ""
	if d.IngestTokenHash == "" {
		var err error
		plainToken, d.IngestTokenHash, err = GenerateIngestToken()
		if err != nil {
			return nil, "", err
		}
	}
	if d.CreatedAt == 0 {
		d.CreatedAt = time.Now().UTC().Unix()
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO devices (
			slug, display_name, kind, ingest_token_hash, color, mlvpn_ip,
			enabled, stealth, include_in_all, last_seen_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.Slug, d.DisplayName, string(d.Kind), d.IngestTokenHash, d.Color, d.MLVPNIP,
		boolToInt(d.Enabled), boolToInt(d.Stealth), boolToInt(d.IncludeInAll), d.LastSeenAt, d.CreatedAt,
	)
	if err != nil {
		if isUniqueErr(err) {
			return nil, "", fmt.Errorf("%w: device slug %q", ErrConflict, d.Slug)
		}
		return nil, "", fmt.Errorf("insert device: %w", err)
	}
	d.ID, _ = res.LastInsertId()
	return &d, plainToken, nil
}

func scanDevice(scanner interface{ Scan(dest ...any) error }) (*Device, error) {
	var d Device
	var kind string
	var enabled, stealth, includeInAll int
	var lastSeen sql.NullInt64

	err := scanner.Scan(
		&d.ID, &d.Slug, &d.DisplayName, &kind, &d.IngestTokenHash,
		&d.Color, &d.MLVPNIP, &enabled, &stealth, &includeInAll,
		&lastSeen, &d.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	d.Kind = DeviceKind(kind)
	d.Enabled = enabled != 0
	d.Stealth = stealth != 0
	d.IncludeInAll = includeInAll != 0
	if lastSeen.Valid {
		v := lastSeen.Int64
		d.LastSeenAt = &v
	}
	return &d, nil
}

const deviceSelectCols = `id, slug, display_name, kind, ingest_token_hash, color, mlvpn_ip, enabled, stealth, include_in_all, last_seen_at, created_at`

func (s *Store) GetDeviceBySlug(ctx context.Context, slug string) (*Device, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+deviceSelectCols+` FROM devices WHERE slug = ?`, slug)
	return scanDevice(row)
}

func (s *Store) GetDeviceByID(ctx context.Context, id int64) (*Device, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+deviceSelectCols+` FROM devices WHERE id = ?`, id)
	return scanDevice(row)
}

// GetDeviceByToken resolves an external or fleet device from its plaintext bearer token
// using SHA-256 index lookup followed by constant-time hash verification.
func (s *Store) GetDeviceByToken(ctx context.Context, plainToken string) (*Device, error) {
	if plainToken == "" {
		return nil, ErrNotFound
	}
	hash := HashToken(plainToken)
	row := s.db.QueryRowContext(ctx, `SELECT `+deviceSelectCols+` FROM devices WHERE ingest_token_hash = ?`, hash)
	d, err := scanDevice(row)
	if err != nil {
		return nil, err
	}
	if !VerifyTokenHash(plainToken, d.IngestTokenHash) {
		return nil, ErrNotFound
	}
	return d, nil
}

func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deviceSelectCols+` FROM devices ORDER BY kind ASC, slug ASC`)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	defer rows.Close()

	var devices []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, *d)
	}
	return devices, rows.Err()
}

func (s *Store) UpdateDevice(ctx context.Context, slug string, upd DeviceUpdate) (*Device, error) {
	cur, err := s.GetDeviceBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	if upd.DisplayName != nil {
		cur.DisplayName = strings.TrimSpace(*upd.DisplayName)
	}
	if upd.Color != nil {
		cur.Color = strings.TrimSpace(*upd.Color)
	}
	if upd.MLVPNIP != nil {
		ipStr := strings.TrimSpace(*upd.MLVPNIP)
		if ipStr != "" && net.ParseIP(ipStr) == nil {
			return nil, fmt.Errorf("%w: invalid mlvpn_ip %q (expected plain IP without CIDR suffix)", ErrInvalid, ipStr)
		}
		cur.MLVPNIP = ipStr
	}
	if upd.Enabled != nil {
		cur.Enabled = *upd.Enabled
	}
	if upd.Stealth != nil {
		cur.Stealth = *upd.Stealth
	}
	if upd.IncludeInAll != nil {
		cur.IncludeInAll = *upd.IncludeInAll
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE devices
		SET display_name = ?, color = ?, mlvpn_ip = ?, enabled = ?, stealth = ?, include_in_all = ?
		WHERE id = ?`,
		cur.DisplayName, cur.Color, cur.MLVPNIP,
		boolToInt(cur.Enabled), boolToInt(cur.Stealth), boolToInt(cur.IncludeInAll),
		cur.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("update device %q: %w", slug, err)
	}
	return cur, nil
}

// RotateDeviceToken generates a new write-only ingest token, immediately invalidating the previous one.
func (s *Store) RotateDeviceToken(ctx context.Context, slug string) (string, error) {
	plain, hash, err := GenerateIngestToken()
	if err != nil {
		return "", err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE devices SET ingest_token_hash = ? WHERE slug = ?`, hash, slug)
	if err != nil {
		return "", fmt.Errorf("rotate device token %q: %w", slug, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return "", ErrNotFound
	}
	return plain, nil
}

// UpsertFleetDevice inserts a FrameFlow fleet unit or updates its mlvpn_ip without
// overwriting operator-managed fields (stealth, include_in_all, enabled, color).
func (s *Store) UpsertFleetDevice(ctx context.Context, slug, displayName, mlvpnIP string) (*Device, bool, error) {
	if err := ValidateSlug(slug); err != nil {
		return nil, false, err
	}
	existing, err := s.GetDeviceBySlug(ctx, slug)
	if err == nil {
		if existing.MLVPNIP != mlvpnIP || existing.Kind != DeviceKindFrameFlow {
			if mlvpnIP != "" && net.ParseIP(mlvpnIP) == nil {
				return nil, false, fmt.Errorf("%w: invalid mlvpn_ip %q", ErrInvalid, mlvpnIP)
			}
			_, err = s.db.ExecContext(ctx, `UPDATE devices SET mlvpn_ip = ?, kind = ? WHERE id = ?`, mlvpnIP, string(DeviceKindFrameFlow), existing.ID)
			if err != nil {
				return nil, false, fmt.Errorf("update fleet device %q: %w", slug, err)
			}
			existing.MLVPNIP = mlvpnIP
			existing.Kind = DeviceKindFrameFlow
		}
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}

	if strings.TrimSpace(displayName) == "" {
		displayName = slug
	}
	created, _, err := s.CreateDevice(ctx, Device{
		Slug:         slug,
		DisplayName:  displayName,
		Kind:         DeviceKindFrameFlow,
		Color:        "#1f6f5c",
		MLVPNIP:      mlvpnIP,
		Enabled:      true,
		Stealth:      false,
		IncludeInAll: true,
	})
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

func (s *Store) TouchDeviceLastSeen(ctx context.Context, deviceID, unixSec int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at = ? WHERE id = ?`, unixSec, deviceID)
	return err
}

func (s *Store) DeleteDevice(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE slug = ?`, slug)
	if err != nil {
		return fmt.Errorf("delete device %q: %w", slug, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Privacy Zones ----------

func (s *Store) CreatePrivacyZone(ctx context.Context, deviceID int64, z privacy.Zone) (*privacy.Zone, error) {
	if !privacy.ValidCoords(z.CenterLat, z.CenterLon) || !privacy.ValidCoords(z.EffectiveLat, z.EffectiveLon) {
		return nil, fmt.Errorf("%w: invalid privacy zone coordinates", ErrInvalid)
	}
	if z.RadiusKm <= 0 {
		return nil, fmt.Errorf("%w: radius_km must be > 0", ErrInvalid)
	}
	now := time.Now().UTC().Unix()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO privacy_zones (
			device_id, label, center_lat, center_lon, radius_km,
			effective_lat, effective_lon, enabled, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		deviceID, strings.TrimSpace(z.Label), z.CenterLat, z.CenterLon, z.RadiusKm,
		z.EffectiveLat, z.EffectiveLon, boolToInt(z.Enabled), now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert privacy zone: %w", err)
	}
	z.ID, _ = res.LastInsertId()
	return &z, nil
}

func (s *Store) CountPrivacyZonesByDevice(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id, COUNT(*) FROM privacy_zones GROUP BY device_id`)
	if err != nil {
		return nil, fmt.Errorf("count privacy zones: %w", err)
	}
	defer rows.Close()

	counts := make(map[int64]int)
	for rows.Next() {
		var devID int64
		var cnt int
		if err := rows.Scan(&devID, &cnt); err != nil {
			return nil, err
		}
		counts[devID] = cnt
	}
	return counts, rows.Err()
}

func (s *Store) ListPrivacyZones(ctx context.Context, deviceID int64) ([]privacy.Zone, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, label, center_lat, center_lon, radius_km, effective_lat, effective_lon, enabled
		FROM privacy_zones
		WHERE device_id = ?
		ORDER BY id ASC`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("list privacy zones: %w", err)
	}
	defer rows.Close()

	var zones []privacy.Zone
	for rows.Next() {
		var z privacy.Zone
		var enabled int
		if err := rows.Scan(&z.ID, &z.Label, &z.CenterLat, &z.CenterLon, &z.RadiusKm, &z.EffectiveLat, &z.EffectiveLon, &enabled); err != nil {
			return nil, err
		}
		z.Enabled = enabled != 0
		zones = append(zones, z)
	}
	return zones, rows.Err()
}

func (s *Store) UpdatePrivacyZone(ctx context.Context, deviceID, zoneID int64, upd PrivacyZoneUpdate) (*privacy.Zone, error) {
	var z privacy.Zone
	var enabled int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, label, center_lat, center_lon, radius_km, effective_lat, effective_lon, enabled
		FROM privacy_zones
		WHERE id = ? AND device_id = ?`, zoneID, deviceID).Scan(
		&z.ID, &z.Label, &z.CenterLat, &z.CenterLon, &z.RadiusKm, &z.EffectiveLat, &z.EffectiveLon, &enabled,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	z.Enabled = enabled != 0

	if upd.Label != nil {
		z.Label = strings.TrimSpace(*upd.Label)
	}
	if upd.CenterLat != nil {
		z.CenterLat = *upd.CenterLat
	}
	if upd.CenterLon != nil {
		z.CenterLon = *upd.CenterLon
	}
	if upd.RadiusKm != nil {
		z.RadiusKm = *upd.RadiusKm
	}
	if upd.EffectiveLat != nil {
		z.EffectiveLat = *upd.EffectiveLat
	}
	if upd.EffectiveLon != nil {
		z.EffectiveLon = *upd.EffectiveLon
	}
	if upd.Enabled != nil {
		z.Enabled = *upd.Enabled
	}

	if !privacy.ValidCoords(z.CenterLat, z.CenterLon) || !privacy.ValidCoords(z.EffectiveLat, z.EffectiveLon) || z.RadiusKm <= 0 {
		return nil, fmt.Errorf("%w: invalid privacy zone parameters", ErrInvalid)
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE privacy_zones
		SET label = ?, center_lat = ?, center_lon = ?, radius_km = ?, effective_lat = ?, effective_lon = ?, enabled = ?
		WHERE id = ? AND device_id = ?`,
		z.Label, z.CenterLat, z.CenterLon, z.RadiusKm, z.EffectiveLat, z.EffectiveLon, boolToInt(z.Enabled),
		zoneID, deviceID,
	)
	if err != nil {
		return nil, fmt.Errorf("update privacy zone %d: %w", zoneID, err)
	}
	return &z, nil
}

func (s *Store) DeletePrivacyZone(ctx context.Context, deviceID, zoneID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM privacy_zones WHERE id = ? AND device_id = ?`, zoneID, deviceID)
	if err != nil {
		return fmt.Errorf("delete privacy zone %d: %w", zoneID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Teams ----------

func (s *Store) CreateTeam(ctx context.Context, t Team) (*Team, error) {
	if err := ValidateSlug(t.Slug); err != nil {
		return nil, err
	}
	if strings.TrimSpace(t.Name) == "" {
		t.Name = t.Slug
	}
	if strings.TrimSpace(t.Color) == "" {
		t.Color = "#3b5bdb"
	}
	if t.CreatedAt == 0 {
		t.CreatedAt = time.Now().UTC().Unix()
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO teams (slug, name, color, description, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		t.Slug, t.Name, t.Color, t.Description, t.CreatedAt,
	)
	if err != nil {
		if isUniqueErr(err) {
			return nil, fmt.Errorf("%w: team slug %q", ErrConflict, t.Slug)
		}
		return nil, fmt.Errorf("insert team: %w", err)
	}
	t.ID, _ = res.LastInsertId()
	t.Members = []string{}
	return &t, nil
}

func (s *Store) GetTeamBySlug(ctx context.Context, slug string) (*Team, error) {
	var t Team
	err := s.db.QueryRowContext(ctx, `
		SELECT id, slug, name, color, description, created_at
		FROM teams WHERE slug = ?`, slug).Scan(
		&t.ID, &t.Slug, &t.Name, &t.Color, &t.Description, &t.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	members, err := s.listTeamMemberSlugs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	t.Members = members
	return &t, nil
}

func (s *Store) ListTeams(ctx context.Context) ([]Team, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, slug, name, color, description, created_at
		FROM teams ORDER BY slug ASC`)
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	defer rows.Close()

	var teams []Team
	for rows.Next() {
		var t Team
		if err := rows.Scan(&t.ID, &t.Slug, &t.Name, &t.Color, &t.Description, &t.CreatedAt); err != nil {
			return nil, err
		}
		teams = append(teams, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range teams {
		members, err := s.listTeamMemberSlugs(ctx, teams[i].ID)
		if err != nil {
			return nil, err
		}
		teams[i].Members = members
	}
	return teams, nil
}

func (s *Store) listTeamMemberSlugs(ctx context.Context, teamID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT d.slug
		FROM team_members tm
		JOIN devices d ON d.id = tm.device_id
		WHERE tm.team_id = ?
		ORDER BY d.slug ASC`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := []string{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, err
		}
		members = append(members, slug)
	}
	return members, rows.Err()
}

func (s *Store) UpdateTeam(ctx context.Context, slug string, upd TeamUpdate) (*Team, error) {
	t, err := s.GetTeamBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	if upd.Name != nil {
		t.Name = strings.TrimSpace(*upd.Name)
	}
	if upd.Color != nil {
		t.Color = strings.TrimSpace(*upd.Color)
	}
	if upd.Description != nil {
		t.Description = *upd.Description
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE teams SET name = ?, color = ?, description = ? WHERE id = ?`,
		t.Name, t.Color, t.Description, t.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("update team %q: %w", slug, err)
	}
	return t, nil
}

// SetTeamMembers atomically replaces all device memberships for a team.
func (s *Store) SetTeamMembers(ctx context.Context, teamSlug string, deviceSlugs []string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var teamID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE slug = ?`, teamSlug).Scan(&teamID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ?`, teamID); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(deviceSlugs))
	for _, dSlug := range deviceSlugs {
		if _, dup := seen[dSlug]; dup {
			continue
		}
		seen[dSlug] = struct{}{}

		var deviceID int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM devices WHERE slug = ?`, dSlug).Scan(&deviceID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%w: device %q", ErrNotFound, dSlug)
			}
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO team_members (team_id, device_id) VALUES (?, ?)`, teamID, deviceID); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.listTeamMemberSlugs(ctx, teamID)
}

func (s *Store) DeleteTeam(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM teams WHERE slug = ?`, slug)
	if err != nil {
		return fmt.Errorf("delete team %q: %w", slug, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Positions ----------

func (s *Store) InsertPosition(ctx context.Context, p Position) error {
	if !privacy.ValidCoords(p.Lat, p.Lon) {
		return fmt.Errorf("%w: invalid coordinates", ErrInvalid)
	}
	if p.RecordedAt == 0 {
		p.RecordedAt = time.Now().UTC().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO positions (device_id, lat, lon, alt, speed_ms, bearing, accuracy, battery, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.DeviceID, p.Lat, p.Lon, p.Alt, p.SpeedMS, p.Bearing, p.Accuracy, p.Battery, p.RecordedAt,
	)
	if err != nil {
		return fmt.Errorf("insert position: %w", err)
	}
	return nil
}

func scanPosition(scanner interface{ Scan(dest ...any) error }) (Position, error) {
	var p Position
	var alt, speed, bearing, acc, batt sql.NullFloat64
	err := scanner.Scan(&p.ID, &p.DeviceID, &p.Lat, &p.Lon, &alt, &speed, &bearing, &acc, &batt, &p.RecordedAt)
	if err != nil {
		return p, err
	}
	if alt.Valid {
		v := alt.Float64
		p.Alt = &v
	}
	if speed.Valid {
		v := speed.Float64
		p.SpeedMS = &v
	}
	if bearing.Valid {
		v := bearing.Float64
		p.Bearing = &v
	}
	if acc.Valid {
		v := acc.Float64
		p.Accuracy = &v
	}
	if batt.Valid {
		v := batt.Float64
		p.Battery = &v
	}
	return p, nil
}

// GetRecentPositions returns up to limit recent sanitized positions for a device,
// ordered chronologically (oldest -> newest) for direct polyline rendering.
func (s *Store) GetRecentPositions(ctx context.Context, deviceID int64, limit int) ([]Position, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, device_id, lat, lon, alt, speed_ms, bearing, accuracy, battery, recorded_at
		FROM (
			SELECT id, device_id, lat, lon, alt, speed_ms, bearing, accuracy, battery, recorded_at
			FROM positions
			WHERE device_id = ?
			ORDER BY recorded_at DESC, id DESC
			LIMIT ?
		) sub
		ORDER BY recorded_at ASC, id ASC`, deviceID, limit)
	if err != nil {
		return nil, fmt.Errorf("get recent positions: %w", err)
	}
	defer rows.Close()

	var out []Position
	for rows.Next() {
		p, err := scanPosition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetLatestPosition(ctx context.Context, deviceID int64) (*Position, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, device_id, lat, lon, alt, speed_ms, bearing, accuracy, battery, recorded_at
		FROM positions
		WHERE device_id = ?
		ORDER BY recorded_at DESC, id DESC
		LIMIT 1`, deviceID)
	p, err := scanPosition(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

func (s *Store) PrunePositionsOlderThan(ctx context.Context, cutoffUnix int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM positions WHERE recorded_at < ?`, cutoffUnix)
	if err != nil {
		return 0, fmt.Errorf("prune positions: %w", err)
	}
	return res.RowsAffected()
}
