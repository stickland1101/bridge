package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
)

func TestSessionIDFromArgs(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--session-id=abc-123", "--verbose"}, "abc-123"},
		{[]string{"--session-id", "abc-456"}, "abc-456"},
		{[]string{"--resume=def-789"}, "def-789"},
		{[]string{"--resume", "def-000"}, "def-000"},
		{[]string{"--resume", "--verbose"}, ""}, // pi 的裸 --resume 不是 id
		{[]string{"--output-format", "stream-json"}, ""},
		{[]string{"--session-id=", "--resume=--bad"}, ""},
	}
	for _, c := range cases {
		if got := sessionIDFromArgs(c.args); got != c.want {
			t.Fatalf("%v -> %q, want %q", c.args, got, c.want)
		}
	}
}

func TestSchedSessionKey(t *testing.T) {
	if got := schedSessionKey("pi-1", nil, "/work"); got != "sid:pi-1" {
		t.Fatalf("expected id: %q", got)
	}
	if got := schedSessionKey("", []string{"--session-id=uuid-1"}, "/work"); got != "sid:uuid-1" {
		t.Fatalf("argv id: %q", got)
	}
	if got := schedSessionKey("", nil, "/work/x/.."); got != "cwd:/work" {
		t.Fatalf("cwd: %q", got)
	}
}

func TestStripRemoteLocalPaths(t *testing.T) {
	in := []string{
		"--output-format", "stream-json",
		"--mcp-config", `{"mcpServers":{"codeg-mcp":{}}}`,
		"--strict-mcp-config",
		"--session-id=abc",
		"--mcp-config=inline",
	}
	got := stripRemoteLocalPaths(in)
	joined := strings.Join(got, " ")
	if strings.Contains(joined, "mcp-config") || strings.Contains(joined, "strict-mcp") {
		t.Fatalf("MCP 参数没有剥干净: %v", got)
	}
	if !strings.Contains(joined, "--session-id=abc") || !strings.Contains(joined, "stream-json") {
		t.Fatalf("误删了会话参数: %v", got)
	}
}

func TestBackendCanAgent(t *testing.T) {
	pi := client.Backend{Name: "a", Session: true}
	if !backendCanAgent(pi, "pi") {
		t.Fatal("pi 应默认可用")
	}
	if backendCanAgent(pi, "claude") {
		t.Fatal("未声明 agents 时不应把 claude 发过去")
	}
	cl := client.Backend{Name: "a", Session: true, Agents: []string{"pi", "claude"}}
	if !backendCanAgent(cl, "claude") {
		t.Fatal("声明 claude 后应可用")
	}
	noSess := client.Backend{Name: "a", Session: false, Agents: []string{"claude"}}
	if backendCanAgent(noSess, "claude") {
		t.Fatal("不支持会话的后端不能跑 claude 会话")
	}
}

func TestDetectAgent(t *testing.T) {
	t.Setenv("BRIDGE_AGENT", "")
	if got := detectAgent("/opt/bridge/bin/claude"); got != "claude" {
		t.Fatalf("claude bin -> %q", got)
	}
	if got := detectAgent("pi"); got != "pi" {
		t.Fatalf("pi bin -> %q", got)
	}
	t.Setenv("BRIDGE_AGENT", "claude")
	if got := detectAgent("pi"); got != "claude" {
		t.Fatalf("env override -> %q", got)
	}
}

func TestIsClaudePreflight(t *testing.T) {
	for _, a := range [][]string{{"--version"}, {"-v"}, {"auth", "status", "--json"}} {
		if !isClaudePreflight(a) {
			t.Fatalf("%v 应识别为预检", a)
		}
	}
	for _, a := range [][]string{{"--output-format", "stream-json"}, {"auth", "login"}} {
		if isClaudePreflight(a) {
			t.Fatalf("%v 不应识别为预检", a)
		}
	}
}

func TestRewriteMCP(t *testing.T) {
	cfg := `{"mcpServers":{"codeg-mcp":{"type":"stdio","command":"/usr/local/bin/codeg-mcp","args":["--parent-pid","419316"]},"other":{"command":"/bin/other"}}}`
	in := []string{"--output-format", "stream-json", "--mcp-config", cfg, "--session-id=abc"}
	out := rewriteMCP(in, "/opt/bridge/bin/codeg-mcp-relay")
	var rewritten string
	for i, a := range out {
		if a == "--mcp-config" && i+1 < len(out) {
			rewritten = out[i+1]
		}
	}
	if rewritten == "" {
		t.Fatalf("没找到 --mcp-config: %v", out)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(rewritten), &root); err != nil {
		t.Fatal(err)
	}
	servers := root["mcpServers"].(map[string]any)
	codeg := servers["codeg-mcp"].(map[string]any)
	if codeg["command"] != "/opt/bridge/bin/codeg-mcp-relay" {
		t.Fatalf("command = %v", codeg["command"])
	}
	if args := codeg["args"].([]any); len(args) != 2 || args[0] != "--parent-pid" {
		t.Fatalf("args 被改了: %v", args)
	}
	other := servers["other"].(map[string]any)
	if other["command"] != "/bin/other" {
		t.Fatalf("其他 MCP 被误改: %v", other)
	}
	if !strings.Contains(strings.Join(out, " "), "--session-id=abc") {
		t.Fatalf("会话参数丢失: %v", out)
	}
}

