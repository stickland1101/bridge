package lanelledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

var (
	// ErrInvalid is returned for malformed lane identity/fields.
	ErrInvalid = errors.New("lanelledger: invalid input")
	// ErrTransition is returned when a requested state transition is illegal.
	ErrTransition = errors.New("lanelledger: invalid state transition")
	// ErrNotFound is returned when a lane is absent.
	ErrNotFound = errors.New("lanelledger: lane not found")
	// ErrNoDB is returned when a read-only open targets a missing database.
	ErrNoDB = errors.New("lanelledger: database not found")
)

// Options configures Open.
type Options struct {
	Path     string
	Role     string
	Now      func() time.Time
	ReadOnly bool
}

// Ledger is a handle to the unified DB ledger.
type Ledger struct {
	store *bridgedb.Store
	opts  Options
}

const laneCols = `lane_id,state,external_id,source,created_at,updated_at,metadata_json,
	branch,marker,repo,folder,model,task_class,ticket_id,dispatch_id,session_id,transcript_path,
	queued_at,dispatched_at,finished_at,settled_at,evaluated_at,lease_expires_at,
	heartbeat_bytes,heartbeat_mtime,heartbeat_at,heartbeat_live,last_progress_at,
	context_peak,checkpoint_count,head_commit,failure_class,last_error,evidence_json`

// Open opens (and migrates) the unified DB for ledger use. ReadOnly requires
// an existing database and does not create files or apply migrations.
func Open(ctx context.Context, opts Options) (*Ledger, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if strings.TrimSpace(opts.Path) == "" {
		opts.Path = bridgedb.DefaultPath()
	}
	if strings.TrimSpace(opts.Role) == "" {
		opts.Role = "lanelledger"
	}
	if opts.ReadOnly {
		if _, err := statFile(opts.Path); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrNoDB, opts.Path)
		}
	}
	st, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: opts.Path, Role: opts.Role, Source: bridgedb.SourceBridge,
		ReadOnly: opts.ReadOnly,
	})
	if err != nil {
		return nil, err
	}
	if st.DegradedReason() != "" {
		// Newer schema opened read-only; keep the handle for reads and let
		// writes surface the underlying degraded error.
	}
	return &Ledger{store: st, opts: opts}, nil
}

func (l *Ledger) Close() error {
	if l == nil || l.store == nil {
		return nil
	}
	return l.store.Close()
}

func (l *Ledger) Path() string { return l.store.Path() }
func (l *Ledger) nowMS() int64 { return l.opts.Now().UnixMilli() }

func (l *Ledger) validSource(s string) string {
	switch s {
	case "", bridgedb.SourceBridge, bridgedb.SourceColabLab, bridgedb.SourceKaggle, bridgedb.SourceModelScope, bridgedb.SourceExternal:
		if s == "" {
			return bridgedb.SourceBridge
		}
		return s
	}
	return bridgedb.SourceExternal
}

func validState(s string) bool {
	switch s {
	case StateQueued, StateDispatching, StateRunning, StateStalled, StateBlocked,
		StateSettled, StateMerged, StateDeployed, StateAbandoned:
		return true
	}
	return false
}

func marshalJSON(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 || string(b) == "null" {
		return fallback
	}
	return string(b)
}

func unmarshalMap(s string) map[string]any {
	if strings.TrimSpace(s) == "" || s == "{}" || s == "null" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func mergeStrings(dst *string, vals ...string) {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v != "" {
			*dst = v
			return
		}
	}
}

