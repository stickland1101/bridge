package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/pathrewrite"
)

// mockSyncScript 写一个假的 claude-transcript-sync：把参数记到 callLog，
// 以 MOCK_EXIT 退出（默认 0）。
func mockSyncScript(t *testing.T, callLog string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "claude-transcript-sync")
	script := "#!/bin/sh\necho \"$@\" >> \"$MOCK_CALL_LOG\"\nexit \"${MOCK_EXIT:-0}\"\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", p)
	t.Setenv("MOCK_CALL_LOG", callLog)
	return p
}

func collectLogf() (func(string, ...any), *[]string) {
	var logs []string
	return func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }, &logs
}

func readCalls(t *testing.T, callLog string) string {
	t.Helper()
	b, err := os.ReadFile(callLog)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(b)
}

func TestParseSessionNew(t *testing.T) {
	resume := `{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"cwd":"/home/collin/acp-remote-verify","mode":"resume","sessionId":"sid-abc"}}`
	mode, sid, cwd, ok := parseSessionNew([]byte(resume + "\n"))
	if !ok || mode != "resume" || sid != "sid-abc" || cwd != "/home/collin/acp-remote-verify" {
		t.Fatalf("resume 应解析出 mode/sid/cwd：ok=%v mode=%q sid=%q cwd=%q", ok, mode, sid, cwd)
	}
	// create 不带 sid 也认（mkdir 只需要 cwd）。
	mode, sid, cwd, ok = parseSessionNew([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create"}}`))
	if !ok || mode != "create" || sid != "" || cwd != "/home/collin/x" {
		t.Fatalf("create 应解析出 mode/cwd：ok=%v mode=%q sid=%q cwd=%q", ok, mode, sid, cwd)
	}
	// resume 缺 sid 也认（mkdir 照常做，push 因无 sid 跳过）。
	mode, sid, cwd, ok = parseSessionNew([]byte(`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"resume"}}`))
	if !ok || mode != "resume" || sid != "" || cwd != "/home/collin/x" {
		t.Fatalf("resume 缺 sid 也应认出 cwd：ok=%v mode=%q sid=%q cwd=%q", ok, mode, sid, cwd)
	}
	cases := map[string]string{
		"其它方法":     `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"prompt":"hi"}}`,
		"缺 cwd":    `{"jsonrpc":"2.0","id":4,"method":"session/new","params":{"mode":"resume","sessionId":"s"}}`,
		"无 params": `{"jsonrpc":"2.0","id":5,"method":"session/new"}`,
		"非 JSON":   `not json at all`,
		"空行":       ``,
		"结果不是请求":   `{"jsonrpc":"2.0","id":6,"result":{"sessionId":"s"}}`,
	}
	for name, line := range cases {
		if _, _, _, ok := parseSessionNew([]byte(line)); ok {
			t.Fatalf("%s 应被忽略", name)
		}
	}
}

func TestRewriteMCPCommand(t *testing.T) {
	from := "/usr/local/bin/codeg-mcp"
	to := "/work/.bridge/bin/codeg-mcp"
	line := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","t"],"env":{}},{"name":"other","command":"/bin/other","args":[]}]}}` + "\n"
	out := rewriteMCPCommand([]byte(line), from, to)
	if !strings.Contains(string(out), `"command":"/work/.bridge/bin/codeg-mcp"`) {
		t.Fatalf("应改写 codeg-mcp 的 command：%s", out)
	}
	if !strings.Contains(string(out), `"command":"/bin/other"`) {
		t.Fatalf("其它 MCP 服务不应被改：%s", out)
	}
	if !strings.Contains(string(out), `"cwd":"/home/collin/x"`) || !strings.Contains(string(out), `"mode":"create"`) {
		t.Fatalf("其余字段应保留：%s", out)
	}
	if !strings.HasSuffix(string(out), "\n") {
		t.Fatalf("行尾换行应保留：%q", out)
	}

	// 不匹配时原样返回，一个字节都不动。
	unchanged := []string{
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create","mcpServers":[{"name":"other","command":"/bin/other"}]}}` + "\n",
		`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create"}}` + "\n",
		`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"prompt":"hi"}}` + "\n",
		`not json at all` + "\n",
		``,
	}
	for _, s := range unchanged {
		if got := rewriteMCPCommand([]byte(s), from, to); string(got) != s {
			t.Fatalf("不应改写：%q -> %q", s, got)
		}
	}
}

func TestRewriteMCPCommandBasename(t *testing.T) {
	// 生产场景（2026-11-24）：codeg 在 session/new 里写本机客户端
	// /usr/local/bin/codeg-mcp，而 adapter 的 canonical/effective 都是
	// /work/.bridge/bin/codeg-mcp。from == to，但 session 的 command 是
	// 另一条同名路径，仍必须改写——旧的精确匹配 + from==to 短路会漏掉它。
	from := "/work/.bridge/bin/codeg-mcp"
	to := "/work/.bridge/bin/codeg-mcp"
	line := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"resume","sessionId":"s","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","t"],"env":{}},{"name":"other","command":"/bin/other","args":[]}]}}` + "\n"
	out := rewriteMCPCommand([]byte(line), from, to)
	if !strings.Contains(string(out), `"command":"/work/.bridge/bin/codeg-mcp"`) {
		t.Fatalf("本机客户端路径应改到 wrapper：%s", out)
	}
	if !strings.Contains(string(out), `"command":"/bin/other"`) {
		t.Fatalf("其它 MCP 服务不应被改：%s", out)
	}

	// wrapper 回退到另一路径时，本机客户端也要改到回退路径。
	out = rewriteMCPCommand([]byte(line), from, "/work/.bridge/bin/codeg-mcp-2")
	if !strings.Contains(string(out), `"command":"/work/.bridge/bin/codeg-mcp-2"`) {
		t.Fatalf("回退路径应生效：%s", out)
	}

	// command 已是 to 时，一个字节都不动。
	already := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create","mcpServers":[{"name":"codeg-mcp","command":"/work/.bridge/bin/codeg-mcp"}]}}` + "\n"
	if got := rewriteMCPCommand([]byte(already), from, to); string(got) != already {
		t.Fatalf("已是 wrapper 时不应改写：%q -> %q", already, got)
	}
}

