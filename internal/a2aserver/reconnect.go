package a2aserver

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// TaskGetter is the GetTask half of an A2A client. *a2aclient.Client satisfies
// it.
type TaskGetter interface {
	GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error)
}

// TaskStreamer is the SubscribeToTask half of an A2A client.
type TaskStreamer interface {
	SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error]
}

// ReconnectConfig tunes reconnect/poll behaviour.
type ReconnectConfig struct {
	// PollInterval is the initial GetTask polling interval. Default 250ms.
	PollInterval time.Duration
	// MaxInterval caps the polling backoff. Default 2s.
	MaxInterval time.Duration
	// MaxWait bounds the total wait. Zero means unbounded (stop only on ctx
	// cancellation or a settled task).
	MaxWait time.Duration
}

func (c ReconnectConfig) withDefaults() ReconnectConfig {
	if c.PollInterval <= 0 {
		c.PollInterval = 250 * time.Millisecond
	}
	if c.MaxInterval <= 0 {
		c.MaxInterval = 2 * time.Second
	}
	if c.MaxInterval < c.PollInterval {
		c.MaxInterval = c.PollInterval
	}
	return c
}

// WaitForTask polls GetTask until the task is terminal or paused in
// INPUT_REQUIRED/AUTH_REQUIRED, then returns it. A transient GetTask error is
// treated as recoverable until MaxWait; a dropped stream is never itself a
// task failure. This is the "SSE unstable → GetTask polling" path.
func WaitForTask(ctx context.Context, getter TaskGetter, taskID a2a.TaskID, cfg ReconnectConfig) (*a2a.Task, error) {
	if getter == nil {
		return nil, errors.New("a2aserver: nil task getter")
	}
	if taskID == "" {
		return nil, fmt.Errorf("%w: empty task id", a2a.ErrInvalidParams)
	}
	cfg = cfg.withDefaults()

	var deadline time.Time
	if cfg.MaxWait > 0 {
		deadline = time.Now().Add(cfg.MaxWait)
	}
	interval := cfg.PollInterval
	var lastErr error

	for {
		task, err := getter.GetTask(ctx, &a2a.GetTaskRequest{ID: taskID})
		if err == nil {
			lastErr = nil
			if settled(task.Status.State) {
				return task, nil
			}
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		} else {
			lastErr = err
		}

		if !deadline.IsZero() && !time.Now().Before(deadline) {
			if lastErr != nil {
				return nil, fmt.Errorf("a2aserver: task %s did not settle within %s: %w", taskID, cfg.MaxWait, lastErr)
			}
			return nil, fmt.Errorf("a2aserver: task %s did not settle within %s", taskID, cfg.MaxWait)
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		if interval < cfg.MaxInterval {
			interval *= 2
			if interval > cfg.MaxInterval {
				interval = cfg.MaxInterval
			}
		}
	}
}

// ResubscribeOrPoll re-attaches to a task with SubscribeToTask. If the stream
// ends or errors before the task settles, it falls back to GetTask polling.
// A dropped stream never marks the task failed.
func ResubscribeOrPoll(ctx context.Context, streamer TaskStreamer, getter TaskGetter, taskID a2a.TaskID, cfg ReconnectConfig) (*a2a.Task, error) {
	if streamer == nil {
		return WaitForTask(ctx, getter, taskID, cfg)
	}
	for ev, err := range streamer.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: taskID}) {
		if err != nil {
			break
		}
		if task, ok := ev.(*a2a.Task); ok && settled(task.Status.State) {
			return task, nil
		}
		if se, ok := ev.(*a2a.TaskStatusUpdateEvent); ok && settled(se.Status.State) {
			return WaitForTask(ctx, getter, taskID, cfg)
		}
	}
	return WaitForTask(ctx, getter, taskID, cfg)
}

func settled(state a2a.TaskState) bool {
	return state.Terminal() ||
		state == a2a.TaskStateInputRequired ||
		state == a2a.TaskStateAuthRequired
}
