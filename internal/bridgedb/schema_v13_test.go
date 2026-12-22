package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSchemaV13FreshAndV12Upgrade exercises the merged schema: a fresh
// database migrates through all versions to v13, an existing beta v12-shaped
// database (executor heartbeat v11 + dynconc v12) upgrades in place to v13 and
// physically gains lane_events plus its indexes, and reopening is idempotent.
func TestSchemaV13FreshAndV12Upgrade(t *testing.T) {
	ctx := context.Background()

	if laneEventsSchemaVersion != 13 {
		t.Fatalf("laneEventsSchemaVersion=%d want 13 (next free after beta v12)", laneEventsSchemaVersion)
	}
	if pipelineTablesSchemaVersion != 14 || trainChangesSchemaVersion != 15 {
		t.Fatalf("pipelineTablesSchemaVersion=%d trainChangesSchemaVersion=%d want 14/15", pipelineTablesSchemaVersion, trainChangesSchemaVersion)
	}
	if branchEventsSchemaVersion != 16 || trunkQueueGateSchemaVersion != 17 {
		t.Fatalf("branchEventsSchemaVersion=%d trunkQueueGateSchemaVersion=%d want 16/17", branchEventsSchemaVersion, trunkQueueGateSchemaVersion)
	}
	if docsChannelSchemaVersion != 18 {
		t.Fatalf("docsChannelSchemaVersion=%d want 18", docsChannelSchemaVersion)
	}
	if want := compatibilityHighWater(migrations); CurrentSchemaVersion != want || CurrentSchemaVersion < docsChannelSchemaVersion {
		t.Fatalf("CurrentSchemaVersion=%d want registry high-water %d (>= docs channel %d)", CurrentSchemaVersion, want, docsChannelSchemaVersion)
	}
	seen := map[int]bool{}
	for _, m := range migrations {
		if m.Version == 0 {
			continue
		}
		if seen[m.Version] {
			t.Fatalf("duplicate migration version %d", m.Version)
		}
		seen[m.Version] = true
	}

	// Fresh DB: all migrations apply, ending at the current compatibility
	// high-water while the legacy v13 lane_events row stays frozen.
	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	fresh, err := Open(ctx, Options{Path: freshPath, NoRegister: true})
	if err != nil {
		t.Fatalf("open fresh: %v", err)
	}
	freshHealth := fresh.Health(ctx)
	if freshHealth.Status != "ok" || freshHealth.SchemaVersion != CurrentSchemaVersion || freshHealth.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("fresh health=%+v", freshHealth)
	}
	var maxVersion, applied int
	if err := fresh.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil || maxVersion != CurrentSchemaVersion {
		t.Fatalf("fresh max version=%d err=%v want %d", maxVersion, err, CurrentSchemaVersion)
	}
	var v13Name, v13Checksum string
	if err := fresh.db.QueryRow(`SELECT name,checksum FROM schema_migrations WHERE version=13`).Scan(&v13Name, &v13Checksum); err != nil || v13Name != "lane_events" || v13Checksum != fmt.Sprintf("%x", sha256.Sum256([]byte(schemaV13))) {
		t.Fatalf("fresh v13 ledger name=%q checksum=%q err=%v", v13Name, v13Checksum, err)
	}
	if err := fresh.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
		t.Fatalf("fresh applied=%d err=%v want %d", applied, err, len(migrations))
	}
	assertLaneEventsTableAndIndexes(t, fresh.db)
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}

	// Seed a beta v12-shaped DB by applying migrations 1..12 directly.
	v12Path := filepath.Join(t.TempDir(), "v12.db")
	db, err := sql.Open("sqlite", sqliteDSN(v12Path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version == 0 || m.Version > 12 {
			continue
		}
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("seed v%d (%s): %v", m.Version, m.Name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'v12-fixture')`, m.Version, m.Name, sum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO source_observations(source,revision,observed_at_ms,row_count,fingerprint)
		VALUES('components',12,4321,4,?)`, fmt.Sprintf("%064x", 2)); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 12 {
		t.Fatalf("v12 fixture version=%d err=%v", version, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='lane_events'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("v12 fixture unexpectedly has lane_events n=%d err=%v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	up, err := Open(ctx, Options{Path: v12Path, NoRegister: true})
	if err != nil {
		t.Fatalf("v12 -> v13 open: %v", err)
	}
	if h := up.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("upgraded health=%+v", h)
	}
	if err := up.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("upgraded max version=%d err=%v want %d", version, err, CurrentSchemaVersion)
	}
	var name, checksum string
	if err := up.db.QueryRow(`SELECT name,checksum FROM schema_migrations WHERE version=13`).Scan(&name, &checksum); err != nil {
		t.Fatal(err)
	}
	wantSum := fmt.Sprintf("%x", sha256.Sum256([]byte(schemaV13)))
	if name != "lane_events" || checksum != wantSum {
		t.Fatalf("v13 ledger name=%q checksum=%q want %q", name, checksum, wantSum)
	}
	var preserved int64
	if err := up.db.QueryRow(`SELECT observed_at_ms FROM source_observations WHERE source='components'`).Scan(&preserved); err != nil || preserved != 4321 {
		t.Fatalf("v12 row lost across v13 migration: observed=%d err=%v", preserved, err)
	}
	assertLaneEventsTableAndIndexes(t, up.db)
	if err := up.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening an already-v13 DB must be idempotent: no checksum drift, no
	// duplicate migration rows.
	again, err := Open(ctx, Options{Path: v12Path, NoRegister: true})
	if err != nil {
		t.Fatalf("v13 reopen: %v", err)
	}
	defer again.Close()
	if h := again.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("reopened health=%+v", h)
	}
	if err := again.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
		t.Fatalf("reopened applied=%d err=%v want %d", applied, err, len(migrations))
	}
}

func assertLaneEventsTableAndIndexes(t *testing.T, db *sql.DB) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='lane_events'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("lane_events table n=%d err=%v", n, err)
	}
	for _, idx := range []string{"idx_lane_events_lane", "idx_lane_events_created", "idx_lane_events_kind"} {
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s n=%d err=%v", idx, n, err)
		}
	}
}

// TestSchemaV13NewerSchemaDegradesReadOnly pins the behavior an older binary
// sees when pointed at a newer schema: init detects ErrSchemaTooNew, startup
// degrades to readonly schema_newer, and mutations are refused instead of
// overwriting.
func TestSchemaV13NewerSchemaDegradesReadOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "future.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	futureVersion := CurrentSchemaVersion + 1
	if _, err := st.db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES(?,'future_schema','deadbeef',1,'test')`, futureVersion); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ro, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("open future schema: %v", err)
	}
	defer ro.Close()
	h := ro.Health(ctx)
	if h.Status != "degraded" || h.DegradedReason != "schema_newer" || h.SchemaVersion != futureVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("future health=%+v", h)
	}
	if _, err := ro.RecordSupplyWatermark(ctx, SupplyWatermarkInput{
		ObservedAtMS: time.UnixMilli(3000).UnixMilli(),
		Policy:       DefaultSupplyPolicy(),
	}); err == nil || !strings.Contains(err.Error(), "schema_newer") {
		t.Fatalf("write to newer schema err=%v want degraded schema_newer refusal", err)
	}
}
