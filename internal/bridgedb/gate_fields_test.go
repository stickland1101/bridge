package bridgedb

import (
	"context"
	"testing"
)

// S1 happy: declared capability + parent validates clean and JSON-visible fields exist.
// S2 boundary: empty capability/parent = not declared, no violation (back compat).
// S3 error: invalid capability and self-parent are itemised.
// S4 wiring: ValidateIntakeGate surfaces invalid declared capability.
// S5 regression: intake without the new fields keeps prior verdict (no new reasons).
func TestGateFieldsScenarios(t *testing.T) {
	task := Task{TaskID: "t1", GateExecutorCapability: "actions", ParentTaskID: "t0"}
	if v := ValidateGateReachabilityFields(task); len(v) != 0 { t.Fatalf("S1 %v", v) }
	if v := ValidateGateReachabilityFields(Task{TaskID: "t1"}); len(v) != 0 { t.Fatalf("S2 %v", v) }
	v := ValidateGateReachabilityFields(Task{TaskID: "t1", GateExecutorCapability: "bogus", ParentTaskID: "t1"})
	if len(v) != 2 { t.Fatalf("S3 %v", v) }
	found := false
	for _, r := range ValidateIntakeGate(IntakeGateInput{GateExecutorCapability: "bogus"}) {
		if r == "invalid_gate_executor_capability" { found = true }
	}
	if !found { t.Fatal("S4 intake wiring missing") }
	for _, r := range ValidateIntakeGate(IntakeGateInput{}) {
		if r == "invalid_gate_executor_capability" || r == "self_parent_task" { t.Fatalf("S5 %v", r) }
	}
}

// plan67 struct wiring: disposition fields roundtrip through Create/Get,
// side states are valid task states but off the main chain order.
func TestTaskGateFieldsRoundtrip(t *testing.T) {
	st := openTest(t, t.TempDir(), "bridge", SourceBridge)
	ctx := context.Background()
	created, err := st.CreateTask(ctx, TaskCreate{
		TaskID: "gate-fields-1", Title: "x", State: TaskStateBlocked,
		ParentTaskID: "parent-1", ActionKind: TaskActionHuman, Priority: "P0",
		GateExecutorCapability: "actions", FrozenReason: "gate unreachable",
		GateTTLAt: 123456789, GateEvidenceSource: "probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ParentTaskID != "parent-1" || created.ActionKind != TaskActionHuman ||
		created.Priority != "P0" || created.GateExecutorCapability != "actions" ||
		created.FrozenReason != "gate unreachable" || created.GateTTLAt != 123456789 ||
		created.GateEvidenceSource != "probe" || created.State != TaskStateBlocked {
		t.Fatalf("roundtrip mismatch: %+v", created)
	}
	got, err := st.GetTask(ctx, "gate-fields-1")
	if err != nil || got.GateExecutorCapability != "actions" || got.ParentTaskID != "parent-1" {
		t.Fatalf("get mismatch: %+v err=%v", got, err)
	}
	for _, s := range []string{TaskStateBlocked, TaskStateWaitingHuman, TaskStateException, TaskStateDeadLetter, TaskStateQueued} {
		if !IsTaskState(s) {
			t.Fatalf("IsTaskState(%q)=false", s)
		}
	}
	if len(TaskSideStates) != 4 {
		t.Fatalf("TaskSideStates=%v want 4", TaskSideStates)
	}
	if IsTaskState("bogus") {
		t.Fatal("IsTaskState(bogus)=true")
	}
	// default action kind is lane
	d, err := st.CreateTask(ctx, TaskCreate{TaskID: "gate-fields-2", Title: "y"})
	if err != nil || d.ActionKind != TaskActionLane {
		t.Fatalf("default action=%q err=%v", d.ActionKind, err)
	}
}
