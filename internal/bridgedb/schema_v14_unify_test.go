package bridgedb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// The two timestamp migrations that parallel lanes allocated before the v14
// compatibility slot was shared. Their full ids are the applied-set identity;
// the integer compatibility version is not an identity.
const (
	testMergeQueueMigrationID   = "20261221124314_merge_queue"
	testLaneOutcomesMigrationID = "20261221124500_lane_outcomes_quality_audits"
)

func migrationByID(t *testing.T, id string) migration {
	t.Helper()
	for _, m := range migrations {
		if m.Identity() == id {
			return m
		}
	}
	t.Fatalf("migration %s is not registered", id)
	return migration{}
}

func legacyOnlyRegistry() []migration {
	var out []migration
	for _, m := range migrations {
		if m.Version > 0 {
			out = append(out, m)
		}
	}
	return out
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatalf("query sqlite_master for %s: %v", name, err)
	}
	return n == 1
}

// seedOneTimestampBranch creates a DB exactly as one parallel binary would
// leave it: all frozen legacy migrations plus only its own timestamp
// migration. Its compatibility version is the shared v14 slot.
func seedOneTimestampBranch(t *testing.T, path string, only migration) {
	t.Helper()
	setMigrationRegistry(t, append(legacyOnlyRegistry(), only))
	s, err := Open(context.Background(), Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("seed %s: %v", only.Identity(), err)
	}
	defer s.Close()
	var version int64
	if err := s.db.QueryRow(`SELECT version FROM schema_migrations WHERE name=?`, only.Identity()).Scan(&version); err != nil {
		t.Fatalf("read compatibility version for %s: %v", only.Identity(), err)
	}
	if version != 14 {
		t.Fatalf("%s compatibility version=%d want shared slot 14", only.Identity(), version)
	}
}

// TestSchemaV14UnifiedCrossOpen is the acceptance fixture: two DBs seeded by
// the parallel v14 binaries must both open through the unified registry, gain
// the missing payload table, and stay writable (not schema_newer).
func TestSchemaV14UnifiedCrossOpen(t *testing.T) {
	ctx := context.Background()
	mq := migrationByID(t, testMergeQueueMigrationID)
	lq := migrationByID(t, testLaneOutcomesMigrationID)
	full := append(legacyOnlyRegistry(), mq, lq)

	for _, tc := range []struct {
		name      string
		first     migration
		wantTable string
	}{
		{name: "merge_queue_db_then_quality", first: mq, wantTable: "lane_quality_audits"},
		{name: "quality_db_then_merge_queue", first: lq, wantTable: "merge_queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cross.db")
			seedOneTimestampBranch(t, path, tc.first)

			setMigrationRegistry(t, full)
			s, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("unified cross-open: %v", err)
			}
			defer s.Close()
			if got := s.DegradedReason(); got != "" {
				t.Fatalf("unified cross-open degraded=%q, want writable", got)
			}
			for _, name := range []string{"merge_queue", "lane_outcomes", "lane_quality_audits"} {
				if !tableExists(t, s.db, name) {
					t.Fatalf("unified cross-open missing table %s", name)
				}
			}
			if _, err := s.db.Exec(`INSERT INTO merge_meta(key,value) VALUES('crossopen','1') ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
				t.Fatalf("write merge_meta after cross-open: %v", err)
			}
			if _, err := s.db.Exec(`INSERT INTO lane_outcomes(lane_id,outcome,mode,created_at,updated_at) VALUES('crossopen','settled_verified','shadow',1,1) ON CONFLICT(lane_id) DO UPDATE SET updated_at=excluded.updated_at`); err != nil {
				t.Fatalf("write lane_outcomes after cross-open: %v", err)
			}
		})
	}
}

// TestSchemaV14OldBinaryCrossOpenReproducesRC1 documents the original defect:
// one branch binary opening the other branch DB sees an unknown applied
// migration, degrades read-only, and its own payload table is absent. A
// command touching that table exits non-zero; here the missing table is the
// equivalent failure.
func TestSchemaV14OldBinaryCrossOpenReproducesRC1(t *testing.T) {
	ctx := context.Background()
	mq := migrationByID(t, testMergeQueueMigrationID)
	lq := migrationByID(t, testLaneOutcomesMigrationID)

	for _, tc := range []struct {
		name      string
		seed      migration
		oldBinary migration
		wantTable string
	}{
		{name: "mergequeue_binary_opens_quality_db", seed: lq, oldBinary: mq, wantTable: "merge_queue"},
		{name: "quality_binary_opens_mergequeue_db", seed: mq, oldBinary: lq, wantTable: "lane_quality_audits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cross.db")
			seedOneTimestampBranch(t, path, tc.seed)

			setMigrationRegistry(t, append(legacyOnlyRegistry(), tc.oldBinary))
			s, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("old binary open: %v", err)
			}
			defer s.Close()
			if got := s.DegradedReason(); got != "schema_newer" {
				t.Fatalf("old binary degraded=%q want schema_newer", got)
			}
			if tableExists(t, s.db, tc.wantTable) {
				t.Fatalf("old binary unexpectedly sees %s", tc.wantTable)
			}
			if _, err := s.db.Exec(`INSERT INTO ` + tc.wantTable + ` DEFAULT VALUES`); err == nil {
				t.Fatalf("write to missing %s unexpectedly succeeded", tc.wantTable)
			}
		})
	}
}
