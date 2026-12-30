package bridgedb

// Snapshot import/read adapters for the dash data sources (components,
// leases, sessions, events, lane_queue). They use the existing v1/v4 schema:
// legacy JSON/SQLite remains authoritative and an importer publishes complete
// current-state snapshots plus a source_observations watermark so dash can
// distinguish an observed empty set from never-observed data.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	SourceDashComponents = "components"
	SourceDashLeases     = "leases"
	SourceDashSessions   = "sessions"
	SourceDashEvents     = "events"
)

// SourceObservation is one committed snapshot watermark.
type SourceObservation struct {
	Source       string `json:"source"`
	Revision     int64  `json:"revision"`
	ObservedAtMS int64  `json:"observed_at_ms"`
	RowCount     int    `json:"row_count"`
	Fingerprint  string `json:"fingerprint"`
}

// DashComponent is the safe, display-only subset of a router backend. Tokens
// and free-form environment values never enter the unified DB.
type DashComponent struct {
	BackendID      string `json:"backend_id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	URL            string `json:"url"`
	Priority       int    `json:"priority"`
	SessionEnabled bool   `json:"session_enabled"`
	ExecEnabled    bool   `json:"exec_enabled"`
	MaxSessions    int    `json:"max_sessions"`
	State          string `json:"state"`
	ConfigRevision string `json:"config_revision,omitempty"`
	UpdatedAt      int64  `json:"updated_at"`
	MetadataJSON   string `json:"metadata_json,omitempty"`
}

// DashLease is a prompt/token-free lease snapshot row. ResumeToken and
// SessionID are deliberately not fields here.
type DashLease struct {
	LeaseID      string `json:"lease_id"`
	RequestID    string `json:"request_id,omitempty"`
	Kind         string `json:"kind"`
	Source       string `json:"source"`
	BackendID    string `json:"backend_id,omitempty"`
	Backend      string `json:"backend,omitempty"`
	Account      string `json:"account,omitempty"`
	InstanceID   string `json:"instance_id,omitempty"`
	Provider     string `json:"provider,omitempty"`
	Role         string `json:"role,omitempty"`
	State        string `json:"state"`
	Generation   int64  `json:"generation,omitempty"`
	RequestedAt  int64  `json:"requested_at,omitempty"`
	StartingAt   int64  `json:"starting_at,omitempty"`
	ActiveAt     int64  `json:"active_at,omitempty"`
	DrainingAt   int64  `json:"draining_at,omitempty"`
	LostAt       int64  `json:"lost_at,omitempty"`
	StoppedAt    int64  `json:"stopped_at,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	HeartbeatAt  int64  `json:"heartbeat_at,omitempty"`
	UpdatedAt    int64  `json:"updated_at"`
	RelayGroup   string `json:"relay_group,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	Reason       string `json:"reason,omitempty"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// DashSession is a lifecycle session summary row (no resume tokens or argv).
type DashSession struct {
	SessionID    string `json:"session_id"`
	LaneID       string `json:"lane_id,omitempty"`
	InstanceID   string `json:"instance_id,omitempty"`
	ExternalID   string `json:"external_id,omitempty"`
	Trace        string `json:"trace,omitempty"`
	Agent        string `json:"agent,omitempty"`
	Backend      string `json:"backend,omitempty"`
	Mode         string `json:"mode,omitempty"`
	State        string `json:"state,omitempty"`
	PID          int    `json:"pid,omitempty"`
	StartedAt    int64  `json:"started_at,omitempty"`
	HeartbeatAt  int64  `json:"heartbeat_at,omitempty"`
	EndedAt      int64  `json:"ended_at,omitempty"`
	ExitCode     int    `json:"exit_code,omitempty"`
	Reason       string `json:"reason,omitempty"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// MaxDashSnapshotBytes bounds one state-owner collect-dash request.
const MaxDashSnapshotBytes = 16 << 20

// DashSnapshot is one complete collection pass submitted to the state owner.
// Present flags distinguish an observed empty domain from an unobserved file.
type DashSnapshot struct {
	ObservedAtMS      int64           `json:"observed_at_ms"`
	ComponentsPresent bool            `json:"components_present"`
	Components        []DashComponent `json:"components,omitempty"`
	LeasesPresent     bool            `json:"leases_present"`
	Leases            []DashLease     `json:"leases,omitempty"`
	SessionsPresent   bool            `json:"sessions_present"`
	Sessions          []DashSession   `json:"sessions,omitempty"`
	EventsPresent     bool            `json:"events_present"`
	Events            []EventInput    `json:"events,omitempty"`
	// Supply is the optional supply-watermark sample for this round. It is
	// written after the dash domains; a watermark error never rolls back the
	// domain snapshot.
	Supply *SupplyWatermarkInput `json:"supply,omitempty"`
	// TelemetryPresent/Telemetry publish scheduler phase-0 lifecycle and
	// replenish observations in the same typed snapshot transaction.
	TelemetryPresent bool                 `json:"telemetry_present"`
	Telemetry        *SchedTelemetryInput `json:"telemetry,omitempty"`
}

// DashSyncResult returns the committed observation watermark for each present
// domain. Absent domains have nil observations.
type DashSyncResult struct {
	Target       string              `json:"target"`
	ObservedAtMS int64               `json:"observed_at_ms"`
	Components   *SourceObservation  `json:"components,omitempty"`
	Leases       *SourceObservation  `json:"leases,omitempty"`
	Sessions     *SourceObservation  `json:"sessions,omitempty"`
	Events       *SourceObservation  `json:"events,omitempty"`
	Telemetry    *SchedTelemetrySync `json:"telemetry,omitempty"`
	// SupplyAlerts are open/close edges produced this round; SupplyError is
	// non-fatal and reported alongside a committed domain snapshot.
	SupplyAlerts []SupplyAlertTransition `json:"supply_alerts,omitempty"`
	SupplyError  string                  `json:"supply_error,omitempty"`
}

const dashImportMarker = `"_bridge_dash":true`

// markDashImportMetadata adds a marker used only to prune rows owned by the
// dash snapshot importer; it never overwrites caller-provided fields.
func markDashImportMetadata(raw string, max int) (string, error) {
	m := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("%w: metadata_json must be an object", ErrInvalid)
		}
	}
	m["_bridge_dash"] = true
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("%w: metadata_json", ErrInvalid)
	}
	if len(b) > max {
		return "", fmt.Errorf("%w: metadata_json exceeds %d bytes", ErrInvalid, max)
	}
	return string(b), nil
}

func canonicalFingerprint(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Store) setSourceObservationTx(ctx context.Context, tx *sql.Tx, source string, observedAt int64, rowCount int, fingerprint string) (SourceObservation, error) {
	if observedAt <= 0 {
		observedAt = s.nowMS()
	}
	out := SourceObservation{Source: source, ObservedAtMS: observedAt, RowCount: rowCount, Fingerprint: fingerprint}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO source_observations(source,revision,observed_at_ms,row_count,fingerprint)
		VALUES(?,1,?,?,?)
		ON CONFLICT(source) DO UPDATE SET revision=source_observations.revision+1,
			observed_at_ms=excluded.observed_at_ms, row_count=excluded.row_count,
			fingerprint=excluded.fingerprint
		RETURNING revision`, source, observedAt, rowCount, fingerprint).Scan(&out.Revision); err != nil {
		return SourceObservation{}, fmt.Errorf("bridgedb: record %s observation: %w", source, err)
	}
	return out, nil
}

