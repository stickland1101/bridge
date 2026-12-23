package bridgedb

import (
	"context"
	"database/sql"
	"fmt"
)

// schemaTableRequirement pins the additive schema objects that an applied
// migration must leave behind. A ledger row alone is not evidence that the
// DDL ran: half-completed/partially restored databases can advertise v12 (or
// v13) while missing a table, column, or index.
type schemaTableRequirement struct {
	// Version identifies a frozen legacy migration. Timestamp migrations use
	// MigrationID as their identity; their compatibility version is derived
	// from the registry at verification time.
	Version     int
	MigrationID string
	Name        string
	Columns     []string
}

func (r schemaTableRequirement) identity() string {
	if r.MigrationID != "" {
		return r.MigrationID
	}
	return LegacyMigrationID(r.Version)
}

type schemaIndexRequirement struct {
	Version     int
	MigrationID string
	Name        string
}

func (r schemaIndexRequirement) identity() string {
	if r.MigrationID != "" {
		return r.MigrationID
	}
	return LegacyMigrationID(r.Version)
}

var requiredSchemaTables = []schemaTableRequirement{
	{
		Version: dynconcSchemaVersion,
		Name:    "dynconc_policy",
		Columns: []string{"id", "revision", "updated_at_ms", "policy_json"},
	},
	{
		Version: dynconcSchemaVersion,
		Name:    "dynconc_state",
		Columns: []string{"id", "target", "breaker_until_ms", "breaker_level", "last_spawn_success", "last_long_stop", "last_429", "updated_at_ms"},
	},
	{
		Version: dynconcSchemaVersion,
		Name:    "dynconc_ticks",
		Columns: []string{"tick_id", "at_ms", "mode", "old_target", "desired", "clamped", "reason_codes", "breaker_state", "breaker_until_ms", "input_summary", "policy_revision", "metrics_json", "created_at_ms"},
	},
	{
		Version: dynconcSchemaVersion,
		Name:    "dynconc_metrics",
		Columns: []string{"tick_id", "group_name", "known", "source", "observed_at_ms", "payload_json"},
	},
	{
		Version: laneEventsSchemaVersion,
		Name:    "lane_events",
		Columns: []string{"event_id", "lane_id", "kind", "from_state", "to_state", "source", "external_id", "reason", "payload_json", "created_at"},
	},
	{
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "changes",
		Columns:     []string{"change_id", "repo", "branch", "lane_id", "external_id", "head_sha", "marker", "state", "source", "created_at_ms", "updated_at_ms", "metadata_json"},
	},
	{
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "trains",
		Columns:     []string{"train_id", "change_id", "repo", "branch", "lane_id", "head_sha", "marker", "state", "phase", "source", "created_at_ms", "updated_at_ms", "deployed_at_ms", "metadata_json"},
	},
	{
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "pipeline_events",
		Columns:     []string{"event_id", "event_key", "change_id", "train_id", "lane_id", "kind", "from_state", "to_state", "source", "reason", "payload_json", "created_at_ms"},
	},
	{
		MigrationID: "20261222072121_train_changes",
		Name:        "train_changes",
		Columns:     []string{"train_id", "change_id", "repo", "branch", "lane_id", "head_sha", "marker", "state", "phase", "source", "payload_json", "created_at_ms", "updated_at_ms"},
	},
	{
		MigrationID: "20261222180129_task_tracking_state_machine",
		Name:        "tasks",
		Columns:     []string{"task_id", "trace_id", "source", "lane_id", "state", "claim_token_hash", "claim_owner", "claim_expires_at", "epoch", "sla_deadline_at", "executor_role", "executor_demoted_to", "created_at", "updated_at"},
	},
	{
		MigrationID: "20261222180129_task_tracking_state_machine",
		Name:        "task_events",
		Columns:     []string{"event_id", "task_id", "kind", "from_state", "to_state", "source", "reason", "payload_json", "created_at"},
	},
	{
		MigrationID: "20261222071242_branch_events_sla",
		Name:        "branch_events",
		Columns:     []string{"event_id", "event_key", "repo", "branch", "head_sha", "kind", "event_at_ms", "event_source", "payload_json", "recorded_at_ms"},
	},
	{
		MigrationID: "20261222071242_branch_events_sla",
		Name:        "branch_sla_metrics",
		Columns:     []string{"metric_id", "repo", "branch", "head_sha", "state", "reason_code", "anchor_kind", "anchor_at_ms", "anchor_source", "age_ms", "has_age", "event_count", "policy_json", "payload_json", "computed_at_ms"},
	},
	{
		MigrationID: "20261222000000_trunk_queue_gate",
		Name:        "gate_runs",
		Columns:     []string{"run_id", "repo", "train_id", "candidate_parent_sha", "candidate_head_sha", "tree_hash", "runner", "verdict", "affected_json", "command", "duration_ms", "output_excerpt", "created_at_ms", "updated_at_ms", "metadata_json"},
	},
	{
		MigrationID: "20261222000000_trunk_queue_gate",
		Name:        "branch_refs",
		Columns:     []string{"repo", "ref", "head_sha", "tree_sha", "tested_tree_hash", "locked_train_id", "lock_acquired_at_ms", "created_at_ms", "updated_at_ms", "metadata_json"},
	},
	{
		MigrationID: "20261222065500_docs_channel",
		Name:        "docs_numbers",
		Columns:     []string{"kind", "number", "doc_path", "reserved_at_ms"},
	},
	{
		MigrationID: "20261222065500_docs_channel",
		Name:        "docs_index_state",
		Columns:     []string{"index_path", "content_sha256", "doc_count", "generated_at_ms", "lag_ms"},
	},
	{
		MigrationID: "20261222192632_channel_probe_ticker",
		Name:        "channel_probe_ticks",
		Columns:     []string{"tick_id", "started_at_ms", "finished_at_ms", "interval_ms", "mode", "state_path", "config_hash", "results_total", "ok_count", "open_count", "half_open_count", "no_data_count", "error_count", "summary_json", "created_at_ms"},
	},
	{
		MigrationID: "20261222192632_channel_probe_ticker",
		Name:        "channel_probe_results",
		Columns:     []string{"tick_id", "channel_id", "state", "classification", "http_status", "code", "stage", "duration_ms", "requests", "skipped", "consecutive_failures", "observed_pass", "quota", "cooldown_until_ms", "event_path", "error"},
	},
	{
		MigrationID: "20261222185341_temp_key_pool",
		Name:        "temp_key_pool",
		Columns: []string{"name", "entry", "provider", "base_url", "model", "api",
			"cred_ref", "state", "probe_status", "probe_chat_http", "probe_tool_http",
			"probe_requests", "probe_at_ms", "expires_at_ms", "isolated_at_ms",
			"isolate_reason", "consecutive_failures", "quality_failures",
			"last_failure_at_ms", "retire_at_ms", "created_at_ms", "updated_at_ms"},
	},
	{
		MigrationID: "20261223170324_ibx_sched_shadow",
		Name:        "ibx_shadow_candidates",
		Columns:     []string{"candidate_id", "provider", "backend", "source", "runtime_kind", "lease_id", "cred_ref", "registered_at_ms", "exit_at_ms", "applied", "state", "conclusion", "concluded_at_ms", "reason"},
	},
	{
		MigrationID: "20261223170324_ibx_sched_shadow",
		Name:        "ibx_shadow_usage",
		Columns:     []string{"candidate_id", "observed_at_ms", "sessions", "max_sessions", "cpu_cores", "mem_total_mb", "mem_avail_mb", "load1", "lease_remaining_s", "decision", "applied"},
	},
}

