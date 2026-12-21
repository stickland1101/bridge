package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"testing"
)

// TestMailboxMigrationUpgradesSchemaV1InPlace ensures an existing unified DB
// created by the phase-1 implementation (schema v1) upgrades through schema v2
// (mailbox tables) and schema v3 (lane_queue fencing epoch) while preserving
// existing rows and migration checksums.
func TestMailboxMigrationUpgradesSchemaV1InPlace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(schemaV1))
	if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES(1,'initial_unified_schema',?,1,'test')`, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO instances(instance_id,source,role,hostname,version,pid,started_at,last_seen_at,state)
		VALUES('old-instance','bridge','dash','h','1',1,1,1,'active')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(context.Background(), Options{Path: path, Role: "mailbox"})
	if err != nil {
		t.Fatalf("open upgraded DB: %v", err)
	}
	defer s.Close()
	h := s.Health(context.Background())
	if h.Status != "ok" || h.SchemaVersion != latestSchemaVersionForCurrentBinary() || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("health=%+v", h)
	}
	var preserved int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM instances WHERE instance_id='old-instance'`).Scan(&preserved); err != nil {
		t.Fatal(err)
	}
	if preserved != 1 {
		t.Fatalf("old instance rows=%d want 1", preserved)
	}
	var migrationCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&migrationCount); err != nil {
		t.Fatal(err)
	}
	if migrationCount != len(migrations) {
		t.Fatalf("schema_migrations=%d want %d", migrationCount, len(migrations))
	}
	// Schema v3 must have added lane_queue.epoch in the same upgrade.
	var epochRows int
	if err := s.db.QueryRow(`SELECT COUNT(epoch) FROM lane_queue`).Scan(&epochRows); err != nil {
		t.Fatalf("lane_queue.epoch missing after upgrade: %v", err)
	}
	for _, table := range []string{
		"lane_bindings", "messages", "message_deliveries", "message_acks",
		"topic_subscriptions", "mailbox_cursors",
	} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("mailbox table %s missing after upgrade: %v", table, err)
		}
	}
}