// ReadSourceObservation returns a domain watermark. ErrNotFound means the
// domain was never observed; that is distinct from an observed empty set.
func (s *Store) ReadSourceObservation(ctx context.Context, source string) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, ErrSchemaTooNew
	}
	var o SourceObservation
	err := s.db.QueryRowContext(ctx, `SELECT source,revision,observed_at_ms,row_count,fingerprint
		FROM source_observations WHERE source=?`, source).Scan(
		&o.Source, &o.Revision, &o.ObservedAtMS, &o.RowCount, &o.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return SourceObservation{}, ErrNotFound
	}
	if err != nil {
		return SourceObservation{}, fmt.Errorf("bridgedb: read %s observation: %w", source, err)
	}
	return o, nil
}

// pruneImportedTx deletes rows previously written by the dash importer when
// they are absent from the new complete snapshot. Rows from native writers
// have no marker and are never touched.
func pruneImportedTx(ctx context.Context, tx *sql.Tx, table, idCol string, keep map[string]bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+idCol+`,metadata_json FROM `+table+` WHERE instr(metadata_json, ?) > 0`,
		dashImportMarker)
	if err != nil {
		return err
	}
	var drop []string
	for rows.Next() {
		var id, meta string
		if err := rows.Scan(&id, &meta); err != nil {
			rows.Close()
			return err
		}
		if !keep[id] {
			drop = append(drop, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+idCol+`=?`, id); err != nil {
			return err
		}
	}
	return nil
}

type dashComponentBatch struct {
	items []DashComponent
	keep  map[string]bool
	fp    string
}

