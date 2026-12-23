package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTaskTestStoreAt(t *testing.T, now *time.Time) *Store {
	t.Helper()
	st, err := Open(context.Background(), Options{
		Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "task-test",
		Now: func() time.Time { return *now },
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func openTaskTestStore(t *testing.T) *Store {
	t.Helper()
	now := time.UnixMilli(1700000000000).UTC()
	return openTaskTestStoreAt(t, &now)
}

func TestTaskStateMachineClaimFencingAndEvents(t *testing.T) {
	ctx := context.Background()
	st := openTaskTestStore(t)
	now := time.UnixMilli(1700000000000).UTC()
	task, err := st.CreateTask(ctx, TaskCreate{
		TaskID: "task-sm-1", Title: "state machine smoke", LaneID: "lane-sm-1",
		SLADeadlineAt: now.Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if task.State != TaskStateQueued || task.Epoch != 0 || task.TaskID != "task-sm-1" {
		t.Fatalf("created task = %+v", task)
	}
	claim, err := st.ClaimTask(ctx, task.TaskID, "worker-a", time.Minute)
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if claim.Token == "" || claim.TokenHash == "" || claim.Epoch != 1 || claim.Owner != "worker-a" {
		t.Fatalf("claim = %+v", claim)
	}
	if _, err := st.ClaimTask(ctx, task.TaskID, "worker-b", time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("second claim err=%v want ErrConflict", err)
	}
	if _, err := st.StartTask(ctx, task.TaskID, "worker-a", "wrong-token", claim.Epoch); !errors.Is(err, ErrStaleEpoch) && !errors.Is(err, ErrConflict) {
		t.Fatalf("start with wrong token err=%v want stale/conflict", err)
	}
	if _, err := st.StartTask(ctx, task.TaskID, "worker-a", claim.Token, claim.Epoch+1); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("start with wrong epoch err=%v want ErrStaleEpoch", err)
	}
	running, err := st.StartTask(ctx, task.TaskID, "worker-a", claim.Token, claim.Epoch)
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	if running.State != TaskStateRunning || running.ClaimTokenHash == "" || running.ClaimOwner != "worker-a" {
		t.Fatalf("running task = %+v", running)
	}
	if _, err := st.TransitionTask(ctx, task.TaskID, TaskStateSettled, "worker-a", claim.Token, claim.Epoch-1, "old epoch"); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("stale epoch transition err=%v want ErrStaleEpoch", err)
	}
	settled, err := st.TransitionTask(ctx, task.TaskID, TaskStateSettled, "worker-a", claim.Token, claim.Epoch, "settled")
	if err != nil {
		t.Fatalf("transition settled: %v", err)
	}
	if settled.State != TaskStateSettled || settled.ClaimTokenHash != "" || settled.ClaimOwner != "" || settled.Epoch != claim.Epoch {
		t.Fatalf("settled task = %+v", settled)
	}
	for _, next := range []string{TaskStateMerged, TaskStateDeployed, TaskStateCanary, TaskStateDone} {
		if _, err := st.TransitionTask(ctx, task.TaskID, next, "", "", claim.Epoch, "advance "+next); err != nil {
			t.Fatalf("transition %s: %v", next, err)
		}
	}
	events, err := st.ListTaskEvents(ctx, task.TaskID, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 8 {
		t.Fatalf("events=%d want 8: %+v", len(events), events)
	}
	if events[0].Kind != TaskEventCreated || events[0].FromState != "" || events[0].ToState != TaskStateQueued ||
		events[len(events)-1].ToState != TaskStateDone {
		t.Fatalf("bad event history first=%+v last=%+v", events[0], events[len(events)-1])
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE task_events SET kind='tampered' WHERE task_id=?`, task.TaskID); err == nil {
		t.Fatal("task_events UPDATE must be blocked by append-only trigger")
	}
	if _, err := st.SQL().ExecContext(ctx, `DELETE FROM task_events WHERE task_id=?`, task.TaskID); err == nil {
		t.Fatal("task_events DELETE must be blocked by append-only trigger")
	}

	// Invalid state jump is rejected.
	if _, err := st.CreateTask(ctx, TaskCreate{TaskID: "task-sm-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionTask(ctx, "task-sm-2", TaskStateMerged, "", "", 0, "skip"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("skip transition err=%v want ErrInvalidTransition", err)
	}

	// Unique active claim is enforced at the DB level.
	if _, err := st.CreateTask(ctx, TaskCreate{TaskID: "task-sm-3"}); err != nil {
		t.Fatal(err)
	}
	c2, err := st.ClaimTask(ctx, "task-sm-2", "worker-c", time.Minute)
	if err != nil {
		t.Fatalf("claim task2: %v", err)
	}
	c3, err := st.ClaimTask(ctx, "task-sm-3", "worker-d", time.Minute)
	if err != nil {
		t.Fatalf("claim task3: %v", err)
	}
	if c2.TokenHash == c3.TokenHash {
		t.Fatalf("distinct claims share token hash %q", c2.TokenHash)
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE tasks SET claim_token_hash=? WHERE task_id=?`, c2.TokenHash, "task-sm-3"); err == nil {
		t.Fatal("unique active claim index must reject duplicate active claim hash")
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE tasks SET state='running', claim_token_hash='' WHERE task_id=?`, "task-sm-1"); err == nil {
		t.Fatal("running-requires-claim trigger must reject empty claim")
	}
}

func TestTaskReapExpiredClaimsAndPlanExport(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1700000000000).UTC()
	st := openTaskTestStoreAt(t, &now)
	if _, err := st.CreateTask(ctx, TaskCreate{TaskID: "task-exp-1", Title: "expiring"}); err != nil {
		t.Fatal(err)
	}
	claim, err := st.ClaimTask(ctx, "task-exp-1", "worker-exp", 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	reaped, err := st.ReapExpiredTaskClaims(ctx)
	if err != nil {
		t.Fatalf("reap expired: %v", err)
	}
	if len(reaped) != 1 || reaped[0].TaskID != "task-exp-1" || reaped[0].Owner != "worker-exp" {
		t.Fatalf("reaped = %+v", reaped)
	}
	task, err := st.GetTask(ctx, "task-exp-1")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != TaskStateQueued || task.ClaimTokenHash != "" || task.Epoch <= claim.Epoch {
		t.Fatalf("task after reap = %+v (claim=%+v)", task, claim)
	}
	if _, err := st.StartTask(ctx, "task-exp-1", "worker-exp", claim.Token, claim.Epoch); err == nil {
		t.Fatal("old expired claim token must not start the task after reap")
	}

	// Executor demotion field records background/attachment and appends history.
	demoted, err := st.DemoteExecutorTask(ctx, "task-exp-1", "attachment", "executor demoted to attachment")
	if err != nil {
		t.Fatalf("demote: %v", err)
	}
	if demoted.ExecutorRole != "attachment" || demoted.ExecutorDemotedTo != "attachment" {
		t.Fatalf("demoted task = %+v", demoted)
	}
	if _, err := st.DemoteExecutorTask(ctx, "task-exp-1", "bogus", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid demotion err=%v want ErrInvalid", err)
	}
	plan, err := st.ExportTaskPlan(ctx, TaskPlanOptions{})
	if err != nil {
		t.Fatalf("export plan: %v", err)
	}
	if !strings.Contains(plan, "- [ ]") || !strings.Contains(plan, "task-exp-1") || !strings.Contains(plan, "queued") {
		t.Fatalf("plan export missing queued task:\n%s", plan)
	}
}

func TestTaskObservationIdempotentMonotonicAndReconcile(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1000).UTC()
	st := openTaskTestStoreAt(t, &now)
	if _, err := st.SQL().ExecContext(ctx,
		`INSERT INTO lanes(lane_id,state,source,created_at,updated_at) VALUES(?,?,?,?,?)`,
		"lane-task-1", "running", "bridge", 1000, 1000); err != nil {
		t.Fatalf("seed lane: %v", err)
	}
	obs := TaskObservation{
		Task: Task{
			TaskID: "lane-task-1", TraceID: "lane-task-1", LaneID: "lane-task-1",
			Source: TaskSourceOwner, Title: "lane task 1", State: TaskStateRunning,
			CreatedAt: 1000, UpdatedAt: 1000, StartedAt: 1000, MetadataJSON: `{"model":"pi"}`,
		},
		NowMS: 1000,
	}
	first, err := st.RecordTaskObservation(ctx, obs)
	if err != nil {
		t.Fatalf("first observation: %v", err)
	}
	if !first.Created || !first.Changed || first.EventsAppended != 1 {
		t.Fatalf("first result = %+v", first)
	}
	second, err := st.RecordTaskObservation(ctx, obs)
	if err != nil {
		t.Fatalf("replay observation: %v", err)
	}
	if second.Created || second.Changed || second.EventsAppended != 0 {
		t.Fatalf("replay must be idempotent: %+v", second)
	}
	rec, err := st.ReconcileTasks(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !rec.OK {
		t.Fatalf("reconcile want OK: %+v", rec)
	}
	// Lane advances to settled: task follows with an append-only event.
	obs.Task.State = TaskStateSettled
	obs.Task.UpdatedAt = 2000
	obs.NowMS = 2000
	third, err := st.RecordTaskObservation(ctx, obs)
	if err != nil {
		t.Fatalf("settle observation: %v", err)
	}
	if third.Created || !third.Changed || third.EventsAppended != 1 {
		t.Fatalf("settle result = %+v", third)
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE lanes SET state='settled' WHERE lane_id=?`, "lane-task-1"); err != nil {
		t.Fatal(err)
	}
	task, err := st.GetTask(ctx, "lane-task-1")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != TaskStateSettled || task.ClaimTokenHash != "" || task.UpdatedAt != 2000 {
		t.Fatalf("settled task = %+v", task)
	}
	// Stale observation cannot regress state or timestamps.
	obs.Task.State = TaskStateRunning
	obs.Task.UpdatedAt = 1500
	stale, err := st.RecordTaskObservation(ctx, obs)
	if err != nil {
		t.Fatalf("stale observation: %v", err)
	}
	if stale.Changed || stale.EventsAppended != 0 {
		t.Fatalf("stale observation changed task: %+v", stale)
	}
	rec, err = st.ReconcileTasks(ctx)
	if err != nil || !rec.OK {
		t.Fatalf("reconcile after settle rec=%+v err=%v", rec, err)
	}
	// Advance lane to deployed and detect mismatch before task materialization.
	if _, err := st.SQL().ExecContext(ctx, `UPDATE lanes SET state='deployed' WHERE lane_id=?`, "lane-task-1"); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcileTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec.OK || len(rec.LaneStateMismatches) == 0 {
		t.Fatalf("expected lane/task mismatch, got %+v", rec)
	}
	// Bring task to done via observation and check checked PLAN export.
	obs.Task.State = TaskStateDone
	obs.Task.UpdatedAt = 3000
	obs.NowMS = 3000
	if _, err := st.RecordTaskObservation(ctx, obs); err != nil {
		t.Fatalf("done observation: %v", err)
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE lanes SET state='abandoned' WHERE lane_id=?`, "lane-task-1"); err != nil {
		t.Fatal(err)
	}
	rec, err = st.ReconcileTasks(ctx)
	if err != nil || !rec.OK {
		t.Fatalf("reconcile after done rec=%+v err=%v", rec, err)
	}
	plan, err := st.ExportTaskPlan(ctx, TaskPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "- [x]") || !strings.Contains(plan, "done") {
		t.Fatalf("plan export should mark done checked:\n%s", plan)
	}
}
