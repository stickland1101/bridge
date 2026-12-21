package a2aserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// TestSSEDropThenGetTaskPollingRecovers covers the "SSE unstable, poll GetTask"
// rule: dropping the client stream must not cancel or fail the task, and a
// reconnect via GetTask must observe the completed result.
func TestSSEDropThenGetTaskPollingRecovers(t *testing.T) {
	release := make(chan struct{})
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(waitForRelease(release)))

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()

	stream := rt.client.SendStreamingMessage(streamCtx, &a2a.SendMessageRequest{
		Message: userMsg("long job", "", ""),
	})
	var (
		taskID    a2a.TaskID
		firstSeen bool
		streamErr error
	)
	for ev, err := range stream {
		if err != nil {
			streamErr = err
			break
		}
		switch e := ev.(type) {
		case *a2a.Task:
			taskID = e.ID
		case *a2a.TaskStatusUpdateEvent:
			taskID = e.TaskID
		}
		if taskID != "" {
			firstSeen = true
			break
		}
	}
	cancelStream() // simulates the SSE connection dropping mid-task
	if streamErr != nil {
		t.Fatalf("stream failed before the first event: %v", streamErr)
	}
	if !firstSeen {
		t.Fatalf("stream produced no task before it ended")
	}

	// The execution must still be alive and non-terminal even though the only
	// subscriber is gone.
	running, err := rt.client.GetTask(context.Background(), &a2a.GetTaskRequest{ID: taskID})
	if err != nil {
		t.Fatalf("GetTask after stream drop: %v", err)
	}
	if running.Status.State.Terminal() {
		t.Fatalf("task became %s after the client disconnected", running.Status.State)
	}

	close(release) // the detached execution finishes after the client is gone

	final, err := WaitForTask(context.Background(), rt.client, taskID, ReconnectConfig{
		PollInterval: 20 * time.Millisecond,
		MaxInterval:  100 * time.Millisecond,
		MaxWait:      5 * time.Second,
	})
	if err != nil {
		t.Fatalf("WaitForTask: %v", err)
	}
	if final.ID != taskID {
		t.Fatalf("polled task %s, want %s", final.ID, taskID)
	}
	if final.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state after stream drop = %s, want completed (a dropped stream is not a task failure)", final.Status.State)
	}
	if got := taskText(final); !strings.Contains(got, "finished after the stream dropped") {
		t.Errorf("artifact text = %q, want the completed reply", got)
	}
}

// TestWaitForTaskToleratesTransientErrors proves polling survives a flaky
// GetTask and settles once the task reaches a terminal state.
func TestWaitForTaskToleratesTransientErrors(t *testing.T) {
	getter := &flakyGetter{
		errorsLeft: 2,
		task: &a2a.Task{
			ID:        "task-1",
			ContextID: "ctx-1",
			Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
		},
	}
	task, err := WaitForTask(context.Background(), getter, "task-1", ReconnectConfig{
		PollInterval: 5 * time.Millisecond,
		MaxInterval:  10 * time.Millisecond,
		MaxWait:      time.Second,
	})
	if err != nil {
		t.Fatalf("WaitForTask: %v", err)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", task.Status.State)
	}
	if getter.calls < 3 {
		t.Fatalf("GetTask calls = %d, want at least 3", getter.calls)
	}
}

func TestWaitForTaskHonoursMaxWait(t *testing.T) {
	getter := &flakyGetter{errorsLeft: 1000, task: &a2a.Task{ID: "task-1"}}
	_, err := WaitForTask(context.Background(), getter, "task-1", ReconnectConfig{
		PollInterval: 5 * time.Millisecond,
		MaxInterval:  10 * time.Millisecond,
		MaxWait:      40 * time.Millisecond,
	})
	if err == nil || !errors.Is(err, errTransient) {
		t.Fatalf("error = %v, want the last transient error wrapped", err)
	}
}

var errTransient = errors.New("transient task store failure")

type flakyGetter struct {
	calls      int
	errorsLeft int
	task       *a2a.Task
}

func (g *flakyGetter) GetTask(context.Context, *a2a.GetTaskRequest) (*a2a.Task, error) {
	g.calls++
	if g.errorsLeft > 0 {
		g.errorsLeft--
		return nil, errTransient
	}
	return g.task, nil
}
