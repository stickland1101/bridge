package a2aserver

import (
	"context"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
)

type recordBridgeSnapshotter struct {
	reasons []bridgea2a.SnapshotReason
}

func (r *recordBridgeSnapshotter) Snapshot(_ context.Context, _ a2a.TaskID, reason bridgea2a.SnapshotReason) error {
	r.reasons = append(r.reasons, reason)
	return nil
}

func TestAdaptSnapshotterForwardsReasons(t *testing.T) {
	rec := &recordBridgeSnapshotter{}
	adapted := AdaptSnapshotter(rec)
	if adapted == nil {
		t.Fatal("AdaptSnapshotter(non-nil) = nil")
	}
	for _, reason := range []SnapshotReason{SnapshotInputRequired, SnapshotTaskCompleted, SnapshotPeriodic} {
		if err := adapted.Snapshot(context.Background(), "task-1", reason); err != nil {
			t.Fatalf("Snapshot(%q): %v", reason, err)
		}
	}
	want := []bridgea2a.SnapshotReason{
		bridgea2a.SnapshotInputRequired,
		bridgea2a.SnapshotTaskCompleted,
		bridgea2a.SnapshotPeriodic,
	}
	if len(rec.reasons) != len(want) {
		t.Fatalf("reasons = %v, want %v", rec.reasons, want)
	}
	for i, w := range want {
		if rec.reasons[i] != w {
			t.Errorf("reasons[%d] = %q, want %q", i, rec.reasons[i], w)
		}
	}
}

func TestAdaptSnapshotterNilStaysNil(t *testing.T) {
	if got := AdaptSnapshotter(nil); got != nil {
		t.Errorf("AdaptSnapshotter(nil) = %T, want nil", got)
	}
}