func (s *Store) prepareDashComponents(rows []DashComponent) (dashComponentBatch, error) {
	items := make([]DashComponent, 0, len(rows))
	keep := make(map[string]bool, len(rows))
	seenName := make(map[string]bool, len(rows))
	for _, r := range rows {
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" || len(r.Name) > 256 {
			return dashComponentBatch{}, fmt.Errorf("%w: component name must be 1..256 bytes", ErrInvalid)
		}
		if seenName[r.Name] {
			return dashComponentBatch{}, fmt.Errorf("%w: duplicate component %q", ErrInvalid, r.Name)
		}
		seenName[r.Name] = true
		if r.BackendID == "" {
			r.BackendID = StableID("backend", r.Name)
		}
		if keep[r.BackendID] {
			return dashComponentBatch{}, fmt.Errorf("%w: duplicate backend_id %q", ErrInvalid, r.BackendID)
		}
		keep[r.BackendID] = true
		if r.Kind == "" {
			r.Kind = "unknown"
		}
		switch r.Kind {
		case "resident", "leased", "local", "remote", "unknown":
		default:
			r.Kind = "unknown"
		}
		if r.State == "" {
			r.State = "active"
		}
		switch r.State {
		case "active", "draining", "disabled":
		default:
			return dashComponentBatch{}, fmt.Errorf("%w: component state %q", ErrInvalid, r.State)
		}
		if len(r.URL) > 2048 {
			return dashComponentBatch{}, fmt.Errorf("%w: component url too long", ErrInvalid)
		}
		meta, err := markDashImportMetadata(r.MetadataJSON, 4096)
		if err != nil {
			return dashComponentBatch{}, err
		}
		r.MetadataJSON = meta
		if r.UpdatedAt <= 0 {
			r.UpdatedAt = s.nowMS()
		}
		items = append(items, r)
	}
	slices.SortFunc(items, func(a, b DashComponent) int { return strings.Compare(a.BackendID, b.BackendID) })
	fp, err := canonicalFingerprint(items)
	if err != nil {
		return dashComponentBatch{}, err
	}
	return dashComponentBatch{items: items, keep: keep, fp: fp}, nil
}

func (s *Store) writeDashComponentsTx(ctx context.Context, tx *sql.Tx, b dashComponentBatch, observedAtMS int64) (SourceObservation, error) {
	// The dash importer is the only writer of backends, so a non-empty
	// complete snapshot also prunes pre-marker legacy rows (e.g. removed
	// kaggle cards) that pruneImportedTx would keep forever.
	if len(b.items) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT backend_id FROM backends`)
		if err != nil {
			return SourceObservation{}, err
		}
		var drop []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return SourceObservation{}, err
			}
			if !b.keep[id] {
				drop = append(drop, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return SourceObservation{}, err
		}
		rows.Close()
		for _, id := range drop {
			if _, err := tx.ExecContext(ctx, `DELETE FROM backends WHERE backend_id=?`, id); err != nil {
				return SourceObservation{}, err
			}
		}
	} else if err := pruneImportedTx(ctx, tx, "backends", "backend_id", b.keep); err != nil {
		return SourceObservation{}, err
	}
	for _, r := range b.items {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO backends(backend_id,name,kind,url,priority,session_enabled,exec_enabled,
				max_sessions,state,config_revision,updated_at,metadata_json)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(backend_id) DO UPDATE SET name=excluded.name, kind=excluded.kind,
				url=excluded.url, priority=excluded.priority, session_enabled=excluded.session_enabled,
				exec_enabled=excluded.exec_enabled, max_sessions=excluded.max_sessions,
				state=excluded.state, config_revision=excluded.config_revision,
				updated_at=excluded.updated_at, metadata_json=excluded.metadata_json`,
			r.BackendID, r.Name, r.Kind, r.URL, r.Priority, boolInt(r.SessionEnabled),
			boolInt(r.ExecEnabled), r.MaxSessions, r.State, r.ConfigRevision, r.UpdatedAt, r.MetadataJSON); err != nil {
			return SourceObservation{}, fmt.Errorf("bridgedb: upsert component %q: %w", r.Name, err)
		}
	}
	return s.setSourceObservationTx(ctx, tx, SourceDashComponents, observedAtMS, len(b.items), b.fp)
}

// SyncDashComponents replaces the importer's component snapshot atomically.
func (s *Store) SyncDashComponents(ctx context.Context, rows []DashComponent, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	b, err := s.prepareDashComponents(rows)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.writeDashComponentsTx(ctx, tx, b, observedAtMS)
		return err
	})
	return obs, err
}

