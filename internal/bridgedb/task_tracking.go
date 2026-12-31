package bridgedb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	TaskStateQueued   = "queued"
	TaskStateClaimed  = "claimed"
	TaskStateRunning  = "running"
	TaskStateSettled  = "settled"
	TaskStateMerged   = "merged"
	TaskStateDeployed = "deployed"
	TaskStateCanary   = "canary"
	TaskStateDone     = "done"
	// Side states (防丢弃): off the main chain, not in TaskStates order.
	TaskStateBlocked      = "blocked"
	TaskStateWaitingHuman = "waiting_human"
	TaskStateException    = "exception"
	TaskStateDeadLetter   = "dead_letter"

	TaskActionLane   = "lane"
	TaskActionHuman  = "human"
	TaskActionConfig = "config"

	TaskSourceOwner = "reconciler-owner"

	TaskEventCreated         = "created"
	TaskEventObserved        = "observed"
	TaskEventClaimed         = "claimed"
	TaskEventStarted         = "started"
	TaskEventClaimRenewed    = "claim_renewed"
	TaskEventClaimExpired    = "claim_expired"
	TaskEventExecutorDemoted = "executor_demoted"

	TaskExecutorAuthority  = "authority"
	TaskExecutorBackground = "background"
	TaskExecutorAttachment = "attachment"

	defaultTaskClaimTTL = 45 * time.Minute
	maxTaskEventPayload = 16 << 10
	maxTaskErrorBytes   = 2048
	maxTaskMetadata     = 4096
)

var TaskSideStates = []string{
	TaskStateBlocked, TaskStateWaitingHuman, TaskStateException, TaskStateDeadLetter,
}

var TaskStates = []string{
	TaskStateQueued, TaskStateClaimed, TaskStateRunning, TaskStateSettled,
	TaskStateMerged, TaskStateDeployed, TaskStateCanary, TaskStateDone,
}

type Task struct {
	TaskID            string `json:"task_id"`
	TraceID           string `json:"trace_id"`
	Source            string `json:"source"`
	LaneID            string `json:"lane_id"`
	SessionID         string `json:"session_id,omitempty"`
	InstanceID        string `json:"instance_id,omitempty"`
	State             string `json:"state"`
	ClaimTokenHash    string `json:"claim_token_hash,omitempty"`
	ClaimOwner        string `json:"claim_owner,omitempty"`
	ClaimExpiresAt    int64  `json:"claim_expires_at,omitempty"`
	Epoch             int64  `json:"epoch"`
	SLADeadlineAt     int64  `json:"sla_deadline_at,omitempty"`
	ExecutorRole      string `json:"executor_role"`
	ExecutorDemotedTo string `json:"executor_demoted_to,omitempty"`
	Title             string `json:"title,omitempty"`
	Repo              string `json:"repo,omitempty"`
	Branch            string `json:"branch,omitempty"`
	Marker            string `json:"marker,omitempty"`
	HeadSHA           string `json:"head_sha,omitempty"`
	StartedAt         int64  `json:"started_at,omitempty"`
	EndedAt           int64  `json:"ended_at,omitempty"`
	UpdatedAt         int64  `json:"updated_at"`
	CreatedAt         int64  `json:"created_at"`
	ExitCode          int    `json:"exit_code,omitempty"`
	Error             string `json:"error,omitempty"`
	PromptRef         string `json:"prompt_ref,omitempty"`
	PromptSHA256      string `json:"prompt_sha256,omitempty"`
	MetadataJSON      string `json:"metadata_json,omitempty"`
	// Gate reachability dependency fields (plan-67a69318): declared
	// executor capability the gate needs reachable, and parent task.
	GateExecutorCapability string `json:"gate_executor_capability,omitempty"`
	ParentTaskID           string `json:"parent_task_id,omitempty"`
	ActionKind             string `json:"action_kind,omitempty"`
	Priority               string `json:"priority,omitempty"`
	FrozenReason           string `json:"frozen_reason,omitempty"`
	GateTTLAt              int64  `json:"gate_ttl_at,omitempty"`
	GateEvidenceSource     string `json:"gate_evidence_source,omitempty"`
}

