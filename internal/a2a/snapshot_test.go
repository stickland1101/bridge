package a2a

import (
	"context"
	"errors"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

type recordingSnapshotter struct {
	calls []SnapshotReason
	tasks []a2a.TaskID
}

func (r *recordingSnapshotter) Snapshot(_ context.Context, taskID a2a.TaskID, reason SnapshotReason) error {
	r.calls = append(r.calls, reason)
	r.tasks = append(r.tasks, taskID)
	return nil
}

func TestSnapshotReasonsAndHooks(t *testing.T) {
	r := &recordingSnapshotter{}
	ctx := context.Background()
	for _, reason := range []SnapshotReason{SnapshotInputRequired, SnapshotTaskCompleted, SnapshotPeriodic} {
		if err := TriggerSnapshot(ctx, r, "task-1", reason); err != nil {
			t.Fatalf("%s: %v", reason, err)
		}
	}
	if len(r.calls) != 3 {
		t.Fatalf("calls %+v", r.calls)
	}
	if r.calls[0] != SnapshotInputRequired || r.calls[1] != SnapshotTaskCompleted || r.calls[2] != SnapshotPeriodic {
		t.Fatalf("order %+v", r.calls)
	}

	wantHooks := map[SnapshotReason]string{
		SnapshotInputRequired: HookSnapshotInputRequired,
		SnapshotTaskCompleted: HookSnapshotTaskCompleted,
		SnapshotPeriodic:      HookSnapshotPeriodic,
	}
	for reason, want := range wantHooks {
		got, err := reason.HookName()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("hook for %s = %q, want %q", reason, got, want)
		}
	}
}

func TestSnapshotRejectsInvalidInput(t *testing.T) {
	r := &recordingSnapshotter{}
	ctx := context.Background()
	if err := TriggerSnapshot(ctx, r, "t", SnapshotReason("sometimes")); !errors.Is(err, ErrInvalidSnapshotReason) {
		t.Fatalf("invalid reason: %v", err)
	}
	if err := TriggerSnapshot(ctx, nil, "t", SnapshotPeriodic); err == nil {
		t.Fatal("nil snapshotter accepted")
	}
	if err := TriggerSnapshot(ctx, r, "", SnapshotPeriodic); err == nil {
		t.Fatal("empty task accepted")
	}
	if len(r.calls) != 0 {
		t.Fatalf("unexpected calls %+v", r.calls)
	}
}