func TestClaudeTranscriptReadyMockScript(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls.log")
	mockSyncScript(t, callLog)
	logf, logs := collectLogf()

	if !claudeTranscriptReady("sid-1", "/home/collin/x", logf) {
		t.Fatal("脚本 exit 0 应返回 true")
	}
	if got := readCalls(t, callLog); !strings.Contains(got, "push-session sid-1 /home/collin/x") {
		t.Fatalf("应调 push-session <sid> <cwd>：%q", got)
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "WRAP-TRANSCRIPT-PUSH-OK sid=sid-1") {
		t.Fatalf("成功应记 WRAP-TRANSCRIPT-PUSH-OK：%q", joined)
	}

	// push 失败（脚本 exit 1）只返回 false，不抛错。
	t.Setenv("MOCK_EXIT", "1")
	*logs = (*logs)[:0]
	if claudeTranscriptReady("sid-2", "/home/collin/y", logf) {
		t.Fatal("脚本失败应返回 false")
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "WRAP-TRANSCRIPT-PUSH-ERR sid=sid-2") {
		t.Fatalf("失败应记 WRAP-TRANSCRIPT-PUSH-ERR：%q", joined)
	}

	// 同步脚本不存在也只返回 false。
	t.Setenv("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", filepath.Join(dir, "no-such-bin"))
	*logs = (*logs)[:0]
	if claudeTranscriptReady("sid-3", "/home/collin/z", logf) {
		t.Fatal("脚本缺失应返回 false")
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "WRAP-TRANSCRIPT-SYNC-MISSING") {
		t.Fatalf("缺失应记 WRAP-TRANSCRIPT-SYNC-MISSING：%q", joined)
	}

	// 空 sid/cwd 不应调脚本。
	if claudeTranscriptReady("", "/home/collin/z", logf) || claudeTranscriptReady("sid-4", "", logf) {
		t.Fatal("空 sid/cwd 应直接返回 false")
	}
}

