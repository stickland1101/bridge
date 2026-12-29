package bridgedb

// plan-67a69318-bridgedb-fields: disposition columns gate_reachability needs.
// parent_task_id already added by b1_unified_fields migration; not repeated.
func init() {
	registerTimestampMigration(
		"20261229091943_task_bridgedb_fields",
		"task_bridgedb_fields",
		`ALTER TABLE tasks ADD COLUMN action_kind TEXT NOT NULL DEFAULT 'lane';
ALTER TABLE tasks ADD COLUMN priority TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN gate_executor_capability TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN frozen_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN gate_ttl_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN gate_evidence_source TEXT NOT NULL DEFAULT '';`,
	)
}
