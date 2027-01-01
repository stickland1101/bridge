package a2aacp

import (
	"bufio"
	"context"
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stickland1101/bridge/internal/a2aserver"
)

// TestHelperACPAdapter is a minimal real stdio ACP peer used by the client
// tests. It speaks newline-delimited JSON-RPC just like claude-agent-acp.
func TestHelperACPAdapter(t *testing.T) {
	if os.Getenv("A2A_ACP_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var msg struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
		}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			continue
		}
		reply := func(result any) {
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": result})
			_, _ = os.Stdout.Write(append(raw, '\n'))
		}
		switch msg.Method {
		case "initialize", "notifications/initialized", "session/cancel":
			if msg.Method != "notifications/initialized" && msg.Method != "session/cancel" {
				reply(map[string]any{"protocolVersion": 1})
			}
		case "session/new":
			reply(map[string]any{"sessionId": "sess-helper"})
		case "session/set_config_option", "authenticate":
			reply(map[string]any{})
		case "session/load":
			reply(map[string]any{})
		case "session/prompt":
			chunk, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "hello from adapter"},
				}},
			})
			_, _ = os.Stdout.Write(append(chunk, '\n'))
			tool, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{"update": map[string]any{
					"sessionUpdate": "tool_call", "title": "read file",
				}},
			})
			_, _ = os.Stdout.Write(append(tool, '\n'))
			reply(map[string]any{"stopReason": "end_turn"})
		default:
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "error": map[string]any{"code": -32601, "message": "unknown method " + msg.Method}})
			_, _ = os.Stdout.Write(append(raw, '\n'))
		}
	}
}

func newTestRunner(t *testing.T) *Runner {
	t.Helper()
	r, err := New(Config{
		Command:          os.Args[0],
		Args:             []string{"-test.run=^TestHelperACPAdapter$"},
		Env:              []string{"A2A_ACP_HELPER=1"},
		Cwd:              t.TempDir(),
		PermissionPolicy: "approve-first",
		Timeout:          10 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func collect(t *testing.T, seq iter.Seq2[a2aserver.TurnUpdate, error]) ([]a2aserver.TurnUpdate, error) {
	t.Helper()
	var out []a2aserver.TurnUpdate
	for upd, err := range seq {
		if err != nil {
			return out, err
		}
		out = append(out, upd)
	}
	return out, nil
}

func TestRunnerRealStdioSessionAndTurn(t *testing.T) {
	r := newTestRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sid, err := r.EnsureSession(ctx, a2aserver.SessionRequest{ContextID: "ctx-1", Backend: "claude"})
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if sid != "sess-helper" {
		t.Fatalf("session id = %q, want sess-helper", sid)
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("do the work"))
	updates, err := collect(t, r.RunTurn(ctx, a2aserver.TurnRequest{ContextID: "ctx-1", SessionID: sid, Prompt: msg}))
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	var text, tool string
	for _, u := range updates {
		text += u.Text
		if u.ToolCall != "" {
			tool = u.ToolCall
		}
	}
	if text != "hello from adapter" {
		t.Errorf("text = %q, want adapter text", text)
	}
	if tool != "read file" {
		t.Errorf("tool = %q, want read file", tool)
	}
}

func TestRunnerResumeReattachesBySessionID(t *testing.T) {
	r := newTestRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sid, err := r.EnsureSession(ctx, a2aserver.SessionRequest{ContextID: "ctx-1"})
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	// Drop the in-process handle to simulate a restart; the binding survives
	// in SessionStore and the runner reattaches via session/load.
	r.mu.Lock()
	for k := range r.sessions {
		delete(r.sessions, k)
	}
	r.mu.Unlock()
	got, err := r.EnsureSession(ctx, a2aserver.SessionRequest{ContextID: "ctx-1", ResumeSessionID: sid})
	if err != nil {
		t.Fatalf("EnsureSession(resume): %v", err)
	}
	if got != sid {
		t.Errorf("resumed session = %q, want %q", got, sid)
	}
}

func TestRunnerUnknownSessionResumesViaLoad(t *testing.T) {
	r := newTestRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	updates, err := collect(t, r.RunTurn(ctx, a2aserver.TurnRequest{ContextID: "ctx-1", SessionID: "sess-from-binding"}))
	if err != nil {
		t.Fatalf("RunTurn after restart: %v", err)
	}
	var text string
	for _, u := range updates {
		text += u.Text
	}
	if !strings.Contains(text, "hello from adapter") {
		t.Errorf("resumed turn text = %q, want adapter text", text)
	}
	if _, ok := r.sessions["sess-from-binding"]; !ok {
		t.Error("resumed session was not registered in the runner")
	}
}

func TestEnvFileOverridesAndNoSecretInErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acp.env")
	content := "# comment\nexport TOKEN_FROM_FILE=test-token-value\nHEADER=x: a\\ny: b\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	r, err := New(Config{Command: os.Args[0], EnvFile: path, Env: []string{"TOKEN_FROM_FILE=old", "KEEP=1"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !contains(r.env, "TOKEN_FROM_FILE=test-token-value") || contains(r.env, "TOKEN_FROM_FILE=old") {
		t.Errorf("env file did not override argv env: %v", r.env)
	}
	if !contains(r.env, "HEADER=x: a\ny: b") {
		t.Errorf("\\n escape not expanded: %q", r.env)
	}
	bad := filepath.Join(t.TempDir(), "bad.env")
	if err := os.WriteFile(bad, []byte("NO_EQUALS_SIGN\n"), 0o600); err != nil {
		t.Fatalf("write bad env: %v", err)
	}
	if _, err := New(Config{Command: "x", EnvFile: bad}); err == nil || strings.Contains(err.Error(), "NO_EQUALS_SIGN") {
		t.Errorf("bad env error = %v, want line-only error without value", err)
	}
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestParseUpdateToolLabelFallback(t *testing.T) {
	cases := []struct{ raw, want string }{
		{`{"update":{"sessionUpdate":"tool_call","title":"Read","kind":"read","name":"r"}}`, "Read"},
		{`{"update":{"sessionUpdate":"tool_call","kind":"edit","name":"e"}}`, "edit"},
		{`{"update":{"sessionUpdate":"tool_call_update","name":"bash"}}`, "bash"},
		{`{"update":{"sessionUpdate":"tool_call"}}`, "tool"},
	}
	for _, c := range cases {
		got := parseUpdate(json.RawMessage(c.raw))
		if len(got) != 1 || got[0].ToolCall != c.want {
			t.Fatalf("parseUpdate(%s)=%+v want ToolCall=%q", c.raw, got, c.want)
		}
	}
}
