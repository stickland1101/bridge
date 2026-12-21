package a2aserver

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
)

// snapshotRuntime wires the real WorkspaceSnapshotter (via AdaptSnapshotter)
// into an in-process A2A server. It is the composition cmd/a2a-server performs,
// minus the binary and the unwired ACPRunner.
type snapshotRuntime struct {
	client *a2aclient.Client
	snap   *bridgea2a.WorkspaceSnapshotter
	store  *bridgea2a.FileStore
	wsRoot string
}

func newSnapshotRuntime(t *testing.T, runner *fakeRunner, wsRoot string) *snapshotRuntime {
	t.Helper()
	store, err := bridgea2a.NewFileStore(bridgea2a.FileStoreConfig{
		Root:       t.TempDir(),
		SigningKey: []byte("integration-test-key-0123456789abcdef"),
		BaseURL:    "http://127.0.0.1/files",
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	snap, err := bridgea2a.NewWorkspaceSnapshotter(bridgea2a.WorkspaceSnapshotterConfig{
		FileStore: store,
		Resolve: func(context.Context, a2a.TaskID) (bridgea2a.Workspace, error) {
			return bridgea2a.Workspace{Root: wsRoot, Backend: "claude"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}
	sessions := NewInMemorySessionStore()
	exec, err := NewExecutor(ExecutorConfig{
		Backend:     string(BackendClaude),
		Runtime:     "snapshot-test-runtime",
		Cwd:         wsRoot,
		Runner:      runner,
		Sessions:    sessions,
		Snapshotter: AdaptSnapshotter(snap),
	})
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}
	srv, err := NewServer(Config{
		Card: CardConfig{
			Backend:     BackendClaude,
			Runtime:     RuntimeInfo{ID: "snapshot-test-0001", Kind: RuntimeColab, Ephemeral: true},
			ProviderOrg: "bridge",
		},
		Executor:  exec,
		FileStore: store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.SetPublicURL(ts.URL)
	return &snapshotRuntime{client: fetchClient(t, ts.URL), snap: snap, store: store, wsRoot: wsRoot}
}

func writeWSFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// TestExecutorSnapshotsWorkspaceOnCompletion proves the wired Snapshotter is
// invoked at task completion and leaves a retrievable manifest plus artifacts in
// the FileStore, exactly what a rotating runtime needs to rebuild the tree.
func TestExecutorSnapshotsWorkspaceOnCompletion(t *testing.T) {
	ws := t.TempDir()
	writeWSFile(t, ws, "main.go", "package main\n")
	writeWSFile(t, ws, "docs/readme.md", "hello from the workspace")

	rt := newSnapshotRuntime(t, newFakeRunner(replyText("done")), ws)
	ctx := context.Background()
	res, err := rt.client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: userMsg("do the thing", "ctx-snapshot-complete", ""),
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	task, ok := res.(*a2a.Task)
	if !ok {
		t.Fatalf("SendMessage returned %T, want *a2a.Task", res)
	}
	if !task.Status.State.Terminal() {
		t.Fatalf("task state = %s, want terminal", task.Status.State)
	}

	rec, err := waitForSnapshot(t, rt.snap, task.ID, bridgea2a.SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("no task_completed snapshot for %s: %v", task.ID, err)
	}
	if rec.Entries != 2 {
		t.Errorf("snapshot entries = %d, want 2", rec.Entries)
	}
	manifest, err := rt.snap.LoadManifest(ctx, task.ID, bridgea2a.SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	want := map[string]string{
		"main.go":        "package main\n",
		"docs/readme.md": "hello from the workspace",
	}
	seen := 0
	for _, entry := range manifest.Manifest {
		content, ok := want[entry.LogicalPath]
		if !ok {
			continue
		}
		seen++
		got, err := rt.store.Read(entry.SHA256)
		if err != nil {
			t.Fatalf("Read artifact %s: %v", entry.LogicalPath, err)
		}
		if string(got) != content {
			t.Errorf("%s artifact = %q, want %q", entry.LogicalPath, got, content)
		}
	}
	if seen != len(want) {
		t.Errorf("manifest matched %d/%d files: %+v", seen, len(want), manifest.Manifest)
	}
}

// TestExecutorSnapshotsWorkspaceOnInputRequired proves the paused state is also
// captured before the task is returned to the client.
func TestExecutorSnapshotsWorkspaceOnInputRequired(t *testing.T) {
	ws := t.TempDir()
	writeWSFile(t, ws, "partial.txt", "work in progress")

	rt := newSnapshotRuntime(t, newFakeRunner(pauseForPermission()), ws)
	ctx := context.Background()
	res, err := rt.client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: userMsg("run the tests", "ctx-snapshot-pause", ""),
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	task, ok := res.(*a2a.Task)
	if !ok {
		t.Fatalf("SendMessage returned %T, want *a2a.Task", res)
	}
	if task.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("task state = %s, want %s", task.Status.State, a2a.TaskStateInputRequired)
	}
	rec, err := waitForSnapshot(t, rt.snap, task.ID, bridgea2a.SnapshotInputRequired)
	if err != nil {
		t.Fatalf("no input_required snapshot for %s: %v", task.ID, err)
	}
	if rec.Entries != 1 {
		t.Errorf("snapshot entries = %d, want 1", rec.Entries)
	}
}

// waitForSnapshot polls because the SDK may return the task to the client while
// Execute is still finishing the snapshot in its goroutine.
func waitForSnapshot(t *testing.T, snap *bridgea2a.WorkspaceSnapshotter, taskID a2a.TaskID, reason bridgea2a.SnapshotReason) (bridgea2a.SnapshotRecord, error) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec, err := snap.Load(context.Background(), taskID, reason)
		if err == nil {
			return rec, nil
		}
		if !errors.Is(err, bridgea2a.ErrSnapshotNotFound) || time.Now().After(deadline) {
			return bridgea2a.SnapshotRecord{}, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}
