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
		Version:     pipelineTablesSchemaVersion,
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "changes",
		Columns:     []string{"change_id", "repo", "branch", "lane_id", "external_id", "head_sha", "marker", "state", "source", "created_at_ms", "updated_at_ms", "metadata_json"},
	},
	{
		Version:     pipelineTablesSchemaVersion,
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "trains",
		Columns:     []string{"train_id", "change_id", "repo", "branch", "lane_id", "head_sha", "marker", "state", "phase", "source", "created_at_ms", "updated_at_ms", "deployed_at_ms", "metadata_json"},
	},
	{
		Version:     pipelineTablesSchemaVersion,
		MigrationID: "20261221214736_pipeline_tables",
		Name:        "pipeline_events",
		Columns:     []string{"event_id", "event_key", "change_id", "train_id", "lane_id", "kind", "from_state", "to_state", "source", "reason", "payload_json", "created_at_ms"},
	},
	{
		Version:     featureFlagRegistrySchemaVersion,
		MigrationID: "20261222064218_feature_flag_registry",
		Name:        "flags",
		Columns:     []string{"flag_key", "flag_type", "owner", "default_value", "status", "expires_at_ms", "cleanup_lane", "cleanup_pointer", "description", "created_at_ms", "updated_at_ms", "metadata_json"},
	},
	{
		Version:     featureFlagRegistrySchemaVersion,
		MigrationID: "20261222064218_feature_flag_registry",
		Name:        "flag_events",
		Columns:     []string{"event_id", "flag_key", "kind", "from_status", "to_status", "actor", "reason", "payload_json", "created_at_ms"},
	},
	{
		Version:     featureFlagRegistrySchemaVersion,
		MigrationID: "20261222064218_feature_flag_registry",
		Name:        "deployments",
		Columns:     []string{"deployment_id", "repo", "environment", "commit_sha", "flag_snapshot_version", "flag_snapshot_json", "deployed_at_ms", "applied_by", "metadata_json"},
	},
}

var requiredSchemaIndexes = []schemaIndexRequirement{
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_ticks_at"},
	{Version: dynconcSchemaVersion, Name: "idx_dynconc_metrics_group"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_lane"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_created"},
	{Version: laneEventsSchemaVersion, Name: "idx_lane_events_kind"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_lane"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_state_updated"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_changes_repo_branch"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_change"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_state_updated"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_trains_lane"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_change"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_train"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_lane"},
	{Version: pipelineTablesSchemaVersion, MigrationID: "20261221214736_pipeline_tables", Name: "idx_pipeline_events_kind_created"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_flags_status_expiry"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_flags_owner"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_flag_events_key"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_flag_events_kind"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_deployments_repo_env"},
	{Version: featureFlagRegistrySchemaVersion, MigrationID: "20261222064218_feature_flag_registry", Name: "idx_deployments_flag_version"},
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
		if req.MigrationID != "" && !registryHasMigrationID(migrations, req.MigrationID) {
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
		if req.MigrationID != "" && !registryHasMigrationID(migrations, req.MigrationID) {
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
	if limit > laneEventsSchemaVersion {
		for _, m := range migrations {
			if m.ID == "" {
				continue
			}
			var checksum string
			err := q.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE name=?`, m.ID).Scan(&checksum)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: missing schema_migrations row %s", ErrSchemaIncomplete, m.ID)
			}
			if err != nil {
				return fmt.Errorf("bridgedb: verify schema %s ledger: %w", m.ID, err)
			}
			if checksum != migrationChecksum(m) {
				return fmt.Errorf("%w: migration %s (%s)", ErrMigrationChanged, m.ID, m.Name)
			}
		}
	}
	return nil
}

func registryHasMigrationID(list []migration, id string) bool {
	for _, m := range list {
		if m.ID == id {
			return true
		}
	}
	return false
}
