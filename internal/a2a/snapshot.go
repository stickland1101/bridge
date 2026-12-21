package a2a

import (
	"context"
	"errors"
	"fmt"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// SnapshotReason identifies one of the three snapshot points. A snapshot is a
// manifest plus the artifacts needed to rebuild the workspace on another
// runtime after eviction or rotation.
type SnapshotReason string

const (
	// SnapshotInputRequired fires when a task enters TASK_STATE_INPUT_REQUIRED
	// (ACP session/request_permission or a clarifying question). Call the
	// Snapshotter before returning the interrupted task to the client so the
	// paused state survives a runtime loss.
	SnapshotInputRequired SnapshotReason = "input_required"

	// SnapshotTaskCompleted fires on every terminal transition (completed,
	// failed, canceled or rejected) before the runtime is released, so the
	// final tree is retrievable after rotation.
	SnapshotTaskCompleted SnapshotReason = "task_completed"

	// SnapshotPeriodic fires on a timer for long-running tasks. The policy is
	// owned by the caller (cmd/acp-remote); this package only defines the hook.
	SnapshotPeriodic SnapshotReason = "periodic"
)

// Hook names are the stable identifiers other packages use when wiring the
// three snapshot points.
const (
	HookSnapshotInputRequired = "a2a.snapshot.input_required"
	HookSnapshotTaskCompleted = "a2a.snapshot.task_completed"
	HookSnapshotPeriodic      = "a2a.snapshot.periodic"
)

var ErrInvalidSnapshotReason = errors.New("a2a: unknown snapshot reason")

// Validate reports whether r is one of the three defined snapshot points.
func (r SnapshotReason) Validate() error {
	switch r {
	case SnapshotInputRequired, SnapshotTaskCompleted, SnapshotPeriodic:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidSnapshotReason, string(r))
	}
}

// HookName returns the stable hook identifier for r.
func (r SnapshotReason) HookName() (string, error) {
	switch r {
	case SnapshotInputRequired:
		return HookSnapshotInputRequired, nil
	case SnapshotTaskCompleted:
		return HookSnapshotTaskCompleted, nil
	case SnapshotPeriodic:
		return HookSnapshotPeriodic, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidSnapshotReason, string(r))
	}
}

// Snapshotter is implemented by the artifact-sync side and called from the ACP
// main loop at the three snapshot points. It must be idempotent: overlapping
// snapshots for the same task are allowed.
type Snapshotter interface {
	Snapshot(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) error
}

// TriggerSnapshot is the single call site helper for the three hooks. It
// rejects reasons outside the defined set so a typo cannot silently skip a
// snapshot.
func TriggerSnapshot(ctx context.Context, s Snapshotter, taskID a2a.TaskID, reason SnapshotReason) error {
	if s == nil {
		return errors.New("a2a: nil snapshotter")
	}
	if err := reason.Validate(); err != nil {
		return err
	}
	if taskID == "" {
		return errors.New("a2a: snapshot requires a task ID")
	}
	return s.Snapshot(ctx, taskID, reason)
}
