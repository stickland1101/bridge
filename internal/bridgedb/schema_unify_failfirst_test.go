package bridgedb

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestPartialTimestampLedgerReadOnlyCollision is the fail-first fixture for
// the schema v14 collision class: two branches each allocate compatibility
// version 14 to a different timestamp migration. A database produced by any
// one of those branches must still open read-only under the merged registry;
// verification is gated by the applied migration identities, never by a
// hardcoded numeric layer.
func TestPartialTimestampLedgerReadOnlyCollision(t *testing.T) {
	ctx := context.Background()
	full := append([]migration(nil), migrations...)
	legacy := legacyRegistryCopy()

	var timestamps []migration
	for _, m := range full {
		if m.ID != "" {
			timestamps = append(timestamps, m)
		}
	}
	if len(timestamps) < 2 {
		t.Fatalf("need at least two timestamp migrations to model v14 collision, got %d", len(timestamps))
	}

	for _, seed := range timestamps {
		seed := seed
		t.Run(seed.ID, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "partial-"+seed.Name+".db")

			// Before the merge: a branch binary has only legacy + this one
			// timestamp migration. It allocates compatibility version 14.
			setMigrationRegistry(t, append(append([]migration(nil), legacy...), seed))
			branch, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("seed branch open %s: %v", seed.ID, err)
			}
			if ids := ledgerIDs(t, branch.db); ids[seed.ID] == 0 {
				t.Fatalf("branch ledger missing %s: %v", seed.ID, ids)
			}
			if err := branch.Close(); err != nil {
				t.Fatal(err)
			}

			// After the merge: the unified registry knows every timestamp
			// migration. Read-only open must verify only the applied identity.
			setMigrationRegistry(t, full)
			ro, err := Open(ctx, Options{Path: path, NoRegister: true, ReadOnly: true})
			if err != nil {
				t.Fatalf("read-only open partial branch %s: %v", seed.ID, err)
			}
			defer ro.Close()
			h := ro.Health(ctx)
			if h.Status != "ok" || h.DegradedReason != "" {
				t.Fatalf("partial branch %s health=%+v want ok", seed.ID, h)
			}

			// Write open heals the pending identities without ever reusing a
			// ledger compatibility version.
			healed, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("heal open partial branch %s: %v", seed.ID, err)
			}
			defer healed.Close()
			ids := ledgerIDs(t, healed.db)
			if len(ids) != len(full) {
				t.Fatalf("healed applied=%d want %d: %v", len(ids), len(full), ids)
			}
			seenVersion := map[int64]string{}
			for id, version := range ids {
				if prev, dup := seenVersion[version]; dup {
					t.Fatalf("duplicate compatibility version %d for %s and %s", version, prev, id)
				}
				seenVersion[version] = id
			}
			if h := healed.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion {
				t.Fatalf("healed health=%+v want schema %d", h, CurrentSchemaVersion)
			}
		})
	}
}

// TestCurrentSchemaVersionDerivedFromRegistry is the fail-first fixture for
// the hardcoded high-water. Adding a timestamp migration to the registry must
// move CurrentSchemaVersion without editing a separate numeric constant.
func TestCurrentSchemaVersionDerivedFromRegistry(t *testing.T) {
	base := append([]migration(nil), migrations...)
	extra := testTimestampMigration("20261222100000_derivation_fixture", `CREATE TABLE derivation_fixture(x INTEGER);`)
	setMigrationRegistry(t, append(base, extra))

	maxLegacy := 0
	timestampCount := 0
	for _, m := range migrations {
		if m.ID != "" {
			timestampCount++
			continue
		}
		if m.Version > maxLegacy {
			maxLegacy = m.Version
		}
	}
	want := maxLegacy + timestampCount
	if CurrentSchemaVersion != want {
		t.Fatalf("CurrentSchemaVersion=%d, want derived registry high-water %d", CurrentSchemaVersion, want)
	}
}

// TestSchemaVerifyScriptDerivesLayerAssertions is the fail-first fixture for
// the schema-verify script's v14 layer assertion F1: layer presence and
// rollback drops must be derived from the binary's schema manifest rather than
// hardcoded to one numeric layer (13/14/15/...).
func TestSchemaVerifyScriptDerivesLayerAssertions(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	scriptPath := filepath.Join(filepath.Dir(file), "..", "..", "scripts", "verify-schema-v12-rollback-20261221.sh")
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read schema verify script: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{
		"target < 14",
		"target < 13",
		"target < 12",
		"if cur >= 14",
		`("changes","trains","pipeline_events")`,
		"CURRENT_SCHEMA=13",
		"CURRENT_SCHEMA=14",
	} {
		if strings.Contains(body, forbidden) {
			t.Errorf("schema verify script still hardcodes layer assertion %q; derive it from the schema manifest", forbidden)
		}
	}
	for _, required := range []string{"bridge-schema", "manifest"} {
		if !strings.Contains(body, required) {
			t.Errorf("schema verify script does not derive assertions from schema %s", required)
		}
	}
}

