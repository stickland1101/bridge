package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
)

// schemaTableRequirement pins the additive schema objects that an applied
// migration must leave behind. A ledger row alone is not evidence that the
// DDL ran: half-completed/partially restored databases can advertise v12 (or
// v13) while missing a table, column, or index.
type schemaTableRequirement struct {
	Version int
	Name    string
	Columns []string
}

type schemaIndexRequirement struct {
	Version int
	Name    string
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
}

var requiredSchemaIndexes = []schemaIndexRequirement{
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_ticks_at"},
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_metrics_group"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_lane"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_created"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_kind"},
}

type schemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// verifySchema checks that every versioned schema object at or below the
// on-disk schema version (capped at this binary's version) is present. It is
// read-only and is called both inside the migration transaction and on
// read-only opens, so a ledger-only/half-completed database fails closed
// instead of reporting healthy or accepting writes.
func verifySchema(ctx context.Context, q schemaQueryer, diskVersion int) error {
	limit := diskVersion
	if limit > CurrentSchemaVersion {
		limit = CurrentSchemaVersion
	}
	for _, version := range []int{dynconcSchemaVersion, laneEventsSchemaVersion} {
		if version > limit {
			continue
		}
		var m migration
		found := false
		for _, candidate := range migrations {
			if candidate.Version == version {
				m, found = candidate, true
				break
			}
		}
		if !found {
			return fmt.Errorf("bridgedb: verify schema v%d: migration definition missing", version)
		}
		var checksum string
		err := q.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE version=?`, version).Scan(&checksum)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: missing schema_migrations row %d", ErrSchemaIncomplete, version)
		}
		if err != nil {
			return fmt.Errorf("bridgedb: verify schema v%d ledger: %w", version, err)
		}
		want := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if checksum != want {
			return fmt.Errorf("%w: version %d (%s)", ErrMigrationChanged, version, m.Name)
		}
	}
	for _, req := range requiredSchemaTables {
		if req.Version > limit {
			continue
		}
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, req.Name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify schema v%d table %s: %w", req.Version, req.Name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: version %d missing table %s", ErrSchemaIncomplete, req.Version, req.Name)
		}
		rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+req.Name+`)`)
		if err != nil {
			return fmt.Errorf("bridgedb: verify schema v%d columns %s: %w", req.Version, req.Name, err)
		}
		present := map[string]bool{}
		for rows.Next() {
			var cid, notNull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				_ = rows.Close()
				return fmt.Errorf("bridgedb: verify schema v%d columns %s: %w", req.Version, req.Name, err)
			}
			present[name] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("bridgedb: verify schema v%d columns %s: %w", req.Version, req.Name, err)
		}
		_ = rows.Close()
		for _, col := range req.Columns {
			if !present[col] {
				return fmt.Errorf("%w: version %d table %s missing column %s", ErrSchemaIncomplete, req.Version, req.Name, col)
			}
		}
	}
	for _, req := range requiredSchemaIndexes {
		if req.Version > limit {
			continue
		}
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, req.Name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify schema v%d index %s: %w", req.Version, req.Name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: version %d missing index %s", ErrSchemaIncomplete, req.Version, req.Name)
		}
	}
	return verifyTimestampSchema(ctx, q)
}

// verifyTimestampSchema verifies applied timestamped migrations known to this
// binary: the ledger checksum must match the registry, and additive objects
// owned by a known timestamp migration must still exist. Unknown timestamp ids
// are left to schema_newer classification (read-only open stays degraded).
func verifyTimestampSchema(ctx context.Context, q schemaQueryer) error {
	registry := registryByID(migrations)
	rows, err := q.QueryContext(ctx, `SELECT name, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		return fmt.Errorf("bridgedb: verify timestamp migrations: %w", err)
	}
	var mergeApplied bool
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			_ = rows.Close()
			return fmt.Errorf("bridgedb: verify timestamp migrations: %w", err)
		}
		if !IsTimestampMigrationID(name) {
			continue
		}
		m, ok := registry[name]
		if !ok {
			continue
		}
		if checksum != migrationChecksum(m) {
			_ = rows.Close()
			return fmt.Errorf("%w: %s (%s)", ErrMigrationChanged, name, m.Name)
		}
		if m.Name == "merge_queue" {
			mergeApplied = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("bridgedb: verify timestamp migrations: %w", err)
	}
	_ = rows.Close()
	if mergeApplied {
		return verifyMergeQueueObjects(ctx, q)
	}
	return nil
}

var mergeQueueSchemaTables = []schemaTableRequirement{
	{
		Name: "merge_queue",
		Columns: []string{
			"id", "repo", "branch", "head_sha", "lane_id", "priority", "smoke_ref",
			"state", "enqueued_at_ms", "updated_at_ms", "batch_id", "eject_reason",
			"eject_class", "result_json", "attempts",
		},
	},
	{
		Name: "merge_leases",
		Columns: []string{
			"repo", "owner", "acquired_at_ms", "heartbeat_at_ms", "expires_at_ms",
		},
	},
	{
		Name: "merge_lease_events",
		Columns: []string{
			"id", "repo", "at_ms", "kind", "owner", "prev_owner", "expires_at_ms",
		},
	},
	{
		Name: "merge_runs",
		Columns: []string{
			"run_id", "repo", "mode", "base_sha", "batch_json", "result_json",
			"gate_source", "started_at_ms", "finished_at_ms", "conclusion",
		},
	},
	{
		Name:    "merge_meta",
		Columns: []string{"key", "value"},
	},
}

var mergeQueueSchemaIndexes = []string{
	"idx_merge_queue_order",
	"idx_merge_lease_events_repo",
	"idx_merge_runs_repo_finished",
}

func verifyMergeQueueObjects(ctx context.Context, q schemaQueryer) error {
	for _, req := range mergeQueueSchemaTables {
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, req.Name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify merge_queue table %s: %w", req.Name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: merge_queue migration missing table %s", ErrSchemaIncomplete, req.Name)
		}
		rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+req.Name+`)`)
		if err != nil {
			return fmt.Errorf("bridgedb: verify merge_queue columns %s: %w", req.Name, err)
		}
		present := map[string]bool{}
		for rows.Next() {
			var cid, notNull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				_ = rows.Close()
				return fmt.Errorf("bridgedb: verify merge_queue columns %s: %w", req.Name, err)
			}
			present[name] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("bridgedb: verify merge_queue columns %s: %w", req.Name, err)
		}
		_ = rows.Close()
		for _, col := range req.Columns {
			if !present[col] {
				return fmt.Errorf("%w: merge_queue table %s missing column %s", ErrSchemaIncomplete, req.Name, col)
			}
		}
	}
	for _, name := range mergeQueueSchemaIndexes {
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil {
			return fmt.Errorf("bridgedb: verify merge_queue index %s: %w", name, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: merge_queue migration missing index %s", ErrSchemaIncomplete, name)
		}
	}
	return nil
}
