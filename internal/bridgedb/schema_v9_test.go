package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestSchemaV9MigrationAndRollbackOrder freezes the forward/rollback contract
// for supply-watermark schema v9 (with newer additive migrations applied on
// top). A v8 database keeps its existing data and gains v9 then newer tables.
// Rollback is reverse-order with writers stopped: drop the newest additive
// tables and delete their schema_migrations rows; the v9 checksum/name stays
// byte-identical throughout. Re-applying the pending migrations later is
// clean because older migration checksums never change.
func TestSchemaV9MigrationAndRollbackOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")

	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	if len(migrations) < supplyWatermarkSchemaVersion {
		t.Fatalf("migrations=%d, need v9", len(migrations))
	}
	for _, m := range migrations[:supplyWatermarkSchemaVersion-1] {
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("seed v%d (%s): %v", m.Version, m.Name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'v8-fixture')`, m.Version, m.Name, sum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO source_observations(source,revision,observed_at_ms,row_count,fingerprint)
		VALUES('components',7,1234,4,?)`, fmt.Sprintf("%064x", 1)); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("v8 fixture version=%d err=%v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("v8 -> v9 open: %v", err)
	}
	if h := store.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("current health=%+v", h)
	}
	var checksum, name string
	if err := store.db.QueryRow(`SELECT name,checksum FROM schema_migrations WHERE version=9`).Scan(&name, &checksum); err != nil {
		t.Fatal(err)
	}
	wantSum := fmt.Sprintf("%x", sha256.Sum256([]byte(schemaV9)))
	if name != "pool_supply_watermark" || checksum != wantSum {
		t.Fatalf("v9 ledger name=%q checksum=%q want %q", name, checksum, wantSum)
	}
	var preserved int64
	if err := store.db.QueryRow(`SELECT observed_at_ms FROM source_observations WHERE source='components'`).Scan(&preserved); err != nil || preserved != 1234 {
		t.Fatalf("v8 row lost across v9 migration: observed=%d err=%v", preserved, err)
	}
	if _, err := store.RecordSupplyWatermark(ctx, SupplyWatermarkInput{
		ObservedAtMS: time.UnixMilli(2000).UnixMilli(),
		Policy:       DefaultSupplyPolicy(),
	}); err != nil {
		t.Fatalf("record v9 watermark: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Supported rollback order: stop all writers, drop newer additive tables
	// first (v18 train_changes, v17 branch_events, v16 docs_channel, v15
	// trunk gate, v14 pipeline, v13 lane_events, v12 dynconc,
	// v11 heartbeat, v10 telemetry), then
	// the v9 tables, deleting their migration rows; verify the schema is exactly
	// v8, and only then run the older binary.
	db, err = sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE tasks DROP COLUMN action_kind`,
		`ALTER TABLE tasks DROP COLUMN priority`,
		`ALTER TABLE tasks DROP COLUMN frozen_reason`,
		`ALTER TABLE tasks DROP COLUMN gate_ttl_at`,
		`ALTER TABLE tasks DROP COLUMN gate_evidence_source`,
		`DELETE FROM schema_migrations WHERE name='20261231012000_task_bridgedb_fields'`,
		`ALTER TABLE tasks DROP COLUMN gate_executor_capability`,
		`DELETE FROM schema_migrations WHERE name='20261230145817_gate_executor_capability'`,
		`DROP TABLE check_results`,
		`DELETE FROM schema_migrations WHERE name='20261224191332_check_results'`,
		`DROP TABLE transition_rejections`,
		`DELETE FROM schema_migrations WHERE name='20261224120000_transition_rejections'`,
		`DROP TABLE attempts`,
		`DROP TABLE model_registry`,
		`DELETE FROM schema_migrations WHERE name='20261224105702_b1_unified_fields'`,
		// NOTE (s10-stockfix 20261227): no 20261224111405_traffic_slo
		// migration ever landed in this tree (no migration file, no
		// reader/writer, no schema_verify requirement; the only
		// traffic_slo references were these rollback lines), so there
		// are no traffic_slo_* tables to drop. Removed as falsified.
		`DROP TABLE ibx_shadow_usage`,
		`DROP TABLE ibx_shadow_candidates`,
		`DELETE FROM schema_migrations WHERE name='20261223170324_ibx_sched_shadow'`,
		`DROP TABLE task_events`,
		`DROP TABLE tasks`,
		`ALTER TABLE tasks_v13_legacy RENAME TO tasks`,
		`CREATE INDEX idx_tasks_state_updated ON tasks(state, updated_at)`,
		`CREATE INDEX idx_tasks_instance ON tasks(instance_id, state)`,
		`DELETE FROM schema_migrations WHERE name='20261222180129_task_tracking_state_machine'`,
		`DROP TABLE branch_sla_metrics`,
		`DROP TABLE branch_events`,
		`DELETE FROM schema_migrations WHERE name='20261222071242_branch_events_sla'`,
		`DROP TABLE train_changes`,
		`DELETE FROM schema_migrations WHERE name='20261222072121_train_changes'`,
		`DROP TABLE gate_runs`,
		`DROP TABLE branch_refs`,
		`DELETE FROM schema_migrations WHERE name='20261222000000_trunk_queue_gate'`,
		`DROP TABLE docs_index_state`,
		`DROP TABLE docs_numbers`,
		`DELETE FROM schema_migrations WHERE name='20261222065500_docs_channel'`,
		`DROP TABLE channel_probe_results`,
		`DROP TABLE channel_probe_ticks`,
		`DELETE FROM schema_migrations WHERE name='20261222192632_channel_probe_ticker'`,
		`DROP TABLE temp_key_pool`,
		`DELETE FROM schema_migrations WHERE name='20261222185341_temp_key_pool'`,
		`DROP TABLE pipeline_events`,
		`DROP TABLE trains`,
		`DROP TABLE changes`,
		`DELETE FROM schema_migrations WHERE name='20261221214736_pipeline_tables'`,
		`DROP TABLE lane_events`,
		`DELETE FROM schema_migrations WHERE name='20261224110400_lane_events_aggregate'`,
		`DELETE FROM schema_migrations WHERE version=13`,
		`DROP TABLE dynconc_metrics`,
		`DROP TABLE dynconc_ticks`,
		`DROP TABLE dynconc_state`,
		`DROP TABLE dynconc_policy`,
		`DELETE FROM schema_migrations WHERE version=12`,
		`DROP TABLE executor_heartbeat_state`,
		`DELETE FROM schema_migrations WHERE version=11`,
		`DROP TABLE sched_replenish_observations`,
		`DROP TABLE sched_lease_lifecycle`,
		`DELETE FROM schema_migrations WHERE version=10`,
		`DELETE FROM schema_migrations WHERE name='20261229173000_pool_watermark_accounts'`,
		`DROP TABLE supply_alerts`,
		`DROP TABLE pool_watermark`,
		`DELETE FROM schema_migrations WHERE version=9`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("rollback %q: %v", q, err)
		}
	}
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("rolled-back ledger version=%d err=%v want 8", version, err)
	}
	var remaining int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('pool_watermark','supply_alerts')`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("rolled-back v9 tables remaining=%d err=%v", remaining, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Forward migration after rollback must re-apply v9 without checksum drift
	// and preserve the v8 data.
	again, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("v8 -> v9 reapply: %v", err)
	}
	defer again.Close()
	if h := again.Health(ctx); h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("reapplied health=%+v", h)
	}
	if err := again.db.QueryRow(`SELECT observed_at_ms FROM source_observations WHERE source='components'`).Scan(&preserved); err != nil || preserved != 1234 {
		t.Fatalf("v8 row lost across rollback/reapply: observed=%d err=%v", preserved, err)
	}
	var applied int
	if err := again.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
		t.Fatalf("reapplied migrations=%d err=%v want %d", applied, err, len(migrations))
	}
}
