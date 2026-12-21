package main

// ROOTFIX-AUTHFIX（2026-12-02）：dash 的 Basic 凭据改走文件注入。
//
// 背景：bridge-dash-tasks 的启动命令曾经是 `-auth "$(cat dash-tasks.auth)"`，
// 口令明文进 argv，ps / docker top 本机可见。这里锁住新约定：
//   - -auth-file 读 user:pass，文件权限必须 0600（组/其他位一律拒绝）；
//   - -auth-file 与 -auth 同时给出时文件优先；
//   - 报错信息不含口令值（避免日志二次泄漏）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAuthFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	// os.WriteFile 受 umask 影响；显式 chmod 让权限用例稳定。
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveDashAuthFromFile(t *testing.T) {
	p := writeAuthFile(t, "dash.auth", "alice:s3cret-value\n", 0o600)
	got, err := resolveDashAuth("", p)
	if err != nil {
		t.Fatalf("resolveDashAuth: %v", err)
	}
	if got != "alice:s3cret-value" {
		t.Fatalf("凭据读取不对（不应包含换行）: %q", got)
	}
}

func TestResolveDashAuthTrimsWhitespace(t *testing.T) {
	p := writeAuthFile(t, "dash.auth", "  alice:pw  \r\n", 0o600)
	got, err := resolveDashAuth("", p)
	if err != nil {
		t.Fatalf("resolveDashAuth: %v", err)
	}
	if got != "alice:pw" {
		t.Fatalf("应去掉首尾空白: %q", got)
	}
}

func TestResolveDashAuthFileWinsOverInline(t *testing.T) {
	p := writeAuthFile(t, "dash.auth", "from-file:pw\n", 0o600)
	got, err := resolveDashAuth("from-inline:other", p)
	if err != nil {
		t.Fatalf("resolveDashAuth: %v", err)
	}
	if got != "from-file:pw" {
		t.Fatalf("-auth-file 应优先于 -auth，得到 %q", got)
	}
}

func TestResolveDashAuthInlineFallback(t *testing.T) {
	got, err := resolveDashAuth(" legacy:secret ", "")
	if err != nil {
		t.Fatalf("resolveDashAuth: %v", err)
	}
	if got != "legacy:secret" {
		t.Fatalf("回退 -auth 应去掉空白: %q", got)
	}
	if got, err := resolveDashAuth("", ""); err != nil || got != "" {
		t.Fatalf("两者都不给应返回空串且不报错: %q %v", got, err)
	}
}

func TestResolveDashAuthFileErrors(t *testing.T) {
	dir := t.TempDir()
	empty := writeAuthFile(t, "empty.auth", "\n \n", 0o600)
	noColon := writeAuthFile(t, "nocolon.auth", "aliceonly\n", 0o600)

	cases := []struct {
		name string
		file string
		want string
	}{
		{"文件缺失", filepath.Join(dir, "missing.auth"), "读取 -auth-file"},
		{"文件是目录", dir, "是目录"},
		{"权限 0644", writeAuthFile(t, "w0644.auth", "alice:pw\n", 0o644), "0600"},
		{"权限 0640", writeAuthFile(t, "w0640.auth", "alice:pw\n", 0o640), "0600"},
		{"权限 0604", writeAuthFile(t, "w0604.auth", "alice:pw\n", 0o604), "0600"},
		{"空文件", empty, "为空"},
		{"缺冒号", noColon, "user:pass"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveDashAuth("", c.file)
			if err == nil {
				t.Fatalf("应报错却成功: %q", got)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("错误信息应包含 %q，得到 %v", c.want, err)
			}
			if got != "" {
				t.Errorf("报错时不应返回凭据: %q", got)
			}
		})
	}
}

// 权限错误的信息里只允许出现路径与权限位，不能把口令带出来。
func TestResolveDashAuthErrorDoesNotLeakSecret(t *testing.T) {
	const secret = "TOPSECRET-donotprint"
	p := writeAuthFile(t, "wide.auth", "alice:"+secret+"\n", 0o644)
	_, err := resolveDashAuth("", p)
	if err == nil {
		t.Fatal("0644 文件应被拒绝")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "alice:") {
		t.Fatalf("错误信息泄漏凭据: %v", err)
	}
}

func TestResolveDashAuthRejectsSymlinkToWideFile(t *testing.T) {
	target := writeAuthFile(t, "real.auth", "alice:pw\n", 0o644)
	link := filepath.Join(t.TempDir(), "link.auth")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink 不可用: %v", err)
	}
	if _, err := resolveDashAuth("", link); err == nil {
		t.Fatal("符号链接指向 0644 目标时应按目标权限拒绝")
	}
}
