package credtools

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// plan-220774ea: waitAdminSock is the deploy-race gate before bootstrap.
func startHealthzSock(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ln, err := credbroker.ListenAdminSocket(sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return sock
}

func TestWaitAdminSockReadyLogsKeywords(t *testing.T) {
	sock := startHealthzSock(t)
	for _, wait := range []string{"", "abc", "-5", "5"} {
		var out bytes.Buffer
		getenv := func(k string) string {
			if k == "BRIDGE_CRED_ADMIN_WAIT_S" {
				return wait
			}
			return ""
		}
		if err := waitAdminSock(context.Background(), sock, getenv, &out); err != nil {
			t.Fatalf("wait=%q: %v", wait, err)
		}
		for _, kw := range []string{"broker_admin_sock_ready", "deploy_race_ok=true", "sock=" + sock} {
			if !strings.Contains(out.String(), kw) {
				t.Fatalf("wait=%q log %q missing %q", wait, out.String(), kw)
			}
		}
	}
}

func TestWaitAdminSockTimeoutBounded(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.sock")
	for _, wait := range []string{"0", "1"} {
		var out bytes.Buffer
		getenv := func(k string) string {
			if k == "BRIDGE_CRED_ADMIN_WAIT_S" {
				return wait
			}
			return ""
		}
		start := time.Now()
		err := waitAdminSock(context.Background(), missing, getenv, &out)
		if err == nil {
			t.Fatalf("wait=%q missing sock: want timeout error", wait)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("wait=%q not bounded by env: %v", wait, elapsed)
		}
		if strings.Contains(out.String(), "deploy_race_ok=true") {
			t.Fatalf("wait=%q logged ready on timeout: %q", wait, out.String())
		}
	}
}