func TestSessionNewHook(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls.log")
	mockSyncScript(t, callLog)
	logf, logs := collectLogf()
	fwd := pathrewrite.New(map[string]string{"/home/collin": "/work"}, false)
	var mkdirCalls []string
	mkdirErr := error(nil)
	mkdir := func(_ context.Context, remoteCwd string) error {
		mkdirCalls = append(mkdirCalls, remoteCwd)
		return mkdirErr
	}
	var seenSessions []string
	hook := sessionNewHook(logf, fwd, mkdir, func(mode, sid string) {
		if sid != "" {
			seenSessions = append(seenSessions, mode+":"+sid)
		}
	})

	// create：只建远端 cwd（本地拼写映射成远端），不推 transcript。
	hook([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/x","mode":"create"}}` + "\n"))
	if len(mkdirCalls) != 1 || mkdirCalls[0] != "/work/x" {
		t.Fatalf("create 应建远端 cwd /work/x：%v", mkdirCalls)
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "ACP-REMOTE-MKDIR-OK cwd=/work/x") {
		t.Fatalf("应记 ACP-REMOTE-MKDIR-OK：%q", joined)
	}
	if got := readCalls(t, callLog); got != "" {
		t.Fatalf("create 不应触发 push：%q", got)
	}

	// resume：先建远端 cwd，再推 transcript。
	resume := `{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"cwd":"/home/collin/acp-remote-verify","mode":"resume","sessionId":"sid-abc"}}`
	hook([]byte(resume + "\n"))
	if len(mkdirCalls) != 2 || mkdirCalls[1] != "/work/acp-remote-verify" {
		t.Fatalf("resume 也应建远端 cwd：%v", mkdirCalls)
	}
	if got := readCalls(t, callLog); !strings.Contains(got, "push-session sid-abc /home/collin/acp-remote-verify") {
		t.Fatalf("resume 行应触发 push：%q", got)
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "ACP-TRANSCRIPT-PUSH-OK sid=sid-abc") {
		t.Fatalf("应记 ACP-TRANSCRIPT-PUSH-OK：%q", joined)
	}

	// 其它消息不触发 mkdir/push。
	nBefore := len(mkdirCalls)
	hook([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"prompt":"hi"}}` + "\n"))
	hook([]byte("garbage line\n"))
	if len(mkdirCalls) != nBefore {
		t.Fatalf("非 session/new 不应触发 mkdir：%v", mkdirCalls)
	}

	// mkdir 失败时只记 ERR，push 照常做，不 panic、不阻断。
	mkdirErr = errors.New("boom")
	*logs = (*logs)[:0]
	hook([]byte(resume + "\n"))
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "ACP-REMOTE-MKDIR-ERR cwd=/work/acp-remote-verify") {
		t.Fatalf("mkdir 失败应记 ACP-REMOTE-MKDIR-ERR：%q", joined)
	}
	if got := readCalls(t, callLog); !strings.Contains(got, "push-session sid-abc /home/collin/acp-remote-verify") {
		t.Fatalf("mkdir 失败也不应阻断 push：%q", got)
	}

	// push 失败时钩子只记 ERR，不 panic、不阻断。
	mkdirErr = nil
	t.Setenv("MOCK_EXIT", "1")
	*logs = (*logs)[:0]
	hook([]byte(resume + "\n"))
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "ACP-TRANSCRIPT-PUSH-ERR sid=sid-abc") {
		t.Fatalf("失败应记 ACP-TRANSCRIPT-PUSH-ERR：%q", joined)
	}

	// session/new 到了但结构认不出时，留一条脱敏的 UNEXPECTED 记录。
	*logs = (*logs)[:0]
	nBefore = len(mkdirCalls)
	hook([]byte(`{"jsonrpc":"2.0","id":9,"method":"session/new","params":{"mode":"resume"}}` + "\n"))
	if len(mkdirCalls) != nBefore {
		t.Fatalf("无 cwd 的 session/new 不应触发 mkdir：%v", mkdirCalls)
	}
	if joined := strings.Join(*logs, "\n"); !strings.Contains(joined, "ACP-SESSION-NEW-UNEXPECTED") {
		t.Fatalf("应记 ACP-SESSION-NEW-UNEXPECTED：%q", joined)
	}
}
