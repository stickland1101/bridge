package a2a

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func newSnapshotTestStore(t *testing.T) *FileStore {
	t.Helper()
	fs, err := NewFileStore(FileStoreConfig{
		Root:       t.TempDir(),
		SigningKey: []byte("snapshotter-test-key-0123456789abcdef"),
		BaseURL:    "http://127.0.0.1/files",
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	return fs
}

func writeWorkspaceFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func staticResolver(root string) WorkspaceResolver {
	return func(context.Context, a2a.TaskID) (Workspace, error) {
		return Workspace{Root: root, Backend: "claude"}, nil
	}
}

func TestWorkspaceSnapshotterStoresManifestAndArtifacts(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "README.md", "hello snapshot")
	writeWorkspaceFile(t, root, "src/main.go", "package main\n")
	writeWorkspaceFile(t, root, "empty.txt", "")
	// Excluded and non-regular entries must never reach the manifest.
	writeWorkspaceFile(t, root, ".git/config", "should not travel")
	if err := os.Symlink(filepath.Join(root, "README.md"), filepath.Join(root, "link.md")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	store := newSnapshotTestStore(t)
	snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{
		FileStore: store,
		Resolve:   staticResolver(root),
	})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}

	ctx := context.Background()
	if err := snap.Snapshot(ctx, "task-1", SnapshotTaskCompleted); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	rec, err := snap.Load(ctx, "task-1", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rec.TaskID != "task-1" || rec.Reason != SnapshotTaskCompleted || rec.Backend != "claude" {
		t.Fatalf("record identity = %+v", rec)
	}
	if rec.Entries != 3 {
		t.Errorf("entries = %d, want 3 (README, src/main.go, empty.txt)", rec.Entries)
	}
	wantBytes := int64(len("hello snapshot") + len("package main\n"))
	if rec.Bytes != wantBytes {
		t.Errorf("bytes = %d, want %d", rec.Bytes, wantBytes)
	}

	manifest, err := snap.LoadManifest(ctx, "task-1", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	byPath := map[string]ManifestEntry{}
	for _, e := range manifest.Manifest {
		byPath[e.LogicalPath] = e
	}
	for _, want := range []string{"README.md", "src/main.go", "empty.txt"} {
		if _, ok := byPath[want]; !ok {
			t.Errorf("manifest missing %q: %+v", want, manifest.Manifest)
		}
	}
	if _, ok := byPath[".git/config"]; ok {
		t.Error("manifest includes .git/config; .git must be skipped")
	}
	if _, ok := byPath["link.md"]; ok {
		t.Error("manifest includes symlink; symlinks must be skipped")
	}

	// Every entry is retrievable from the FileStore by its content hash.
	contents := map[string]string{
		"README.md":   "hello snapshot",
		"src/main.go": "package main\n",
		"empty.txt":   "",
	}
	for logical, want := range contents {
		entry, ok := byPath[logical]
		if !ok {
			continue
		}
		got, err := store.Read(entry.SHA256)
		if err != nil {
			t.Fatalf("Read(%s): %v", logical, err)
		}
		if string(got) != want {
			t.Errorf("%s content = %q, want %q", logical, got, want)
		}
		if int64(len(got)) != entry.Size {
			t.Errorf("%s size = %d, manifest says %d", logical, len(got), entry.Size)
		}
	}
	// The manifest object itself is content-addressed in the same store.
	raw, err := store.Read(rec.ManifestHash)
	if err != nil {
		t.Fatalf("Read(manifest %s): %v", rec.ManifestHash, err)
	}
	if len(raw) == 0 {
		t.Error("stored manifest is empty")
	}
}

func TestWorkspaceSnapshotterIsIdempotent(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "a.txt", "alpha")
	writeWorkspaceFile(t, root, "dir/b.txt", "beta")

	store := newSnapshotTestStore(t)
	snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{
		FileStore: store,
		Resolve:   staticResolver(root),
	})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}
	ctx := context.Background()

	first, err := snap.Take(ctx, "task-idem", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("first Take: %v", err)
	}
	manifest1, err := snap.LoadManifest(ctx, "task-idem", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("LoadManifest after first: %v", err)
	}

	// Touching mtime without changing content must not change the snapshot:
	// the manifest is content-addressed by path+sha256+size only.
	later := time.Now().Add(time.Hour)
	for _, rel := range []string{"a.txt", "dir/b.txt"} {
		p := filepath.Join(root, rel)
		if err := os.Chtimes(p, later, later); err != nil {
			t.Fatalf("chtimes %s: %v", rel, err)
		}
	}

	second, err := snap.Take(ctx, "task-idem", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("second Take: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("record changed across identical snapshots:\n first=%+v\nsecond=%+v", first, second)
	}
	manifest2, err := snap.LoadManifest(ctx, "task-idem", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("LoadManifest after second: %v", err)
	}
	if !reflect.DeepEqual(manifest1, manifest2) {
		t.Errorf("manifest changed across identical snapshots:\n first=%+v\nsecond=%+v", manifest1, manifest2)
	}

	// Different reasons keep separate index records, never overwriting each other.
	periodic, err := snap.Take(ctx, "task-idem", SnapshotPeriodic)
	if err != nil {
		t.Fatalf("periodic Take: %v", err)
	}
	if periodic.Reason != SnapshotPeriodic {
		t.Errorf("periodic reason = %q", periodic.Reason)
	}
	if periodic.ManifestHash != first.ManifestHash {
		t.Errorf("periodic manifest hash %s differs from completed %s for the same tree", periodic.ManifestHash, first.ManifestHash)
	}
}

