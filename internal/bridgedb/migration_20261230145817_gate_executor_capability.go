package bridgedb

// Gate reachability persistence (plan-67a69318-bridgedb-fields successor):
// tasks.parent_task_id already landed with b1_unified_fields; this adds the
// missing gate_executor_capability column so the declared capability the
// gate needs reachable survives in the DB instead of only in Task JSON.
// Expand-only and nullable: undeclared stays NULL (missing != ''), old rows
// backfill NULL, no CHECK so validation stays in gateFieldViolations.
// Rollback (writers stopped, reverse order): ALTER TABLE tasks DROP COLUMN
// gate_executor_capability; DELETE FROM schema_migrations WHERE
// name='20261230145817_gate_executor_capability'; then older migrations.
func init() {
	registerTimestampMigration(
		"20261230145817_gate_executor_capability",
		"gate_executor_capability",
		`ALTER TABLE tasks ADD COLUMN gate_executor_capability TEXT;
`,
	)
}