func mergeMap(dst map[string]any, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func scanLane(sc interface{ Scan(...any) error }) (Lane, error) {
	var x Lane
	var meta, ev string
	var live int
	err := sc.Scan(
		&x.LaneID, &x.State, &x.ExternalID, &x.Source, &x.CreatedAt, &x.UpdatedAt, &meta,
		&x.Branch, &x.Marker, &x.Repo, &x.Folder, &x.Model, &x.TaskClass, &x.TicketID,
		&x.DispatchID, &x.SessionID, &x.TranscriptPath,
		&x.QueuedAt, &x.DispatchedAt, &x.FinishedAt, &x.SettledAt, &x.EvaluatedAt, &x.LeaseExpiresAt,
		&x.HeartbeatBytes, &x.HeartbeatMtime, &x.HeartbeatAt, &live, &x.LastProgressAt,
		&x.ContextPeak, &x.CheckpointCount, &x.Head, &x.FailureClass, &x.LastError, &ev,
	)
	if err != nil {
		return Lane{}, err
	}
	x.HeartbeatLive = live != 0
	x.State = CanonicalState(x.State)
	x.StateLabel = StateLabel(x.State)
	x.Metadata = unmarshalMap(meta)
	x.Evidence = unmarshalMap(ev)
	return x, nil
}

func loadLaneTx(ctx context.Context, tx *sql.Tx, laneID string) (Lane, bool, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+laneCols+` FROM lanes WHERE lane_id=?`, laneID)
	x, err := scanLane(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Lane{}, false, nil
	}
	if err != nil {
		return Lane{}, false, fmt.Errorf("lanelledger: load lane: %w", err)
	}
	return x, true, nil
}