// TestBetaCompatVersionLedgerAcceptedWithoutRenumber is the rebase fixture for
// beta's docs_channel/trunk_queue_gate merges: a database created by beta's
// apply-time allocator may carry timestamp identities at compatibility
// versions that differ from the sorted registry projection. Reader verification
// and writer reconciliation must key on immutable migration identity, preserve
// existing version numbers, and heal missing identities without collisions.
func TestBetaCompatVersionLedgerAcceptedWithoutRenumber(t *testing.T) {
	ctx := context.Background()
	byID := registryByID(migrations)
	historical := []string{
		"20261221214736_pipeline_tables",
		"20261222071242_branch_events_sla",
		"20261222072121_train_changes",
		"20261222000000_trunk_queue_gate",
		"20261222065500_docs_channel",
	}
	for _, id := range historical {
		if _, ok := byID[id]; !ok {
			t.Fatalf("merged registry missing beta timestamp migration %s", id)
		}
	}
	seed := func(t *testing.T, timestamps []string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "beta-era.db")
		db, err := sql.Open("sqlite", sqliteDSN(path, false))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(schemaMigrationsSQL); err != nil {
			t.Fatal(err)
		}
		applyOne := func(m migration, version int64, name string) {
			t.Helper()
			if _, err := db.Exec(m.SQL); err != nil {
				t.Fatalf("apply %s: %v", m.Identity(), err)
			}
			if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
				VALUES(?,?,?,1,'beta-era-fixture')`, version, name, migrationChecksum(m)); err != nil {
				t.Fatalf("ledger %s: %v", m.Identity(), err)
			}
		}
		for _, m := range orderedMigrations(migrations) {
			if m.ID == "" {
				applyOne(m, int64(m.Version), m.Name)
			}
		}
		for i, id := range timestamps {
			applyOne(byID[id], int64(14+i), id)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	checkPreserved := func(t *testing.T, st *Store, want map[string]int64) {
		t.Helper()
		applied, err := st.AppliedMigrations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		seenVersion := map[int64]string{}
		for _, row := range applied {
			got[row.ID] = row.Version
			if prev, dup := seenVersion[row.Version]; dup {
				t.Fatalf("duplicate compatibility version %d for %s and %s", row.Version, prev, row.ID)
			}
			seenVersion[row.Version] = row.ID
		}
		for id, version := range want {
			if got[id] != version {
				t.Fatalf("ledger %s version=%d want preserved %d (all=%v)", id, got[id], version, got)
			}
		}
		if len(got) != len(migrations) {
			t.Fatalf("applied identities=%d want %d", len(got), len(migrations))
		}
		h := st.Health(ctx)
		if h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
			t.Fatalf("health=%+v current=%d", h, CurrentSchemaVersion)
		}
	}

	t.Run("full_beta_era_ledger", func(t *testing.T) {
		path := seed(t, historical)
		ro, err := Open(ctx, Options{Path: path, NoRegister: true, ReadOnly: true})
		if err != nil {
			t.Fatalf("read-only open beta-era ledger: %v", err)
		}
		defer ro.Close()
		want := map[string]int64{}
		for i, id := range historical {
			want[id] = int64(14 + i)
		}
		checkPreserved(t, ro, want)

		rw, err := Open(ctx, Options{Path: path, NoRegister: true})
		if err != nil {
			t.Fatalf("write open beta-era ledger: %v", err)
		}
		defer rw.Close()
		checkPreserved(t, rw, want)
	})

	t.Run("partial_beta_heals_without_collision", func(t *testing.T) {
		path := seed(t, historical[:3])
		rw, err := Open(ctx, Options{Path: path, NoRegister: true})
		if err != nil {
			t.Fatalf("heal beta-era partial ledger: %v", err)
		}
		defer rw.Close()
		checkPreserved(t, rw, map[string]int64{
			historical[0]: 14,
			historical[1]: 15,
			historical[2]: 16,
		})
		applied, err := rw.AppliedMigrations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, row := range applied {
			got[row.ID] = row.Version
		}
		for _, id := range []string{
			"20261222000000_trunk_queue_gate",
			"20261222065500_docs_channel",
		} {
			if got[id] <= 16 {
				t.Fatalf("healed %s version=%d must be newly allocated above existing 16", id, got[id])
			}
		}
	})
}
