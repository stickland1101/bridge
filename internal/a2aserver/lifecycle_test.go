package a2aserver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func taskText(task *a2a.Task) string {
	var b strings.Builder
	for _, artifact := range task.Artifacts {
		for _, part := range artifact.Parts {
			b.WriteString(part.Text())
		}
	}
	return b.String()
}

func TestSendMessageCompletesWithArtifact(t *testing.T) {
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(replyText("hello from the fake ACP")))

	task := sendText(t, rt, "say hello", "")
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", task.Status.State)
	}
	if task.ID == "" || task.ContextID == "" {
		t.Fatalf("task identity missing: id=%q context=%q", task.ID, task.ContextID)
	}
	if got := taskText(task); !strings.Contains(got, "hello from the fake ACP") {
		t.Errorf("artifact text = %q, want the agent reply", got)
	}
	if !rt.snaps.has(SnapshotTaskCompleted) {
		t.Errorf("snapshots = %v, want %q", rt.snaps.seen(), SnapshotTaskCompleted)
	}
}

// TestTerminalTaskRefusesContinuationNewTaskSameContext covers the design rule:
// a terminal task is immutable, but the same context can host a new task
// (a new ACP turn) reusing the existing ACP session.
func TestTerminalTaskRefusesContinuationNewTaskSameContext(t *testing.T) {
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(replyText("done")))
	ctx := context.Background()

	first := sendText(t, rt, "first turn", "")
	if first.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("first state = %s, want completed", first.Status.State)
	}

	_, err := rt.client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: userMsg("continue the finished task", first.ContextID, first.ID),
	})
	if err == nil {
		t.Fatalf("continuing a terminal task succeeded, want error")
	}
	if !errors.Is(err, a2a.ErrUnsupportedOperation) {
		t.Fatalf("error = %v, want ErrUnsupportedOperation", err)
	}

	stored, err := rt.client.GetTask(ctx, &a2a.GetTaskRequest{ID: first.ID})
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if stored.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("terminal task changed state after refused resume: %s", stored.Status.State)
	}

	second := sendText(t, rt, "second turn", first.ContextID)
	if second.ID == first.ID {
		t.Fatalf("new turn reused terminal task id %s", first.ID)
	}
	if second.ContextID != first.ContextID {
		t.Fatalf("new task context = %q, want %q", second.ContextID, first.ContextID)
	}
	if second.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("second state = %s, want completed", second.Status.State)
	}
	if got := rt.runner.ensures(); got != 1 {
		t.Errorf("EnsureSession calls = %d, want 1 (ACP session reused across turns)", got)
	}
}

// TestInputRequiredResumeKeepsTask covers INPUT_REQUIRED ↔ ACP
// session/request_permission and the DataPart{"resume":...} resumption path.
func TestInputRequiredResumeKeepsTask(t *testing.T) {
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(pauseForPermission()))
	ctx := context.Background()

	paused := sendText(t, rt, "run the tests", "")
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", paused.Status.State)
	}
	if !hasResumePart(paused.Status.Message) {
		t.Errorf("input-required status message has no DataPart resume payload: %+v", paused.Status.Message)
	}
	if !rt.snaps.has(SnapshotInputRequired) {
		t.Errorf("snapshots = %v, want %q", rt.snaps.seen(), SnapshotInputRequired)
	}

	resume := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart(map[string]any{
		"resume": map[string]any{"permissionId": "perm-1", "decision": "allow"},
	}))
	resume.TaskID = paused.ID
	resume.ContextID = paused.ContextID
	res, err := rt.client.SendMessage(ctx, &a2a.SendMessageRequest{Message: resume})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	finished, ok := res.(*a2a.Task)
	if !ok {
		t.Fatalf("resume returned %T, want *a2a.Task", res)
	}
	if finished.ID != paused.ID {
		t.Fatalf("resume produced task %s, want the paused task %s", finished.ID, paused.ID)
	}
	if finished.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("resumed state = %s, want completed", finished.Status.State)
	}
	if got := taskText(finished); !strings.Contains(got, "approved") {
		t.Errorf("resumed artifact text = %q, want the post-approval reply", got)
	}
	if got := rt.runner.ensures(); got != 1 {
		t.Errorf("EnsureSession calls = %d, want 1", got)
	}
	if !rt.snaps.has(SnapshotTaskCompleted) {
		t.Errorf("snapshots = %v, want %q", rt.snaps.seen(), SnapshotTaskCompleted)
	}
}

func hasResumePart(m *a2a.Message) bool {
	if m == nil {
		return false
	}
	for _, part := range m.Parts {
		if data, ok := part.Data().(map[string]any); ok {
			if _, ok := data["resume"]; ok {
				return true
			}
		}
	}
	return false
}
