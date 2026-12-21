package a2a_test

import (
	"context"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/stickland1101/bridge/test/a2a/stubserver"
)

// TestSSEDisconnectRecovery covers acceptance item 4: drop the SSE stream after
// the task is accepted, then recover with SubscribeToTask and fall back to
// GetTask polling. The task must end COMPLETED, not FAILED.
func TestSSEDisconnectRecovery(t *testing.T) {
	base := t.TempDir()
	srv := startStub(t, base)
	client := dial(t, srv)

	streamCtx, streamCancel := context.WithCancel(context.Background())
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("long task"))
	meta := map[string]any{
		stubserver.MetadataKey: map[string]any{"op": "long_task", "delayMs": 1500},
	}

	var taskID a2a.TaskID
	sawWorking := false
	for ev, err := range client.SendStreamingMessage(streamCtx, &a2a.SendMessageRequest{Message: msg, Metadata: meta}) {
		if err != nil {
			break
		}
		switch e := ev.(type) {
		case *a2a.Task:
			taskID = e.ID
		case *a2a.TaskStatusUpdateEvent:
			if e.TaskID != "" {
				taskID = e.TaskID
			}
			if e.Status.State == a2a.TaskStateWorking {
				sawWorking = true
			}
		case *a2a.TaskArtifactUpdateEvent:
			if e.TaskID != "" {
				taskID = e.TaskID
			}
		}
		if sawWorking {
			break
		}
	}
	streamCancel() // simulated network drop

	if !sawWorking {
		t.Fatal("never observed WORKING before disconnecting")
	}
	if taskID == "" {
		t.Fatal("no task id observed before disconnecting")
	}

	recoveredVia := recoverTask(t, client, taskID)
	t.Logf("recovered task %s via %s", taskID, recoveredVia)
}

// recoverTask tries SubscribeToTask first and falls back to GetTask polling,
// which is the recovery recipe the bridge client must implement.
func recoverTask(t *testing.T, client *a2aclient.Client, taskID a2a.TaskID) string {
	t.Helper()
	subCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	for ev, err := range client.SubscribeToTask(subCtx, &a2a.SubscribeToTaskRequest{ID: taskID}) {
		if err != nil {
			break
		}
		if st, ok := ev.(*a2a.TaskStatusUpdateEvent); ok && st.Status.State.Terminal() {
			if st.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("subscribed task ended %s", st.Status.State)
			}
			return "SubscribeToTask"
		}
		if task, ok := ev.(*a2a.Task); ok && task.Status.State.Terminal() {
			if task.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("subscribed task ended %s", task.Status.State)
			}
			return "SubscribeToTask"
		}
	}

	// Fallback: poll GetTask until the task reaches a terminal state.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer waitCancel()
	for {
		task, err := client.GetTask(waitCtx, &a2a.GetTaskRequest{ID: taskID})
		if err == nil && task.Status.State.Terminal() {
			if task.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("polled task ended %s", task.Status.State)
			}
			return "GetTask"
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("task %s never reached a terminal state (last=%v)", taskID, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
