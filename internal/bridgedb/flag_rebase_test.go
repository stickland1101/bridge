package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// TestFeatureFlagRebaseSchemaCoexistence is the fail-first fixture for the
// trunk flag registry rebase onto beta: beta's five timestamp migrations end
// at compatibility high-water 18, so the additive feature-flag migration must
// land on 19 without dropping beta's schema objects or rows.
func TestFeatureFlagRebaseSchemaCoexistence(t *testing.T) {
	ctx := context.Background()
	if docsChannelSchemaVersion != 18 {
		t.Fatalf("docsChannelSchemaVersion=%d want 18", docsChannelSchemaVersion)
	}
	if featureFlagRegistrySchemaVersion != docsChannelSchemaVersion+1 {
		t.Fatalf("featureFlagRegistrySchemaVersion=%d want %d (next free after beta docs_channel %d)",
			featureFlagRegistrySchemaVersion, docsChannelSchemaVersion+1, docsChannelSchemaVersion)
	}
	if CurrentSchemaVersion != featureFlagRegistrySchemaVersion {
		t.Fatalf("CurrentSchemaVersion=%d featureFlagRegistrySchemaVersion=%d want equal",
			CurrentSchemaVersion, featureFlagRegistrySchemaVersion)
	}

	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	fresh, err := Open(ctx, Options{Path: freshPath, NoRegister: true})
	if err != nil {
		t.Fatalf("open fresh: %v", err)
	}
	if h := fresh.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("fresh health=%+v want current=%d", h, CurrentSchemaVersion)
	}
	var maxVersion int
	if err := fresh.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil || maxVersion != CurrentSchemaVersion {
		t.Fatalf("fresh max version=%d err=%v want %d", maxVersion, err, CurrentSchemaVersion)
	}
	for _, table := range []string{
		"flags", "flag_events", "deployments",
		"changes", "trains", "pipeline_events", "train_changes",
		"branch_events", "branch_sla_metrics", "gate_runs", "branch_refs",
		"docs_numbers", "docs_index_state",
	} {
		var n int
		if err := fresh.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("fresh table %s n=%d err=%v", table, n, err)
		}
	}
	for _, idx := range []string{
		"idx_flags_status_expiry", "idx_flags_owner",
		"idx_flag_events_key", "idx_flag_events_kind",
		"idx_deployments_repo_env", "idx_deployments_flag_version",
		"idx_train_changes_change", "idx_branch_events_repo_branch_at",
		"idx_gate_runs_tree", "idx_docs_numbers_path",
	} {
		var n int
		if err := fresh.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil || n != 1 {
			t.Fatalf("fresh index %s n=%d err=%v", idx, n, err)
		}
	}
	for _, id := range []string{
		"20261221214736_pipeline_tables",
		"20261222000000_trunk_queue_gate",
		"20261222064218_feature_flag_registry",
		"20261222065500_docs_channel",
		"20261222071242_branch_events_sla",
		"20261222072121_train_changes",
	} {
		var n int
		if err := fresh.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name=?`, id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("fresh ledger %s n=%d err=%v", id, n, err)
		}
	}
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}

	// Build a beta v18-shaped database: all beta timestamp migrations applied,
	// feature-flag migration absent. Opening it with the rebased binary must
	// add the flags tables at 19 and preserve existing beta rows.
	betaPath := filepath.Join(t.TempDir(), "beta-v18.db")
	db, err := sql.Open("sqlite", sqliteDSN(betaPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range orderedMigrations(migrations) {
		if m.ID == "20261222064218_feature_flag_registry" {
			continue
		}
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("seed beta migration %s: %v", m.Identity(), err)
		}
		version := int64(m.Version)
		if m.ID != "" {
			if err := db.QueryRow(`SELECT COALESCE(MAX(version),0)+1 FROM schema_migrations`).Scan(&version); err != nil {
				t.Fatal(err)
			}
		}
		name := m.Name
		if m.ID != "" {
			name = m.ID
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'beta-v18-fixture')`, version, name, sum); err != nil {
			t.Fatal(err)
		}
	}
	var betaMax int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&betaMax); err != nil || betaMax != 18 {
		t.Fatalf("beta v18 fixture max=%d err=%v want 18", betaMax, err)
	}
	if _, err := db.Exec(`INSERT INTO docs_numbers(kind,number,doc_path,reserved_at_ms)
		VALUES('adr',999,'docs/adr/999-rebase-fixture.md',1234)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	up, err := Open(ctx, Options{Path: betaPath, NoRegister: true})
	if err != nil {
		t.Fatalf("open beta v18 upgrade: %v", err)
	}
	defer up.Close()
	if h := up.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("upgraded health=%+v want current=%d", h, CurrentSchemaVersion)
	}
	var featureVersion int
	if err := up.db.QueryRow(`SELECT version FROM schema_migrations WHERE name='20261222064218_feature_flag_registry'`).Scan(&featureVersion); err != nil {
		t.Fatalf("feature ledger row missing after upgrade: %v", err)
	}
	if featureVersion != CurrentSchemaVersion {
		t.Fatalf("feature ledger version=%d want %d", featureVersion, CurrentSchemaVersion)
	}
	var preserved int64
	if err := up.db.QueryRow(`SELECT reserved_at_ms FROM docs_numbers WHERE kind='adr' AND number=999`).Scan(&preserved); err != nil || preserved != 1234 {
		t.Fatalf("beta docs row lost across upgrade: preserved=%d err=%v", preserved, err)
	}
	for _, table := range []string{"flags", "flag_events", "deployments"} {
		var n int
		if err := up.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("upgraded table %s n=%d err=%v", table, n, err)
		}
	}
}
