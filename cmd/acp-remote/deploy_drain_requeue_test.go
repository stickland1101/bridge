package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredPlaneDeployWindowErrorClassification(t *testing.T) {
	// Real unix dial to an absent admin socket produces the production error
	// chain (url/net/os -> ENOENT). It must be transient so the existing spawn
	// breaker backs off and retries instead of immediately cancelling spawn.
	sock := filepath.Join(shortSocketDir(t), "missing-admin.sock")
	conn, dialErr := net.Dial("unix", sock)
	if conn != nil {
		_ = conn.Close()
	}
	if dialErr == nil {
		t.Fatal("test setup unexpectedly connected to missing unix socket")
	}
	wrapped := fmt.Errorf("capability-only: capability issuance failed: cred-dispatch: resolve parent lease binding: cred-dispatch: admin socket: %w", dialErr)
	if !isTransientSpawnError(wrapped) {
		t.Fatalf("absent admin socket during deploy window must be transient: %v", wrapped)
	}

	// Synthetic production-shape error strings (e.g. remote fixtures) also
	// classify as transient; deterministic config/denials must stay fatal.
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "string no such file",
			err:  errors.New(`capability-only: capability issuance failed: cred-dispatch: resolve parent lease binding: cred-dispatch: admin socket: Get "http://unix/v1/capability/self": dial unix /home/collin/.local/state/bridge/cred-broker/admin.sock: connect: no such file or directory`),
			want: true,
		},
		{
			name: "string connection refused",
			err:  errors.New("capability-only: capability issuance failed: cred-dispatch: admin socket: dial unix /run/cred.sock: connect: connection refused"),
			want: true,
		},
		{
			name: "lease token map file absent",
			err:  fmt.Errorf("capability-only: lease capability unavailable: lease token file: %w", &os.PathError{Op: "lstat", Path: "/state/lease.token", Err: os.ErrNotExist}),
			want: true,
		},
		{
			name: "old unit string dial refused stays fatal",
			err:  errors.New("capability-only: capability issuance failed: cred-dispatch: admin socket: dial refused"),
			want: false,
		},
		{
			name: "admin socket not configured",
			err:  errors.New("capability-only: capability issuance failed: cred-dispatch: admin socket is not configured"),
			want: false,
		},
		{
			name: "admin socket permission denied",
			err:  errors.New("capability-only: capability issuance failed: cred-dispatch: admin socket: dial unix /run/cred.sock: connect: permission denied"),
			want: false,
		},
		{
			name: "token file mode misconfigured",
			err:  errors.New("capability-only: lease capability unavailable: lease token file mode 0644 is not 0600"),
			want: false,
		},
		{
			name: "broker denial status 403",
			err:  errors.New("capability-only: capability issuance failed: cred-dispatch: admin status 403: forbidden"),
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransientSpawnError(tc.err); got != tc.want {
				t.Fatalf("isTransientSpawnError(%v)=%v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestCredPlaneUnavailableReasonReportsMissingLeaseTokenMap(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-lease.token")
	r := &acpRunner{
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{
			Mode: credDispatchModeLease,
			LeaseTokenFiles: map[string]string{
				"stickland1101/bridge.git": missing,
			},
		}},
	}
	reason := r.credPlaneUnavailableReason()
	if reason == "" {
		t.Fatal("missing mapped lease token file must be reported as deploy hold reason")
	}
	if !containsAll(reason, "lease token", "stickland1101/bridge.git", missing) {
		t.Fatalf("hold reason lacks repo/path detail: %q", reason)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