func TestRewriteMCPNonJSON(t *testing.T) {
	in := []string{"--mcp-config", "/tmp/mcp.json"}
	out := rewriteMCP(in, "/relay")
	if strings.Join(out, " ") != "--mcp-config /tmp/mcp.json" {
		t.Fatalf("路径形式不应改写: %v", out)
	}
}

func TestResumeInvocation(t *testing.T) {
	for _, a := range [][]string{{"--resume", "uuid"}, {"--resume=uuid"}} {
		if !isResumeInvocation(a) {
			t.Fatalf("%v 应识别为 --resume", a)
		}
	}
	for _, a := range [][]string{{"--continue"}, {"-c"}} {
		if isResumeInvocation(a) {
			t.Fatalf("%v 没有稳定 sid，不应算 --resume", a)
		}
		if !isContinueInvocation(a) {
			t.Fatalf("%v 应识别为 --continue", a)
		}
	}
	for _, a := range [][]string{{"--session-id=uuid"}, {"--output-format", "stream-json"}} {
		if isResumeInvocation(a) || isContinueInvocation(a) {
			t.Fatalf("%v 不应识别为恢复", a)
		}
	}
}

func TestConfiguredBackendsSkipsLocal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	raw := `{"backends":[{"name":"agent","session":true},{"name":"local","local":true}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := configuredBackends(rt)
	if len(got) != 1 || got[0] != "agent" {
		t.Fatalf("configuredBackends=%v", got)
	}
}

func TestClaudeTranscriptReady(t *testing.T) {
	dir := t.TempDir()
	argsPath := filepath.Join(dir, "args")
	okBin := filepath.Join(dir, "sync-ok")
	if err := os.WriteFile(okBin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+argsPath+"'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", okBin)
	if !claudeTranscriptReady("sid-1", "/work/x", &logger{}) {
		t.Fatal("push 成功应返回 true")
	}
	raw, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != "push-session\nsid-1\n/work/x\n" {
		t.Fatalf("push 参数不对: %q", got)
	}

	badBin := filepath.Join(dir, "sync-bad")
	if err := os.WriteFile(badBin, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", badBin)
	if claudeTranscriptReady("sid-1", "/work/x", &logger{}) {
		t.Fatal("push 失败应返回 false")
	}

	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", filepath.Join(dir, "missing"))
	if claudeTranscriptReady("sid-1", "/work/x", &logger{}) {
		t.Fatal("脚本不存在应返回 false")
	}
	if claudeTranscriptReady("", "/work/x", &logger{}) {
		t.Fatal("没有 sid 不应尝试远端恢复")
	}
}

func TestSplitFlagsBoolDoesNotConsumePositional(t *testing.T) {
	flags, rest := splitFlags([]string{"-resume", "sid:abc", "-agent", "pi"}, "resume")
	if len(rest) != 1 || rest[0] != "sid:abc" {
		t.Fatalf("位置参数被吞: flags=%v rest=%v", flags, rest)
	}
	want := []string{"-resume", "-agent", "pi"}
	if strings.Join(flags, " ") != strings.Join(want, " ") {
		t.Fatalf("flags=%v want=%v", flags, want)
	}
}

func TestNormalizeSchedKey(t *testing.T) {
	abs, err := filepath.Abs("./proj")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"uuid-1":      "sid:uuid-1",
		"sid:x":       "sid:x",
		"/work/proj":  "cwd:/work/proj",
		"./proj":      "cwd:" + abs,
		"cwd:/work/x": "cwd:/work/x",
	}
	for in, want := range cases {
		if got := normalizeSchedKey(in); got != want {
			t.Fatalf("%q -> %q want %q", in, got, want)
		}
	}
}

func TestSanitizeArgsForLog(t *testing.T) {
	in := []string{"--mcp-config", `{"mcpServers":{"x":{"token":"secret"}}}`, "--token=abc", "--session-id=keep"}
	out := sanitizeArgsForLog(in)
	joined := strings.Join(out, " ")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "abc") {
		t.Fatalf("密钥没被隐藏: %v", out)
	}
	if !strings.Contains(joined, "--session-id=keep") {
		t.Fatalf("普通参数被误删: %v", out)
	}
	if !strings.Contains(joined, "<redacted>") {
		t.Fatalf("没有替换标记: %v", out)
	}
}
