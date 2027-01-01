package credbroker

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// plan-220774ea: broker admin.sock readiness is a real unix-socket HTTP
// healthz, not mere file existence; cred-lease waits bounded for it.
func TestListenAdminSocketReady(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "run", "admin.sock")
	ln, err := ListenAdminSocket(sock)
	if err != nil {
		t.Fatalf("ListenAdminSocket: %v", err)
	}
	defer ln.Close()
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat sock: %v", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("not a socket: %v", fi.Mode())
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("sock perm = %o, want 600", fi.Mode().Perm())
	}
	srv := &http.Server{Handler: (&Server{}).AdminHandler()}
	go srv.Serve(ln)
	defer srv.Close()
	if err := WaitAdminSockReady(context.Background(), sock, 5*time.Second); err != nil {
		t.Fatalf("WaitAdminSockReady: %v", err)
	}
}

func TestWaitAdminSockReadyTimeoutAndRegularFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.sock")
	start := time.Now()
	if err := WaitAdminSockReady(context.Background(), missing, 300*time.Millisecond); err == nil {
		t.Fatal("missing sock: want timeout error")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("wait not bounded: %v", time.Since(start))
	}
	regular := filepath.Join(dir, "regular.sock")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenAdminSocket(regular); err == nil {
		t.Fatal("regular file at sock path: want refusal, never clobber")
	}
	if err := WaitAdminSockReady(context.Background(), regular, 300*time.Millisecond); err == nil {
		t.Fatal("regular file is not readiness: want error")
	}
}

func TestWaitAdminSockReadyDelayed(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "admin.sock")
	go func() {
		time.Sleep(200 * time.Millisecond)
		ln, err := ListenAdminSocket(sock)
		if err != nil {
			return
		}
		defer ln.Close()
		_ = http.Serve(ln, (&Server{}).AdminHandler())
	}()
	if err := WaitAdminSockReady(context.Background(), sock, 5*time.Second); err != nil {
		t.Fatalf("delayed sock: %v", err)
	}
}