var requiredSchemaIndexes = []schemaIndexRequirement{
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_ticks_at"},
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_metrics_group"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_lane"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_created"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_kind"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_lane"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_state_updated"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_repo_branch"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_change"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_state_updated"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_lane"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_change"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_train"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_lane"},
	{MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_kind_created"},
	{MigrationID: "20261222072121_train_changes", Name: "idx_train_changes_change"},
	{MigrationID: "20261222072121_train_changes", Name: "idx_train_changes_lane"},
	{MigrationID: "20261222072121_train_changes", Name: "idx_train_changes_updated"},
	{MigrationID: "20261222180129_task_tracking_state_machine", Name: "idx_tasks_active_claim"},
	{MigrationID: "20261222180129_task_tracking_state_machine", Name: "idx_tasks_sla_deadline"},
	{MigrationID: "20261222180129_task_tracking_state_machine", Name: "idx_tasks_state_updated"},
	{MigrationID: "20261222180129_task_tracking_state_machine", Name: "idx_tasks_claim_expires"},
	{MigrationID: "20261222180129_task_tracking_state_machine", Name: "idx_task_events_task"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_events_repo_branch_at"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_events_kind_at"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_events_at"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_sla_metrics_repo_branch"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_sla_metrics_state"},
	{MigrationID: "20261222071242_branch_events_sla", Name: "idx_branch_sla_metrics_computed"},
	{MigrationID: "20261222000000_trunk_queue_gate", Name: "idx_gate_runs_tree"},
	{MigrationID: "20261222000000_trunk_queue_gate", Name: "idx_gate_runs_train"},
	{MigrationID: "20261222000000_trunk_queue_gate", Name: "idx_gate_runs_verdict"},
	{MigrationID: "20261222000000_trunk_queue_gate", Name: "idx_branch_refs_lock"},
	{MigrationID: "20261222000000_trunk_queue_gate", Name: "idx_branch_refs_repo_updated"},
	{MigrationID: "20261222065500_docs_channel", Name: "idx_docs_numbers_path"},
	{MigrationID: "20261222065500_docs_channel", Name: "idx_docs_index_state_generated"},
	{MigrationID: "20261222192632_channel_probe_ticker", Name: "idx_channel_probe_ticks_finished"},
	{MigrationID: "20261222192632_channel_probe_ticker", Name: "idx_channel_probe_ticks_created"},
	{MigrationID: "20261222192632_channel_probe_ticker", Name: "idx_channel_probe_results_channel"},
	{MigrationID: "20261222185341_temp_key_pool", Name: "idx_temp_key_pool_updated"},
	{MigrationID: "20261223170324_ibx_sched_shadow", Name: "idx_ibx_shadow_candidates_state"},
	{MigrationID: "20261223170324_ibx_sched_shadow", Name: "idx_ibx_shadow_usage_candidate"},
}

type schemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// verifySchema verifies only the migration identities present in the applied
// set. The ledger is authoritative: a partial branch database that applied one
// timestamp migration at compatibility version 14 must not fail merely because
// the merged registry also knows other timestamp migrations whose versions are
// derived at a different order. Unknown newer identities are skipped here and
// reported as schema_newer by the caller, while every known applied identity
// must have its checksum and schema objects intact.
func verifySchema(ctx context.Context, q schemaQueryer) error {
	if err := validateMigrations(migrations); err != nil {
		return err
	}
	ledgerRows, err := scanMigrationLedger(q.QueryContext(ctx,
		`SELECT version,name,checksum FROM schema_migrations ORDER BY version`))
	if err != nil {
		return fmt.Errorf("bridgedb: verify schema ledger: %w", err)
	}
	registry := registryByID(migrations)
	applied := make(map[string]migrationLedgerRow, len(ledgerRows))
	appliedVersions := make(map[int64]string, len(ledgerRows))
	maxLegacyApplied := 0
	for _, row := range ledgerRows {
		id := row.Identity()
		if prev, dup := applied[id]; dup {
			return fmt.Errorf("%w: duplicate applied migration id %q (versions %d and %d)",
				ErrSchemaIncomplete, id, prev.Version, row.Version)
		}
		if prev, dup := appliedVersions[row.Version]; dup && prev != id {
			return fmt.Errorf("%w: ledger version %d is shared by %q and %q",
				ErrSchemaIncomplete, row.Version, prev, id)
		}
		appliedVersions[row.Version] = id
		m, known := registry[id]
		if !known {
			// A newer migration unknown to this binary is reported through
			// schema_newer by the caller; verification of the known applied
			// subset still proceeds fail-closed.
			continue
		}
		if row.Checksum != migrationChecksum(m) {
			return fmt.Errorf("%w: %s (%s)", ErrMigrationChanged, id, m.Name)
		}
		applied[id] = row
		if m.ID == "" && m.Version > maxLegacyApplied {
			maxLegacyApplied = m.Version
		}
	}
	// Legacy migrations are contiguous and frozen: an applied legacy high-water
	// implies every lower legacy version row is present.
	for _, m := range orderedMigrations(migrations) {
		if m.ID != "" || m.Version > maxLegacyApplied {
			continue
		}
		if _, ok := applied[m.Identity()]; !ok {
			return fmt.Errorf("%w: missing schema_migrations row %d", ErrSchemaIncomplete, m.Version)
		}
	}
	versionOf := func(id string) int {
		if row, ok := applied[id]; ok {
			return int(row.Version)
		}
		if v, ok := schemaCompatVersions(migrations)[id]; ok {
			return v
		}
		return 0
	}
	requirementApplied := func(id string) bool {
		if _, registered := registry[id]; !registered {
			return false
		}
		_, ok := applied[id]
		return ok
	}
	for _, req := range requiredSchemaTables {
		id := req.identity()
		if !requirementApplied(id) {
			continue
		}
		version := versionOf(id)
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, req.Name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify schema %s table %s: %w", id, req.Name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: version %d (%s) missing table %s", ErrSchemaIncomplete, version, id, req.Name)
		}
		rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+req.Name+`)`)
		if err != nil {
			return fmt.Errorf("bridgedb: verify schema %s columns %s: %w", id, req.Name, err)
		}
		present := map[string]bool{}
		for rows.Next() {
			var cid, notNull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				_ = rows.Close()
				return fmt.Errorf("bridgedb: verify schema %s columns %s: %w", id, req.Name, err)
			}
			present[name] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("bridgedb: verify schema %s columns %s: %w", id, req.Name, err)
		}
		_ = rows.Close()
		for _, col := range req.Columns {
			if !present[col] {
				return fmt.Errorf("%w: version %d (%s) table %s missing column %s", ErrSchemaIncomplete, version, id, req.Name, col)
			}
		}
	}
	for _, req := range requiredSchemaIndexes {
		id := req.identity()
		if !requirementApplied(id) {
			continue
		}
		version := versionOf(id)
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, req.Name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify schema %s index %s: %w", id, req.Name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: version %d (%s) missing index %s", ErrSchemaIncomplete, version, id, req.Name)
		}
	}
	return nil
}
