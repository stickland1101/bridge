package a2aserver

import (
	"context"

	"github.com/a2aproject/a2a-go/v2/a2a"
	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
)

// AdaptSnapshotter wraps an artifact-sync Snapshotter as an a2aserver
// Snapshotter so the executor can invoke the three snapshot points
// (input_required / task_completed / periodic) on it. The two SnapshotReason
// types are distinct named string types with identical values, so the
// conversion is a plain string cast. A nil Snapshotter stays nil, which the
// executor reads as "snapshots disabled".
func AdaptSnapshotter(s bridgea2a.Snapshotter) Snapshotter {
	if s == nil {
		return nil
	}
	return snapshotterAdapter{s: s}
}

type snapshotterAdapter struct {
	s bridgea2a.Snapshotter
}

func (ad snapshotterAdapter) Snapshot(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) error {
	return ad.s.Snapshot(ctx, taskID, bridgea2a.SnapshotReason(reason))
}
