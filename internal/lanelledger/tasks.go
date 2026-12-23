package lanelledger

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// materializeTasks projects reconciled lane truth into the DB-backed task
// state machine (tasks/task_events). It is the owner-side shadow real-row
// writer: the task tables become the queryable projection while tasks.jsonl
// remains the executor's legacy log (demotable to background/attachment via
// the task executor_role/executor_demoted_to fields). Re-running the same tick
// is idempotent and never fabricates merge/deploy/canary decisions.
func (l *Ledger) materializeTasks(ctx context.Context, opts ReconcileOptions, lanes []Lane) []string {
	var errs []string
	addErr := func(format string, args ...any) {
		errs = append(errs, "materialize tasks "+fmt.Sprintf(format, args...))
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	for _, lane := range lanes {
		taskID := strings.TrimSpace(lane.LaneID)
		if taskID == "" {
			continue
		}
		state := bridgedb.TaskStateFromLane(CanonicalState(lane.State))
		if state == "" {
			continue
		}
		created := firstPositive(lane.CreatedAt, lane.QueuedAt, lane.DispatchedAt, nowMS)
		updated := firstPositive(lane.UpdatedAt, lane.LastProgressAt, lane.HeartbeatAt, lane.FinishedAt, lane.SettledAt, created)
		if updated < created {
			updated = created
		}
		title := firstNonEmptyTaskText(lane.Marker, lane.Branch, lane.ExternalID, lane.TaskClass, lane.LaneID)
		task := bridgedb.Task{
			TaskID: taskID, TraceID: taskID, LaneID: lane.LaneID,
			Source: bridgedb.TaskSourceOwner, State: state,
			Title: title, Repo: lane.Repo, Branch: lane.Branch, Marker: lane.Marker, HeadSHA: lane.Head,
			CreatedAt: created, UpdatedAt: updated,
			SessionID:    lane.SessionID,
			MetadataJSON: taskMetadata(lane),
		}
		if state != bridgedb.TaskStateQueued {
			task.StartedAt = created
		}
		if _, err := l.store.RecordTaskObservation(ctx, bridgedb.TaskObservation{
			Task: task, NowMS: nowMS, ClaimOwner: "reconciler-owner",
		}); err != nil {
			addErr("lane %s: %v", lane.LaneID, err)
		}
	}
	rec, err := l.store.ReconcileTasks(ctx)
	if err != nil {
		addErr("reconcile: %v", err)
		return errs
	}
	if !rec.OK {
		addErr("reconcile tasks=%d events=%d active_claims=%d expired=%d sla_overdue=%d running_without_claim=%d missing_events=%d state_mismatches=%d orphan_events=%d missing_lane_tasks=%d lane_mismatches=%d invalid_states=%d",
			rec.Tasks, rec.Events, rec.ActiveClaims, len(rec.ExpiredClaims), len(rec.SLAOverdue),
			len(rec.RunningWithoutClaim), len(rec.MissingTaskEvents), len(rec.StateMismatches),
			len(rec.OrphanEvents), len(rec.MissingLaneTasks), len(rec.LaneStateMismatches), len(rec.InvalidStates))
	}
	return errs
}

func firstNonEmptyTaskText(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return truncate(s, 512)
		}
	}
	return ""
}

func taskMetadata(lane Lane) string {
	m := map[string]any{}
	put := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			m[k] = truncate(v, 512)
		}
	}
	put("dispatch_id", lane.DispatchID)
	put("ticket_id", lane.TicketID)
	put("session_id", lane.SessionID)
	put("model", lane.Model)
	put("task_class", lane.TaskClass)
	put("failure_class", lane.FailureClass)
	b, err := json.Marshal(m)
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}