// ListDashComponents reads current components plus the observation watermark.
func (s *Store) ListDashComponents(ctx context.Context) ([]DashComponent, SourceObservation, error) {
	obs, err := s.ReadSourceObservation(ctx, SourceDashComponents)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, SourceObservation{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT backend_id,name,kind,url,priority,session_enabled,
		exec_enabled,max_sessions,state,config_revision,updated_at,metadata_json
		FROM backends ORDER BY priority DESC, name ASC`)
	if err != nil {
		return nil, SourceObservation{}, fmt.Errorf("bridgedb: list components: %w", err)
	}
	defer rows.Close()
	out := make([]DashComponent, 0)
	for rows.Next() {
		var r DashComponent
		var se, ee int
		if err := rows.Scan(&r.BackendID, &r.Name, &r.Kind, &r.URL, &r.Priority, &se, &ee,
			&r.MaxSessions, &r.State, &r.ConfigRevision, &r.UpdatedAt, &r.MetadataJSON); err != nil {
			return nil, SourceObservation{}, err
		}
		r.SessionEnabled, r.ExecEnabled = se != 0, ee != 0
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, SourceObservation{}, err
	}
	return out, obs, nil
}

type dashLeaseBatch struct {
	items []DashLease
	keep  map[string]bool
	fp    string
}

func (s *Store) prepareDashLeases(rows []DashLease) (dashLeaseBatch, error) {
	items := make([]DashLease, 0, len(rows))
	keep := make(map[string]bool, len(rows))
	for _, r := range rows {
		r.LeaseID = strings.TrimSpace(r.LeaseID)
		if r.LeaseID == "" || len(r.LeaseID) > 256 {
			return dashLeaseBatch{}, fmt.Errorf("%w: lease_id must be 1..256 bytes", ErrInvalid)
		}
		if keep[r.LeaseID] {
			return dashLeaseBatch{}, fmt.Errorf("%w: duplicate lease_id %q", ErrInvalid, r.LeaseID)
		}
		keep[r.LeaseID] = true
		switch r.Kind {
		case "colab", "kaggle", "modelscope", "leased", "resident":
		default:
			return dashLeaseBatch{}, fmt.Errorf("%w: lease kind %q", ErrInvalid, r.Kind)
		}
		switch r.Source {
		case "bridge", "colab-lab", "kaggle", "modelscope", "external":
		default:
			return dashLeaseBatch{}, fmt.Errorf("%w: lease source %q", ErrInvalid, r.Source)
		}
		if r.Role == "" {
			r.Role = "active"
		}
		switch r.Role {
		case "active", "warm", "pool":
		default:
			r.Role = "active"
		}
		if r.State == "" {
			r.State = "active"
		}
		switch r.State {
		case "requested", "starting", "active", "draining", "lost", "stopped":
		default:
			return dashLeaseBatch{}, fmt.Errorf("%w: lease state %q", ErrInvalid, r.State)
		}
		if len(r.Endpoint) > 2048 {
			return dashLeaseBatch{}, fmt.Errorf("%w: lease endpoint too long", ErrInvalid)
		}
		if len(r.Reason) > 1024 {
			r.Reason = r.Reason[:1024]
		}
		meta, err := markDashImportMetadata(r.MetadataJSON, 8192)
		if err != nil {
			return dashLeaseBatch{}, err
		}
		r.MetadataJSON = meta
		if r.UpdatedAt <= 0 {
			r.UpdatedAt = s.nowMS()
		}
		if r.RequestedAt <= 0 {
			r.RequestedAt = r.UpdatedAt
		}
		items = append(items, r)
	}
	slices.SortFunc(items, func(a, b DashLease) int { return strings.Compare(a.LeaseID, b.LeaseID) })
	fp, err := canonicalFingerprint(items)
	if err != nil {
		return dashLeaseBatch{}, err
	}
	return dashLeaseBatch{items: items, keep: keep, fp: fp}, nil
}

func (s *Store) writeDashLeasesTx(ctx context.Context, tx *sql.Tx, b dashLeaseBatch, observedAtMS int64) (SourceObservation, error) {
	if err := pruneImportedTx(ctx, tx, "leases", "lease_id", b.keep); err != nil {
		return SourceObservation{}, err
	}
	for _, r := range b.items {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO leases(lease_id,request_id,kind,source,backend_id,backend,account,
				instance_id,provider,role,state,generation,requested_at,starting_at,active_at,
				draining_at,lost_at,stopped_at,expires_at,heartbeat_at,updated_at,
				relay_group,endpoint,reason,metadata_json)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(lease_id) DO UPDATE SET request_id=excluded.request_id,kind=excluded.kind,
				source=excluded.source,backend_id=excluded.backend_id,backend=excluded.backend,
				account=excluded.account,instance_id=excluded.instance_id,provider=excluded.provider,
				role=excluded.role,state=excluded.state,generation=excluded.generation,
				requested_at=excluded.requested_at,starting_at=excluded.starting_at,
				active_at=excluded.active_at,draining_at=excluded.draining_at,lost_at=excluded.lost_at,
				stopped_at=excluded.stopped_at,expires_at=excluded.expires_at,
				heartbeat_at=excluded.heartbeat_at,updated_at=excluded.updated_at,
				relay_group=excluded.relay_group,endpoint=excluded.endpoint,
				reason=excluded.reason,metadata_json=excluded.metadata_json`,
			r.LeaseID, r.RequestID, r.Kind, r.Source, r.BackendID, r.Backend, r.Account,
			r.InstanceID, r.Provider, r.Role, r.State, r.Generation, r.RequestedAt,
			r.StartingAt, r.ActiveAt, r.DrainingAt, r.LostAt, r.StoppedAt, r.ExpiresAt,
			r.HeartbeatAt, r.UpdatedAt, r.RelayGroup, r.Endpoint, r.Reason, r.MetadataJSON); err != nil {
			return SourceObservation{}, fmt.Errorf("bridgedb: upsert lease %q: %w", r.LeaseID, err)
		}
	}
	return s.setSourceObservationTx(ctx, tx, SourceDashLeases, observedAtMS, len(b.items), b.fp)
}