func TestWorkspaceSnapshotterConcurrentSnapshots(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "x.txt", "x")

	store := newSnapshotTestStore(t)
	snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{
		FileStore: store,
		Resolve:   staticResolver(root),
	})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- snap.Snapshot(ctx, "task-conc", SnapshotPeriodic)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Snapshot: %v", err)
		}
	}
	rec, err := snap.Load(ctx, "task-conc", SnapshotPeriodic)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rec.Entries != 1 {
		t.Errorf("entries = %d, want 1", rec.Entries)
	}
}

func TestWorkspaceSnapshotterRejectsBadInput(t *testing.T) {
	store := newSnapshotTestStore(t)
	base := staticResolver(t.TempDir())

	tests := []struct {
		name    string
		resolve WorkspaceResolver
		taskID  a2a.TaskID
		reason  SnapshotReason
	}{
		{name: "invalid reason", resolve: base, taskID: "t", reason: SnapshotReason("sometimes")},
		{name: "empty task", resolve: base, taskID: "", reason: SnapshotPeriodic},
		{name: "missing root", resolve: staticResolver(filepath.Join(t.TempDir(), "nope")), taskID: "t", reason: SnapshotPeriodic},
		{name: "root is a file", resolve: staticResolver(writeTempFile(t)), taskID: "t", reason: SnapshotPeriodic},
		{name: "resolver error", resolve: func(context.Context, a2a.TaskID) (Workspace, error) {
			return Workspace{}, errors.New("boom")
		}, taskID: "t", reason: SnapshotPeriodic},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{FileStore: store, Resolve: tc.resolve})
			if err != nil {
				t.Fatalf("NewWorkspaceSnapshotter: %v", err)
			}
			if err := snap.Snapshot(context.Background(), tc.taskID, tc.reason); err == nil {
				t.Fatal("Snapshot = nil error, want error")
			}
		})
	}

	if _, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{Resolve: base}); err == nil {
		t.Error("NewWorkspaceSnapshotter without FileStore = nil error")
	}
	if _, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{FileStore: store}); err == nil {
		t.Error("NewWorkspaceSnapshotter without Resolve = nil error")
	}

	// Load on an unknown pair is a distinct, recognisable miss.
	snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{FileStore: store, Resolve: base})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}
	if _, err := snap.Load(context.Background(), "never", SnapshotPeriodic); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("Load(never) = %v, want ErrSnapshotNotFound", err)
	}
}

func TestWorkspaceSnapshotterEmptyWorkspace(t *testing.T) {
	store := newSnapshotTestStore(t)
	snap, err := NewWorkspaceSnapshotter(WorkspaceSnapshotterConfig{
		FileStore: store,
		Resolve:   staticResolver(t.TempDir()),
	})
	if err != nil {
		t.Fatalf("NewWorkspaceSnapshotter: %v", err)
	}
	if err := snap.Snapshot(context.Background(), "empty-task", SnapshotTaskCompleted); err != nil {
		t.Fatalf("Snapshot(empty): %v", err)
	}
	rec, err := snap.Load(context.Background(), "empty-task", SnapshotTaskCompleted)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rec.Entries != 0 || rec.Bytes != 0 {
		t.Errorf("empty workspace record = %+v, want 0 entries/bytes", rec)
	}
}

func writeTempFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	return p
}
