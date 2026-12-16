package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/client"
)

func TestPlacementFencesUploadExecAndSession(t *testing.T) {
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-a")
	s := New(Config{Name: "worker", Token: "test-key", AllowSession: true})
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b := client.Backend{Name: "worker", Token: "test-key", URL: h.URL, FallbackURL: "http://unused.invalid"}
	c, err := client.NewForPlacement(b, "lease-a")
	if err != nil {
		t.Fatal(err)
	}
	if c.B.FallbackURL != "" {
		t.Fatal("bound requests may not fall back")
	}
	if err := c.VerifyPlacement(ctx); err != nil {
		t.Fatalf("correct placement refused: %v", err)
	}
	dir := t.TempDir()
	if err := c.PutFile(ctx, dir, "bound", []byte("fixture"), 0600); err != nil {
		t.Fatalf("bound upload failed: %v", err)
	}

	// Another generation is now listening behind the same backend URL.
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-b")
	conflict := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "409") {
			t.Errorf("wrong placement: want HTTP 409, got %v", err)
		}
	}
	conflict(c.VerifyPlacement(ctx))
	conflict(c.PutFile(ctx, dir, "wrong", []byte("fixture"), 0600))
	_, err = c.Exec(ctx, client.ExecReq{Cwd: dir, Argv: []string{"/bin/true"}}, nil)
	conflict(err)
	ws, err := c.SessionResumable(ctx, dir, []string{"/bin/true"})
	if ws != nil {
		_ = ws.Close()
	}
	conflict(err)
	if _, err := os.Stat(filepath.Join(dir, "wrong")); !os.IsNotExist(err) {
		t.Fatalf("wrong lease wrote a file, stat=%v", err)
	}
	b.Name = "wrong-worker"
	wrongName, err := client.NewForPlacement(b, "lease-b")
	if err != nil {
		t.Fatal(err)
	}
	conflict(wrongName.VerifyPlacement(ctx))
	b.Name = "worker"
	if err := client.New(b).PutFile(ctx, dir, "legacy", []byte("fixture"), 0600); err != nil {
		t.Fatalf("legacy request changed: %v", err)
	}
}

func TestPlacementSignatureRejectedByLegacyVerifier(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := auth.Verify("test-key", r.Header.Get(auth.HeaderTs), r.Header.Get(auth.HeaderNonce), r.Method,
			r.URL.Path, r.URL.RawQuery, "", r.Header.Get(auth.HeaderSig), time.Now()); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer h.Close()
	c, err := client.NewForPlacement(client.Backend{Name: "worker", URL: h.URL, Token: "test-key"}, "lease-a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.VerifyPlacement(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("legacy verifier accepted a placement signature: %v", err)
	}
}
