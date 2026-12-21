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
	Version     int
	MigrationID string
	Name        string
	Columns     []string
}

type schemaIndexRequirement struct {
	Version     int
	MigrationID string
	Name        string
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
		MigrationID: laneOutcomesQualityMigrationID,
		Name:        "lane_outcomes",
		Columns:     []string{"lane_id", "outcome", "model", "branch", "remote_head", "remote_state", "mode", "evidence_json", "checked_at", "created_at", "updated_at"},
	},
	{
		MigrationID: laneOutcomesQualityMigrationID,
		Name:        "lane_quality_audits",
		Columns: []string{"lane_id", "branch", "head", "model", "task_class", "lane_state", "terminal", "outcome", "outcome_mode",
			"remote_state", "remote_head", "machine_gate", "gate_mode", "gate_expires_at", "sampling_checked", "sampling_verdict",
			"sampling_note", "rating", "fake_done", "fake_done_reason", "returned", "return_reason", "landed", "landed_evidence",
			"evidence_json", "audited_at", "created_at", "updated_at"},
	},
}

var requiredSchemaIndexes = []schemaIndexRequirement{
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_ticks_at"},
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_metrics_group"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_lane"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_created"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_kind"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_outcomes_outcome"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_outcomes_branch"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_quality_audits_terminal"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_quality_audits_model"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_quality_audits_gate"},
	{MigrationID: laneOutcomesQualityMigrationID, Name: "idx_lane_quality_audits_outcome"},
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
	appliedNames := map[string]bool{}
	timestampRows, err := q.QueryContext(ctx, `SELECT name FROM schema_migrations WHERE length(name) > 14 AND substr(name,1,14) GLOB '[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]'`)
	if err != nil {
		return fmt.Errorf("bridgedb: verify schema timestamp ledger: %w", err)
	}
	for timestampRows.Next() {
		var name string
		if err := timestampRows.Scan(&name); err != nil {
			_ = timestampRows.Close()
			return fmt.Errorf("bridgedb: verify schema timestamp ledger: %w", err)
		}
		appliedNames[name] = true
	}
	if err := timestampRows.Err(); err != nil {
		_ = timestampRows.Close()
		return fmt.Errorf("bridgedb: verify schema timestamp ledger: %w", err)
	}
	_ = timestampRows.Close()
	requirementActive := func(version int, migrationID string) bool {
		if migrationID != "" {
			return appliedNames[migrationID]
		}
		return version <= limit
	}
	for _, req := range requiredSchemaTables {
		if !requirementActive(req.Version, req.MigrationID) {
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
		if !requirementActive(req.Version, req.MigrationID) {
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
	return nil
}
