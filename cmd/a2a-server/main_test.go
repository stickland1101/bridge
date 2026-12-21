package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
	"github.com/stickland1101/bridge/internal/a2aserver"
)

func TestOpenStoresEmptyMeansUnconfigured(t *testing.T) {
	ts, fs, err := openStores("", "", "", "http://127.0.0.1/files")
	if err != nil {
		t.Fatalf("openStores(empty): %v", err)
	}
	if ts != nil {
		t.Errorf("task store = %T, want nil", ts)
	}
	if fs != nil {
		t.Errorf("file store = %T, want nil", fs)
	}
}

func TestOpenStoresBuildsBoth(t *testing.T) {
	taskDir := t.TempDir()
	fileDir := t.TempDir()
	ts, fs, err := openStores(taskDir, fileDir, "test-signing-key-0123456789abcdef", "http://127.0.0.1/files")
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}
	if ts == nil {
		t.Error("task store = nil, want non-nil")
	}
	if fs == nil {
		t.Fatal("file store = nil, want non-nil")
	}
	if got := fs.Root(); got != fileDir {
		t.Errorf("file store root = %q, want %q", got, fileDir)
	}
}

func TestOpenStoresEphemeralKeyWhenUnset(t *testing.T) {
	_, fs, err := openStores("", t.TempDir(), "", "http://127.0.0.1/files")
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}
	if fs == nil {
		t.Fatal("file store = nil, want non-nil with ephemeral key")
	}
}

func TestOpenStoresBadDirErrors(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	if _, _, err := openStores("", filepath.Join(blocker, "sub"), "k", "http://127.0.0.1/files"); err == nil {
		t.Error("openStores(file under a file) = nil error, want error")
	}
}

func TestResolveSigningKeyInline(t *testing.T) {
	got, err := resolveSigningKey("inline-key", "")
	if err != nil {
		t.Fatalf("resolveSigningKey(inline): %v", err)
	}
	if got != "inline-key" {
		t.Errorf("key = %q, want %q", got, "inline-key")
	}
}

func TestResolveSigningKeyEmptyStaysEmpty(t *testing.T) {
	got, err := resolveSigningKey("", "")
	if err != nil {
		t.Fatalf("resolveSigningKey(empty): %v", err)
	}
	if got != "" {
		t.Errorf("key = %q, want empty", got)
	}
}

func TestResolveSigningKeyFromFileTrimsWhitespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signing.key")
	if err := os.WriteFile(path, []byte("  file-key-0123456789abcdef\r\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	got, err := resolveSigningKey("", path)
	if err != nil {
		t.Fatalf("resolveSigningKey(file): %v", err)
	}
	if got != "file-key-0123456789abcdef" {
		t.Errorf("key = %q, want trimmed value", got)
	}
}

func TestResolveSigningKeyFileMissingErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.key")
	if _, err := resolveSigningKey("", missing); err == nil {
		t.Error("resolveSigningKey(missing file) = nil error, want error")
	}
}

func TestResolveSigningKeyFileEmptyErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.key")
	if err := os.WriteFile(path, []byte(" \n\t\r\n"), 0o600); err != nil {
		t.Fatalf("write empty key: %v", err)
	}
	if _, err := resolveSigningKey("", path); err == nil {
		t.Error("resolveSigningKey(empty file) = nil error, want error")
	}
}

func TestResolveSigningKeyBothSetErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signing.key")
	if err := os.WriteFile(path, []byte("file-key"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	if _, err := resolveSigningKey("inline-key", path); err == nil {
		t.Error("resolveSigningKey(inline+file) = nil error, want error")
	}
}

func TestWorkspaceResolverUsesStoredBinding(t *testing.T) {
	ctx := context.Background()
	tasks, err := bridgea2a.NewFileTaskStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewFileTaskStore: %v", err)
	}
	task := &a2a.Task{
		ID:        "task-1",
		ContextID: "ctx-1",
		Status:    a2a.TaskStatus{State: a2a.TaskStateWorking},
	}
	if _, err := tasks.Create(ctx, task); err != nil {
		t.Fatalf("Create task: %v", err)
	}
	sessions := a2aserver.NewInMemorySessionStore()
	if err := sessions.Put(ctx, a2aserver.SessionBinding{
		ContextID: "ctx-1", SessionID: "sess-1", Cwd: "/work/project", Backend: "claude",
	}); err != nil {
		t.Fatalf("Put binding: %v", err)
	}

	resolve := workspaceResolver(tasks, sessions, "/fallback")
	ws, err := resolve(ctx, "task-1")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws.Root != "/work/project" || ws.Backend != "claude" {
		t.Errorf("workspace = %+v, want root /work/project backend claude", ws)
	}
}

func TestWorkspaceResolverFallsBackToCwd(t *testing.T) {
	resolve := workspaceResolver(nil, a2aserver.NewInMemorySessionStore(), "/work/fallback")
	ws, err := resolve(context.Background(), "unknown-task")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws.Root != "/work/fallback" {
		t.Errorf("workspace root = %q, want /work/fallback", ws.Root)
	}
}

func TestWorkspaceResolverErrorsWithoutWorkspace(t *testing.T) {
	resolve := workspaceResolver(nil, a2aserver.NewInMemorySessionStore(), "")
	if _, err := resolve(context.Background(), "task-x"); err == nil {
		t.Error("resolve without binding or cwd = nil error, want error")
	}
}
