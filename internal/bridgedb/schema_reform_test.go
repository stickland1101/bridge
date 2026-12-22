package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setMigrationRegistry swaps the package registry for one test and restores it
// afterwards. Tests in this package do not call t.Parallel, so the swap is
// process-local and deterministic.
func setMigrationRegistry(t *testing.T, list []migration) {
	t.Helper()
	old := migrations
	oldCurrent := CurrentSchemaVersion
	migrations = list
	refreshCurrentSchemaVersion()
	t.Cleanup(func() {
		migrations = old
		CurrentSchemaVersion = oldCurrent
	})
}

func legacyRegistryCopy() []migration {
	out := make([]migration, 0, len(migrations))
	for _, m := range migrations {
		if m.Version > 0 {
			out = append(out, m)
		}
	}
	return out
}

func testTimestampMigration(id, sql string) migration {
	return migration{ID: id, Name: "test_" + id, SQL: sql}
}

func ledgerIDs(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT version,name FROM schema_migrations`)
	if err != nil {
		t.Fatalf("query ledger: %v", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var version int64
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			t.Fatalf("scan ledger: %v", err)
		}
		id := name
		if !IsTimestampMigrationID(name) {
			id = LegacyMigrationID(int(version))
		}
		if _, dup := out[id]; dup {
			t.Fatalf("duplicate ledger identity %q", id)
		}
		out[id] = version
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ledger: %v", err)
	}
	return out
}

// TestLegacyDuplicateIntegerVersionRejected is the old-mechanism collision
// fixture: two parallel lanes both allocated integer v11. Under the old loop
// the second one failed later as an opaque checksum mismatch (or could be
// skipped); the reformed registry must reject the duplicate up front.
func TestLegacyDuplicateIntegerVersionRejected(t *testing.T) {
	ctx := context.Background()
	setMigrationRegistry(t, []migration{
		{Version: 1, Name: "base", SQL: `CREATE TABLE base(id INTEGER PRIMARY KEY);`},
		{Version: 11, Name: "lane_events_7428", SQL: `CREATE TABLE a(x INTEGER);`},
		{Version: 11, Name: "heartbeat_7414", SQL: `CREATE TABLE b(x INTEGER);`},
	})
	_, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "dup.db"), NoRegister: true})
	if err == nil || !strings.Contains(err.Error(), "duplicate legacy migration version 11") {
		t.Fatalf("duplicate integer versions: got %v, want explicit duplicate legacy migration version 11", err)
	}
}

// TestTimestampMigrationsParallelMergeAnyOrder models two branches that each
// add a timestamp migration. Whichever branch lands first, the merged registry
// must apply the other one too (pending is decided by the applied set, not by
// MAX(version)), and a second open must be a no-op.
func TestTimestampMigrationsParallelMergeAnyOrder(t *testing.T) {
	ctx := context.Background()
	base := legacyRegistryCopy()
	a := testTimestampMigration("20261221120000_branch_a", `CREATE TABLE ts_a(x INTEGER);`)
	b := testTimestampMigration("20261221120500_branch_b", `CREATE TABLE ts_b(x INTEGER);`)

	for _, tc := range []struct {
		name         string
		firstApplied migration
	}{
		{name: "b_lands_first", firstApplied: b},
		{name: "a_lands_first", firstApplied: a},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "merge.db")

			setMigrationRegistry(t, append(append([]migration(nil), base...), tc.firstApplied))
			first, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("seed %s: %v", tc.firstApplied.ID, err)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}

			// Both branches are now merged into one binary.
			setMigrationRegistry(t, append(append([]migration(nil), base...), a, b))
			merged, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("merged open: %v", err)
			}
			ids := ledgerIDs(t, merged.db)
			if _, ok := ids[a.ID]; !ok {
				t.Fatalf("applied set missing %s: %v", a.ID, ids)
			}
			if _, ok := ids[b.ID]; !ok {
				t.Fatalf("applied set missing %s: %v", b.ID, ids)
			}
			if len(ids) != len(base)+2 {
				t.Fatalf("applied=%d want %d: %v", len(ids), len(base)+2, ids)
			}
			for _, m := range base {
				if _, ok := ids[m.Identity()]; !ok {
					t.Fatalf("legacy %s missing from applied set", m.Identity())
				}
			}
			if err := merged.Close(); err != nil {
				t.Fatal(err)
			}

			again, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("idempotent reopen: %v", err)
			}
			defer again.Close()
			if ids2 := ledgerIDs(t, again.db); len(ids2) != len(ids) {
				t.Fatalf("reopen applied=%d want %d", len(ids2), len(ids))
			}
		})
	}
}

// TestTimestampMigrationChecksumDriftRejected pins the read-only rule for
// already-merged migrations: editing an applied migration's SQL must be red.
func TestTimestampMigrationChecksumDriftRejected(t *testing.T) {
	ctx := context.Background()
	base := legacyRegistryCopy()
	id := "20261221130000_drift"
	path := filepath.Join(t.TempDir(), "drift.db")

	setMigrationRegistry(t, append(append([]migration(nil), base...), testTimestampMigration(id, `CREATE TABLE drift(x INTEGER);`)))
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	setMigrationRegistry(t, append(append([]migration(nil), base...), testTimestampMigration(id, `CREATE TABLE drift(x INTEGER, y INTEGER);`)))
	_, err = Open(ctx, Options{Path: path, NoRegister: true})
	if !errors.Is(err, ErrMigrationChanged) {
		t.Fatalf("edited applied migration: got %v, want ErrMigrationChanged", err)
	}
}

// TestTimestampMigrationIsSchemaNewerForOldRegistry records what an older
// binary (or a branch binary that has not merged the new migration yet) sees:
// the compatibility version is above the legacy high-water, so it degrades to
// read-only schema_newer instead of writing under an unknown schema.
func TestTimestampMigrationIsSchemaNewerForOldRegistry(t *testing.T) {
	ctx := context.Background()
	base := legacyRegistryCopy()
	id := "20261221140000_future"
	path := filepath.Join(t.TempDir(), "future.db")

	setMigrationRegistry(t, append(append([]migration(nil), base...), testTimestampMigration(id, `CREATE TABLE future_t(x INTEGER);`)))
	applied, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	ids := ledgerIDs(t, applied.db)
	version := ids[id]
	if version <= int64(laneEventsSchemaVersion) {
		t.Fatalf("timestamp migration version=%d, must sort above frozen legacy high-water %d", version, laneEventsSchemaVersion)
	}
	if err := applied.Close(); err != nil {
		t.Fatal(err)
	}

	// Registry without the timestamp migration = old binary / unmerged branch.
	setMigrationRegistry(t, base)
	old, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("old registry should degrade, not fail open: %v", err)
	}
	h := old.Health(ctx)
	if h.Status != "degraded" || h.DegradedReason != "schema_newer" || h.SchemaVersion != int(version) || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("old registry health=%+v want degraded schema_newer version=%d binary=%d", h, version, CurrentSchemaVersion)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := Open(ctx, Options{Path: path, NoRegister: true, ReadOnly: true})
	if err != nil {
		t.Fatalf("old registry read-only open: %v", err)
	}
	defer ro.Close()
	if h := ro.Health(ctx); h.Status != "degraded" || h.DegradedReason != "schema_newer" {
		t.Fatalf("old registry read-only health=%+v", h)
	}
}

func TestNextTimestampVersionSameSecondBumps(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if got := NextTimestampVersion(now, nil); got != "20261221120000" {
		t.Fatalf("fresh version=%q", got)
	}
	got := NextTimestampVersion(now, []string{"20261221120000_other_branch"})
	if got != "20261221120001" {
		t.Fatalf("same-second version=%q want 20261221120001", got)
	}
	if got := NextTimestampVersion(now, []string{"20261221115959_older"}); got != "20261221120000" {
		t.Fatalf("unrelated second version=%q", got)
	}
}

func TestTimestampMigrationIDValidation(t *testing.T) {
	valid := []string{
		"20261221120000_add_lane_events",
		"20261221120000_a-b_c",
	}
	for _, id := range valid {
		if !IsTimestampMigrationID(id) {
			t.Errorf("%q should be a timestamp migration id", id)
		}
		if _, _, err := ParseTimestampMigrationID(id); err != nil {
			t.Errorf("parse %q: %v", id, err)
		}
	}
	invalid := []string{
		"", "13", "lane_events", "2026122112000_add", "20261321120000_bad_month",
		"20261221120000_", "20261221120000_BadSlug", "legacy:13",
	}
	for _, id := range invalid {
		if IsTimestampMigrationID(id) {
			t.Errorf("%q should not be a timestamp migration id", id)
		}
	}
	if LegacyMigrationID(13) != "legacy:13" {
		t.Fatalf("legacy id=%q", LegacyMigrationID(13))
	}
}

// TestLegacyMigrationChecksumsFrozen is the zero-diff guard for existing
// migrations (including v12 dynconc and v13 lane_events): their SQL checksums
// are pinned to beta head 080e4719. Editing a merged migration is red; new work
// must be a timestamp migration instead.
func TestLegacyMigrationChecksumsFrozen(t *testing.T) {
	want := map[int]string{
		1:  "bc68f4796e230c5b88b655c4ffcb7729f5c2a9e92a09a094911ca71c5fb17eda",
		2:  "0051da94efe963be5a74a6df7e572be5248a22a11f282b878a5ad64003e1224a",
		3:  "1a9a9a72e5c7d8e26feecde6391435c09b12476339d77602e1be248368ae2b66",
		4:  "eaa3cfcb5bbc965f25904b4a40ce8683b61ccb4c04e637a91abc5ede185c38f3",
		5:  "18557cfb3000c62c2502d41811aa868e136b6579ea2283485e07c21d2413f2a6",
		6:  "b931c9685447f9e849e33c4cd6bd241cf35b61bfb55859f9a2e701ba65d5f40b",
		7:  "7b32e4c3224022fab106991d5035a9154090bb3605f9826f23d1fd52de91007e",
		8:  "6917277f7fbe427a3be61a0b3ff1969e655c1cc8615abb402b21d271dade51a3",
		9:  "a6b73fca3619b7570fd070ea953ea2320fad89ec196ad741273ac28c900af5d3",
		10: "cff23479947a714b3a5b372b038fa8063d66d1c68ad54de7e321b8511c1decbd",
		11: "2aa81c19a518a942bb1aa6e38050ac703a3c2228a0bf0887ff093da3b91ad49a",
		12: "f15371f9d87b1ed9c027802256b3466c5899a28d5038f3c34f26b57d82dba314",
		13: "944b7af5206beec0957fcdb1c0a9536eac2bbddd2ee1cefbe0a1ec9a2abc3814",
	}
	seen := map[int]bool{}
	for _, m := range migrations {
		if m.Version == 0 {
			continue
		}
		seen[m.Version] = true
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if want[m.Version] != got {
			t.Errorf("legacy v%d (%s) SQL changed: checksum %s, want %s; merged migrations are immutable, add a timestamp migration", m.Version, m.Name, got, want[m.Version])
		}
	}
	for v := range want {
		if !seen[v] {
			t.Errorf("legacy v%d missing from registry", v)
		}
	}
}

// TestBetaHeadDatabaseUpgradeLossless seeds a DB exactly as beta head
// 080e4719 would have left it (legacy v1..v13 rows plus real data), then opens
// it with a registry that also has a timestamp migration. The new step applies
// while every pre-existing row and the frozen legacy checksums stay intact.
func TestBetaHeadDatabaseUpgradeLossless(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "beta-head.db")
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	base := legacyRegistryCopy()
	for _, m := range orderedMigrations(base) {
		if m.Version == 0 {
			continue
		}
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("seed v%d (%s): %v", m.Version, m.Name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'beta-head-fixture')`, m.Version, m.Name, migrationChecksum(m)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO source_observations(source,revision,observed_at_ms,row_count,fingerprint)
		VALUES('components',13,987654,7,?)`, fmt.Sprintf("%064x", 13)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lane_events(lane_id,kind,created_at) VALUES('lane-keep','test',1234)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ts := testTimestampMigration("20261221150000_after_beta", `CREATE TABLE after_beta(x INTEGER);`)
	setMigrationRegistry(t, append(append([]migration(nil), base...), ts))
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("beta head -> timestamp upgrade: %v", err)
	}
	defer st.Close()
	if h := st.Health(ctx); h.Status != "ok" {
		t.Fatalf("upgraded health=%+v", h)
	}
	ids := ledgerIDs(t, st.db)
	if _, ok := ids[ts.ID]; !ok {
		t.Fatalf("timestamp migration not applied: %v", ids)
	}
	var observed int64
	if err := st.db.QueryRow(`SELECT observed_at_ms FROM source_observations WHERE source='components'`).Scan(&observed); err != nil || observed != 987654 {
		t.Fatalf("source_observations lost: observed=%d err=%v", observed, err)
	}
	var laneRows int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM lane_events WHERE lane_id='lane-keep'`).Scan(&laneRows); err != nil || laneRows != 1 {
		t.Fatalf("lane_events lost: rows=%d err=%v", laneRows, err)
	}
	var integrity string
	if err := st.db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity=%q err=%v", integrity, err)
	}
	for _, m := range base {
		if got := ids[m.Identity()]; got != int64(m.Version) {
			t.Fatalf("legacy %s version changed to %d", m.Identity(), got)
		}
	}
}

func TestEmptyDatabaseReplayIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "empty.db")
	first, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("empty replay: %v", err)
	}
	ids := ledgerIDs(t, first.db)
	if len(ids) != len(migrations) {
		t.Fatalf("empty replay applied=%d want %d", len(ids), len(migrations))
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	defer second.Close()
	if ids2 := ledgerIDs(t, second.db); len(ids2) != len(ids) {
		t.Fatalf("rerun applied=%d want %d", len(ids2), len(ids))
	}
}
