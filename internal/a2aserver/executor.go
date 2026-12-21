package a2aserver

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

// SnapshotReason mirrors the three snapshot points defined by the artifact-sync
// package (internal/a2a). The string values match its SnapshotReason exactly so
// the two packages interoperate without importing each other.
type SnapshotReason string

const (
	SnapshotInputRequired SnapshotReason = "input_required"
	SnapshotTaskCompleted SnapshotReason = "task_completed"
	SnapshotPeriodic      SnapshotReason = "periodic"
)

// Snapshotter is implemented by the artifact-sync side. It must be idempotent.
// A nil Snapshotter disables snapshots.
type Snapshotter interface {
	Snapshot(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) error
}

// SessionBinding is the persisted mapping of one A2A context to one ACP
// session. The control-plane implementation backs it with durable storage
// ({contextId ↔ acpSessionId, backend, runtime, cwd}); InMemorySessionStore is
// the test/local implementation.
type SessionBinding struct {
	ContextID string
	SessionID string
	Backend   string
	Runtime   string
	Cwd       string
}

// SessionStore persists SessionBindings across turns and across runtime
// restarts.
type SessionStore interface {
	Get(ctx context.Context, contextID string) (SessionBinding, bool, error)
	Put(ctx context.Context, binding SessionBinding) error
}

// InMemorySessionStore is a map-backed SessionStore for tests and local use.
type InMemorySessionStore struct {
	mu sync.RWMutex
	m  map[string]SessionBinding
}

// NewInMemorySessionStore returns an empty in-memory SessionStore.
func NewInMemorySessionStore() *InMemorySessionStore {
	return &InMemorySessionStore{m: make(map[string]SessionBinding)}
}

// Get implements SessionStore.
func (s *InMemorySessionStore) Get(_ context.Context, contextID string) (SessionBinding, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.m[contextID]
	return b, ok, nil
}

// Put implements SessionStore.
func (s *InMemorySessionStore) Put(_ context.Context, binding SessionBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[binding.ContextID] = binding
	return nil
}

// SessionRequest asks the ACP host to open or resume a session for a context.
type SessionRequest struct {
	ContextID string
	Backend   string
	Runtime   string
	Cwd       string
	// ResumeSessionID is non-empty when resuming an existing ACP session (for
	// example session/load on a new runtime). Empty means create a new session.
	ResumeSessionID string
}

// TurnRequest is one ACP turn: the execution of a single A2A Task.
type TurnRequest struct {
	ContextID string
	TaskID    a2a.TaskID
	SessionID string
	Backend   string
	// Prompt is the user message that triggered this turn.
	Prompt *a2a.Message
	// Resume carries the DataPart{"resume":...} value when a turn is resumed
	// after INPUT_REQUIRED. It is nil for a fresh turn.
	Resume any
}

// PermissionRequest is an ACP session/request_permission mapped to
// TASK_STATE_INPUT_REQUIRED.
type PermissionRequest struct {
	ID      string
	Title   string
	Options []string
}

// ArtifactChunk is one chunk of an artifact emitted by the ACP host.
type ArtifactChunk struct {
	ArtifactID  a2a.ArtifactID
	Name        string
	Description string
	Parts       []*a2a.Part
	Append      bool
	LastChunk   bool
	Metadata    map[string]any
}

// TurnUpdate is a normalized ACP session/update. ToolCall is rendered as a
// status text, never as a fake function-call type (A2A has none).
type TurnUpdate struct {
	// Text is assistant text. It is accumulated and delivered as an artifact.
	Text string
	// StatusText is a progress line delivered as a TASK_STATE_WORKING status.
	StatusText string
	// ToolCall is a tool label delivered as a status text.
	ToolCall string
	// Permission requests user input and pauses the task in INPUT_REQUIRED.
	Permission *PermissionRequest
	// Artifact is an optional artifact chunk.
	Artifact *ArtifactChunk
	// StopReason is the ACP stop reason, informational.
	StopReason string
}

