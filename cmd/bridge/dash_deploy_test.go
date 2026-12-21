package main

// ROOTFIX-AUTHFIX（2026-12-02）：部署面口令注入回归。
//
// 这些用例把「代码 -auth-file」和「仓库部署脚本」钉在一起：
//   - entrypoint 只把路径传给 -auth-file，绝不把文件内容拼进 argv；
//   - 凭据文件缺失时降级为无认证（仅回环），不静默带病启动；
//   - keepalive 的 status 探测也不把口令放进 curl argv；
//   - compose 的 dash-tasks 服务仍然经 entrypoint 启动（不直接写 -auth）。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	dashTasksEntrypoint  = "../../deploy/docker/entrypoint-dash-tasks.sh"
	dashTasksKeepalive   = "../../deploy/dash-tasks-keepalive.sh"
	dashControlCompose   = "../../deploy/docker/compose.control.yml"
	dashTestCredential   = "alice:DEPLOY-TEST-SECRET-donotprint"
	dashTestAuthFileName = "dash-tasks.auth"
)

func runDashEntrypoint(t *testing.T, env []string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", dashTasksEntrypoint)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// fakeBridge 写一个把 argv 落盘的假二进制，返回 (路径, argv 文件路径)。
func fakeBridge(t *testing.T, dir string) (string, string) {
	t.Helper()
	argvFile := filepath.Join(dir, "argv.txt")
	bin := filepath.Join(dir, "fake-bridge")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argvFile + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argvFile
}

func readDashArgv(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("假 bridge 未被调用（argv 文件缺失）: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func hasArgPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestDashTasksEntrypointPassesAuthFileOnly(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(state, dashTestAuthFileName)
	if err := os.WriteFile(authPath, []byte(dashTestCredential+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, argvFile := fakeBridge(t, dir)

	out, err := runDashEntrypoint(t, []string{
		"BRIDGE_BIN=" + bin,
		"BRIDGE_STATE_DIR=" + state,
		"BRIDGE_CONFIG=" + filepath.Join(dir, "backends.json"),
	})
	if err != nil {
		t.Fatalf("entrypoint 失败: %v\n%s", err, out)
	}
	args := readDashArgv(t, argvFile)
	if !hasArgPair(args, "-auth-file", authPath) {
		t.Errorf("argv 缺少 -auth-file %s: %v", authPath, args)
	}
	for _, a := range args {
		if a == "-auth" {
			t.Errorf("argv 仍含已废弃的 -auth：%v", args)
		}
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, dashTestCredential) || strings.Contains(joined, "DEPLOY-TEST-SECRET") {
		t.Error("口令值泄漏进 argv/ps")
	}
	if strings.Contains(out, dashTestCredential) || strings.Contains(out, "DEPLOY-TEST-SECRET") {
		t.Error("口令值泄漏进 entrypoint 日志")
	}
}

func TestDashTasksEntrypointWarnsOnWidePermissions(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(state, dashTestAuthFileName)
	if err := os.WriteFile(authPath, []byte(dashTestCredential+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(authPath, 0o644); err != nil {
		t.Fatal(err)
	}
	bin, argvFile := fakeBridge(t, dir)

	out, err := runDashEntrypoint(t, []string{
		"BRIDGE_BIN=" + bin,
		"BRIDGE_STATE_DIR=" + state,
		"BRIDGE_CONFIG=" + filepath.Join(dir, "backends.json"),
	})
	if err != nil {
		t.Fatalf("entrypoint 失败: %v\n%s", err, out)
	}
	if !strings.Contains(out, "0600") || !strings.Contains(out, authPath) {
		t.Errorf("权限过宽时应提示路径与 0600 要求:\n%s", out)
	}
	// 仍然只传路径：dash 自己会因权限位拒绝启动，不会把口令读到 argv 里。
	if args := readDashArgv(t, argvFile); !hasArgPair(args, "-auth-file", authPath) {
		t.Errorf("argv 缺少 -auth-file %s: %v", authPath, args)
	}
}

func TestDashTasksEntrypointMissingFileStartsWithoutAuth(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	bin, argvFile := fakeBridge(t, dir)

	out, err := runDashEntrypoint(t, []string{
		"BRIDGE_BIN=" + bin,
		"BRIDGE_STATE_DIR=" + state,
		"BRIDGE_CONFIG=" + filepath.Join(dir, "backends.json"),
	})
	if err != nil {
		t.Fatalf("凭据缺失时 entrypoint 不应失败（仅回环降级）: %v\n%s", err, out)
	}
	if !strings.Contains(out, "无认证") {
		t.Errorf("凭据缺失应给出明确告警:\n%s", out)
	}
	args := readDashArgv(t, argvFile)
	for _, a := range args {
		if a == "-auth" || a == "-auth-file" {
			t.Errorf("凭据文件缺失时不应传认证参数: %v", args)
		}
	}
}

// 静态守卫：仓库里的部署脚本不得再把凭据内容拼进 argv。
func TestDashDeployScriptsDoNotInlineCredential(t *testing.T) {
	for _, path := range []string{dashTasksEntrypoint, dashTasksKeepalive, "../../deploy/dash-tasks-keepalive.sh"} {
		src := string(mustReadFile(t, path))
		if strings.Contains(src, `-auth "$(`) || strings.Contains(src, `-auth "$(cat`) {
			t.Errorf("%s 仍把口令内容拼进 -auth 参数", path)
		}
		if strings.Contains(src, `-u "$(cat`) {
			t.Errorf("%s 仍把口令放进 curl -u argv", path)
		}
	}

	entry := string(mustReadFile(t, dashTasksEntrypoint))
	if !strings.Contains(entry, "-auth-file") {
		t.Fatalf("%s 应通过 -auth-file 传凭据路径", dashTasksEntrypoint)
	}
	keepalive := string(mustReadFile(t, dashTasksKeepalive))
	if !strings.Contains(keepalive, `-auth-file "$AUTH_FILE"`) {
		t.Fatalf("%s 应以 -auth-file 传文件路径", dashTasksKeepalive)
	}
	if strings.Contains(keepalive, "DASH_AUTH=(-auth ") {
		t.Fatalf("%s 仍用已废弃的 -auth", dashTasksKeepalive)
	}
}

// compose 的 dash-tasks 服务必须走 entrypoint，不能在 command 里直接写 -auth。
func TestDashDeployWiresInProcessCollector(t *testing.T) {
	cases := map[string][]string{
		dashControlCompose: {
			"-collect-interval ${BRIDGE_DASH_COLLECT_INTERVAL:-60s}",
			"-collect-timeout ${BRIDGE_DASH_COLLECT_TIMEOUT:-50s}",
		},
		"../../deploy/docker/run-control-docker.sh": {
			"-collect-interval ${BRIDGE_DASH_COLLECT_INTERVAL:-60s}",
			"-collect-timeout ${BRIDGE_DASH_COLLECT_TIMEOUT:-50s}",
		},
		"../../deploy/systemd/bridge-dash.service": {
			"-collect-interval 60s", "-collect-timeout 50s",
		},
		"../../deploy/dash-keepalive.sh": {
			`-collect-interval "${BRIDGE_DASH_COLLECT_INTERVAL:-60s}"`,
			`-collect-timeout "${BRIDGE_DASH_COLLECT_TIMEOUT:-50s}"`,
		},
	}
	for path, wants := range cases {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		body := string(raw)
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", path, want)
			}
		}
	}
}

func TestControlComposeDashTasksUsesEntrypoint(t *testing.T) {
	src := string(mustReadFile(t, dashControlCompose))
	block := composeServiceBlock(t, src, "dash-tasks")
	if !strings.Contains(block, "entrypoint-dash-tasks.sh") {
		t.Errorf("dash-tasks 应由 entrypoint-dash-tasks.sh 启动:\n%s", block)
	}
	if strings.Contains(block, "-auth ") || strings.Contains(block, "-auth-file ") {
		t.Errorf("dash-tasks 的凭据参数应由 entrypoint 注入，不写在 compose command 里:\n%s", block)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

// composeServiceBlock 返回 compose 中某个 service 的文本块。
func composeServiceBlock(t *testing.T, src, name string) string {
	t.Helper()
	lines := strings.Split(src, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+name+":" {
			start = i
			continue
		}
		if start >= 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":") {
			return strings.Join(lines[start:i], "\n")
		}
	}
	if start < 0 {
		t.Fatalf("compose service %q 未找到", name)
	}
	return strings.Join(lines[start:], "\n")
}
