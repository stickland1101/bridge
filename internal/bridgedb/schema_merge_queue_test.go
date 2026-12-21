package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// TestMergeQueueTimestampMigrationSchema pins the additive merge_queue schema
// migration: generated timestamp id (no hand-picked legacy version), frozen
// legacy ledger rows, in-place upgrade with real rows preserved, idempotent
// reopen, and fail-closed verification for missing objects and checksum drift.
func TestMergeQueueTimestampMigrationSchema(t *testing.T) {
	ctx := context.Background()
	var mergeMigration migration
	found := false
	for _, m := range migrations {
		if m.Name == "merge_queue" && m.ID != "" {
			mergeMigration, found = m, true
			break
		}
	}
	if !found {
		t.Fatal("merge_queue timestamp migration not registered")
	}
	if !IsTimestampMigrationID(mergeMigration.ID) {
		t.Fatalf("merge_queue migration id %q is not a timestamp id", mergeMigration.ID)
	}
	if mergeMigration.Version != 0 {
		t.Fatalf("merge_queue timestamp migration carries hand-picked legacy version %d", mergeMigration.Version)
	}

	// Fresh open applies the timestamp migration with a compatibility high-water
	// above the frozen legacy v13 row, whose checksum stays byte-identical.
	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	fresh, err := Open(ctx, Options{Path: freshPath, NoRegister: true})
	if err != nil {
		t.Fatalf("open fresh: %v", err)
	}
	var ledgerVersion int
	var ledgerName, ledgerChecksum string
	if err := fresh.db.QueryRow(`SELECT version,name,checksum FROM schema_migrations WHERE name=?`,
		mergeMigration.ID).Scan(&ledgerVersion, &ledgerName, &ledgerChecksum); err != nil {
		t.Fatalf("merge_queue ledger row: %v", err)
	}
	if ledgerVersion != latestSchemaVersionForCurrentBinary() {
		t.Fatalf("merge_queue ledger version=%d want %d", ledgerVersion, latestSchemaVersionForCurrentBinary())
	}
	if ledgerName != mergeMigration.ID || ledgerChecksum != migrationChecksum(mergeMigration) {
		t.Fatalf("merge_queue ledger name=%q checksum=%q", ledgerName, ledgerChecksum)
	}
	var v13Name, v13Checksum string
	if err := fresh.db.QueryRow(`SELECT name,checksum FROM schema_migrations WHERE version=?`,
		laneEventsSchemaVersion).Scan(&v13Name, &v13Checksum); err != nil {
		t.Fatalf("frozen v13 ledger row: %v", err)
	}
	var v13 migration
	for _, m := range migrations {
		if m.ID == "" && m.Name == "lane_events" && m.Version == laneEventsSchemaVersion {
			v13 = m
		}
	}
	if v13Name != "lane_events" || v13Checksum != migrationChecksum(v13) {
		t.Fatalf("frozen v13 row changed: name=%q checksum=%q", v13Name, v13Checksum)
	}
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}

	// Seed a v13-shaped DB with real lane_events data, then upgrade in place.
	upgradePath := filepath.Join(t.TempDir(), "v13.db")
	raw, err := sql.Open("sqlite", sqliteDSN(upgradePath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range orderedMigrations(migrations) {
		if m.ID != "" || m.Version > laneEventsSchemaVersion {
			continue
		}
		if _, err := raw.Exec(m.SQL); err != nil {
			t.Fatalf("seed legacy v%d (%s): %v", m.Version, m.Name, err)
		}
		if _, err := raw.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'v13-fixture')`, m.Version, m.Name, migrationChecksum(m)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO lane_events(lane_id,kind,created_at) VALUES('lane-keep','test',1234)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	up, err := Open(ctx, Options{Path: upgradePath, NoRegister: true})
	if err != nil {
		t.Fatalf("v13 -> merge_queue upgrade: %v", err)
	}
	var laneRows int
	if err := up.db.QueryRow(`SELECT COUNT(*) FROM lane_events WHERE lane_id='lane-keep'`).Scan(&laneRows); err != nil || laneRows != 1 {
		t.Fatalf("lane_events lost across upgrade: rows=%d err=%v", laneRows, err)
	}
	var mergeRows int
	if err := up.db.QueryRow(`SELECT COUNT(*) FROM merge_queue`).Scan(&mergeRows); err != nil || mergeRows != 0 {
		t.Fatalf("merge_queue after upgrade rows=%d err=%v", mergeRows, err)
	}
	if err := up.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(ctx, Options{Path: upgradePath, NoRegister: true})
	if err != nil {
		t.Fatalf("reopen after merge_queue upgrade: %v", err)
	}
	var applied int
	if err := again.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
		t.Fatalf("reopened applied=%d err=%v want %d", applied, err, len(migrations))
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}

	// Missing merge object fails closed on writable and read-only opens.
	brokenPath := filepath.Join(t.TempDir(), "broken.db")
	broken, err := Open(ctx, Options{Path: brokenPath, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broken.db.Exec(`DROP TABLE merge_meta`); err != nil {
		t.Fatal(err)
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, Options{Path: brokenPath, NoRegister: true}); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("writable open missing merge_meta err=%v want ErrSchemaIncomplete", err)
	}
	if _, err := Open(ctx, Options{Path: brokenPath, ReadOnly: true, NoRegister: true}); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("read-only open missing merge_meta err=%v want ErrSchemaIncomplete", err)
	}

	// Timestamp ledger checksum drift fails closed on read-only open.
	driftPath := filepath.Join(t.TempDir(), "drift.db")
	drift, err := Open(ctx, Options{Path: driftPath, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := drift.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err = sql.Open("sqlite", sqliteDSN(driftPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(fmt.Sprintf(`UPDATE schema_migrations SET checksum='deadbeef' WHERE name='%s'`, mergeMigration.ID)); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, Options{Path: driftPath, ReadOnly: true, NoRegister: true}); !errors.Is(err, ErrMigrationChanged) {
		t.Fatalf("read-only open checksum drift err=%v want ErrMigrationChanged", err)
	}
}
