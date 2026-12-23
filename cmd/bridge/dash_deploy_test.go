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

// Production collect-dash is the external per-minute scheduler installed by
// deploy/collect-dash-cron/deploy-ensure.sh (systemd timer first, cron
// fallback). Deployment entrypoints must not also enable dash's in-process
// collector: on a rebuilt host that would run two collectors against the same
// bridge.db writer lock. -collect-interval stays an explicit manual opt-in
// (default 0) only.
func TestDashDeployUsesSingleExternalCollectScheduler(t *testing.T) {
	entrypoints := []string{
		dashControlCompose,
		"../../deploy/docker/run-control-docker.sh",
		"../../deploy/docker/run-control-compose.sh",
		"../../deploy/systemd/bridge-dash.service",
		"../../deploy/dash-keepalive.sh",
		"../../deploy/docker/containers.spec.json",
	}
	forbidden := []string{
		"-collect-interval",
		"-collect-timeout",
		"BRIDGE_DASH_COLLECT_INTERVAL",
		"BRIDGE_DASH_COLLECT_TIMEOUT",
	}
	for _, path := range entrypoints {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		body := string(raw)
		for _, token := range forbidden {
			if strings.Contains(body, token) {
				t.Errorf("%s must not enable dash in-process collect (%q); external scheduler is the single collector", path, token)
			}
		}
	}
	for _, path := range []string{
		"../../deploy/docker/run-control-compose.sh",
		"../../deploy/docker/run-control-docker.sh",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(raw), "deploy/collect-dash-cron/deploy-ensure.sh") {
			t.Errorf("%s must wire the external collect-dash scheduler", path)
		}
	}
}

// dash_snapshots writer must be genuinely enabled on every deploy form, with
// BRIDGE_DASH_SNAPSHOTS_WRITE plumbed through so the escape switch reaches the
// process that runs SyncDashSnapshot. Cron/timer collect uses docker exec into
// bridge-dash, so the compose dash env covers both schedulers too.
func TestDashDeployWiresSnapshotWriterEscapeSwitch(t *testing.T) {
	compose := string(mustReadFile(t, dashControlCompose))
	dashBlock := composeServiceBlock(t, compose, "dash")
	if !strings.Contains(dashBlock, `BRIDGE_DASH_SNAPSHOTS_WRITE: "${BRIDGE_DASH_SNAPSHOTS_WRITE:-1}"`) {
		t.Errorf("compose dash service missing default-ON BRIDGE_DASH_SNAPSHOTS_WRITE passthrough:\n%s", dashBlock)
	}

	dockerSh := string(mustReadFile(t, "../../deploy/docker/run-control-docker.sh"))
	if !strings.Contains(dockerSh, `-e BRIDGE_DASH_SNAPSHOTS_WRITE="${BRIDGE_DASH_SNAPSHOTS_WRITE:-1}"`) {
		t.Errorf("run-control-docker.sh dash container missing BRIDGE_DASH_SNAPSHOTS_WRITE passthrough")
	}

	systemd := string(mustReadFile(t, "../../deploy/systemd/bridge-dash.service"))
	envAt := strings.Index(systemd, "Environment=BRIDGE_DASH_SNAPSHOTS_WRITE=1")
	fileAt := strings.Index(systemd, "EnvironmentFile=-%h/.config/bridge/dash.env")
	if envAt < 0 || fileAt < 0 || envAt > fileAt {
		t.Errorf("bridge-dash.service must default BRIDGE_DASH_SNAPSHOTS_WRITE=1 before dash.env override (envAt=%d fileAt=%d)", envAt, fileAt)
	}

	keepalive := string(mustReadFile(t, "../../deploy/dash-keepalive.sh"))
	if !strings.Contains(keepalive, `export BRIDGE_DASH_SNAPSHOTS_WRITE="${BRIDGE_DASH_SNAPSHOTS_WRITE:-1}"`) {
		t.Errorf("dash-keepalive.sh missing BRIDGE_DASH_SNAPSHOTS_WRITE default/override export")
	}

	for _, path := range []string{
		"../../deploy/cron/bridge-collect-dash.cron",
		"../../deploy/systemd/bridge-collect-dash.service",
	} {
		body := string(mustReadFile(t, path))
		if !strings.Contains(body, "docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once") {
			t.Errorf("%s must collect via docker exec bridge-dash so container env escape applies", path)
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
