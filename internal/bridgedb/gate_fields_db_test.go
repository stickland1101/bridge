package bridgedb

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Gate fields DB persistence (plan-67a69318-bridgedb-fields successor):
// tasks.gate_executor_capability column + TaskCreate/scan/insert wiring.
// S1 happy: declared capability+parent roundtrip via CreateTask/GetTask/ListTasks and raw column.
// S2 boundary: undeclared fields stay NULL (missing != ''), read back empty.
// S3 error: invalid capability / self-parent rejected at CreateTask, no row written.
// S4 wiring: persisted task passes ValidateGateReachabilityFields; migration ledger row present.
// S5 regression: reopening the same DB re-applies nothing and keeps the column+values.
func TestGateFieldsDBPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bridge.db")
	s, err := Open(ctx, Options{Path: path, Role: "dash", Source: SourceBridge})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// S1 happy
	created, err := s.CreateTask(ctx, TaskCreate{
		TaskID: "gate-db-1", Source: "test", State: TaskStateQueued,
		GateExecutorCapability: "actions", ParentTaskID: "gate-db-0",
	})
	if err != nil {
		t.Fatalf("S1 CreateTask: %v", err)
	}
	if created.GateExecutorCapability != "actions" || created.ParentTaskID != "gate-db-0" {
		t.Fatalf("S1 created fields=%q/%q", created.GateExecutorCapability, created.ParentTaskID)
	}
	got, err := s.GetTask(ctx, "gate-db-1")
	if err != nil {
		t.Fatalf("S1 GetTask: %v", err)
	}
	if got.GateExecutorCapability != "actions" || got.ParentTaskID != "gate-db-0" {
		t.Fatalf("S1 GetTask fields=%q/%q", got.GateExecutorCapability, got.ParentTaskID)
	}
	var rawCap, rawParent any
	if err := s.db.QueryRowContext(ctx,
		`SELECT gate_executor_capability, parent_task_id FROM tasks WHERE task_id='gate-db-1'`,
	).Scan(&rawCap, &rawParent); err != nil {
		t.Fatalf("S1 raw columns: %v", err)
	}
	if rawCap != "actions" || rawParent != "gate-db-0" {
		t.Fatalf("S1 raw=%v/%v", rawCap, rawParent)
	}
	list, err := s.ListTasks(ctx, TaskFilter{})
	if err != nil {
		t.Fatalf("S1 ListTasks: %v", err)
	}
	found := false
	for _, tk := range list {
		if tk.TaskID == "gate-db-1" && tk.GateExecutorCapability == "actions" && tk.ParentTaskID == "gate-db-0" {
			found = true
		}
	}
	if !found {
		t.Fatalf("S1 ListTasks missing persisted gate fields: %+v", list)
	}
	// S4 wiring
	if v := ValidateGateReachabilityFields(got); len(v) != 0 {
		t.Fatalf("S4 persisted task violations=%v", v)
	}
	var ledger int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE name LIKE '%gate_executor_capability%'`,
	).Scan(&ledger); err != nil || ledger != 1 {
		t.Fatalf("S4 migration ledger rows=%d err=%v", ledger, err)
	}

	// S2 boundary: undeclared stays NULL, reads back empty (old callers unchanged).
	if _, err := s.CreateTask(ctx, TaskCreate{TaskID: "gate-db-2", Source: "test", State: TaskStateQueued}); err != nil {
		t.Fatalf("S2 CreateTask: %v", err)
	}
	var nullCap, nullParent any
	if err := s.db.QueryRowContext(ctx,
		`SELECT gate_executor_capability, parent_task_id FROM tasks WHERE task_id='gate-db-2'`,
	).Scan(&nullCap, &nullParent); err != nil {
		t.Fatalf("S2 raw columns: %v", err)
	}
	if nullCap != nil || nullParent != nil {
		t.Fatalf("S2 undeclared must be NULL, got %v/%v", nullCap, nullParent)
	}
	got2, err := s.GetTask(ctx, "gate-db-2")
	if err != nil || got2.GateExecutorCapability != "" || got2.ParentTaskID != "" {
		t.Fatalf("S2 GetTask=%+v err=%v", got2, err)
	}

	// S3 error: invalid declared values rejected, no row.
	for _, in := range []TaskCreate{
		{TaskID: "gate-db-bad1", Source: "test", State: TaskStateQueued, GateExecutorCapability: "bogus"},
		{TaskID: "gate-db-bad2", Source: "test", State: TaskStateQueued, ParentTaskID: "gate-db-bad2"},
	} {
		if _, err := s.CreateTask(ctx, in); err == nil {
			t.Fatalf("S3 CreateTask %+v must fail", in)
		} else if !strings.Contains(err.Error(), "invalid_gate_executor_capability") &&
			!strings.Contains(err.Error(), "self_parent_task") {
			t.Fatalf("S3 error must name violation, got %v", err)
		}
		if _, err := s.GetTask(ctx, in.TaskID); err == nil {
			t.Fatalf("S3 rejected task %s must not persist", in.TaskID)
		}
	}

	// S5 regression: reopen same DB, values survive, no duplicate-column failure.
	if err := s.Close(); err != nil {
		t.Fatalf("S5 Close: %v", err)
	}
	s2, err := Open(ctx, Options{Path: path, Role: "dash", Source: SourceBridge})
	if err != nil {
		t.Fatalf("S5 reopen: %v", err)
	}
	defer s2.Close()
	got3, err := s2.GetTask(ctx, "gate-db-1")
	if err != nil || got3.GateExecutorCapability != "actions" || got3.ParentTaskID != "gate-db-0" {
		t.Fatalf("S5 reopened GetTask=%+v err=%v", got3, err)
	}
}
