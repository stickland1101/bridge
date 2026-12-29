package bridgedb

import (
	"context"
	"testing"
)

// plan67 struct wiring: disposition fields roundtrip through Create/Get,
// side states are valid task states but off the main chain order.
func TestTaskGateFieldsRoundtrip(t *testing.T) {
	st := openTest(t, t.TempDir(), "bridge", SourceBridge)
	ctx := context.Background()
	created, err := st.CreateTask(ctx, TaskCreate{
		TaskID: "gate-fields-1", Title: "x", State: TaskStateBlocked,
		ParentTaskID: "parent-1", ActionKind: TaskActionHuman, Priority: "P0",
		GateExecutorCapability: "ssh", FrozenReason: "gate unreachable",
		GateTTLAt: 123456789, GateEvidenceSource: "probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ParentTaskID != "parent-1" || created.ActionKind != TaskActionHuman ||
		created.Priority != "P0" || created.GateExecutorCapability != "ssh" ||
		created.FrozenReason != "gate unreachable" || created.GateTTLAt != 123456789 ||
		created.GateEvidenceSource != "probe" || created.State != TaskStateBlocked {
		t.Fatalf("roundtrip mismatch: %+v", created)
	}
	got, err := st.GetTask(ctx, "gate-fields-1")
	if err != nil || got.GateExecutorCapability != "ssh" || got.ParentTaskID != "parent-1" {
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