type TaskCreate struct {
	TaskID         string
	TraceID        string
	Source         string
	LaneID         string
	SessionID      string
	InstanceID     string
	State          string
	ClaimTokenHash string
	ClaimOwner     string
	ClaimExpiresAt int64
	Epoch          int64
	SLADeadlineAt  int64
	Title          string
	Repo           string
	Branch         string
	Marker         string
	HeadSHA        string
	StartedAt      int64
	EndedAt        int64
	CreatedAt      int64
	UpdatedAt      int64
	ExitCode       int
	Error          string
	PromptRef      string
	PromptSHA256   string
	MetadataJSON   string
	// Gate reachability dependency fields (plan-67a69318): persisted to
	// tasks.gate_executor_capability / tasks.parent_task_id; empty means
	// not declared and is stored NULL.
	GateExecutorCapability string
	ParentTaskID           string
	ActionKind             string
	Priority               string
	FrozenReason           string
	GateTTLAt              int64
	GateEvidenceSource     string
}

type TaskClaim struct {
	TaskID    string `json:"task_id"`
	Owner     string `json:"owner"`
	Token     string `json:"token,omitempty"`
	TokenHash string `json:"token_hash"`
	Epoch     int64  `json:"epoch"`
	ExpiresAt int64  `json:"expires_at"`
}

type TaskClaimReap struct {
	TaskID        string `json:"task_id"`
	Owner         string `json:"owner"`
	Epoch         int64  `json:"epoch"`
	PreviousState string `json:"previous_state"`
	ExpiresAt     int64  `json:"expires_at"`
	NewEpoch      int64  `json:"new_epoch"`
}

