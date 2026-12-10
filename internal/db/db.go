package db

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Store wraps the SQLite database connection pool and schema lifecycle.
type Store struct {
	db *sql.DB
}

// Open initializes a SQLite Store in WAL mode with foreign keys enabled and
// applies all idempotent schema migrations.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty database path", ErrInvalid)
	}

	isMemory := path == ":memory:" || strings.Contains(path, "mode=memory")
	if !isMemory {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("create database dir %s: %w", dir, err)
			}
		}
	}

	dsn := path
	if !strings.Contains(dsn, "?") {
		dsn += "?_journal_mode=WAL&_foreign_keys=ON&_busy_timeout=5000"
	}

	sqlDB, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}

	// Single writer connection keeps SQLite lock-free under concurrent HTTP/WS load
	// and preserves :memory: state across queries in tests.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", path, err)
	}

	pragmas := []string{
		`PRAGMA foreign_keys = ON;`,
		`PRAGMA busy_timeout = 5000;`,
	}
	if !isMemory {
		pragmas = append(pragmas, `PRAGMA journal_mode = WAL;`)
	}
	for _, p := range pragmas {
		if _, err := sqlDB.Exec(p); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	store := &Store{db: sqlDB}
	if err := store.migrate(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return store, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying *sql.DB for diagnostics or tests.
func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) migrate() error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS devices (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT NOT NULL UNIQUE,
			display_name TEXT NOT NULL,
			kind TEXT NOT NULL CHECK(kind IN ('frameflow', 'external')),
			ingest_token_hash TEXT NOT NULL DEFAULT '',
			color TEXT NOT NULL DEFAULT '#1f6f5c',
			mlvpn_ip TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			stealth INTEGER NOT NULL DEFAULT 0,
			include_in_all INTEGER NOT NULL DEFAULT 0,
			last_seen_at INTEGER,
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_devices_token_hash
			ON devices(ingest_token_hash)
			WHERE ingest_token_hash != '';`,
		`CREATE TABLE IF NOT EXISTS privacy_zones (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
			label TEXT NOT NULL DEFAULT '',
			center_lat REAL NOT NULL,
			center_lon REAL NOT NULL,
			radius_km REAL NOT NULL CHECK(radius_km > 0),
			effective_lat REAL NOT NULL,
			effective_lon REAL NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_privacy_zones_device
			ON privacy_zones(device_id);`,
		`CREATE TABLE IF NOT EXISTS teams (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			color TEXT NOT NULL DEFAULT '#3b5bdb',
			description TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS team_members (
			team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
			device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
			role TEXT NOT NULL DEFAULT 'member',
			PRIMARY KEY (team_id, device_id)
		);`,
		`CREATE TABLE IF NOT EXISTS positions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
			lat REAL NOT NULL,
			lon REAL NOT NULL,
			alt REAL,
			speed_ms REAL,
			bearing REAL,
			accuracy REAL,
			battery REAL,
			recorded_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_positions_device_recorded
			ON positions(device_id, recorded_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_positions_recorded
			ON positions(recorded_at);`,
	}

	for _, stmt := range statements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate sqlite statement failed: %w", err)
		}
	}
	return nil
}

// StartRetentionPruner periodically removes position history older than the
// configured retention window until ctx is cancelled. If retentionHoursFn returns <= 0,
// pruning is skipped for that tick.
func (s *Store) StartRetentionPruner(ctx context.Context, interval time.Duration, retentionHoursFn func() int) {
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hours := retentionHoursFn()
			if hours <= 0 {
				continue
			}
			cutoff := time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Unix()
			if _, err := s.PrunePositionsOlderThan(ctx, cutoff); err != nil {
				log.Printf("[db] position retention prune error: %v", err)
			}
		}
	}
}
