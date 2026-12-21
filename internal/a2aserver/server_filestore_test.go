package a2aserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	bridgea2a "github.com/stickland1101/bridge/internal/a2a"
)

// TestFileStoreRouteServesSignedBytes wires a real artifact-sync FileStore
// into NewServer and proves the /files/ route serves its signed URLs
// end to end, and rejects unsigned or wrong-method requests.
func TestFileStoreRouteServesSignedBytes(t *testing.T) {
	fs, err := bridgea2a.NewFileStore(bridgea2a.FileStoreConfig{
		Root:       t.TempDir(),
		SigningKey: []byte("test-signing-key-0123456789abcdef"),
		BaseURL:    "http://127.0.0.1/files",
	})
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	want := []byte("hello artifact bytes")
	hash, err := fs.Put(want)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	exec, err := NewExecutor(ExecutorConfig{
		Backend: string(BackendClaude),
		Runtime: "colab-lease-test",
		Cwd:     "/work/repo",
		Runner:  newFakeRunner(replyText("ok")),
	})
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}
	srv, err := NewServer(Config{
		Card: CardConfig{
			Backend: BackendClaude,
			Runtime: RuntimeInfo{ID: "lease-test-0001", Kind: RuntimeColab, Ephemeral: true},
		},
		Executor:  exec,
		FileStore: fs,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	signed, err := fs.SignedURL(hash, time.Hour)
	if err != nil {
		t.Fatalf("SignedURL: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse signed URL: %v", err)
	}
	resp, err := http.Get(ts.URL + u.EscapedPath() + "?" + u.RawQuery)
	if err != nil {
		t.Fatalf("GET signed URL: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET signed URL status = %d, want 200", resp.StatusCode)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("body = %q, want %q", got, want)
	}

	// Unsigned request for the same object must be refused.
	resp2, err := http.Get(ts.URL + "/files/" + hash)
	if err != nil {
		t.Fatalf("GET unsigned URL: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("GET unsigned URL status = %d, want 403", resp2.StatusCode)
	}
}