type TaskEvent struct {
	EventID     int64  `json:"event_id"`
	TaskID      string `json:"task_id"`
	Kind        string `json:"kind"`
	FromState   string `json:"from_state,omitempty"`
	ToState     string `json:"to_state,omitempty"`
	Source      string `json:"source,omitempty"`
	Reason      string `json:"reason,omitempty"`
	PayloadJSON string `json:"payload_json,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

type TaskFilter struct {
	State        string
	LaneID       string
	Owner        string
	TaskIDPrefix string
	Limit        int
}

type TaskSnapshot struct {
	Tasks        []Task         `json:"tasks"`
	Events       []TaskEvent    `json:"events"`
	StateCounts  map[string]int `json:"state_counts"`
	ActiveClaims int            `json:"active_claims"`
	TotalTasks   int            `json:"total_tasks"`
	TotalEvents  int            `json:"total_events"`
}

type TaskObservation struct {
	Task           Task
	NowMS          int64
	ClaimOwner     string
	ClaimTTL       time.Duration
	ClaimExpiresAt int64
}

type TaskWriteResult struct {
	Created        bool `json:"created"`
	Changed        bool `json:"changed"`
	EventsAppended int  `json:"events_appended"`
}

type TaskReconcileResult struct {
	OK                  bool     `json:"ok"`
	Tasks               int      `json:"tasks"`
	Events              int      `json:"events"`
	ActiveClaims        int      `json:"active_claims"`
	ExpiredClaims       []string `json:"expired_claims,omitempty"`
	SLAOverdue          []string `json:"sla_overdue,omitempty"`
	RunningWithoutClaim []string `json:"running_without_claim,omitempty"`
	MissingTaskEvents   []string `json:"missing_task_events,omitempty"`
	StateMismatches     []string `json:"state_mismatches,omitempty"`
	OrphanEvents        []string `json:"orphan_events,omitempty"`
	MissingLaneTasks    []string `json:"missing_lane_tasks,omitempty"`
	LaneStateMismatches []string `json:"lane_state_mismatches,omitempty"`
	InvalidStates       []string `json:"invalid_states,omitempty"`
	Errors              []string `json:"errors,omitempty"`
}

type TaskPlanOptions struct {
	State    string
	OpenOnly bool
}

type TaskPlanItem struct {
	TaskID        string `json:"task_id"`
	Title         string `json:"title"`
	State         string `json:"state"`
	Owner         string `json:"owner,omitempty"`
	Epoch         int64  `json:"epoch"`
	SLADeadlineAt int64  `json:"sla_deadline_at,omitempty"`
	ExecutorRole  string `json:"executor_role"`
	DemotedTo     string `json:"executor_demoted_to,omitempty"`
	Done          bool   `json:"done"`
}

func IsTaskState(s string) bool {
	if TaskStateIndex(s) >= 0 {
		return true
	}
	for _, side := range TaskSideStates {
		if s == side {
			return true
		}
	}
	return false
}

func TaskStateIndex(s string) int {
	for i, v := range TaskStates {
		if v == s {
			return i
		}
	}
	return -1
}

func CanTransitionTask(from, to string) bool {
	fi, ti := TaskStateIndex(from), TaskStateIndex(to)
	if fi < 0 || ti < 0 {
		return false
	}
	return fi == ti || ti == fi+1
}

// TaskStateFromLane maps lane-ledger truth into the task state machine.
// Abandoned lanes are closed as done so no open task leaks forever.
func TaskStateFromLane(laneState string) string {
	switch laneState {
	case "queued":
		return TaskStateQueued
	case "dispatching", "running", "active", "starting", "stalled", "blocked":
		return TaskStateRunning
	case "settled", "completed":
		return TaskStateSettled
	case "merged":
		return TaskStateMerged
	case "deployed":
		return TaskStateDeployed
	case "abandoned", "cancelled", "failed", "done":
		return TaskStateDone
	default:
		return ""
	}
}

const taskSelectExpr = `COALESCE(task_id,''), COALESCE(trace_id,''), COALESCE(source,''), COALESCE(lane_id,''),
COALESCE(session_id,''), COALESCE(instance_id,''), COALESCE(state,''),
COALESCE(claim_token_hash,''), COALESCE(claim_owner,''), COALESCE(claim_expires_at,0), COALESCE(epoch,0), COALESCE(sla_deadline_at,0),
COALESCE(executor_role,'authority'), COALESCE(executor_demoted_to,''), COALESCE(title,''), COALESCE(repo,''), COALESCE(branch,''), COALESCE(marker,''), COALESCE(head_sha,''),
COALESCE(started_at,0), COALESCE(ended_at,0), COALESCE(updated_at,0), COALESCE(created_at,0), COALESCE(exit_code,0), COALESCE(error,''), COALESCE(prompt_ref,''), COALESCE(prompt_sha256,''), COALESCE(metadata_json,'{}'), COALESCE(gate_executor_capability,''), COALESCE(parent_task_id,''), COALESCE(action_kind,'lane'), COALESCE(priority,''), COALESCE(frozen_reason,''), COALESCE(gate_ttl_at,0), COALESCE(gate_evidence_source,'')`

func scanTaskRow(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := sc.Scan(
		&t.TaskID, &t.TraceID, &t.Source, &t.LaneID, &t.SessionID, &t.InstanceID, &t.State,
		&t.ClaimTokenHash, &t.ClaimOwner, &t.ClaimExpiresAt, &t.Epoch, &t.SLADeadlineAt,
		&t.ExecutorRole, &t.ExecutorDemotedTo, &t.Title, &t.Repo, &t.Branch, &t.Marker, &t.HeadSHA,
		&t.StartedAt, &t.EndedAt, &t.UpdatedAt, &t.CreatedAt, &t.ExitCode, &t.Error, &t.PromptRef, &t.PromptSHA256, &t.MetadataJSON, &t.GateExecutorCapability, &t.ParentTaskID, &t.ActionKind, &t.Priority, &t.FrozenReason, &t.GateTTLAt, &t.GateEvidenceSource,
	)
	return t, err
}

func clipTaskText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		s = s[:max]
	}
	return s
}

func normalizeTaskMetadata(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "{}", nil
	}
	if len(raw) > maxTaskMetadata {
		return "", fmt.Errorf("%w: task metadata_json exceeds %d bytes", ErrInvalid, maxTaskMetadata)
	}
	if !json.Valid([]byte(raw)) {
		return "", fmt.Errorf("%w: task metadata_json is not valid JSON", ErrInvalid)
	}
	return raw, nil
}

func normalizeTaskCreate(in TaskCreate) (TaskCreate, error) {
	in.TaskID = clipTaskText(in.TaskID, 256)
	if in.TaskID == "" {
		return in, fmt.Errorf("%w: task_id is required", ErrInvalid)
	}
	if in.TraceID = clipTaskText(in.TraceID, 256); in.TraceID == "" {
		in.TraceID = in.TaskID
	}
	if in.Source = clipTaskText(in.Source, 64); in.Source == "" {
		in.Source = "bridge"
	}
	in.LaneID = clipTaskText(in.LaneID, 256)
	in.SessionID = clipTaskText(in.SessionID, 256)
	in.InstanceID = clipTaskText(in.InstanceID, 256)
	if in.State = strings.TrimSpace(in.State); in.State == "" {
		in.State = TaskStateQueued
	}
	if !IsTaskState(in.State) {
		return in, fmt.Errorf("%w: invalid task state %q", ErrInvalid, in.State)
	}
	in.ClaimTokenHash = clipTaskText(in.ClaimTokenHash, 128)
	in.ClaimOwner = clipTaskText(in.ClaimOwner, 128)
	if in.Epoch < 0 {
		return in, fmt.Errorf("%w: negative task epoch", ErrInvalid)
	}
	if in.State == TaskStateClaimed || in.State == TaskStateRunning {
		if in.ClaimTokenHash == "" || in.ClaimOwner == "" || in.ClaimExpiresAt <= 0 || in.Epoch <= 0 {
			return in, fmt.Errorf("%w: active task requires claim token/owner/expiry/epoch", ErrInvalid)
		}
	}
	in.Title = clipTaskText(in.Title, 512)
	in.Repo = clipTaskText(in.Repo, 256)
	in.Branch = clipTaskText(in.Branch, 256)
	in.Marker = clipTaskText(in.Marker, 256)
	in.HeadSHA = clipTaskText(in.HeadSHA, 128)
	in.Error = clipTaskText(in.Error, maxTaskErrorBytes)
	in.PromptRef = clipTaskText(in.PromptRef, 512)
	in.PromptSHA256 = clipTaskText(in.PromptSHA256, 128)
	in.GateExecutorCapability = clipTaskText(in.GateExecutorCapability, 64)
	in.ParentTaskID = clipTaskText(in.ParentTaskID, 256)
	if v := gateFieldViolations(in.GateExecutorCapability, in.ParentTaskID, in.TaskID); len(v) > 0 {
		return in, fmt.Errorf("%w: gate fields %s", ErrInvalid, strings.Join(v, ","))
	}
	if in.ActionKind = clipTaskText(in.ActionKind, 64); in.ActionKind == "" {
		in.ActionKind = TaskActionLane
	}
	in.Priority = clipTaskText(in.Priority, 16)
	in.FrozenReason = clipTaskText(in.FrozenReason, 512)
	in.GateEvidenceSource = clipTaskText(in.GateEvidenceSource, 128)
	meta, err := normalizeTaskMetadata(in.MetadataJSON)
	if err != nil {
		return in, err
	}
	in.MetadataJSON = meta
	return in, nil
}

type taskQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getTaskWith(ctx context.Context, q taskQueryer, taskID string) (Task, error) {
	row := q.QueryRowContext(ctx, `SELECT `+taskSelectExpr+` FROM tasks WHERE task_id = ?`, taskID)
	t, err := scanTaskRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	return t, err
}

func (s *Store) GetTask(ctx context.Context, taskID string) (Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return Task{}, fmt.Errorf("%w: task_id is required", ErrInvalid)
	}
	return getTaskWith(ctx, s.db, taskID)
}

func (s *Store) ListTasks(ctx context.Context, filter TaskFilter) ([]Task, error) {
	var where []string
	var args []any
	if filter.State != "" {
		where = append(where, "state = ?")
		args = append(args, filter.State)
	}
	if filter.LaneID != "" {
		where = append(where, "lane_id = ?")
		args = append(args, filter.LaneID)
	}
	if filter.Owner != "" {
		where = append(where, "claim_owner = ?")
		args = append(args, filter.Owner)
	}
	if filter.TaskIDPrefix != "" {
		where = append(where, "task_id LIKE ? ESCAPE '\\'")
		args = append(args, escapeTaskLike(filter.TaskIDPrefix)+"%")
	}
	q := `SELECT ` + taskSelectExpr + ` FROM tasks`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY updated_at DESC, task_id ASC"
	if filter.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func escapeTaskLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (s *Store) ListTaskEvents(ctx context.Context, taskID string, limit int) ([]TaskEvent, error) {
	// transition_rejected_sample rows are shadow diagnostics capped in
	// task_events for attribution (see recordRejectionSample); they are not
	// task state history and must not pollute the event list. Direct SQL
	// consumers (sample collector) still see them.
	q := `SELECT event_id, task_id, kind, from_state, to_state, source, reason, payload_json, created_at FROM task_events WHERE kind != 'transition_rejected_sample'`
	var args []any
	if strings.TrimSpace(taskID) != "" {
		q += ` AND task_id = ?`
		args = append(args, strings.TrimSpace(taskID))
	}
	q += ` ORDER BY event_id ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var e TaskEvent
		if err := rows.Scan(&e.EventID, &e.TaskID, &e.Kind, &e.FromState, &e.ToState, &e.Source, &e.Reason, &e.PayloadJSON, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) TaskSnapshot(ctx context.Context, limit int) (TaskSnapshot, error) {
	snap := TaskSnapshot{StateCounts: map[string]int{}}
	var err error
	if snap.Tasks, err = s.ListTasks(ctx, TaskFilter{Limit: limit}); err != nil {
		return snap, err
	}
	if snap.Events, err = s.ListTaskEvents(ctx, "", limit); err != nil {
		return snap, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&snap.TotalTasks); err != nil {
		return snap, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events`).Scan(&snap.TotalEvents); err != nil {
		return snap, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id IS NOT NULL AND task_id <> '' AND state IN ('claimed','running') AND claim_token_hash <> ''`).Scan(&snap.ActiveClaims); err != nil {
		return snap, err
	}
	for _, state := range TaskStates {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id IS NOT NULL AND task_id <> '' AND state = ?`, state).Scan(&n); err != nil {
			return snap, err
		}
		if n > 0 {
			snap.StateCounts[state] = n
		}
	}
	return snap, nil
}

func appendTaskEventTx(ctx context.Context, tx *sql.Tx, taskID, kind, from, to, source, reason, payload string, nowMS int64) error {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		payload = "{}"
	}
	if len(payload) > maxTaskEventPayload {
		payload = "{}"
	} else if !json.Valid([]byte(payload)) {
		return fmt.Errorf("%w: task event payload is not valid JSON", ErrInvalid)
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO task_events(task_id, kind, from_state, to_state, source, reason, payload_json, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		taskID, kind, from, to, clipTaskText(source, 64), clipTaskText(reason, 1024), payload, nowMS)
	return err
}

func taskEventPayload(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func newTaskClaimToken() (string, string, error) {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", err
	}
	token := hex.EncodeToString(buf[:])
	return token, tokenHash(token), nil
}

func (s *Store) CreateTask(ctx context.Context, in TaskCreate) (Task, error) {
	in, err := normalizeTaskCreate(in)
	if err != nil {
		return Task{}, err
	}
	now := s.nowMS()
	if in.CreatedAt <= 0 {
		in.CreatedAt = now
	}
	if in.UpdatedAt <= 0 {
		in.UpdatedAt = in.CreatedAt
	}
	if in.StartedAt <= 0 && in.State != TaskStateQueued {
		in.StartedAt = in.CreatedAt
	}
	var out Task
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id = ?`, in.TaskID).Scan(&exists)
		if err != nil {
			return err
		}
		if exists > 0 {
			return fmt.Errorf("%w: task %s already exists", ErrConflict, in.TaskID)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tasks(
			task_id, trace_id, source, lane_id, session_id, instance_id, state,
			claim_token_hash, claim_owner, claim_expires_at, epoch, sla_deadline_at,
			executor_role, executor_demoted_to, title, repo, branch, marker, head_sha,
			started_at, ended_at, updated_at, created_at, exit_code, error, prompt_ref, prompt_sha256, metadata_json,
			gate_executor_capability, parent_task_id, action_kind, priority, frozen_reason, gate_ttl_at, gate_evidence_source
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.TaskID, in.TraceID, in.Source, in.LaneID, in.SessionID, in.InstanceID, in.State,
			in.ClaimTokenHash, in.ClaimOwner, in.ClaimExpiresAt, in.Epoch, in.SLADeadlineAt,
			TaskExecutorAuthority, "", in.Title, in.Repo, in.Branch, in.Marker, in.HeadSHA,
			in.StartedAt, in.EndedAt, in.UpdatedAt, in.CreatedAt, in.ExitCode, in.Error, in.PromptRef, in.PromptSHA256, in.MetadataJSON, nullStr(in.GateExecutorCapability), nullStr(in.ParentTaskID), in.ActionKind, in.Priority, in.FrozenReason, in.GateTTLAt, in.GateEvidenceSource)
		if err != nil {
			return err
		}
		if err := appendTaskEventTx(ctx, tx, in.TaskID, TaskEventCreated, "", in.State, in.Source, "", taskEventPayload(map[string]any{
			"title": in.Title, "lane_id": in.LaneID, "sla_deadline_at": in.SLADeadlineAt,
		}), in.CreatedAt); err != nil {
			return err
		}
		out, err = getTaskWith(ctx, tx, in.TaskID)
		return err
	})
	if err == nil {
		// Intake shadow (K-N): post-commit only, aggregate-only,
		// never blocks or mutates the created task.
		s.shadowCheckIntake(ctx, in)
	}
	return out, err
}