// SyncDashLeases replaces the importer's lease snapshot atomically.
func (s *Store) SyncDashLeases(ctx context.Context, rows []DashLease, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	b, err := s.prepareDashLeases(rows)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.writeDashLeasesTx(ctx, tx, b, observedAtMS)
		return err
	})
	return obs, err
}

// ListDashLeases reads current lease rows plus the observation watermark.
func (s *Store) ListDashLeases(ctx context.Context) ([]DashLease, SourceObservation, error) {
	obs, err := s.ReadSourceObservation(ctx, SourceDashLeases)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, SourceObservation{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT lease_id,request_id,kind,source,backend_id,backend,
		account,instance_id,provider,role,state,generation,requested_at,starting_at,active_at,
		draining_at,lost_at,stopped_at,expires_at,heartbeat_at,updated_at,relay_group,
		endpoint,reason,metadata_json FROM leases ORDER BY updated_at DESC, lease_id ASC`)
	if err != nil {
		return nil, SourceObservation{}, fmt.Errorf("bridgedb: list leases: %w", err)
	}
	defer rows.Close()
	out := make([]DashLease, 0)
	for rows.Next() {
		var r DashLease
		if err := rows.Scan(&r.LeaseID, &r.RequestID, &r.Kind, &r.Source, &r.BackendID,
			&r.Backend, &r.Account, &r.InstanceID, &r.Provider, &r.Role, &r.State,
			&r.Generation, &r.RequestedAt, &r.StartingAt, &r.ActiveAt, &r.DrainingAt,
			&r.LostAt, &r.StoppedAt, &r.ExpiresAt, &r.HeartbeatAt, &r.UpdatedAt,
			&r.RelayGroup, &r.Endpoint, &r.Reason, &r.MetadataJSON); err != nil {
			return nil, SourceObservation{}, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, SourceObservation{}, err
	}
	return out, obs, nil
}

type dashSessionBatch struct {
	items []DashSession
	keep  map[string]bool
	fp    string
}

func (s *Store) prepareDashSessions(rows []DashSession, observedAtMS int64) (dashSessionBatch, error) {
	items := make([]DashSession, 0, len(rows))
	keep := make(map[string]bool, len(rows))
	for _, r := range rows {
		r.SessionID = strings.TrimSpace(r.SessionID)
		if r.SessionID == "" || len(r.SessionID) > 256 {
			return dashSessionBatch{}, fmt.Errorf("%w: session_id must be 1..256 bytes", ErrInvalid)
		}
		if keep[r.SessionID] {
			return dashSessionBatch{}, fmt.Errorf("%w: duplicate session_id %q", ErrInvalid, r.SessionID)
		}
		keep[r.SessionID] = true
		if r.State == "" {
			r.State = "unknown"
		}
		switch r.State {
		case "starting", "active", "draining", "ended", "lost", "unknown":
		default:
			r.State = "unknown"
		}
		meta, err := markDashImportMetadata(r.MetadataJSON, 8192)
		if err != nil {
			return dashSessionBatch{}, err
		}
		r.MetadataJSON = meta
		if r.StartedAt <= 0 {
			r.StartedAt = observedAtMS
			if r.StartedAt <= 0 {
				r.StartedAt = s.nowMS()
			}
		}
		if r.HeartbeatAt <= 0 {
			r.HeartbeatAt = r.StartedAt
		}
		if len(r.Reason) > 1024 {
			r.Reason = r.Reason[:1024]
		}
		items = append(items, r)
	}
	slices.SortFunc(items, func(a, b DashSession) int { return strings.Compare(a.SessionID, b.SessionID) })
	fp, err := canonicalFingerprint(items)
	if err != nil {
		return dashSessionBatch{}, err
	}
	return dashSessionBatch{items: items, keep: keep, fp: fp}, nil
}

func (s *Store) writeDashSessionsTx(ctx context.Context, tx *sql.Tx, b dashSessionBatch, observedAtMS int64) (SourceObservation, error) {
	if err := pruneImportedTx(ctx, tx, "sessions", "session_id", b.keep); err != nil {
		return SourceObservation{}, err
	}
	for _, r := range b.items {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sessions(session_id,lane_id,instance_id,external_id,trace,agent,backend,
				mode,state,pid,started_at,heartbeat_at,ended_at,exit_code,reason,metadata_json)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(session_id) DO UPDATE SET
				lane_id=CASE WHEN excluded.lane_id<>'' THEN excluded.lane_id ELSE sessions.lane_id END,
				external_id=CASE WHEN excluded.external_id<>'' THEN excluded.external_id ELSE sessions.external_id END,
				instance_id=excluded.instance_id,
				trace=excluded.trace,agent=excluded.agent,backend=excluded.backend,
				mode=excluded.mode,state=excluded.state,pid=excluded.pid,
				started_at=excluded.started_at,heartbeat_at=excluded.heartbeat_at,
				ended_at=excluded.ended_at,exit_code=excluded.exit_code,
				reason=excluded.reason,metadata_json=excluded.metadata_json`,
			r.SessionID, r.LaneID, r.InstanceID, r.ExternalID, r.Trace, r.Agent,
			r.Backend, r.Mode, r.State, r.PID, r.StartedAt, r.HeartbeatAt,
			r.EndedAt, r.ExitCode, r.Reason, r.MetadataJSON); err != nil {
			return SourceObservation{}, fmt.Errorf("bridgedb: upsert session %q: %w", r.SessionID, err)
		}
	}
	return s.setSourceObservationTx(ctx, tx, SourceDashSessions, observedAtMS, len(b.items), b.fp)
}

