package bridgedb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestINFRA2MigrationNumberingAndNewTables(t *testing.T) {
	seen := map[int]string{}
	maxVersion := 0
	required := map[string]bool{
		"executor_memory_telemetry": false,
		"lane_ledger_evaluations":   false,
	}
	for _, m := range migrations {
		if m.ID != "" {
			if m.Version != 0 {
				t.Fatalf("timestamp migration %q carries legacy version %d", m.ID, m.Version)
			}
			if _, _, err := ParseTimestampMigrationID(m.ID); err != nil {
				t.Fatalf("invalid timestamp migration id %q: %v", m.ID, err)
			}
			continue
		}
		if m.Version < 1 {
			t.Fatalf("migration version %d < 1 (name=%q)", m.Version, m.Name)
		}
		if prev, dup := seen[m.Version]; dup {
			t.Fatalf("duplicate migration version %d: %q and %q", m.Version, prev, m.Name)
		}
		if m.Name == "" || m.SQL == "" {
			t.Fatalf("migration v%d has empty name or SQL", m.Version)
		}
		seen[m.Version] = m.Name
		if m.Version > maxVersion {
			maxVersion = m.Version
		}
		if _, ok := required[m.Name]; ok {
			required[m.Name] = true
		}
	}
	for name, ok := range required {
		if !ok {
			t.Fatalf("required integration migration %q missing from migrations table", name)
		}
	}
	legacyCount := 0
	for _, m := range migrations {
		if m.Version > 0 {
			legacyCount++
		}
	}
	if legacyCount != maxVersion {
		t.Fatalf("legacy migration versions not contiguous: count=%d max=%d seen=%v", legacyCount, maxVersion, seen)
	}
	if CurrentSchemaVersion < maxVersion {
		t.Fatalf("CurrentSchemaVersion=%d, max legacy migration=%d", CurrentSchemaVersion, maxVersion)
	}

	path := filepath.Join(t.TempDir(), "bridge.db")
	st, err := Open(context.Background(), Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("Open empty DB: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	for _, table := range []string{
		"schema_migrations",
		"executor_telemetry_current",
		"executor_telemetry_history",
		"lanes",
		"lane_evaluations",
		"lane_inbox",
		"lane_events",
	} {
		var name string
		err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("expected table %q after empty DB init: %v", table, err)
		}
	}
	var applied int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if applied != len(migrations) {
		t.Fatalf("applied migrations=%d, want %d", applied, len(migrations))
	}
	var appliedMax int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&appliedMax); err != nil {
		t.Fatalf("max applied version: %v", err)
	}
	if appliedMax != CurrentSchemaVersion {
		t.Fatalf("max applied version=%d, CurrentSchemaVersion=%d", appliedMax, CurrentSchemaVersion)
	}
}