func (s *Store) ClaimTask(ctx context.Context, taskID, owner string, ttl time.Duration) (TaskClaim, error) {
	taskID = strings.TrimSpace(taskID)
	owner = clipTaskText(owner, 128)
	if taskID == "" || owner == "" {
		return TaskClaim{}, fmt.Errorf("%w: task_id and owner are required", ErrInvalid)
	}
	if ttl <= 0 {
		ttl = defaultTaskClaimTTL
	}
	token, hash, err := newTaskClaimToken()
	if err != nil {
		return TaskClaim{}, err
	}
	var claim TaskClaim
	var pending []shadowTransitionCheck
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		c, err := s.claimTaskTx(ctx, tx, taskID, owner, ttl, token, hash, &pending)
		claim = c
		return err
	})
	if err == nil {
		s.runShadowTransitionChecks(ctx, pending)
	}
	return claim, err
}

// claimTaskTx is the single claim CAS shared by ClaimTask and the admission
// round. It runs inside the caller's transaction so a whole admitted batch and
// its dedup record commit or roll back together.
func (s *Store) claimTaskTx(ctx context.Context, tx *sql.Tx, taskID, owner string, ttl time.Duration, token, hash string, pending *[]shadowTransitionCheck) (TaskClaim, error) {
	if ttl <= 0 {
		ttl = defaultTaskClaimTTL
	}
	now := s.nowMS()
	expires := now + ttl.Milliseconds()
	t, err := getTaskWith(ctx, tx, taskID)
	if err != nil {
		return TaskClaim{}, err
	}
	if t.State == TaskStateClaimed || t.State == TaskStateRunning {
		if t.ClaimExpiresAt > 0 && t.ClaimExpiresAt <= now {
			newEpoch := t.Epoch + 1
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state='queued', claim_token_hash='', claim_owner='', claim_expires_at=0, epoch=?, updated_at=? WHERE task_id=? AND state=? AND epoch=?`,
				newEpoch, now, taskID, t.State, t.Epoch); err != nil {
				return TaskClaim{}, err
			}
			queueShadowTransition(pending, taskID, t.State, TaskStateQueued, "claim_expired")
			if err := appendTaskEventTx(ctx, tx, taskID, TaskEventClaimExpired, t.State, TaskStateQueued, t.Source, "expired before claim", taskEventPayload(map[string]any{
				"owner": t.ClaimOwner, "epoch": t.Epoch, "expires_at": t.ClaimExpiresAt, "new_epoch": newEpoch,
			}), now); err != nil {
				return TaskClaim{}, err
			}
			t.State = TaskStateQueued
			t.Epoch = newEpoch
			t.ClaimTokenHash, t.ClaimOwner, t.ClaimExpiresAt = "", "", 0
		}
	}
	if t.State != TaskStateQueued {
		return TaskClaim{}, fmt.Errorf("%w: task %s is %s", ErrConflict, taskID, t.State)
	}
	newEpoch := t.Epoch + 1
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET state='claimed', claim_token_hash=?, claim_owner=?, claim_expires_at=?, epoch=?, updated_at=? WHERE task_id=? AND state='queued' AND epoch=?`,
		hash, owner, expires, newEpoch, now, taskID, t.Epoch)
	if err != nil {
		return TaskClaim{}, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return TaskClaim{}, fmt.Errorf("%w: task %s claim raced", ErrConflict, taskID)
	}
	queueShadowTransition(pending, taskID, TaskStateQueued, TaskStateClaimed, "claim")
	if err := appendTaskEventTx(ctx, tx, taskID, TaskEventClaimed, TaskStateQueued, TaskStateClaimed, t.Source, "claimed by "+owner, taskEventPayload(map[string]any{
		"owner": owner, "epoch": newEpoch, "expires_at": expires,
	}), now); err != nil {
		return TaskClaim{}, err
	}
	return TaskClaim{TaskID: taskID, Owner: owner, Token: token, TokenHash: hash, Epoch: newEpoch, ExpiresAt: expires}, nil
}

func verifyTaskClaim(t Task, owner, token string, epoch int64, now int64) error {
	if t.State != TaskStateClaimed && t.State != TaskStateRunning {
		return fmt.Errorf("%w: task %s is %s without active claim", ErrConflict, t.TaskID, t.State)
	}
	if token == "" || t.ClaimTokenHash == "" || tokenHash(token) != t.ClaimTokenHash {
		return fmt.Errorf("%w: task %s claim token mismatch", ErrStaleEpoch, t.TaskID)
	}
	if epoch != t.Epoch {
		return fmt.Errorf("%w: task %s epoch %d != %d", ErrStaleEpoch, t.TaskID, epoch, t.Epoch)
	}
	if owner != "" && t.ClaimOwner != "" && owner != t.ClaimOwner {
		return fmt.Errorf("%w: task %s claim owner mismatch", ErrConflict, t.TaskID)
	}
	if t.ClaimExpiresAt > 0 && t.ClaimExpiresAt <= now {
		return fmt.Errorf("%w: task %s claim expired", ErrConflict, t.TaskID)
	}
	return nil
}

func (s *Store) StartTask(ctx context.Context, taskID, owner, token string, epoch int64) (Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return Task{}, fmt.Errorf("%w: task_id is required", ErrInvalid)
	}
	now := s.nowMS()
	var out Task
	var pending []shadowTransitionCheck
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskWith(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if t.State == TaskStateRunning {
			if err := verifyTaskClaim(t, owner, token, epoch, now); err != nil {
				return err
			}
			out = t
			return nil
		}
		if t.State != TaskStateClaimed {
			return fmt.Errorf("%w: task %s cannot start from %s", ErrInvalidTransition, taskID, t.State)
		}
		if err := verifyTaskClaim(t, owner, token, epoch, now); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET state='running', started_at=CASE WHEN started_at>0 THEN started_at ELSE ? END, updated_at=? WHERE task_id=? AND state='claimed' AND epoch=? AND claim_token_hash=?`,
			now, now, taskID, t.Epoch, t.ClaimTokenHash)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return fmt.Errorf("%w: task %s start raced", ErrConflict, taskID)
		}
		queueShadowTransition(&pending, taskID, TaskStateClaimed, TaskStateRunning, "start")
		if err := appendTaskEventTx(ctx, tx, taskID, TaskEventStarted, TaskStateClaimed, TaskStateRunning, t.Source, "started by "+t.ClaimOwner, taskEventPayload(map[string]any{
			"owner": t.ClaimOwner, "epoch": t.Epoch,
		}), now); err != nil {
			return err
		}
		out, err = getTaskWith(ctx, tx, taskID)
		return err
	})
	if err == nil {
		s.runShadowTransitionChecks(ctx, pending)
	}
	return out, err
}

func (s *Store) TransitionTask(ctx context.Context, taskID, toState, owner, token string, epoch int64, reason string) (Task, error) {
	taskID = strings.TrimSpace(taskID)
	toState = strings.TrimSpace(toState)
	if taskID == "" || !IsTaskState(toState) {
		return Task{}, fmt.Errorf("%w: task_id and valid to_state are required", ErrInvalid)
	}
	now := s.nowMS()
	var out Task
	var pending []shadowTransitionCheck
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskWith(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if t.State == toState {
			if (t.State == TaskStateClaimed || t.State == TaskStateRunning) && (token != "" || epoch != 0) {
				if err := verifyTaskClaim(t, owner, token, epoch, now); err != nil {
					return err
				}
			}
			out = t
			return nil
		}
		if !CanTransitionTask(t.State, toState) {
			return fmt.Errorf("%w: task %s %s -> %s", ErrInvalidTransition, taskID, t.State, toState)
		}
		if t.State == TaskStateQueued && toState == TaskStateClaimed {
			return fmt.Errorf("%w: use ClaimTask for queued -> claimed", ErrInvalidTransition)
		}
		if t.State == TaskStateClaimed || t.State == TaskStateRunning {
			if err := verifyTaskClaim(t, owner, token, epoch, now); err != nil {
				return err
			}
		} else if epoch != 0 && t.Epoch != 0 && epoch != t.Epoch {
			return fmt.Errorf("%w: task %s epoch %d != %d", ErrStaleEpoch, taskID, epoch, t.Epoch)
		}
		from := t.State
		endedAt := t.EndedAt
		if toState == TaskStateDone && endedAt == 0 {
			endedAt = now
		}
		claimHash, claimOwner, claimExpires := t.ClaimTokenHash, t.ClaimOwner, t.ClaimExpiresAt
		if toState != TaskStateClaimed && toState != TaskStateRunning {
			claimHash, claimOwner, claimExpires = "", "", 0
		}
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?, claim_token_hash=?, claim_owner=?, claim_expires_at=?, ended_at=?, updated_at=? WHERE task_id=? AND state=? AND epoch=?`,
			toState, claimHash, claimOwner, claimExpires, endedAt, now, taskID, from, t.Epoch)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return fmt.Errorf("%w: task %s transition raced", ErrConflict, taskID)
		}
		queueShadowTransition(&pending, taskID, from, toState, "transition_task")
		kind := toState
		if toState == TaskStateRunning {
			kind = TaskEventStarted
		}
		if err := appendTaskEventTx(ctx, tx, taskID, kind, from, toState, t.Source, reason, taskEventPayload(map[string]any{
			"owner": owner, "epoch": t.Epoch, "reason": clipTaskText(reason, 512),
		}), now); err != nil {
			return err
		}
		out, err = getTaskWith(ctx, tx, taskID)
		return err
	})
	if err == nil {
		s.runShadowTransitionChecks(ctx, pending)
	}
	return out, err
}

