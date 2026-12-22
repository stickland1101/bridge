package bridgedb

import (
	"context"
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
