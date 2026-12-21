package server

import (
	"os"
	"path/filepath"
	"testing"
)

// 白名单只做字符串前缀时，根目录里的软链可以指到外面：
// /work/link -> /etc，随后 /work/link/passwd 会通过前缀检查。
func TestResolvePathRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("当前环境不支持软链: %v", err)
	}

	srv := New(Config{AllowedRoots: []string{root}})
	if _, err := srv.resolvePath(filepath.Join(root, "escape", "secret")); err == nil {
		t.Fatal("软链越界路径被放行")
	}
	// 软链指向根目录内部仍然允许。
	inside := filepath.Join(root, "inside")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(root, "inside-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.resolvePath(filepath.Join(root, "inside-link", "f")); err != nil {
		t.Fatalf("根目录内部软链被误拒: %v", err)
	}
}

// 新建目录/文件尚不存在时不能因为 EvalSymlinks 失败就拒绝。
func TestResolvePathAllowsMissingSuffix(t *testing.T) {
	root := t.TempDir()
	srv := New(Config{AllowedRoots: []string{root}})
	got, err := srv.resolvePath(filepath.Join(root, "new", "dir", "file"))
	if err != nil {
		t.Fatalf("不存在的新建路径被拒: %v", err)
	}
	if got != filepath.Join(root, "new", "dir", "file") {
		t.Fatalf("resolvePath 改写了调用方路径: %q", got)
	}
}

// 悬空软链（目标还不存在）也必须解析：/work/link -> /outside/missing，
// 随后 /work/link/file 不能在“最长存在前缀”里被当成根内普通路径。
func TestResolvePathRejectsDanglingSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(root, "dangling")); err != nil {
		t.Skipf("当前环境不支持软链: %v", err)
	}

	srv := New(Config{AllowedRoots: []string{root}})
	if _, err := srv.resolvePath(filepath.Join(root, "dangling", "file")); err == nil {
		t.Fatal("悬空软链越界路径被放行")
	}
}