func (s *Store) RenewTaskClaim(ctx context.Context, taskID, owner, token string, epoch int64, ttl time.Duration) (TaskClaim, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || token == "" || epoch <= 0 {
		return TaskClaim{}, fmt.Errorf("%w: task_id, token and epoch are required", ErrInvalid)
	}
	if ttl <= 0 {
		ttl = defaultTaskClaimTTL
	}
	now := s.nowMS()
	expires := now + ttl.Milliseconds()
	var out TaskClaim
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskWith(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if err := verifyTaskClaim(t, owner, token, epoch, now); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET claim_expires_at=?, updated_at=? WHERE task_id=? AND state=? AND epoch=? AND claim_token_hash=?`,
			expires, now, taskID, t.State, t.Epoch, t.ClaimTokenHash)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return fmt.Errorf("%w: task %s renew raced", ErrConflict, taskID)
		}
		if err := appendTaskEventTx(ctx, tx, taskID, TaskEventClaimRenewed, t.State, t.State, t.Source, "claim renewed", taskEventPayload(map[string]any{
			"owner": t.ClaimOwner, "epoch": t.Epoch, "expires_at": expires,
		}), now); err != nil {
			return err
		}
		out = TaskClaim{TaskID: taskID, Owner: t.ClaimOwner, Token: token, TokenHash: t.ClaimTokenHash, Epoch: t.Epoch, ExpiresAt: expires}
		return nil
	})
	return out, err
}

func (s *Store) ReapExpiredTaskClaims(ctx context.Context) ([]TaskClaimReap, error) {
	now := s.nowMS()
	var out []TaskClaimReap
	var pending []shadowTransitionCheck
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT task_id, COALESCE(state,''), COALESCE(claim_owner,''), COALESCE(claim_expires_at,0), COALESCE(epoch,0), COALESCE(source,'')
			FROM tasks WHERE task_id IS NOT NULL AND task_id <> '' AND state IN ('claimed','running') AND claim_expires_at > 0 AND claim_expires_at <= ?
			ORDER BY task_id ASC`, now)
		if err != nil {
			return err
		}
		type expiredRow struct {
			id, state, owner, source string
			expires, epoch           int64
		}
		var expired []expiredRow
		for rows.Next() {
			var r expiredRow
			if err := rows.Scan(&r.id, &r.state, &r.owner, &r.expires, &r.epoch, &r.source); err != nil {
				rows.Close()
				return err
			}
			expired = append(expired, r)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range expired {
			newEpoch := r.epoch + 1
			res, err := tx.ExecContext(ctx, `UPDATE tasks SET state='queued', claim_token_hash='', claim_owner='', claim_expires_at=0, epoch=?, updated_at=?
				WHERE task_id=? AND state=? AND epoch=?`, newEpoch, now, r.id, r.state, r.epoch)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n != 1 {
				continue
			}
			queueShadowTransition(&pending, r.id, r.state, TaskStateQueued, "reap_expired")
			if err := appendTaskEventTx(ctx, tx, r.id, TaskEventClaimExpired, r.state, TaskStateQueued, r.source, "claim expired", taskEventPayload(map[string]any{
				"owner": r.owner, "epoch": r.epoch, "expires_at": r.expires, "new_epoch": newEpoch,
			}), now); err != nil {
				return err
			}
			out = append(out, TaskClaimReap{TaskID: r.id, Owner: r.owner, Epoch: r.epoch, PreviousState: r.state, ExpiresAt: r.expires, NewEpoch: newEpoch})
		}
		return nil
	})
	if err == nil {
		s.runShadowTransitionChecks(ctx, pending)
	}
	return out, err
}

func (s *Store) DemoteExecutorTask(ctx context.Context, taskID, role, reason string) (Task, error) {
	taskID = strings.TrimSpace(taskID)
	role = strings.TrimSpace(role)
	if taskID == "" || (role != TaskExecutorBackground && role != TaskExecutorAttachment) {
		return Task{}, fmt.Errorf("%w: task_id and demotion role background|attachment are required", ErrInvalid)
	}
	now := s.nowMS()
	var out Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskWith(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if t.ExecutorRole == role && t.ExecutorDemotedTo == role {
			out = t
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET executor_role=?, executor_demoted_to=?, updated_at=? WHERE task_id=?`, role, role, now, taskID); err != nil {
			return err
		}
		if err := appendTaskEventTx(ctx, tx, taskID, TaskEventExecutorDemoted, t.State, t.State, t.Source, reason, taskEventPayload(map[string]any{
			"executor_role": role, "executor_demoted_to": role, "reason": clipTaskText(reason, 512),
		}), now); err != nil {
			return err
		}
		out, err = getTaskWith(ctx, tx, taskID)
		return err
	})
	return out, err
}