// ACPRunner is the narrow seam to the per-runtime ACP host. The real host
// spawns claude-agent-acp / pi-acp / opencode acp / codex-acp and speaks Zed
// ACP over stdio; tests use a fake and never contact a real runtime.
type ACPRunner interface {
	// EnsureSession opens (or resumes) the ACP session for a context.
	EnsureSession(ctx context.Context, req SessionRequest) (sessionID string, err error)
	// RunTurn runs one ACP turn and streams normalized updates.
	RunTurn(ctx context.Context, req TurnRequest) iter.Seq2[TurnUpdate, error]
	// CancelTurn asks the ACP host to cancel an in-flight turn.
	CancelTurn(ctx context.Context, sessionID string) error
}

// ExecutorConfig configures the bridge AgentExecutor.
type ExecutorConfig struct {
	Backend  string
	Runtime  string
	Cwd      string
	Runner   ACPRunner
	Sessions SessionStore
	// Snapshotter is optional. When set it is invoked at input_required and at
	// every terminal transition.
	Snapshotter Snapshotter
}

// Executor adapts the ACP host to the a2a-go AgentExecutor interface. It maps
// contextId ↔ ACP session and Task ↔ ACP turn (design §3.2).
type Executor struct {
	cfg ExecutorConfig
}

var _ a2asrv.AgentExecutor = (*Executor)(nil)

// NewExecutor validates cfg and returns an Executor. A nil Sessions defaults to
// an in-memory store.
func NewExecutor(cfg ExecutorConfig) (*Executor, error) {
	if cfg.Runner == nil {
		return nil, errors.New("a2aserver: executor requires an ACPRunner")
	}
	if cfg.Sessions == nil {
		cfg.Sessions = NewInMemorySessionStore()
	}
	return &Executor{cfg: cfg}, nil
}

// Execute implements a2asrv.AgentExecutor.
func (e *Executor) Execute(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if execCtx == nil || execCtx.Message == nil {
			yield(nil, fmt.Errorf("%w: executor called without a message", a2a.ErrInvalidParams))
			return
		}

		if stored := execCtx.StoredTask; stored != nil {
			if stored.Status.State.Terminal() {
				yield(nil, fmt.Errorf("task %s is %s (terminal); open a new task in context %s: %w",
					stored.ID, stored.Status.State, stored.ContextID, a2a.ErrUnsupportedOperation))
				return
			}
			switch stored.Status.State {
			case a2a.TaskStateInputRequired, a2a.TaskStateAuthRequired:
				// resumable: fall through
			default:
				yield(nil, fmt.Errorf("task %s is %s, not resumable: %w",
					stored.ID, stored.Status.State, a2a.ErrUnsupportedOperation))
				return
			}
		}

		_, sessionID, err := e.bind(ctx, execCtx.ContextID)
		if err != nil {
			yield(nil, err)
			return
		}

		if execCtx.StoredTask == nil {
			if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
				return
			}
		}
		if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, agentMessage(execCtx, "working")), nil) {
			return
		}

		resume := extractResume(execCtx.Message)
		var text strings.Builder
		interrupted := false

		for upd, runErr := range e.cfg.Runner.RunTurn(ctx, TurnRequest{
			ContextID: execCtx.ContextID,
			TaskID:    execCtx.TaskID,
			SessionID: sessionID,
			Backend:   e.cfg.Backend,
			Prompt:    execCtx.Message,
			Resume:    resume,
		}) {
			if runErr != nil {
				if errors.Is(runErr, context.Canceled) {
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, agentMessage(execCtx, "canceled")), nil)
				} else {
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateFailed, agentMessage(execCtx, runErr.Error())), nil)
				}
				e.snapshot(ctx, execCtx.TaskID, SnapshotTaskCompleted)
				return
			}

			switch {
			case upd.Permission != nil:
				if !yield(inputRequiredEvent(execCtx, upd.Permission), nil) {
					return
				}
				interrupted = true
			case upd.Artifact != nil:
				if !yield(artifactEvent(execCtx, upd.Artifact), nil) {
					return
				}
			case upd.ToolCall != "":
				if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, agentMessage(execCtx, "tool: "+upd.ToolCall)), nil) {
					return
				}
			case upd.StatusText != "":
				if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, agentMessage(execCtx, upd.StatusText)), nil) {
					return
				}
			case upd.Text != "":
				text.WriteString(upd.Text)
			}
			if interrupted {
				break
			}
		}

		if interrupted {
			e.snapshot(ctx, execCtx.TaskID, SnapshotInputRequired)
			return
		}

		if text.Len() > 0 {
			chunk := &ArtifactChunk{
				ArtifactID: a2a.NewArtifactID(),
				Name:       "response",
				Parts:      []*a2a.Part{a2a.NewTextPart(text.String())},
				LastChunk:  true,
			}
			if !yield(artifactEvent(execCtx, chunk), nil) {
				return
			}
		}

		if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil) {
			return
		}
		e.snapshot(ctx, execCtx.TaskID, SnapshotTaskCompleted)
	}
}

