package a2aserver

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

// fakeRunner is an in-memory ACPRunner. Tests never contact a real runtime.
type fakeRunner struct {
	mu          sync.Mutex
	sessions    map[string]string
	ensureCalls int
	cancelCalls []string
	fn          func(ctx context.Context, req TurnRequest) iter.Seq2[TurnUpdate, error]
}

func newFakeRunner(fn func(ctx context.Context, req TurnRequest) iter.Seq2[TurnUpdate, error]) *fakeRunner {
	return &fakeRunner{sessions: make(map[string]string), fn: fn}
}

func (r *fakeRunner) EnsureSession(_ context.Context, req SessionRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureCalls++
	if sid, ok := r.sessions[req.ContextID]; ok {
		return sid, nil
	}
	sid := fmt.Sprintf("sess-%d", len(r.sessions)+1)
	r.sessions[req.ContextID] = sid
	return sid, nil
}

func (r *fakeRunner) RunTurn(ctx context.Context, req TurnRequest) iter.Seq2[TurnUpdate, error] {
	if r.fn == nil {
		return func(yield func(TurnUpdate, error) bool) {
			yield(TurnUpdate{Text: "ok"}, nil)
		}
	}
	return r.fn(ctx, req)
}

func (r *fakeRunner) CancelTurn(_ context.Context, sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelCalls = append(r.cancelCalls, sessionID)
	return nil
}

func (r *fakeRunner) ensures() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureCalls
}

func (r *fakeRunner) cancels() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cancelCalls...)
}

// replyText returns a runner that answers every turn with text.
func replyText(text string) func(context.Context, TurnRequest) iter.Seq2[TurnUpdate, error] {
	return func(context.Context, TurnRequest) iter.Seq2[TurnUpdate, error] {
		return func(yield func(TurnUpdate, error) bool) {
			yield(TurnUpdate{Text: text}, nil)
		}
	}
}

// pauseForPermission asks for permission on a fresh turn and finishes when the
// task is resumed with a DataPart.
func pauseForPermission() func(context.Context, TurnRequest) iter.Seq2[TurnUpdate, error] {
	return func(_ context.Context, req TurnRequest) iter.Seq2[TurnUpdate, error] {
		return func(yield func(TurnUpdate, error) bool) {
			if req.Resume == nil {
				yield(TurnUpdate{Permission: &PermissionRequest{
					ID:      "perm-1",
					Title:   "Run the test suite?",
					Options: []string{"allow", "deny"},
				}}, nil)
				return
			}
			yield(TurnUpdate{Text: "approved: tests ran"}, nil)
		}
	}
}

// waitForRelease blocks until release is closed, which lets a test simulate a
// client dropping its stream while the turn keeps running.
func waitForRelease(release <-chan struct{}) func(context.Context, TurnRequest) iter.Seq2[TurnUpdate, error] {
	return func(ctx context.Context, _ TurnRequest) iter.Seq2[TurnUpdate, error] {
		return func(yield func(TurnUpdate, error) bool) {
			if !yield(TurnUpdate{StatusText: "long running"}, nil) {
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			yield(TurnUpdate{Text: "finished after the stream dropped"}, nil)
		}
	}
}

type snapRecorder struct {
	mu     sync.Mutex
	reason []SnapshotReason
}

func (s *snapRecorder) Snapshot(_ context.Context, _ a2a.TaskID, reason SnapshotReason) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reason = append(s.reason, reason)
	return nil
}

func (s *snapRecorder) seen() []SnapshotReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SnapshotReason(nil), s.reason...)
}

func (s *snapRecorder) has(reason SnapshotReason) bool {
	for _, r := range s.seen() {
		if r == reason {
			return true
		}
	}
	return false
}

// testRuntime is one fully wired in-process runtime (httptest, no Colab).
type testRuntime struct {
	ts     *httptest.Server
	srv    *Server
	client *a2aclient.Client
	runner *fakeRunner
	snaps  *snapRecorder
}

func newTestRuntime(t *testing.T, backend Backend, runner *fakeRunner) *testRuntime {
	t.Helper()
	snaps := &snapRecorder{}
	exec, err := NewExecutor(ExecutorConfig{
		Backend:     string(backend),
		Runtime:     "colab-lease-test",
		Cwd:         "/work/repo",
		Runner:      runner,
		Snapshotter: snaps,
	})
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}
	srv, err := NewServer(Config{
		Card: CardConfig{
			Backend: backend,
			Runtime: RuntimeInfo{
				ID:        "lease-test-0001",
				Kind:      RuntimeColab,
				Ephemeral: true,
			},
			ProviderOrg: "bridge",
		},
		Executor: exec,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.SetPublicURL(ts.URL)

	return &testRuntime{
		ts:     ts,
		srv:    srv,
		client: fetchClient(t, ts.URL),
		runner: runner,
		snaps:  snaps,
	}
}

func fetchClient(t *testing.T, baseURL string) *a2aclient.Client {
	t.Helper()
	resp, err := http.Get(baseURL + a2asrv.WellKnownAgentCardPath)
	if err != nil {
		t.Fatalf("fetch agent card: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch agent card: status %d", resp.StatusCode)
	}
	var card a2a.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatalf("decode agent card: %v", err)
	}
	client, err := a2aclient.NewFromCard(context.Background(), &card)
	if err != nil {
		t.Fatalf("NewFromCard: %v", err)
	}
	return client
}

func userMsg(text, contextID string, taskID a2a.TaskID) *a2a.Message {
	m := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
	m.ContextID = contextID
	m.TaskID = taskID
	return m
}

func sendText(t *testing.T, rt *testRuntime, text, contextID string) *a2a.Task {
	t.Helper()
	res, err := rt.client.SendMessage(context.Background(), &a2a.SendMessageRequest{
		Message: userMsg(text, contextID, ""),
	})
	if err != nil {
		t.Fatalf("SendMessage(%q): %v", text, err)
	}
	task, ok := res.(*a2a.Task)
	if !ok {
		t.Fatalf("SendMessage returned %T, want *a2a.Task", res)
	}
	return task
}
