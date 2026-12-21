package archive

// 2026-12-03 事故回归：预同步 walk 到不可读条目/套接字/systemd-private-* 时必须
// 跳过并计数，不能 abort 整个 push。这里用 openFile 注入确定性的 EACCES，
// 使测试在 root 与非 root 下都走同一条“打不开”的分支。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/testsock"
)

func tarEntryNames(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	names := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[strings.TrimSuffix(hdr.Name, "/")] = true
	}
	return names
}

// shortSocketDir returns a short directory for a tree that contains a real
// unix socket. The socket path must fit sockaddr_un.sun_path (107 bytes on
// Linux), but t.TempDir() honours $TMPDIR, which may itself be longer than
// that — net.Listen then fails with "bind: invalid argument". The socket
// must live inside the walked tree, so the tree root itself is short here.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

func makeSyncSkipTree(t *testing.T) (root, locked, private string, opt Options) {
	t.Helper()
	root = shortSocketDir(t)
	locked = filepath.Join(root, "locked.bin")
	if err := os.WriteFile(locked, []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "keep2.txt"), []byte("keep2"), 0o644); err != nil {
		t.Fatal(err)
	}
	private = filepath.Join(root, "systemd-private-1234-systemd-logind.service-abc")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "secret"), []byte("systemd"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("创建 unix socket: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	stats := &SkipStats{}
	opt = Options{
		SkipStats: stats,
		openFile: func(p string) (*os.File, error) {
			if p == locked {
				return nil, &os.PathError{Op: "open", Path: p, Err: os.ErrPermission}
			}
			return os.Open(p)
		},
	}
	return root, locked, private, opt
}

func TestPushSkipsUnreadableNonRegularAndSystemdPrivate(t *testing.T) {
	root, locked, private, opt := makeSyncSkipTree(t)
	var buf bytes.Buffer
	if err := TarGz(&buf, root, opt); err != nil {
		t.Fatalf("不可读/非常规/模式目录不应 abort 整个 push: %v", err)
	}
	got := tarEntryNames(t, buf.Bytes())
	for _, want := range []string{"keep.txt", "sub/keep2.txt"} {
		if !got[want] {
			t.Errorf("正常文件缺失: %s", want)
		}
	}
	for _, bad := range []string{
		filepath.ToSlash(strings.TrimPrefix(locked, root+string(os.PathSeparator))),
		"agent.sock",
		filepath.ToSlash(strings.TrimPrefix(private, root+string(os.PathSeparator))),
		filepath.ToSlash(strings.TrimPrefix(private, root+string(os.PathSeparator)) + "/secret"),
	} {
		if got[bad] {
			t.Errorf("被跳过的条目不应出现在 tar 里: %s", bad)
		}
	}
	stats := opt.SkipStats
	if stats.Unreadable == 0 {
		t.Error("不可读文件应计入 Unreadable")
	}
	if stats.NonRegular == 0 {
		t.Error("socket 应计入 NonRegular")
	}
	if stats.Pattern == 0 {
		t.Error("systemd-private-* 应计入 Pattern")
	}
}

func TestManifestSkipsUnreadableNonRegularAndSystemdPrivate(t *testing.T) {
	root, _, private, opt := makeSyncSkipTree(t)
	m, err := BuildWorkspaceManifest(root, opt)
	if err != nil {
		t.Fatalf("不可读/非常规/模式目录不应 abort 清单构建: %v", err)
	}
	got := manifestByPath(m)
	for _, want := range []string{"keep.txt", "sub/keep2.txt"} {
		if _, ok := got[want]; !ok {
			t.Errorf("正常文件缺失: %s", want)
		}
	}
	for _, bad := range []string{
		"locked.bin",
		"agent.sock",
		filepath.ToSlash(strings.TrimPrefix(private, root+string(os.PathSeparator))),
		filepath.ToSlash(strings.TrimPrefix(private, root+string(os.PathSeparator)) + "/secret"),
	} {
		if _, ok := got[bad]; ok {
			t.Errorf("被跳过的条目不应出现在 manifest 里: %s", bad)
		}
	}
	stats := opt.SkipStats
	if stats.Unreadable == 0 || stats.NonRegular == 0 || stats.Pattern == 0 {
		t.Errorf("清单跳过计数不完整: %s", stats)
	}
}