// SyncDashSessions replaces the importer's session summary snapshot.
func (s *Store) SyncDashSessions(ctx context.Context, rows []DashSession, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	b, err := s.prepareDashSessions(rows, observedAtMS)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.writeDashSessionsTx(ctx, tx, b, observedAtMS)
		return err
	})
	return obs, err
}

// ListDashSessions reads current session rows plus the observation watermark.
func (s *Store) ListDashSessions(ctx context.Context) ([]DashSession, SourceObservation, error) {
	obs, err := s.ReadSourceObservation(ctx, SourceDashSessions)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, SourceObservation{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT session_id,lane_id,instance_id,external_id,trace,
		agent,backend,mode,state,pid,started_at,heartbeat_at,ended_at,exit_code,reason,metadata_json
		FROM sessions ORDER BY started_at DESC, session_id ASC`)
	if err != nil {
		return nil, SourceObservation{}, fmt.Errorf("bridgedb: list sessions: %w", err)
	}
	defer rows.Close()
	out := make([]DashSession, 0)
	for rows.Next() {
		var r DashSession
		if err := rows.Scan(&r.SessionID, &r.LaneID, &r.InstanceID, &r.ExternalID,
			&r.Trace, &r.Agent, &r.Backend, &r.Mode, &r.State, &r.PID,
			&r.StartedAt, &r.HeartbeatAt, &r.EndedAt, &r.ExitCode,
			&r.Reason, &r.MetadataJSON); err != nil {
			return nil, SourceObservation{}, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, SourceObservation{}, err
	}
	return out, obs, nil
}

type dashEventBatch struct {
	items []EventInput
	fp    string
}

func (s *Store) prepareDashEvents(rows []EventInput) (dashEventBatch, error) {
	items := make([]EventInput, 0, len(rows))
	dedupeSeen := make(map[string]bool, len(rows))
	keys := make([]string, 0, len(rows))
	for _, in := range rows {
		if in.Source == "" {
			in.Source = s.opts.Source
		}
		if !validSources[in.Source] {
			return dashEventBatch{}, fmt.Errorf("%w: source %q", ErrInvalid, in.Source)
		}
		if in.Level == "" {
			in.Level = "info"
		}
		if !validLevels[in.Level] {
			return dashEventBatch{}, fmt.Errorf("%w: level %q", ErrInvalid, in.Level)
		}
		in.Kind = strings.TrimSpace(in.Kind)
		if in.Kind == "" {
			return dashEventBatch{}, fmt.Errorf("%w: event kind required", ErrInvalid)
		}
		payload, err := normalizeJSON(in.PayloadJSON, maxEventPayloadBytes)
		if err != nil {
			return dashEventBatch{}, err
		}
		in.PayloadJSON = payload
		if len(in.Message) > 4096 {
			in.Message = in.Message[:4096]
		}
		if in.DedupeKey == "" {
			// Every snapshot event must be idempotent across repeated imports.
			h, _ := canonicalFingerprint([]any{in.OccurredAt, in.Kind, in.SessionID, in.Trace, in.PayloadJSON})
			in.DedupeKey = "dash:" + h
		}
		if dedupeSeen[in.DedupeKey] {
			continue
		}
		dedupeSeen[in.DedupeKey] = true
		items = append(items, in)
		keys = append(keys, in.DedupeKey)
	}
	slices.Sort(keys)
	fp, err := canonicalFingerprint(keys)
	if err != nil {
		return dashEventBatch{}, err
	}
	return dashEventBatch{items: items, fp: fp}, nil
}

func (s *Store) writeDashEventsTx(ctx context.Context, tx *sql.Tx, b dashEventBatch, observedAtMS int64) (SourceObservation, error) {
	now := s.nowMS()
	for _, in := range b.items {
		occurred := in.OccurredAt
		if occurred == 0 {
			occurred = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO events(event_id,occurred_at,received_at,source,instance_id,level,kind,
				trace,session_id,lane_id,lease_id,backend,message,payload_json,dedupe_key)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(dedupe_key) DO NOTHING`,
			newUUID(), occurred, now, in.Source, in.InstanceID, in.Level, in.Kind,
			in.Trace, in.SessionID, in.LaneID, in.LeaseID, in.Backend, in.Message,
			in.PayloadJSON, in.DedupeKey); err != nil {
			return SourceObservation{}, fmt.Errorf("bridgedb: import event %q: %w", in.DedupeKey, err)
		}
	}
	return s.setSourceObservationTx(ctx, tx, SourceDashEvents, observedAtMS, len(b.items), b.fp)
}

