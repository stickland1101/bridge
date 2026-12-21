package client

// 2026-12-03 事故的端到端回归：PushDirStream 走真实 archive walk，
// 树里的不可读文件 / unix socket / systemd-private-* 目录不能让 push 失败。

import (
	"bytes"
	"context"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/testsock"
)

// shortSocketDir returns a short directory for a tree that contains a real
// unix socket. The socket path must fit sockaddr_un.sun_path (107 bytes on
// Linux), but t.TempDir() (used by writeTree) honours $TMPDIR, which may
// itself be longer than that — net.Listen then fails with "bind: invalid
// argument". The socket must live inside the pushed tree, so this test
// builds its tree in a short directory instead of via writeTree.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

func TestPushDirStreamSkipsUnreadableNonRegularAndSystemdPrivate(t *testing.T) {
	src := shortSocketDir(t)
	for rel, content := range map[string]string{
		"keep.txt": "keep",
		"systemd-private-1234-systemd-logind.service-abc/secret": "systemd",
	} {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	private := filepath.Join(src, "systemd-private-1234-systemd-logind.service-abc")
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(src, "locked.bin")
	if err := os.WriteFile(locked, []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(src, "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("创建 unix socket: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", t.TempDir())
	cap := &putCapture{}
	srv := httptest.NewServer(cap.handler(t, true))
	defer srv.Close()
	c := New(Backend{Name: "t", URL: srv.URL})
	if _, err := c.PushDirStream(context.Background(), src, "/work/x", 0); err != nil {
		t.Fatalf("push 不应因不可读/非常规/模式目录失败: %v", err)
	}
	_, _, _, _, _, body := cap.snapshot()
	dst := t.TempDir()
	if _, err := archive.ExtractTarGz(bytes.NewReader(body), dst); err != nil {
		t.Fatalf("推送产物解包失败: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "keep.txt")); err != nil || string(b) != "keep" {
		t.Fatalf("正常文件未到远端: %q %v", b, err)
	}
	for _, bad := range []string{"agent.sock", "systemd-private-1234-systemd-logind.service-abc", "systemd-private-1234-systemd-logind.service-abc/secret"} {
		if _, err := os.Lstat(filepath.Join(dst, bad)); err == nil {
			t.Errorf("被跳过的条目不应出现在远端: %s", bad)
		}
	}
	if os.Geteuid() != 0 {
		if _, err := os.Lstat(filepath.Join(dst, "locked.bin")); err == nil {
			t.Error("不可读文件不应出现在远端")
		}
	}
}