// Cancel implements a2asrv.AgentExecutor. Cancellation is best-effort at the
// ACP layer; the terminal state is reconciled through GetTask.
func (e *Executor) Cancel(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if execCtx == nil {
			yield(nil, a2a.ErrInvalidParams)
			return
		}
		if b, ok, err := e.cfg.Sessions.Get(ctx, execCtx.ContextID); err == nil && ok {
			_ = e.cfg.Runner.CancelTurn(ctx, b.SessionID)
		}
		yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, agentMessage(execCtx, "canceled by client")), nil)
	}
}

func (e *Executor) bind(ctx context.Context, contextID string) (SessionBinding, string, error) {
	if b, ok, err := e.cfg.Sessions.Get(ctx, contextID); err != nil {
		return SessionBinding{}, "", fmt.Errorf("a2aserver: load session binding: %w", err)
	} else if ok && b.SessionID != "" {
		return b, b.SessionID, nil
	}
	sid, err := e.cfg.Runner.EnsureSession(ctx, SessionRequest{
		ContextID: contextID,
		Backend:   e.cfg.Backend,
		Runtime:   e.cfg.Runtime,
		Cwd:       e.cfg.Cwd,
	})
	if err != nil {
		return SessionBinding{}, "", fmt.Errorf("a2aserver: open ACP session: %w", err)
	}
	if sid == "" {
		return SessionBinding{}, "", errors.New("a2aserver: ACP host returned an empty session id")
	}
	b := SessionBinding{
		ContextID: contextID,
		SessionID: sid,
		Backend:   e.cfg.Backend,
		Runtime:   e.cfg.Runtime,
		Cwd:       e.cfg.Cwd,
	}
	if err := e.cfg.Sessions.Put(ctx, b); err != nil {
		return SessionBinding{}, "", fmt.Errorf("a2aserver: store session binding: %w", err)
	}
	return b, sid, nil
}

func (e *Executor) snapshot(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) {
	if e.cfg.Snapshotter == nil {
		return
	}
	// The client can receive the terminal/input_required event and cancel the
	// request context while the snapshot is still running; the snapshot must
	// outlive the request or the paused/final tree is lost.
	_ = e.cfg.Snapshotter.Snapshot(context.WithoutCancel(ctx), taskID, reason)
}

func agentMessage(execCtx a2a.TaskInfoProvider, text string) *a2a.Message {
	return a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart(text))
}

func inputRequiredEvent(execCtx a2a.TaskInfoProvider, perm *PermissionRequest) *a2a.TaskStatusUpdateEvent {
	msg := a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart(perm.Title))
	msg.Parts = append(msg.Parts, a2a.NewDataPart(map[string]any{
		"resume": map[string]any{
			"permissionId": perm.ID,
			"options":      perm.Options,
		},
	}))
	return a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, msg)
}

func artifactEvent(execCtx a2a.TaskInfoProvider, c *ArtifactChunk) *a2a.TaskArtifactUpdateEvent {
	info := execCtx.TaskInfo()
	id := c.ArtifactID
	if id == "" {
		id = a2a.NewArtifactID()
	}
	return &a2a.TaskArtifactUpdateEvent{
		ContextID: info.ContextID,
		TaskID:    info.TaskID,
		Append:    c.Append,
		LastChunk: c.LastChunk,
		Artifact: &a2a.Artifact{
			ID:          id,
			Name:        c.Name,
			Description: c.Description,
			Parts:       c.Parts,
			Metadata:    c.Metadata,
		},
	}
}

// extractResume pulls the DataPart{"resume":...} value out of a resumption
// message (LangGraph interrupt-artifact pattern).
func extractResume(m *a2a.Message) any {
	if m == nil {
		return nil
	}
	for _, p := range m.Parts {
		if p == nil {
			continue
		}
		if data, ok := p.Data().(map[string]any); ok {
			if r, ok := data["resume"]; ok {
				return r
			}
		}
	}
	return nil
}