// SyncDashEvents appends idempotent event rows and records an events coverage
// watermark. Events are append-only: a snapshot does not rewrite history.
func (s *Store) SyncDashEvents(ctx context.Context, rows []EventInput, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	b, err := s.prepareDashEvents(rows)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.writeDashEventsTx(ctx, tx, b, observedAtMS)
		return err
	})
	return obs, err
}

// SyncDashSnapshot validates all present domains before writing them in one
// transaction. The state owner calls this so collect-dash never opens SQLite.
func (s *Store) SyncDashSnapshot(ctx context.Context, snap DashSnapshot) (DashSyncResult, error) {
	if s.degraded != "" {
		return DashSyncResult{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	observedAtMS := snap.ObservedAtMS
	if observedAtMS <= 0 {
		observedAtMS = s.nowMS()
	}
	var compBatch dashComponentBatch
	var leaseBatch dashLeaseBatch
	var sessBatch dashSessionBatch
	var evBatch dashEventBatch
	var telBatch schedTelemetryBatch
	var err error
	if snap.ComponentsPresent {
		if compBatch, err = s.prepareDashComponents(snap.Components); err != nil {
			return DashSyncResult{}, err
		}
	}
	if snap.LeasesPresent {
		if leaseBatch, err = s.prepareDashLeases(snap.Leases); err != nil {
			return DashSyncResult{}, err
		}
	}
	if snap.SessionsPresent {
		if sessBatch, err = s.prepareDashSessions(snap.Sessions, observedAtMS); err != nil {
			return DashSyncResult{}, err
		}
	}
	if snap.EventsPresent {
		if evBatch, err = s.prepareDashEvents(snap.Events); err != nil {
			return DashSyncResult{}, err
		}
	}
	if snap.TelemetryPresent {
		in := SchedTelemetryInput{}
		if snap.Telemetry != nil {
			in = *snap.Telemetry
		}
		if telBatch, err = s.prepareSchedTelemetry(in, observedAtMS); err != nil {
			return DashSyncResult{}, err
		}
	}
	res := DashSyncResult{Target: s.path, ObservedAtMS: observedAtMS}
	writeSnapshot := dashSnapshotsWriteEnabled()
	if !writeSnapshot && !snap.ComponentsPresent && !snap.LeasesPresent && !snap.SessionsPresent && !snap.EventsPresent && !snap.TelemetryPresent && snap.Supply == nil {
		return res, nil
	}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if snap.ComponentsPresent {
			obs, err := s.writeDashComponentsTx(ctx, tx, compBatch, observedAtMS)
			if err != nil {
				return err
			}
			res.Components = &obs
		}
		if snap.LeasesPresent {
			obs, err := s.writeDashLeasesTx(ctx, tx, leaseBatch, observedAtMS)
			if err != nil {
				return err
			}
			res.Leases = &obs
		}
		if snap.SessionsPresent {
			obs, err := s.writeDashSessionsTx(ctx, tx, sessBatch, observedAtMS)
			if err != nil {
				return err
			}
			res.Sessions = &obs
		}
		if snap.EventsPresent {
			obs, err := s.writeDashEventsTx(ctx, tx, evBatch, observedAtMS)
			if err != nil {
				return err
			}
			res.Events = &obs
		}
		if snap.TelemetryPresent {
			sync, err := s.writeSchedTelemetryTx(ctx, tx, telBatch, observedAtMS)
			if err != nil {
				return err
			}
			res.Telemetry = &sync
		}
		if writeSnapshot {
			if err := s.writeDashSnapshotTx(ctx, tx, snap, res, observedAtMS); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return DashSyncResult{}, err
	}
	if snap.Supply != nil {
		alerts, err := s.RecordSupplyWatermark(ctx, *snap.Supply)
		if err != nil {
			res.SupplyError = err.Error()
		} else {
			res.SupplyAlerts = alerts
		}
	}
	s.checkpointWALBestEffort(ctx)
	return res, nil
}

// checkpointWALBestEffort makes the just-synced dash round visible to
// passive immutable readers (dash DB-read shadow): immutable=1 ignores
// the WAL, so without a checkpoint freshness ages until autocheckpoint
// (~8min in prod) and cycles stale past the 300s window, breaking the
// evidence streak. Best-effort: a busy checkpoint retries next round.
func (s *Store) checkpointWALBestEffort(ctx context.Context) {
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
}

// American spelling alias used by callers that prefer the dominant package style.
func (s *Store) SynchronizeDashEvents(ctx context.Context, rows []EventInput, observedAtMS int64) (SourceObservation, error) {
	return s.SyncDashEvents(ctx, rows, observedAtMS)
}

// QueryDashEvents returns the most recent events with the given kind prefix,
// in ascending time order (the shape dash/sessionlog expects).
func (s *Store) QueryDashEvents(ctx context.Context, kindPrefix string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 5000 {
		limit = 5000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq,event_id,occurred_at,received_at,source,
		instance_id,level,kind,trace,session_id,lane_id,lease_id,backend,message,
		payload_json,COALESCE(dedupe_key,'') FROM events
		WHERE kind LIKE ? ORDER BY occurred_at DESC, seq DESC LIMIT ?`, kindPrefix+"%", limit)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: query dash events: %w", err)
	}
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// RecordDashLaneQueueObservation writes the lane_queue coverage watermark for
// the current table contents (used after explicit legacy lanequeue import).
func (s *Store) RecordDashLaneQueueObservation(ctx context.Context, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ticket_id,dispatch_id,state,epoch,updated_at
		FROM lane_queue ORDER BY ticket_id ASC`)
	if err != nil {
		return SourceObservation{}, fmt.Errorf("bridgedb: lane observation rows: %w", err)
	}
	type laneKey struct {
		TicketID   string `json:"ticket_id"`
		DispatchID string `json:"dispatch_id"`
		State      string `json:"state"`
		Epoch      int64  `json:"epoch"`
		UpdatedAt  int64  `json:"updated_at"`
	}
	keys := make([]laneKey, 0)
	for rows.Next() {
		var k laneKey
		if err := rows.Scan(&k.TicketID, &k.DispatchID, &k.State, &k.Epoch, &k.UpdatedAt); err != nil {
			rows.Close()
			return SourceObservation{}, err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SourceObservation{}, err
	}
	rows.Close()
	fp, err := canonicalFingerprint(keys)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.setSourceObservationTx(ctx, tx, "lane_queue", observedAtMS, len(keys), fp)
		return err
	})
	return obs, err
}