func insertLaneTx(ctx context.Context, tx *sql.Tx, x Lane) error {
	live := 0
	if x.HeartbeatLive {
		live = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO lanes(`+laneCols+`) VALUES(`+
		`?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.LaneID, x.State, x.ExternalID, x.Source, x.CreatedAt, x.UpdatedAt, marshalJSON(x.Metadata, "{}"),
		x.Branch, x.Marker, x.Repo, x.Folder, x.Model, x.TaskClass, x.TicketID,
		x.DispatchID, x.SessionID, x.TranscriptPath,
		x.QueuedAt, x.DispatchedAt, x.FinishedAt, x.SettledAt, x.EvaluatedAt, x.LeaseExpiresAt,
		x.HeartbeatBytes, x.HeartbeatMtime, x.HeartbeatAt, live, x.LastProgressAt,
		x.ContextPeak, x.CheckpointCount, x.Head, x.FailureClass, x.LastError, marshalJSON(x.Evidence, "{}"))
	if err != nil {
		return fmt.Errorf("lanelledger: insert lane: %w", err)
	}
	return nil
}

func updateLaneTx(ctx context.Context, tx *sql.Tx, x Lane) error {
	live := 0
	if x.HeartbeatLive {
		live = 1
	}
	res, err := tx.ExecContext(ctx, `UPDATE lanes SET
		state=?,external_id=?,source=?,updated_at=?,metadata_json=?,
		branch=?,marker=?,repo=?,folder=?,model=?,task_class=?,ticket_id=?,dispatch_id=?,session_id=?,transcript_path=?,
		queued_at=?,dispatched_at=?,finished_at=?,settled_at=?,evaluated_at=?,lease_expires_at=?,
		heartbeat_bytes=?,heartbeat_mtime=?,heartbeat_at=?,heartbeat_live=?,last_progress_at=?,
		context_peak=?,checkpoint_count=?,head_commit=?,failure_class=?,last_error=?,evidence_json=?
		WHERE lane_id=?`,
		x.State, x.ExternalID, x.Source, x.UpdatedAt, marshalJSON(x.Metadata, "{}"),
		x.Branch, x.Marker, x.Repo, x.Folder, x.Model, x.TaskClass, x.TicketID, x.DispatchID, x.SessionID, x.TranscriptPath,
		x.QueuedAt, x.DispatchedAt, x.FinishedAt, x.SettledAt, x.EvaluatedAt, x.LeaseExpiresAt,
		x.HeartbeatBytes, x.HeartbeatMtime, x.HeartbeatAt, live, x.LastProgressAt,
		x.ContextPeak, x.CheckpointCount, x.Head, x.FailureClass, x.LastError, marshalJSON(x.Evidence, "{}"),
		x.LaneID)
	if err != nil {
		return fmt.Errorf("lanelledger: update lane: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Register creates or enriches a lane idempotently. Empty input fields do not
// overwrite recorded values, timestamps never regress, and illegal transitions
// are rejected. When State is empty, a newly registered lane with a session or
// dispatch id starts as dispatching; otherwise it starts queued.
func (l *Ledger) Register(ctx context.Context, in RegisterInput) (Lane, error) {
	lane, _, _, err := l.register(ctx, in)
	return lane, err
}

func (l *Ledger) register(ctx context.Context, in RegisterInput) (Lane, bool, bool, error) {
	in.LaneID = strings.TrimSpace(in.LaneID)
	if in.LaneID == "" || len(in.LaneID) > 128 {
		return Lane{}, false, false, fmt.Errorf("%w: lane_id must be 1..128 bytes", ErrInvalid)
	}
	reqState := ""
	if strings.TrimSpace(in.State) != "" {
		reqState = CanonicalState(in.State)
		if !validState(reqState) {
			return Lane{}, false, false, fmt.Errorf("%w: state %q", ErrInvalid, in.State)
		}
	}
	now := l.nowMS()
	var out Lane
	var rejectedFrom, rejectedTo string
	created, changed := false, false
	err := l.store.WithTx(ctx, func(tx *sql.Tx) error {
		old, found, err := loadLaneTx(ctx, tx, in.LaneID)
		if err != nil {
			return err
		}
		if !found {
			createdAt := in.CreatedAt
			if createdAt <= 0 {
				createdAt = now
			}
			updatedAt := in.UpdatedAt
			if updatedAt <= 0 {
				updatedAt = now
			}
			if updatedAt < createdAt {
				updatedAt = createdAt
			}
			x := Lane{
				LaneID: in.LaneID, State: StateQueued, Source: l.validSource(in.Source),
				CreatedAt: createdAt, UpdatedAt: updatedAt,
				ExternalID: strings.TrimSpace(in.ExternalID),
				Branch:     strings.TrimSpace(in.Branch), Marker: strings.TrimSpace(in.Marker),
				Repo: strings.TrimSpace(in.Repo), Folder: strings.TrimSpace(in.Folder),
				Model: strings.TrimSpace(in.Model), TaskClass: strings.TrimSpace(in.TaskClass),
				TicketID: strings.TrimSpace(in.TicketID), DispatchID: strings.TrimSpace(in.DispatchID),
				SessionID: strings.TrimSpace(in.SessionID), TranscriptPath: strings.TrimSpace(in.TranscriptPath),
				Head: strings.TrimSpace(in.Head), FailureClass: normalizeFailureClass(in.FailureClass),
				LastError: strings.TrimSpace(in.LastError), ContextPeak: in.ContextPeak,
				CheckpointCount: in.CheckpointCount, QueuedAt: in.QueuedAt, DispatchedAt: in.DispatchedAt,
				FinishedAt: in.FinishedAt, SettledAt: in.SettledAt, LeaseExpiresAt: in.LeaseExpiresAt,
				Metadata: in.Metadata, Evidence: in.Evidence,
			}
			if reqState != "" {
				x.State = reqState
			} else if x.DispatchID != "" || x.SessionID != "" || x.DispatchedAt > 0 {
				x.State = StateDispatching
			}
			switch x.State {
			case StateQueued:
				if x.QueuedAt == 0 {
					x.QueuedAt = now
				}
			case StateDispatching:
				if x.QueuedAt == 0 {
					x.QueuedAt = now
				}
				if x.DispatchedAt == 0 {
					x.DispatchedAt = now
				}
			case StateRunning:
				if x.QueuedAt == 0 {
					x.QueuedAt = now
				}
				if x.DispatchedAt == 0 {
					x.DispatchedAt = now
				}
				if x.LastProgressAt == 0 {
					x.LastProgressAt = x.DispatchedAt
				}
			case StateSettled, StateMerged, StateDeployed:
				if x.SettledAt == 0 {
					x.SettledAt = now
				}
				if x.FinishedAt == 0 {
					x.FinishedAt = x.SettledAt
				}
			case StateBlocked, StateAbandoned:
				if x.FinishedAt == 0 {
					x.FinishedAt = now
				}
			}
			if err := insertLaneTx(ctx, tx, x); err != nil {
				return err
			}
			out, created, changed = x, true, true
			return nil
		}

		x := old
		before := x
		// Enrichment fields: non-empty wins, never erase recorded facts.
		mergeStrings(&x.ExternalID, in.ExternalID)
		mergeStrings(&x.Branch, in.Branch)
		mergeStrings(&x.Marker, in.Marker)
		mergeStrings(&x.Repo, in.Repo)
		mergeStrings(&x.Folder, in.Folder)
		mergeStrings(&x.Model, in.Model)
		mergeStrings(&x.TaskClass, in.TaskClass)
		mergeStrings(&x.TicketID, in.TicketID)
		mergeStrings(&x.DispatchID, in.DispatchID)
		mergeStrings(&x.SessionID, in.SessionID)
		mergeStrings(&x.TranscriptPath, in.TranscriptPath)
		mergeStrings(&x.Head, in.Head)
		mergeStrings(&x.LastError, in.LastError)
		if fc := normalizeFailureClass(in.FailureClass); fc != "" {
			x.FailureClass = fc
		}
		if in.Source != "" && x.Source == "" {
			x.Source = l.validSource(in.Source)
		}
		if in.ContextPeak > x.ContextPeak {
			x.ContextPeak = in.ContextPeak
		}
		if in.CheckpointCount > x.CheckpointCount {
			x.CheckpointCount = in.CheckpointCount
		}
		x.QueuedAt = maxInt64(x.QueuedAt, in.QueuedAt)
		x.DispatchedAt = maxInt64(x.DispatchedAt, in.DispatchedAt)
		x.FinishedAt = maxInt64(x.FinishedAt, in.FinishedAt)
		x.SettledAt = maxInt64(x.SettledAt, in.SettledAt)
		x.LeaseExpiresAt = maxInt64(x.LeaseExpiresAt, in.LeaseExpiresAt)
		x.Metadata = mergeMap(x.Metadata, in.Metadata)
		x.Evidence = mergeMap(x.Evidence, in.Evidence)

		target := reqState
		if target == "" {
			if x.State == StateQueued && (in.DispatchID != "" || in.SessionID != "" || in.DispatchedAt > 0) {
				target = StateDispatching
			}
			if x.State == StateDispatching && in.SessionID != "" {
				target = StateRunning
			}
		}
		if target != "" && target != x.State {
			if !CanTransition(x.State, target) {
				rejectedFrom, rejectedTo = x.State, target
				return fmt.Errorf("%w: %s -> %s", ErrTransition, x.State, target)
			}
			x.State = target
		}
		if x.State == StateDispatching && x.DispatchedAt == 0 {
			x.DispatchedAt = now
		}
		if x.State == StateRunning {
			if x.DispatchedAt == 0 {
				x.DispatchedAt = now
			}
			if x.LastProgressAt == 0 {
				x.LastProgressAt = x.DispatchedAt
			}
			// A running transition means the lane survived dispatch; clear a
			// stale blocked/lease failure marker unless explicitly re-supplied.
			if in.FailureClass == "" && !in.LastErrorPresent() {
				x.FailureClass = ""
			}
		}
		if x.State == StateSettled || x.State == StateMerged || x.State == StateDeployed {
			if x.SettledAt == 0 {
				x.SettledAt = now
			}
			if x.FinishedAt == 0 {
				x.FinishedAt = x.SettledAt
			}
		}
		if x.State == StateBlocked || x.State == StateAbandoned {
			if x.FinishedAt == 0 {
				x.FinishedAt = now
			}
		}
		x.StateLabel = StateLabel(x.State)
		x.UpdatedAt = maxInt64(old.UpdatedAt, now)
		if mapEqual(before.Metadata, x.Metadata) && mapEqual(before.Evidence, x.Evidence) {
			// Still compare relevant scalar fields via JSON to detect change.
		}
		if laneEqualForWrite(before, x) {
			out = x
			return nil
		}
		if err := updateLaneTx(ctx, tx, x); err != nil {
			return err
		}
		out, changed = x, true
		return nil
	})
	if err != nil {
		if rejectedFrom != "" || rejectedTo != "" {
			_, _ = l.AppendLaneEvent(ctx, LaneEvent{
				LaneID: in.LaneID, Kind: "illegal_transition",
				FromState: rejectedFrom, ToState: rejectedTo, Source: "register",
				ExternalID: in.ExternalID, Reason: err.Error(),
			})
		}
		return Lane{}, false, false, err
	}
	out.State = CanonicalState(out.State)
	out.StateLabel = StateLabel(out.State)
	return out, created, changed, nil
}

func (in RegisterInput) LastErrorPresent() bool { return strings.TrimSpace(in.LastError) != "" }

func mapEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func laneEqualForWrite(a, b Lane) bool {
	// updated_at is intentionally ignored so a pure no-op register does not
	// churn UpdatedAt (important for backfill idempotency).
	am, bm := a.Metadata, b.Metadata
	ae, be := a.Evidence, b.Evidence
	a.UpdatedAt, b.UpdatedAt = 0, 0
	a.StateLabel, b.StateLabel = "", ""
	a.Metadata, b.Metadata = nil, nil
	a.Evidence, b.Evidence = nil, nil
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb) && mapEqual(am, bm) && mapEqual(ae, be)
}

// Get fetches a lane by lane id, with fallback aliases dispatch/ticket/external
// ids so CLI/keeper lookups work even when the caller only knows a ticket id.
func (l *Ledger) Get(ctx context.Context, id string) (Lane, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Lane{}, fmt.Errorf("%w: empty lane id", ErrInvalid)
	}
	row := l.store.SQL().QueryRowContext(ctx, `SELECT `+laneCols+` FROM lanes WHERE lane_id=?`, id)
	x, err := scanLane(row)
	if err == nil {
		return x, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Lane{}, fmt.Errorf("lanelledger: get lane: %w", err)
	}
	row = l.store.SQL().QueryRowContext(ctx, `SELECT `+laneCols+` FROM lanes
		WHERE dispatch_id=? OR ticket_id=? OR external_id=? OR session_id=?
		ORDER BY updated_at DESC LIMIT 1`, id, id, id, id)
	x, err = scanLane(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Lane{}, ErrNotFound
	}
	if err != nil {
		return Lane{}, fmt.Errorf("lanelledger: get lane alias: %w", err)
	}
	return x, nil
}

// List returns lanes ordered by most recently updated.
func (l *Ledger) List(ctx context.Context, f LaneFilter) ([]Lane, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 5000 {
		limit = 5000
	}
	where := []string{"1=1"}
	args := []any{}
	if s := strings.TrimSpace(f.State); s != "" {
		cs := CanonicalState(s)
		where = append(where, "state=?")
		args = append(args, cs)
		if cs == StateRunning {
			// Legacy active rows are equivalent to running.
			where[len(where)-1] = "(state=? OR state='active')"
		}
	}
	if s := strings.TrimSpace(f.Model); s != "" {
		where = append(where, "model=?")
		args = append(args, s)
	}
	if s := strings.TrimSpace(f.TaskClass); s != "" {
		where = append(where, "task_class=?")
		args = append(args, s)
	}
	args = append(args, limit)
	q := `SELECT ` + laneCols + ` FROM lanes WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY updated_at DESC, lane_id ASC LIMIT ?`
	rows, err := l.store.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("lanelledger: list lanes: %w", err)
	}
	defer rows.Close()
	out := make([]Lane, 0)
	for rows.Next() {
		x, err := scanLane(rows)
		if err != nil {
			return nil, fmt.Errorf("lanelledger: scan lane: %w", err)
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanelledger: iterate lanes: %w", err)
	}
	return out, nil
}

// SyncQueue mirrors lane_queue ticket states into the ledger truth source.
func (l *Ledger) SyncQueue(ctx context.Context, entries []QueueEntry) (SyncResult, error) {
	var res SyncResult
	for _, te := range entries {
		res.Scanned++
		laneID := strings.TrimSpace(te.LaneID)
		if laneID == "" {
			laneID = strings.TrimSpace(te.DispatchID)
		}
		if laneID == "" {
			laneID = strings.TrimSpace(te.TicketID)
		}
		if laneID == "" {
			res.Errors++
			continue
		}
		in := RegisterInput{
			LaneID: laneID, ExternalID: te.ExternalID, TicketID: te.TicketID,
			DispatchID: te.DispatchID, TaskClass: te.TaskClass, Model: te.Model,
			Folder: te.WorkingDir, LastError: te.LastError,
			QueuedAt: te.EnqueuedAt, DispatchedAt: te.DispatchedAt,
			FinishedAt: te.FinishedAt, LeaseExpiresAt: te.LeaseExpiresAt,
		}
		if te.AgentType != "" {
			in.Metadata = map[string]any{"agent_type": te.AgentType}
		}
		if te.Title != "" {
			in.Metadata = mergeMap(in.Metadata, map[string]any{"title": te.Title})
		}
		if te.PromptRef != "" {
			in.Metadata = mergeMap(in.Metadata, map[string]any{"prompt_ref": te.PromptRef})
		}
		if te.Priority != 0 {
			in.Metadata = mergeMap(in.Metadata, map[string]any{"priority": te.Priority})
		}
		switch strings.TrimSpace(te.State) {
		case "queued":
			in.State = StateQueued
			if te.Model != "" {
				in.Metadata = mergeMap(in.Metadata, map[string]any{"model": te.Model})
			}
		case "granted":
			in.State = StateDispatching
		case "dispatched":
			if te.ExternalID != "" {
				in.State = StateRunning
			} else {
				in.State = StateDispatching
			}
			if te.Backend != "" {
				in.Evidence = map[string]any{"backend": te.Backend}
			}
		case "completed":
			in.State = StateSettled
			in.Evidence = map[string]any{"queue_state": "completed"}
			if te.FinishedAt == 0 {
				in.FinishedAt = l.nowMS()
			}
		case "failed", "expired":
			in.State = StateBlocked
			in.FailureClass = "unknown"
			if te.State == "expired" {
				in.FailureClass = "lease"
			}
		case "cancelled":
			in.State = StateAbandoned
		case "unknown":
			in.State = StateStalled
		}
		_, created, changed, err := l.register(ctx, in)
		if err != nil {
			// A terminal ledger state must not regress just because the queue
			// mirror is slightly behind. Only count real errors.
			if errors.Is(err, ErrTransition) {
				res.Unchanged++
				continue
			}
			res.Errors++
			continue
		}
		switch {
		case created:
			res.Created++
		case changed:
			res.Updated++
		default:
			res.Unchanged++
		}
	}
	return res, nil
}

// SetState performs an explicit transition (used by CLI/keeper).
func (l *Ledger) SetState(ctx context.Context, laneID, state, failureClass, lastErr string) (Lane, error) {
	return l.Register(ctx, RegisterInput{LaneID: laneID, State: state, FailureClass: failureClass, LastError: lastErr})
}

// touchLane runs a read-modify-write transaction on one lane.
func (l *Ledger) touchLane(ctx context.Context, laneID string, fn func(*Lane) error) (Lane, error) {
	var out Lane
	err := l.store.WithTx(ctx, func(tx *sql.Tx) error {
		x, found, err := loadLaneTx(ctx, tx, laneID)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		before := x
		if err := fn(&x); err != nil {
			return err
		}
		x.State = CanonicalState(x.State)
		if x.StateLabel == "" {
			x.StateLabel = StateLabel(x.State)
		}
		if laneEqualForWrite(before, x) && maxInt64(before.UpdatedAt, x.UpdatedAt) == before.UpdatedAt {
			out = x
			return nil
		}
		if err := updateLaneTx(ctx, tx, x); err != nil {
			return err
		}
		out = x
		return nil
	})
	if err != nil {
		return Lane{}, err
	}
	out.State = CanonicalState(out.State)
	out.StateLabel = StateLabel(out.State)
	return out, nil
}

func (l *Ledger) statNow() time.Time {
	if l == nil || l.opts.Now == nil {
		return time.Now()
	}
	return l.opts.Now()
}
