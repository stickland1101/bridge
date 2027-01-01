package credbroker

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// ListenAdminSocket creates the broker admin unix socket (0600). A stale
// socket from a previous broker is removed; a regular file at the path is
// never clobbered. The parent dir is created 0700.
func ListenAdminSocket(path string) (net.Listener, error) {
	if err := checkUnixSocketPath(path); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("admin socket path %s exists and is not a socket", path)
		}
		_ = os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("admin socket dir: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen admin socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("chmod admin socket: %w", err)
	}
	return ln, nil
}

// AdminSockReady reports whether the admin socket answers HTTP /healthz.
// Mere file existence (stale socket, regular file) is not readiness.
func AdminSockReady(ctx context.Context, path string) bool {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://admin/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

// WaitAdminSockReady polls AdminSockReady until ready or timeout (bounded,
// fail-fast; no fixed sleep dependency for callers).
func WaitAdminSockReady(ctx context.Context, path string, timeout time.Duration) error {
	if err := checkUnixSocketPath(path); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		if AdminSockReady(ctx, path) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout after %s waiting for broker admin.sock readiness: %s", timeout, path)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
