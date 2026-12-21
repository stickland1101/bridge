package a2aserver

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFileSessionStoreSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "sessions.json")
	first, err := NewFileSessionStore(path)
	if err != nil {
		t.Fatalf("NewFileSessionStore: %v", err)
	}
	binding := SessionBinding{ContextID: "ctx-1", SessionID: "acp-1", Backend: "claude", Runtime: "colab", Cwd: "/work/x"}
	if err := first.Put(context.Background(), binding); err != nil {
		t.Fatalf("Put: %v", err)
	}

	second, err := NewFileSessionStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, ok, err := second.Get(context.Background(), "ctx-1")
	if err != nil || !ok {
		t.Fatalf("Get after reopen = %+v, %v, %v; want stored binding", got, ok, err)
	}
	if got != binding {
		t.Errorf("binding = %+v, want %+v", got, binding)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("session file mode = %v (%v), want 0600", st.Mode().Perm(), err)
	}
}

func TestFileSessionStoreUpdatesExistingContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	store, err := NewFileSessionStore(path)
	if err != nil {
		t.Fatalf("NewFileSessionStore: %v", err)
	}
	ctx := context.Background()
	if err := store.Put(ctx, SessionBinding{ContextID: "ctx", SessionID: "old"}); err != nil {
		t.Fatalf("Put old: %v", err)
	}
	if err := store.Put(ctx, SessionBinding{ContextID: "ctx", SessionID: "new"}); err != nil {
		t.Fatalf("Put new: %v", err)
	}
	got, ok, _ := store.Get(ctx, "ctx")
	if !ok || got.SessionID != "new" {
		t.Errorf("binding = %+v, %v, want new session", got, ok)
	}
	reopened, err := NewFileSessionStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, ok, _ = reopened.Get(ctx, "ctx")
	if !ok || got.SessionID != "new" {
		t.Errorf("reopened binding = %+v, %v, want new session", got, ok)
	}
}

func TestFileSessionStoreRejectsCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if _, err := NewFileSessionStore(path); err == nil {
		t.Error("NewFileSessionStore(corrupt) = nil error, want error")
	}
}
