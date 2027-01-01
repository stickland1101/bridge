package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
)

// newFakeWatchSocket starts a minimal lease admin plane on a real 0600 unix
// socket. The bootstrap response carries initialExp and a 1s renew interval so
// the watcher tick fires quickly; each renew returns renewedExp and (when set)
// a rotated token.
func newFakeWatchSocket(t *testing.T, initialExp, renewedExp, maxExp time.Time, rotatedToken string) string {
	t.Helper()
	var renews atomic.Int64
	mux := http.NewServeMux()
	// Real broker admin handler serves /healthz (server.go AdminHandler);
	// cred-lease waitAdminSock gates bootstrap on it (plan-220774ea).
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/v1/lease/bootstrap", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "cbt_bootstrap_test", "id": "cap-watch", "lease": "lease-cli",
			"lane": "lane-cli", "backend": "colab-cli", "repo": "owner/demo.git",
			"kind": "git", "expires_at": initialExp, "max_expires_at": maxExp,
			"renew_interval_s": 1, "max_renews": 4,
		})
	})
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, _ *http.Request) {
		resp := map[string]any{
			"id": "cap-watch", "expires_at": renewedExp, "max_expires_at": maxExp,
			"renew_count": int(renews.Add(1)), "max_renews": 4,
		}
		if rotatedToken != "" {
			resp["token"] = rotatedToken
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	socket := filepath.Join(shortSocketDir(t), "fake-admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewUnstartedServer(mux)
	hs.Listener.Close()
	hs.Listener = ln
	hs.Start()
	t.Cleanup(hs.Close)
	return socket
}

func waitForEnvLine(t *testing.T, path, want string, cancel context.CancelFunc, done <-chan int, errb *bytes.Buffer) string {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		raw, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(raw), want) {
			return string(raw)
		}
		if time.Now().After(deadline) {
			cancel()
			code := <-done
			// Never echo env file contents: they carry the capability token.
			t.Fatalf("env file never contained %q after watch renew; code=%d stderr=%s", want, code, errb.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestRunWatchRenewRewritesEnvAndRotatedToken(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	initialExp := now.Add(2 * time.Minute)
	renewedExp := now.Add(2 * time.Hour)
	maxExp := now.Add(4 * time.Hour)
	const rotatedToken = "cbt_rotated_test"
	socket := newFakeWatchSocket(t, initialExp, renewedExp, maxExp, rotatedToken)

	dir := t.TempDir()
	spec := writeDecl(t, dir)
	envPath := filepath.Join(dir, "lane.env")
	tokenPath := filepath.Join(dir, "lease.token")
	env := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   socket,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{
			"watch", "-spec", spec, "-broker-url", "http://127.0.0.1:18996",
			"-env-out", envPath, "-token-out", tokenPath,
		}, envFunc(env), &out, &errb)
	}()

	wantExp := "BRIDGE_CRED_EXPIRES=" + renewedExp.Format(time.RFC3339)
	text := waitForEnvLine(t, envPath, wantExp, cancel, done, &errb)
	if strings.Contains(text, "BRIDGE_CRED_EXPIRES="+initialExp.Format(time.RFC3339)) {
		t.Fatal("env file still has the bootstrap EXPIRES after renew")
	}
	keys := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "BRIDGE_CRED_") && strings.Contains(line, "=") {
			keys++
		}
	}
	if keys != 7 {
		t.Fatalf("env file has %d BRIDGE_CRED_ keys, want 7", keys)
	}
	if !strings.Contains(text, "BRIDGE_CRED_TOKEN="+rotatedToken+"\n") {
		t.Fatal("env file did not pick up the rotated token")
	}
	if fi, err := os.Stat(envPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode = %v err=%v, want 0600", fi.Mode(), err)
	}
	tokRaw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(tokRaw)) != rotatedToken {
		t.Fatal("token-out was not synced with the rotated token")
	}
	if fi, err := os.Stat(tokenPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v err=%v, want 0600", fi.Mode(), err)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("watch exit = %d stderr=%s", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop after cancel")
	}
}

// TestRunWatchRenewKeepsDirectFetchPassthrough pins the renewal writeback: the
// watcher rewrites lane.env from the session snapshot, so a passthrough switch
// that only survived the first write would vanish on the first renew and send
// fetch back through the broker packfile relay.
func TestRunWatchRenewKeepsDirectFetchPassthrough(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	initialExp := now.Add(2 * time.Minute)
	renewedExp := now.Add(2 * time.Hour)
	maxExp := now.Add(4 * time.Hour)
	socket := newFakeWatchSocket(t, initialExp, renewedExp, maxExp, "")

	dir := t.TempDir()
	spec := writeDecl(t, dir)
	envPath := filepath.Join(dir, "lane.env")
	env := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   socket,
		credtools.EnvDirectFetch:     "on",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{
			"watch", "-spec", spec, "-broker-url", "http://127.0.0.1:18996",
			"-env-out", envPath,
		}, envFunc(env), &out, &errb)
	}()

	wantExp := "BRIDGE_CRED_EXPIRES=" + renewedExp.Format(time.RFC3339)
	text := waitForEnvLine(t, envPath, wantExp, cancel, done, &errb)
	if !strings.Contains(text, credtools.EnvDirectFetch+"=1\n") {
		t.Fatalf("renewed lane env lost the %s passthrough", credtools.EnvDirectFetch)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("watch exit = %d stderr=%s", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop after cancel")
	}
}
