package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

func firstTaskText(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func taskStatesSQLList() string {
	quoted := make([]string, 0, len(TaskStates))
	for _, s := range TaskStates {
		quoted = append(quoted, "'"+s+"'")
	}
	return strings.Join(quoted, ",")
}

func mergeTaskObservation(base Task, obs Task) Task {
	out := base
	if v := clipTaskText(obs.TraceID, 256); v != "" {
		out.TraceID = v
	}
	if v := clipTaskText(obs.Source, 64); v != "" {
		out.Source = v
	}
	if v := clipTaskText(obs.LaneID, 256); v != "" {
		out.LaneID = v
	}
	if v := clipTaskText(obs.SessionID, 256); v != "" {
		out.SessionID = v
	}
	if v := clipTaskText(obs.InstanceID, 256); v != "" {
		out.InstanceID = v
	}
	if v := clipTaskText(obs.Title, 512); v != "" {
		out.Title = v
	}
	if v := clipTaskText(obs.Repo, 256); v != "" {
		out.Repo = v
	}
	if v := clipTaskText(obs.Branch, 256); v != "" {
		out.Branch = v
	}
	if v := clipTaskText(obs.Marker, 256); v != "" {
		out.Marker = v
	}
	if v := clipTaskText(obs.HeadSHA, 128); v != "" {
		out.HeadSHA = v
	}
	if obs.SLADeadlineAt > 0 {
		out.SLADeadlineAt = obs.SLADeadlineAt
	}
	if meta, err := normalizeTaskMetadata(obs.MetadataJSON); err == nil && meta != "{}" {
		out.MetadataJSON = meta
	}
	if out.Source == "" {
		out.Source = TaskSourceOwner
	}
	if out.TraceID == "" {
		out.TraceID = out.TaskID
	}
	if out.MetadataJSON == "" {
		out.MetadataJSON = "{}"
	}
	if role := strings.TrimSpace(obs.ExecutorRole); role == TaskExecutorBackground || role == TaskExecutorAttachment || role == TaskExecutorAuthority {
		out.ExecutorRole = role
	}
	if demoted := strings.TrimSpace(obs.ExecutorDemotedTo); demoted == TaskExecutorBackground || demoted == TaskExecutorAttachment {
		out.ExecutorDemotedTo = demoted
		if out.ExecutorRole == "" || out.ExecutorRole == TaskExecutorAuthority {
			out.ExecutorRole = demoted
		}
	}
	if out.ExecutorRole == "" {
		out.ExecutorRole = TaskExecutorAuthority
	}
	if out.ExecutorRole != TaskExecutorAuthority && out.ExecutorDemotedTo == "" {
		out.ExecutorDemotedTo = out.ExecutorRole
	}
	return out
}

func sameTaskDescription(a, b Task) bool {
	return a.TraceID == b.TraceID && a.Source == b.Source && a.LaneID == b.LaneID &&
		a.SessionID == b.SessionID && a.InstanceID == b.InstanceID &&
		a.Title == b.Title && a.Repo == b.Repo && a.Branch == b.Branch &&
		a.Marker == b.Marker && a.HeadSHA == b.HeadSHA &&
		a.SLADeadlineAt == b.SLADeadlineAt && a.MetadataJSON == b.MetadataJSON &&
		a.ExecutorRole == b.ExecutorRole && a.ExecutorDemotedTo == b.ExecutorDemotedTo
}

// RecordTaskObservation mirrors current lane/ledger truth into the task tables.
// It is monotonic (never regresses state/timestamps) and idempotent: replaying
// the same observation appends no events. New rows are created directly at the
// observed state; transitions beyond the current state advance through each
// intermediate state so the event journal remains a valid state-machine path.
func (s *Store) RecordTaskObservation(ctx context.Context, obs TaskObservation) (TaskWriteResult, error) {
	task := obs.Task
	task.TaskID = clipTaskText(task.TaskID, 256)
	task.State = strings.TrimSpace(task.State)
	if task.TaskID == "" || !IsTaskState(task.State) {
		return TaskWriteResult{}, fmt.Errorf("%w: observation task_id and valid state are required", ErrInvalid)
	}
	if task.Source = clipTaskText(task.Source, 64); task.Source == "" {
		task.Source = TaskSourceOwner
	}
	if task.TraceID = clipTaskText(task.TraceID, 256); task.TraceID == "" {
		task.TraceID = task.TaskID
	}
	meta, err := normalizeTaskMetadata(task.MetadataJSON)
	if err != nil {
		return TaskWriteResult{}, err
	}
	task.MetadataJSON = meta
	task.LaneID = clipTaskText(task.LaneID, 256)
	task.SessionID = clipTaskText(task.SessionID, 256)
	task.InstanceID = clipTaskText(task.InstanceID, 256)
	task.Title = clipTaskText(task.Title, 512)
	task.Repo = clipTaskText(task.Repo, 256)
	task.Branch = clipTaskText(task.Branch, 256)
	task.Marker = clipTaskText(task.Marker, 256)
	task.HeadSHA = clipTaskText(task.HeadSHA, 128)
	nowMS := obs.NowMS
	if nowMS <= 0 {
		nowMS = s.nowMS()
	}
	created := task.CreatedAt
	if created <= 0 {
		created = nowMS
	}
	updated := task.UpdatedAt
	if updated <= 0 {
		updated = created
	}
	ttl := obs.ClaimTTL
	if ttl <= 0 {
		ttl = defaultTaskClaimTTL
	}
	claimOwner := firstTaskText(obs.ClaimOwner, task.ClaimOwner, "reconciler-owner")
	claimExpires := obs.ClaimExpiresAt
	if claimExpires <= 0 {
		claimExpires = task.ClaimExpiresAt
	}
	if claimExpires <= 0 {
		claimExpires = nowMS + ttl.Milliseconds()
	}

	result := TaskWriteResult{}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		existing, err := getTaskWith(ctx, tx, task.TaskID)
		if errors.Is(err, ErrNotFound) {
			t := mergeTaskObservation(Task{TaskID: task.TaskID, State: task.State, CreatedAt: created, UpdatedAt: updated, StartedAt: task.StartedAt, EndedAt: task.EndedAt, ClaimOwner: claimOwner, ClaimExpiresAt: claimExpires, Epoch: task.Epoch}, task)
			t.State = task.State
			t.StartedAt = task.StartedAt
			if t.StartedAt <= 0 && t.State != TaskStateQueued {
				t.StartedAt = created
			}
			if t.State == TaskStateClaimed || t.State == TaskStateRunning {
				if t.Epoch <= 0 {
					t.Epoch = 1
				}
				if t.ClaimTokenHash == "" {
					t.ClaimTokenHash = tokenHash(fmt.Sprintf("task-observation:%s:%d", t.TaskID, t.Epoch))
				}
				t.ClaimOwner = claimOwner
				t.ClaimExpiresAt = claimExpires
			} else {
				t.ClaimTokenHash, t.ClaimOwner, t.ClaimExpiresAt = "", "", 0
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO tasks(
				task_id, trace_id, source, lane_id, session_id, instance_id, state,
				claim_token_hash, claim_owner, claim_expires_at, epoch, sla_deadline_at,
				executor_role, executor_demoted_to, title, repo, branch, marker, head_sha,
				started_at, ended_at, updated_at, created_at, exit_code, error, prompt_ref, prompt_sha256, metadata_json
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				t.TaskID, t.TraceID, t.Source, t.LaneID, t.SessionID, t.InstanceID, t.State,
				t.ClaimTokenHash, t.ClaimOwner, t.ClaimExpiresAt, t.Epoch, t.SLADeadlineAt,
				t.ExecutorRole, t.ExecutorDemotedTo, t.Title, t.Repo, t.Branch, t.Marker, t.HeadSHA,
				t.StartedAt, t.EndedAt, t.UpdatedAt, t.CreatedAt, 0, "", t.PromptRef, t.PromptSHA256, t.MetadataJSON)
			if err != nil {
				return err
			}
			if err := appendTaskEventTx(ctx, tx, t.TaskID, TaskEventObserved, "", t.State, t.Source, "observed lane truth", taskEventPayload(map[string]any{
				"lane_id": t.LaneID, "state": t.State, "epoch": t.Epoch,
			}), t.UpdatedAt); err != nil {
				return err
			}
			result = TaskWriteResult{Created: true, Changed: true, EventsAppended: 1}
			return nil
		}
		if err != nil {
			return err
		}
		curIdx := TaskStateIndex(existing.State)
		if curIdx < 0 {
			return nil // legacy/non-state-machine row: never mutate via observation
		}
		targetIdx := TaskStateIndex(task.State)
		if targetIdx < curIdx {
			return nil // monotonic: stale observation never regresses
		}
		merged := mergeTaskObservation(existing, task)
		if targetIdx == curIdx {
			if sameTaskDescription(existing, merged) {
				return nil
			}
			newUpdated := existing.UpdatedAt
			if updated > newUpdated {
				newUpdated = updated
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET trace_id=?, source=?, lane_id=?, session_id=?, instance_id=?, sla_deadline_at=?, executor_role=?, executor_demoted_to=?, title=?, repo=?, branch=?, marker=?, head_sha=?, updated_at=?, metadata_json=? WHERE task_id=?`,
				merged.TraceID, merged.Source, merged.LaneID, merged.SessionID, merged.InstanceID, merged.SLADeadlineAt,
				merged.ExecutorRole, merged.ExecutorDemotedTo, merged.Title, merged.Repo, merged.Branch, merged.Marker, merged.HeadSHA, newUpdated, merged.MetadataJSON, existing.TaskID); err != nil {
				return err
			}
			if err := appendTaskEventTx(ctx, tx, existing.TaskID, TaskEventObserved, existing.State, existing.State, merged.Source, "observation metadata updated", taskEventPayload(map[string]any{
				"lane_id": merged.LaneID, "state": existing.State,
			}), newUpdated); err != nil {
				return err
			}
			result = TaskWriteResult{Changed: true, EventsAppended: 1}
			return nil
		}
		current := existing
		current.State = existing.State
		curEpoch := existing.Epoch
		claimHash, claimOwnerNow, claimExp := existing.ClaimTokenHash, existing.ClaimOwner, existing.ClaimExpiresAt
		startedAt, endedAt := existing.StartedAt, existing.EndedAt
		stepUpdated := updated
		if stepUpdated < existing.UpdatedAt {
			stepUpdated = existing.UpdatedAt
		}
		events := 0
		for step := curIdx + 1; step <= targetIdx; step++ {
			from := current.State
			to := TaskStates[step]
			if to == TaskStateClaimed || (to == TaskStateRunning && claimHash == "") {
				curEpoch++
				claimHash = tokenHash(fmt.Sprintf("task-observation:%s:%d", task.TaskID, curEpoch))
				claimOwnerNow = claimOwner
				claimExp = claimExpires
				if claimExp <= stepUpdated {
					claimExp = stepUpdated + ttl.Milliseconds()
				}
			}
			if to == TaskStateRunning && startedAt <= 0 {
				startedAt = stepUpdated
			}
			if to != TaskStateClaimed && to != TaskStateRunning {
				claimHash, claimOwnerNow, claimExp = "", "", 0
			}
			if to == TaskStateDone && endedAt <= 0 {
				endedAt = stepUpdated
			}
			res, err := tx.ExecContext(ctx, `UPDATE tasks SET trace_id=?, source=?, lane_id=?, session_id=?, instance_id=?,
				state=?, claim_token_hash=?, claim_owner=?, claim_expires_at=?, epoch=?, sla_deadline_at=?,
				executor_role=?, executor_demoted_to=?, title=?, repo=?, branch=?, marker=?, head_sha=?, started_at=?, ended_at=?, updated_at=?, metadata_json=?
				WHERE task_id=? AND state=?`,
				merged.TraceID, merged.Source, merged.LaneID, merged.SessionID, merged.InstanceID,
				to, claimHash, claimOwnerNow, claimExp, curEpoch, merged.SLADeadlineAt,
				merged.ExecutorRole, merged.ExecutorDemotedTo, merged.Title, merged.Repo, merged.Branch, merged.Marker, merged.HeadSHA,
				startedAt, endedAt, stepUpdated, merged.MetadataJSON, existing.TaskID, from)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n != 1 {
				return fmt.Errorf("%w: task %s observation raced", ErrConflict, existing.TaskID)
			}
			if err := appendTaskEventTx(ctx, tx, existing.TaskID, TaskEventObserved, from, to, merged.Source, "observed lane state", taskEventPayload(map[string]any{
				"lane_id": merged.LaneID, "state": to, "epoch": curEpoch,
			}), stepUpdated); err != nil {
				return err
			}
			events++
			current.State = to
		}
		result = TaskWriteResult{Changed: true, EventsAppended: events}
		return nil
	})
	return result, err
}

func (s *Store) queryStringColumn(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) ReconcileTasks(ctx context.Context) (TaskReconcileResult, error) {
	now := s.nowMS()
	res := TaskReconcileResult{}
	states := taskStatesSQLList()
	nonLegacy := `task_id IS NOT NULL AND task_id <> ''`
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&res.Tasks); err != nil {
		return res, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events`).Scan(&res.Events); err != nil {
		return res, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE `+nonLegacy+` AND state IN ('claimed','running') AND claim_token_hash <> ''`).Scan(&res.ActiveClaims); err != nil {
		return res, err
	}
	var err error
	if res.ExpiredClaims, err = s.queryStringColumn(ctx, `SELECT task_id FROM tasks WHERE `+nonLegacy+` AND state IN ('claimed','running') AND claim_expires_at > 0 AND claim_expires_at <= ? ORDER BY task_id`, now); err != nil {
		return res, err
	}
	if res.SLAOverdue, err = s.queryStringColumn(ctx, `SELECT task_id FROM tasks WHERE `+nonLegacy+` AND state IN (`+states+`) AND sla_deadline_at > 0 AND sla_deadline_at <= ? AND state <> 'done' ORDER BY task_id`, now); err != nil {
		return res, err
	}
	if res.RunningWithoutClaim, err = s.queryStringColumn(ctx, `SELECT task_id FROM tasks WHERE `+nonLegacy+` AND state IN ('claimed','running') AND claim_token_hash = '' ORDER BY task_id`); err != nil {
		return res, err
	}
	if res.MissingTaskEvents, err = s.queryStringColumn(ctx, `SELECT t.task_id FROM tasks t WHERE t.`+nonLegacy+` AND t.state IN (`+states+`) AND NOT EXISTS (SELECT 1 FROM task_events e WHERE e.task_id=t.task_id) ORDER BY t.task_id`); err != nil {
		return res, err
	}
	if res.StateMismatches, err = s.queryStringColumn(ctx, `SELECT t.task_id || ':state=' || t.state || ',event=' || COALESCE((SELECT e.to_state FROM task_events e WHERE e.task_id=t.task_id ORDER BY e.event_id DESC LIMIT 1),'')
		FROM tasks t WHERE t.`+nonLegacy+` AND t.state IN (`+states+`) AND EXISTS (SELECT 1 FROM task_events e WHERE e.task_id=t.task_id)
		AND COALESCE((SELECT e.to_state FROM task_events e WHERE e.task_id=t.task_id ORDER BY e.event_id DESC LIMIT 1),'') <> t.state
		ORDER BY t.task_id`); err != nil {
		return res, err
	}
	if res.OrphanEvents, err = s.queryStringColumn(ctx, `SELECT DISTINCT e.task_id FROM task_events e WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.task_id=e.task_id) ORDER BY e.task_id`); err != nil {
		return res, err
	}
	if res.InvalidStates, err = s.queryStringColumn(ctx, `SELECT task_id || ':state=' || state FROM tasks WHERE `+nonLegacy+` AND state NOT IN (`+states+`,'starting','active','completed','failed','cancelled','unknown') ORDER BY task_id`); err != nil {
		return res, err
	}
	if res.MissingLaneTasks, err = s.queryStringColumn(ctx, `SELECT l.lane_id FROM lanes l WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.lane_id=l.lane_id AND t.`+nonLegacy+` AND t.state IN (`+states+`)) ORDER BY l.lane_id`); err != nil {
		return res, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.lane_id, COALESCE(l.state,''), COALESCE(t.task_id,''), COALESCE(t.state,'')
		FROM lanes l JOIN tasks t ON t.lane_id=l.lane_id
		WHERE t.`+nonLegacy+` AND t.state IN (`+states+`)
		ORDER BY l.lane_id, t.task_id`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var laneID, laneState, taskID, taskState string
		if err := rows.Scan(&laneID, &laneState, &taskID, &taskState); err != nil {
			rows.Close()
			return res, err
		}
		mapped := TaskStateFromLane(laneState)
		if mapped == "" {
			continue
		}
		ti, mi := TaskStateIndex(taskState), TaskStateIndex(mapped)
		if ti < 0 || mi < 0 {
			continue
		}
		if ti < mi {
			res.LaneStateMismatches = append(res.LaneStateMismatches, fmt.Sprintf("%s:lane=%s,task=%s", laneID, laneState, taskState))
		}
	}
	if err := rows.Close(); err != nil {
		return res, err
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	sort.Strings(res.LaneStateMismatches)
	res.OK = len(res.ExpiredClaims) == 0 && len(res.SLAOverdue) == 0 &&
		len(res.RunningWithoutClaim) == 0 && len(res.MissingTaskEvents) == 0 &&
		len(res.StateMismatches) == 0 && len(res.OrphanEvents) == 0 &&
		len(res.MissingLaneTasks) == 0 && len(res.LaneStateMismatches) == 0 &&
		len(res.InvalidStates) == 0 && len(res.Errors) == 0
	return res, nil
}

func (s *Store) TaskPlanItems(ctx context.Context, opts TaskPlanOptions) ([]TaskPlanItem, error) {
	var where []string
	var args []any
	where = append(where, `task_id IS NOT NULL AND task_id <> ''`)
	where = append(where, `state IN (`+taskStatesSQLList()+`)`)
	if opts.State != "" {
		where = append(where, `state = ?`)
		args = append(args, opts.State)
	}
	if opts.OpenOnly {
		where = append(where, `state <> 'done'`)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskSelectExpr+` FROM tasks WHERE `+strings.Join(where, " AND ")+` ORDER BY created_at ASC, task_id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TaskPlanItem{}
	for rows.Next() {
		t, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		title := firstTaskText(t.Title, t.Marker, t.PromptRef, t.TaskID)
		title = strings.Join(strings.Fields(title), " ")
		if len(title) > 200 {
			title = title[:200]
		}
		items = append(items, TaskPlanItem{
			TaskID: t.TaskID, Title: title, State: t.State, Owner: t.ClaimOwner,
			Epoch: t.Epoch, SLADeadlineAt: t.SLADeadlineAt,
			ExecutorRole: t.ExecutorRole, DemotedTo: t.ExecutorDemotedTo,
			Done: t.State == TaskStateDone,
		})
	}
	return items, rows.Err()
}

// ExportTaskPlan renders a deterministic PLAN-style markdown checklist view
// straight from the DB task tables. Secrets/claim hashes are never exported.
func (s *Store) ExportTaskPlan(ctx context.Context, opts TaskPlanOptions) (string, error) {
	items, err := s.TaskPlanItems(ctx, opts)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Bridge Task Plan (DB export)\n\n")
	b.WriteString("Source: task/task_events state machine\n\n")
	for _, it := range items {
		box := "[ ]"
		if it.Done {
			box = "[x]"
		}
		fmt.Fprintf(&b, "- %s %s — state=%s task_id=%s epoch=%d", box, it.Title, it.State, it.TaskID, it.Epoch)
		if it.Owner != "" {
			fmt.Fprintf(&b, " owner=%s", it.Owner)
		}
		if it.SLADeadlineAt > 0 {
			fmt.Fprintf(&b, " sla_deadline_at=%s", time.UnixMilli(it.SLADeadlineAt).UTC().Format(time.RFC3339))
		}
		if it.DemotedTo != "" {
			fmt.Fprintf(&b, " executor_demoted_to=%s", it.DemotedTo)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
