package sessionclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIsRetryableTurnFailure(t *testing.T) {
	cases := []struct {
		name       string
		stopReason string
		errText    string
		want       bool
	}{
		{"504 rejected", "rejected", "API Error: 504 Gateway time-out", true},
		{"502 rejected", "rejected", "API Error: 502 Bad Gateway", true},
		{"503 rejected", "rejected", "503 Service Unavailable", true},
		{"429 rejected", "rejected", "API Error: 429 too many requests", true},
		{"500 rejected (D 新增)", "rejected", "API Error: 500 Internal Server Error", true},
		{"408 rejected (D 新增)", "rejected", "API Error: 408 Request Timeout", true},
		{"409 not retried (D 不加)", "rejected", "API Error: 409 Conflict", false},
		{"overloaded rejected", "rejected", "the model is overloaded, try again", true},
		{"529 overloaded keyword", "rejected", "API Error: 529 overloaded", true},
		{"gateway timeout words", "rejected", "gateway time-out after 100s", true},
		{"error stopReason 504", "error", "Pi agent ended with an error: 504", true},
		{"400 not retried", "rejected", "API Error: 400 Bad Request", false},
		{"401 not retried", "rejected", "API Error: 401 Unauthorized", false},
		{"402 not retried (D 新增)", "rejected", "API Error: 402 Payment Required", false},
		{"403 not retried", "rejected", "API Error: 403 Forbidden", false},
		{"404 not retried", "error", "API Error: 404 Not Found", false},
		{"end_turn with explicit 504 retried", "end_turn", "API Error: 504", true},
		{"end_turn cloudflare 504 body", "end_turn", `{"title":"Error 504: Gateway time-out","error_name":"origin_gateway_timeout","status":504}`, true},
		{"end_turn 504 gateway timeout words", "end_turn", "request failed: 504 Gateway Time-out", true},
		{"end_turn origin_gateway_timeout only", "end_turn", "upstream error origin_gateway_timeout, retry later", true},
		{"end_turn 1504 not retried", "end_turn", "Catalog works — 1,504 instruments.", false},
		{"end_turn bare 1504 not retried", "end_turn", "processed 1504 rows", false},
		{"end_turn gateway timeout without code not retried", "end_turn", "hit a gateway time-out, continuing", false},
		{"end_turn overloaded word not retried", "end_turn", "the model is overloaded, try again later", false},
		{"end_turn 403 not retried", "end_turn", "API Error: 403 Forbidden", false},
		{"end_turn plain summary not retried", "end_turn", "Done. Crawl is running in the background.", false},
		{"rejected 1504 not retried", "rejected", "Catalog works — 1,504 instruments.", false},
		{"rejected version 2.504 not retried", "rejected", "version 2.504 released", false},
		{"context window veto beats 504", "rejected", "API Error: 504 context window exceeded", false},
		{"prompt too long veto beats 504", "rejected", "prompt too long, API Error: 504", false},
		{"token limit veto beats 429", "rejected", "token limit reached, 429", false},
		{"exceeds context veto beats 504", "rejected", "input exceeds maximum context length, 504", false},
		{"413 veto beats 504", "rejected", "API Error: 413 Payload Too Large, 504", false},
		{"budget exhausted 429 veto (F 1-1)", "rejected", "API Error: 429 Budget exhausted", false},
		{"insufficient_quota veto", "rejected", "insufficient_quota", false},
		{"quota exceeded veto", "rejected", "You exceeded your quota", false},
		{"credit depleted veto", "rejected", "credit balance depleted", false},
		{"bare budget word is not a veto", "rejected", "API Error: 504, check budget settings later", true},
		{"unknown not retried", "rejected", "something unexpected happened", false},
		{"cancelled never retried", "cancelled", "API Error: 504", false},
		{"rejected without marker not retried", "rejected", "content policy refusal", false},
		{"empty", "rejected", "", false},
		{"empty stopReason", "", "API Error: 504", false},
	}
	for _, c := range cases {
		if got := IsRetryableTurnFailure(c.stopReason, c.errText); got != c.want {
			t.Errorf("%s: IsRetryableTurnFailure(%q, %q) = %v, want %v",
				c.name, c.stopReason, c.errText, got, c.want)
		}
	}
}

func TestRetryableCause(t *testing.T) {
	cases := []struct {
		name       string
		stopReason string
		errText    string
		want       string
	}{
		{"rejected 504", "rejected", "API Error: 504 Gateway time-out", "HTTP 504"},
		{"error 504", "error", "Pi agent ended with an error: 504", "HTTP 504"},
		{"rejected overloaded keyword", "rejected", "overloaded, retry later", "overloaded"},
		{"rejected 403", "rejected", "API Error: 403 Forbidden", ""},
		{"rejected 403 beats keyword", "rejected", "API Error: 403 overloaded", ""},
		{"rejected 1504", "rejected", "Catalog works — 1,504 instruments.", ""},
		{"rejected 1404", "rejected", "1,404 errors in log", ""},
		{"rejected var name", "rejected", "env has CLAUDE_CODE_OVERLOADED_RETRY set", ""},
		{"error bare origin_gateway_timeout", "error", "upstream error origin_gateway_timeout, retry later", ""},
		{"end_turn explicit 504", "end_turn", "API Error: 504", "HTTP 504"},
		{"end_turn origin_gateway_timeout only", "end_turn", "upstream error origin_gateway_timeout, retry later", "HTTP 504"},
		{"end_turn 1504", "end_turn", "Catalog works — 1,504 instruments.", ""},
		{"end_turn plain summary", "end_turn", "Done. Crawl is running in the background.", ""},
		{"cancelled 504", "cancelled", "API Error: 504", ""},
	}
	for _, c := range cases {
		if got := RetryableCause(c.stopReason, c.errText); got != c.want {
			t.Errorf("%s: RetryableCause(%q, %q) = %q, want %q", c.name, c.stopReason, c.errText, got, c.want)
		}
	}
}

// 探针 5 回归：error turn + 裸 origin_gateway_timeout 时，NO-RETRY 行的
// cause 必须为空（与 retryable=false 一致），不能写 HTTP 504。
func TestTurnRetrierNoRetryCauseMatchesDecision(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	logf := func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	cfg := TurnRetryConfig{Attempts: 3, BaseDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
	tr := NewTurnRetrier(cfg, logf, func([]byte) {})
	tr.ObserveClientLine([]byte(promptReq))
	ogw := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"upstream error origin_gateway_timeout, retry later"}}}}` + "\n"
	if got := tr.ObserveServerLine([]byte(ogw)); string(got) != ogw {
		t.Fatalf("chunk 应原样放行，got %q", got)
	}
	errResp := `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"Internal error"}}` + "\n"
	if got := tr.ObserveServerLine([]byte(errResp)); got == nil {
		t.Fatal("不可重试的 error 响应应放行")
	}
	found := false
	for _, l := range lines {
		if strings.Contains(l, "TURN-RETRY-NO-RETRY") {
			found = true
			if !strings.Contains(l, "cause= retryable=false") {
				t.Fatalf("NO-RETRY 行 cause 应为空且 retryable=false，got %q", l)
			}
		}
	}
	if !found {
		t.Fatalf("应记 NO-RETRY，现有日志：%v", lines)
	}
	// 否决感知的 cause：被否决的 504/429 不是可重试原因，cause 为空。
	if got := RetryableCause("rejected", "API Error: 504 context window exceeded"); got != "" {
		t.Fatalf("上下文耗尽否决后不应有 cause，got %q", got)
	}
	if got := RetryableCause("rejected", "API Error: 429 Budget exhausted"); got != "" {
		t.Fatalf("预算耗尽否决后不应有 cause，got %q", got)
	}
	if got := RetryableCause("rejected", "API Error: 500 Internal Server Error"); got != "HTTP 500" {
		t.Fatalf("500 的 cause 应为 HTTP 500，got %q", got)
	}
}

func TestTurnRetryConfigFromEnv(t *testing.T) {
	def := DefaultTurnRetryConfig()
	if def.Attempts != 3 || def.BaseDelay != 120*time.Second || def.MaxDelay != 480*time.Second {
		t.Fatalf("默认值不对：%+v", def)
	}
	get := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	cfg := TurnRetryConfigFromEnv(get(map[string]string{
		"BRIDGE_TURN_RETRY_ATTEMPTS":   "2",
		"BRIDGE_TURN_RETRY_BASE_DELAY": "30s",
		"BRIDGE_TURN_RETRY_MAX_DELAY":  "90",
	}))
	if cfg.Attempts != 2 || cfg.BaseDelay != 30*time.Second || cfg.MaxDelay != 90*time.Second {
		t.Fatalf("环境变量解析不对：%+v", cfg)
	}
	// 非法值退回默认；0 关闭；负数按 0；上限 10。
	cfg = TurnRetryConfigFromEnv(get(map[string]string{
		"BRIDGE_TURN_RETRY_ATTEMPTS":   "abc",
		"BRIDGE_TURN_RETRY_BASE_DELAY": "nope",
	}))
	if cfg.Attempts != 3 || cfg.BaseDelay != 120*time.Second {
		t.Fatalf("非法值应退回默认：%+v", cfg)
	}
	cfg = TurnRetryConfigFromEnv(get(map[string]string{"BRIDGE_TURN_RETRY_ATTEMPTS": "0"}))
	if cfg.Attempts != 0 {
		t.Fatalf("0 应关闭：%+v", cfg)
	}
	cfg = TurnRetryConfigFromEnv(get(map[string]string{"BRIDGE_TURN_RETRY_ATTEMPTS": "99"}))
	if cfg.Attempts != 10 {
		t.Fatalf("应钳到 10：%+v", cfg)
	}
	if got := TurnRetryConfigFromEnv(nil); got != def {
		t.Fatalf("nil getenv 应回默认：%+v", got)
	}
}

func TestParseClientRequestAndCancel(t *testing.T) {
	req, ok := parseClientRequest([]byte("{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"session/prompt\",\"params\":{\"sessionId\":\"sess-1\",\"prompt\":[]}}\n"))
	if !ok || req.id != "7" || req.method != "session/prompt" || req.sessionID != "sess-1" {
		t.Fatalf("prompt 请求解析不对：%+v %v", req, ok)
	}
	if _, ok := parseClientRequest([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/cancel\",\"params\":{\"sessionId\":\"sess-1\"}}\n")); ok {
		t.Fatal("通知（无 id）不应被认作请求")
	}
	if !isClientCancel([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/cancel\",\"params\":{\"sessionId\":\"sess-1\"}}\n")) {
		t.Fatal("session/cancel 没认出来")
	}
	if isClientCancel([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"session/prompt\",\"params\":{}}\n")) {
		t.Fatal("prompt 不应被认作 cancel")
	}
}

func TestParseServerResponse(t *testing.T) {
	resp, ok := parseServerResponse([]byte("{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"rejected\"}}\n"))
	if !ok || resp.id != "7" || resp.stopReason != "rejected" {
		t.Fatalf("prompt 响应解析不对：%+v %v", resp, ok)
	}
	resp, ok = parseServerResponse([]byte("{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"sessionId\":\"sess-9\"}}\n"))
	if !ok || resp.sessionID != "sess-9" {
		t.Fatalf("session/new 响应解析不对：%+v %v", resp, ok)
	}
	resp, ok = parseServerResponse([]byte("{\"jsonrpc\":\"2.0\",\"id\":7,\"error\":{\"code\":-32000,\"message\":\"API Error: 503\"}}\n"))
	if !ok || !resp.hasError || resp.errMsg != "API Error: 503" {
		t.Fatalf("error 响应解析不对：%+v %v", resp, ok)
	}
	if _, ok := parseServerResponse([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{}}\n")); ok {
		t.Fatal("通知不应被认作响应")
	}
	if _, ok := parseServerResponse([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"session/prompt\",\"params\":{}}\n")); ok {
		t.Fatal("请求不应被认作响应")
	}
}

func TestParseAgentMessageChunk(t *testing.T) {
	line := []byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"API Error: 504\"}}}}\n")
	text, ok := parseAgentMessageChunk(line)
	if !ok || text != "API Error: 504" {
		t.Fatalf("chunk 解析不对：%q %v", text, ok)
	}
	// tool_call_update 里含 504 也不算 agent 文本（假阳性防护）。
	tool := []byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"tool_call_update\",\"content\":[{\"type\":\"text\",\"text\":\"504\"}]}}}\n")
	if _, ok := parseAgentMessageChunk(tool); ok {
		t.Fatal("tool_call_update 不应被认作 agent 文本")
	}
}

// retryHarness 是 TurnRetrier 的测试支架：短退避 + 捕获注入 + 捕获日志。
type retryHarness struct {
	tr     *TurnRetrier
	mu     sync.Mutex
	inject []string
	logs   []string
	ch     chan string
}

func newRetryHarness(t *testing.T, attempts int) *retryHarness {
	t.Helper()
	h := &retryHarness{ch: make(chan string, 16)}
	cfg := TurnRetryConfig{Attempts: attempts, BaseDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
	h.tr = NewTurnRetrier(cfg, func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}, func(line []byte) {
		h.mu.Lock()
		h.inject = append(h.inject, string(line))
		h.mu.Unlock()
		h.ch <- string(line)
	})
	t.Cleanup(func() { h.tr.Flush() })
	return h
}

// hasLog 断言决策日志里出现过含 substr 的行。
func (h *retryHarness) hasLog(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.logs {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// chunkTextLine 拼一行 agent_message_chunk（agent 文本，参与判定）。
func chunkTextLine(text string) []byte {
	t, _ := json.Marshal(text)
	return []byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":" + string(t) + "}}}}\n")
}

func (h *retryHarness) waitInject(t *testing.T) string {
	t.Helper()
	select {
	case line := <-h.ch:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("超时：没等到注入的继续 prompt")
		return ""
	}
}

func (h *retryHarness) noInject(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case line := <-h.ch:
		t.Fatalf("不应注入，却注入了：%s", line)
	case <-time.After(d):
	}
}

const (
	promptReq = "{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"session/prompt\",\"params\":{\"sessionId\":\"sess-1\",\"prompt\":[{\"type\":\"text\",\"text\":\"do work\"}]}}\n"
	chunk504  = "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"sess-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"API Error: 504 Gateway time-out\"}}}}\n"
	rejected7 = "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"rejected\"}}\n"
)

// TestTurnRetrierDecisionLogs：判定日志在关键分支都要留行，否则
// “没触发”与“没走到判定”无法区分（2026-11-27 可控 504 实测的教训）。
func TestTurnRetrierDecisionLogs(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	logf := func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	has := func(substr string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			if strings.Contains(l, substr) {
				return true
			}
		}
		return false
	}
	newHarness := func(attempts int) *TurnRetrier {
		cfg := TurnRetryConfig{Attempts: attempts, BaseDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
		return NewTurnRetrier(cfg, logf, func([]byte) {})
	}
	// 关闭状态也要留行。
	newHarness(0)
	if !has("TURN-RETRY-DISABLED") {
		t.Fatalf("关闭时应记 DISABLED，现有日志：%v", lines)
	}
	// 正常流程：CONFIG → TRACK → SCHEDULED。
	tr := newHarness(3)
	if !has("TURN-RETRY-CONFIG attempts=3") {
		t.Fatalf("启动应记 CONFIG，现有日志：%v", lines)
	}
	tr.ObserveClientLine([]byte(promptReq))
	if !has("TURN-RETRY-TRACK method=session/prompt id=7 session=sess-1") {
		t.Fatalf("prompt 应记 TRACK，现有日志：%v", lines)
	}
	tr.ObserveServerLine([]byte(chunk504))
	// 未跟踪的响应 id 应记 UNTRACKED 而不是静默放行。
	untracked := "{\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{\"stopReason\":\"rejected\"}}\n"
	if got := tr.ObserveServerLine([]byte(untracked)); got == nil {
		t.Fatal("未跟踪响应应原样放行")
	}
	if !has("TURN-RETRY-UNTRACKED id=99") {
		t.Fatalf("未跟踪响应应记 UNTRACKED，现有日志：%v", lines)
	}
	if got := tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("可重试的 rejected 应扣住，got %q", got)
	}
	if !has("TURN-RETRY-SCHEDULED") {
		t.Fatalf("扣住时应记 SCHEDULED，现有日志：%v", lines)
	}
	// 成功结束的原 prompt 应记 NO-RETRY（证明走到了判定）。
	tr2 := newHarness(3)
	tr2.ObserveClientLine([]byte(promptReq))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := tr2.ObserveServerLine([]byte(endTurn)); got == nil {
		t.Fatal("end_turn 应放行")
	}
	if !has("TURN-RETRY-NO-RETRY stopReason=end_turn") {
		t.Fatalf("end_turn 应记 NO-RETRY，现有日志：%v", lines)
	}
}

func TestTurnRetrierRetryFlow(t *testing.T) {
	h := newRetryHarness(t, 3)
	if fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应有放行：%s", fwd)
	}
	if got := h.tr.ObserveServerLine([]byte(chunk504)); string(got) != chunk504 {
		t.Fatalf("chunk 应原样放行，got %q", got)
	}
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("可重试的 rejected 响应应被扣住，got %q", got)
	}
	injected := h.waitInject(t)
	var req map[string]any
	if err := json.Unmarshal([]byte(injected), &req); err != nil {
		t.Fatalf("注入的行不是 JSON：%v", err)
	}
	if req["method"] != "session/prompt" || req["id"] != "bridge-turn-retry-1" {
		t.Fatalf("注入的请求不对：%v", req)
	}
	params := req["params"].(map[string]any)
	if params["sessionId"] != "sess-1" {
		t.Fatalf("注入的 sessionId 不对：%v", params)
	}
	prompt := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(prompt, "504") || !strings.Contains(prompt, "继续") {
		t.Fatalf("继续 prompt 应提及原因与继续语义：%q", prompt)
	}
	if strings.Contains(prompt, "do work") {
		t.Fatalf("继续 prompt 不应原样重放原 prompt：%q", prompt)
	}
	// 重试 turn 正常结束：响应 id 改回原 id 再放行。
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(endTurn))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) || !bytes.Contains(got, []byte("end_turn")) {
		t.Fatalf("重试成功响应应改回原 id 放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierExhausts(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("第 1 次 rejected 应扣住，got %q", got)
	}
	// 3 次重试 turn 全部 rejected：每次都注入一次。
	for i := 1; i <= 3; i++ {
		injected := h.waitInject(t)
		if !strings.Contains(injected, "bridge-turn-retry-"+string(rune('0'+i))) {
			t.Fatalf("第 %d 次注入 id 不对：%s", i, injected)
		}
		h.tr.ObserveServerLine([]byte(chunk504))
		resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-" + string(rune('0'+i)) + "\",\"result\":{\"stopReason\":\"rejected\"}}\n"
		got := h.tr.ObserveServerLine([]byte(resp))
		if i < 3 && got != nil {
			t.Fatalf("第 %d 次重试 rejected 应扣住，got %q", i, got)
		}
		if i == 3 && got == nil {
			t.Fatal("预算用尽后应放行，不应再扣")
		}
		if i == 3 && !bytes.Contains(got, []byte(`"id":7`)) {
			t.Fatalf("用尽后放行的响应应改回原 id，got %q", got)
		}
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierNonRetryable(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	chunk400 := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"API Error: 400 Bad Request\"}}}}\n"
	h.tr.ObserveServerLine([]byte(chunk400))
	got := h.tr.ObserveServerLine([]byte(rejected7))
	if got == nil || string(got) != rejected7 {
		t.Fatalf("400 的 rejected 应原样放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierEndTurn504Retried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("带着明确 504 文本正常结束的 turn 应扣住重试，got %q", got)
	}
	injected := h.waitInject(t)
	var req map[string]any
	if err := json.Unmarshal([]byte(injected), &req); err != nil {
		t.Fatalf("注入的行不是 JSON：%v", err)
	}
	if req["id"] != "bridge-turn-retry-1" {
		t.Fatalf("注入 id 不对：%v", req)
	}
	prompt := req["params"].(map[string]any)["prompt"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(prompt, "504") || !strings.Contains(prompt, "继续") {
		t.Fatalf("继续 prompt 应提及原因与继续语义：%q", prompt)
	}
	// 重试 turn 正常结束：响应 id 改回原 id 再放行。
	endTurnRetry := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(endTurnRetry))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) {
		t.Fatalf("重试成功响应应改回原 id 放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierEndTurn1504NotRetried(t *testing.T) {
	// 2026-11-27 ce3fce98 的真实形态：正常 turn 的文本里含 "1,504
	// instruments"，绝不能当成 504 重试（那次 turn 的爬虫已在跑）。
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	chunk := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"sess-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"Catalog works — 1,504 instruments.\"}}}}\n"
	h.tr.ObserveServerLine([]byte(chunk))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("含 1,504 的正常 end_turn 应原样放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierEndTurn403NotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	chunk403 := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"API Error: 403 Forbidden\"}}}}\n"
	h.tr.ObserveServerLine([]byte(chunk403))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("403 文本的 end_turn 应原样放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierEndTurn504Exhausts(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("第 1 次 end_turn+504 应扣住，got %q", got)
	}
	// 3 次重试 turn 全部 end_turn+504：每次都注入一次。
	for i := 1; i <= 3; i++ {
		injected := h.waitInject(t)
		if !strings.Contains(injected, "bridge-turn-retry-"+string(rune('0'+i))) {
			t.Fatalf("第 %d 次注入 id 不对：%s", i, injected)
		}
		h.tr.ObserveServerLine([]byte(chunk504))
		resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-" + string(rune('0'+i)) + "\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
		got := h.tr.ObserveServerLine([]byte(resp))
		if i < 3 && got != nil {
			t.Fatalf("第 %d 次重试 end_turn+504 应扣住，got %q", i, got)
		}
		if i == 3 && got == nil {
			t.Fatal("预算用尽后应放行，不应再扣")
		}
		if i == 3 && !bytes.Contains(got, []byte(`"id":7`)) {
			t.Fatalf("用尽后放行的响应应改回原 id，got %q", got)
		}
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierToolOutput504NotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	// 工具输出里含 504（假阳性）：agent 文本里没有，turn 不应重试。
	tool := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"tool_call_update\",\"content\":[{\"type\":\"content\",\"content\":{\"type\":\"text\",\"text\":\"grep 504\"}}]}}}\n"
	h.tr.ObserveServerLine([]byte(tool))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); string(got) != rejected7 {
		t.Fatalf("仅工具输出含 504 时不应重试，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestTurnRetrierJSONRPCErrorRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	errResp := "{\"jsonrpc\":\"2.0\",\"id\":7,\"error\":{\"code\":-32000,\"message\":\"API Error: 503 Service Unavailable\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(errResp)); got != nil {
		t.Fatalf("503 的 error 响应应扣住重试，got %q", got)
	}
	injected := h.waitInject(t)
	if !strings.Contains(injected, "bridge-turn-retry-1") {
		t.Fatalf("应注入继续 prompt，got %s", injected)
	}
}

func TestTurnRetrierCancelAborts(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("rejected 应扣住，got %q", got)
	}
	cancel := "{\"jsonrpc\":\"2.0\",\"method\":\"session/cancel\",\"params\":{\"sessionId\":\"sess-1\"}}\n"
	fwd := h.tr.ObserveClientLine([]byte(cancel))
	if fwd == nil || string(fwd) != rejected7 {
		t.Fatalf("cancel 应放行扣住的原响应，got %q", fwd)
	}
	// 退避到期也不应再注入（定时器已停）。
	h.noInject(t, 300*time.Millisecond)
}

func TestTurnRetrierDisabled(t *testing.T) {
	tr := NewTurnRetrier(TurnRetryConfig{Attempts: 0}, nil, nil)
	tr.ObserveClientLine([]byte(promptReq))
	tr.ObserveServerLine([]byte(chunk504))
	if got := tr.ObserveServerLine([]byte(rejected7)); string(got) != rejected7 {
		t.Fatalf("关闭时应原样放行，got %q", got)
	}
	var nilTr *TurnRetrier
	if got := nilTr.ObserveServerLine([]byte(rejected7)); string(got) != rejected7 {
		t.Fatalf("nil retrier 应原样放行，got %q", got)
	}
	if fwd := nilTr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("nil retrier 客户端行应返回 nil，got %q", fwd)
	}
}

func TestTurnRetryWriterSplitsAndFlushes(t *testing.T) {
	h := newRetryHarness(t, 3)
	var out bytes.Buffer
	w := NewTurnRetryWriter(&out, h.tr)
	h.tr.ObserveClientLine([]byte(promptReq))
	// 分两次写 chunk 行：行不完整时不出，补齐后放行。
	if _, err := w.Write([]byte(chunk504[:40])); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatal("不完整的行不应输出")
	}
	if _, err := w.Write([]byte(chunk504[40:])); err != nil {
		t.Fatal(err)
	}
	if out.String() != chunk504 {
		t.Fatalf("补齐后应放行整行，got %q", out.String())
	}
	// rejected 响应被扣住；Flush 时放行。
	if _, err := w.Write([]byte(rejected7)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), chunk504) {
		t.Fatalf("rejected 响应被扣住前不应多出输出，got %q", out.String())
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	// 守卫契约：扣住的 rejected 在 Flush 放行时改写为同 id 的 JSON-RPC error（-32603）。
	wantErr := `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"agent turn ended with non-ACP stopReason \"rejected\""}}` + "\n"
	if !strings.HasSuffix(out.String(), wantErr) {
		t.Fatalf("Flush 应把扣住的响应改写为 -32603，got %q", out.String())
	}
	if strings.Contains(out.String(), rejected7) {
		t.Fatalf("Flush 后下游不得出现非法 stopReason：%q", out.String())
	}
	h.noInject(t, 100*time.Millisecond)
}

func TestRewriteResponseID(t *testing.T) {
	line := []byte("{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-2\",\"result\":{\"stopReason\":\"end_turn\"}}\n")
	got := rewriteResponseID(line, `"bridge-turn-retry-2"`, "7")
	if !bytes.Contains(got, []byte(`"id":7`)) || !bytes.Contains(got, []byte("end_turn")) {
		t.Fatalf("id 改写不对：%q", got)
	}
	if rewriteResponseID(line, `"bridge-turn-retry-9"`, "7") != nil {
		t.Fatal("找不到 id 时应返回 nil")
	}
}

func TestInputAppend(t *testing.T) {
	in := NewInput(1 << 20)
	in.Append([]byte("hello "))
	in.Append([]byte("world"))
	p, eof, err := in.Read(0, 100, nil)
	if err != nil || eof || string(p) != "hello world" {
		t.Fatalf("Append 后应能读到：%q eof=%v err=%v", p, eof, err)
	}
	if end := in.End(); end != 11 {
		t.Fatalf("End 应为 11，got %d", end)
	}
}

// TestDecideTurnRetryRules：D §3.1 翻译总表 + §7 阴性对照，判定级。
func TestDecideTurnRetryRules(t *testing.T) {
	cases := []struct {
		name       string
		stopReason string
		errText    string
		wantRetry  bool
		wantRule   string
	}{
		{"504", "rejected", "API Error: 504 Gateway time-out", true, "code:504"},
		{"500 新增", "rejected", "API Error: 500 Internal Server Error", true, "code:500"},
		{"408 新增", "rejected", "API Error: 408 Request Timeout", true, "code:408"},
		{"409 不加", "rejected", "API Error: 409 Conflict", false, "no-signal"},
		{"402 新增", "rejected", "API Error: 402 Payment Required", false, "non-retryable:402"},
		{"401", "rejected", "API Error: 401 Unauthorized", false, "non-retryable:401"},
		{"403", "rejected", "API Error: 403 Forbidden", false, "non-retryable:403"},
		{"overloaded 关键词", "rejected", "the model is overloaded", true, "keyword:overloaded"},
		{"gateway timeout 关键词", "rejected", "Gateway Time-Out after 100s", true, "keyword:gateway time out"},
		{"rate limit 关键词", "rejected", "rate limit exceeded, try later", true, "keyword:rate limit"},
		{"上下文耗尽否决 504", "rejected", "API Error: 504 context window exceeded", false, "veto:context-window"},
		{"prompt too long 否决", "rejected", "prompt too long, API Error: 504", false, "veto:context-window"},
		{"token limit 否决 429", "rejected", "token limit reached, 429", false, "veto:context-window"},
		{"exceeds context 否决", "rejected", "input exceeds maximum context length, 504", false, "veto:context-window"},
		{"413 否决 504", "rejected", "API Error: 413 Payload Too Large, 504", false, "veto:payload-too-large"},
		{"预算耗尽否决 429", "rejected", "API Error: 429 Budget exhausted", false, "veto:budget-exhausted"},
		{"insufficient_quota 否决", "rejected", "insufficient_quota", false, "veto:budget-exhausted"},
		{"quota exceeded 否决", "rejected", "You exceeded your quota", false, "veto:budget-exhausted"},
		{"credit depleted 否决", "rejected", "credit balance depleted", false, "veto:budget-exhausted"},
		{"unknown 不重试", "rejected", "something unexpected happened", false, "no-signal"},
		{"end_turn 不参与判定", "end_turn", "API Error: 504", false, "not-failed"},
	}
	for _, c := range cases {
		dec := decideTurnRetry(c.stopReason, c.errText)
		if dec.retry != c.wantRetry || dec.rule != c.wantRule {
			t.Errorf("%s: decideTurnRetry = (%v, %q), want (%v, %q)",
				c.name, dec.retry, dec.rule, c.wantRetry, c.wantRule)
		}
	}
}

// TestDeterministicTurnBackoff：D §3.2 收敛值——默认 120s/480s 时
// 第 1/2/3 次等待落在 96–144 / 192–288 / 384–576 秒，且同一输入确定。
func TestDeterministicTurnBackoff(t *testing.T) {
	cfg := DefaultTurnRetryConfig()
	ranges := []struct {
		attempt int
		lo, hi  time.Duration
	}{
		{1, 96 * time.Second, 144 * time.Second},
		{2, 192 * time.Second, 288 * time.Second},
		{3, 384 * time.Second, 576 * time.Second},
		{4, 384 * time.Second, 576 * time.Second}, // 标称封顶 480s，第 4 次仍在同一区间
	}
	for _, r := range ranges {
		d := deterministicTurnBackoff(cfg.BaseDelay, cfg.MaxDelay, r.attempt, "sess-1")
		if d < r.lo || d > r.hi {
			t.Errorf("attempt %d: backoff = %s, want [%s, %s]", r.attempt, d, r.lo, r.hi)
		}
		if d2 := deterministicTurnBackoff(cfg.BaseDelay, cfg.MaxDelay, r.attempt, "sess-1"); d2 != d {
			t.Errorf("attempt %d: 同一输入两次结果不同：%s vs %s", r.attempt, d, d2)
		}
	}
	// 不同会话的种子不同，但都落在同一区间内（区间本身与种子无关）。
	for _, sid := range []string{"a", "b", "sess-xyz", "01a21d0e-0000-4000-8000-000000000000", ""} {
		d := deterministicTurnBackoff(cfg.BaseDelay, cfg.MaxDelay, 1, sid)
		if d < 96*time.Second || d > 144*time.Second {
			t.Errorf("session %q: attempt 1 backoff = %s, want [96s, 144s]", sid, d)
		}
	}
}

// TestComputeRetryDelayRetryAfter：D §3.3——Retry-After 取大者且封顶 480s。
func TestComputeRetryDelayRetryAfter(t *testing.T) {
	cfg := DefaultTurnRetryConfig()
	dec := decideTurnRetry("rejected", "API Error: 504 Gateway time-out")
	if !dec.retry || dec.rule != "code:504" {
		t.Fatalf("前置判定不对：%+v", dec)
	}
	// 无 retry_after：本地退避 96–144s，rule 不变。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 504", dec); d < 96*time.Second || d > 144*time.Second || rule != "code:504" {
		t.Errorf("无 retry_after: delay=%s rule=%q, want [96s,144s] code:504", d, rule)
	}
	// retry_after=130：sess-1 第 1 次本地退避为 122.4s（确定性），130 更大
	// 则取大者，delay=130s，rule=retry-after:130。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 504 retry_after=130", dec); d != 130*time.Second || rule != "retry-after:130" {
		t.Errorf("retry_after=130: delay=%s rule=%q, want 130s retry-after:130", d, rule)
	}
	// retry_after=200：大于本地上限 144s，取大者，delay=200s。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 504 retry_after=200", dec); d != 200*time.Second || rule != "retry-after:200" {
		t.Errorf("retry_after=200: delay=%s rule=%q, want 200s retry-after:200", d, rule)
	}
	// retry_after=30：小于本地退避，不生效。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 504 retry_after=30", dec); d < 96*time.Second || d > 144*time.Second || rule != "code:504" {
		t.Errorf("retry_after=30: delay=%s rule=%q, want [96s,144s] code:504", d, rule)
	}
	// retry_after=3600：封顶 480s，rule=retry-after:480。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 504 retry-after: 3600", dec); d != 480*time.Second || rule != "retry-after:480" {
		t.Errorf("retry-after=3600: delay=%s rule=%q, want 480s retry-after:480", d, rule)
	}
	// 第 2 次 retry_after=250：sess-1 第 2 次本地退避为 211.2s（确定性），
	// 250 更大则取大者，delay=250s，rule=retry-after:250。
	if d, rule := computeRetryDelay(cfg, 2, "sess-1", "API Error: 504 retry_after=250", dec); d != 250*time.Second || rule != "retry-after:250" {
		t.Errorf("第 2 次 retry_after=250: delay=%s rule=%q, want 250s retry-after:250", d, rule)
	}
}

// TestComputeRetryDelay429RetryAfter：429 走同一套确定性退避，并认
// Retry-After（取大者、封顶 MaxDelay）。504 的用例在
// TestComputeRetryDelayRetryAfter；这里钉死 429，避免限流路径回归成
// 「立即重试」或「忽略 Retry-After」。
func TestComputeRetryDelay429RetryAfter(t *testing.T) {
	cfg := DefaultTurnRetryConfig()
	dec := decideTurnRetry("rejected", "API Error: 429 Too Many Requests")
	if !dec.retry || dec.rule != "code:429" {
		t.Fatalf("429 前置判定不对：%+v", dec)
	}
	// 无 Retry-After：仍须退避（96–144s），不是立即重试。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 429 Too Many Requests", dec); d < 96*time.Second || d > 144*time.Second || rule != "code:429" {
		t.Errorf("429 无 Retry-After: delay=%s rule=%q, want [96s,144s] code:429", d, rule)
	}
	// Retry-After 大于本地退避：取大者。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 429 Too Many Requests retry_after=130", dec); d != 130*time.Second || rule != "retry-after:130" {
		t.Errorf("429 retry_after=130: delay=%s rule=%q, want 130s retry-after:130", d, rule)
	}
	// 超大树值封顶 MaxDelay，不能撑爆 idle 窗口。
	if d, rule := computeRetryDelay(cfg, 1, "sess-1", "API Error: 429 retry-after: 3600", dec); d != 480*time.Second || rule != "retry-after:480" {
		t.Errorf("429 retry-after=3600: delay=%s rule=%q, want 480s retry-after:480", d, rule)
	}
}

// TestTurnRetrierScheduledRuleAndOutcomeSaved：D §7 验收 1–3——504 排期
// 记 rule=code:504 + trace=，重试 turn 以 end_turn 结束记 OUTCOME saved。
func TestTurnRetrierScheduledRuleAndOutcomeSaved(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.SetTraceID("trace-1")
	h.tr.ObserveClientLine([]byte(promptReq))
	if got := h.tr.ObserveServerLine([]byte(chunk504)); string(got) != chunk504 {
		t.Fatalf("chunk 应原样放行，got %q", got)
	}
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("可重试的 rejected 应扣住，got %q", got)
	}
	if !h.hasLog("TURN-RETRY-SCHEDULED") || !h.hasLog("rule=code:504") {
		t.Fatalf("排期应记 rule=code:504，现有日志：%v", h.logs)
	}
	if !h.hasLog("trace=trace-1") {
		t.Fatalf("决策日志应带 trace=trace-1，现有日志：%v", h.logs)
	}
	h.waitInject(t)
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(endTurn))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) || !bytes.Contains(got, []byte("end_turn")) {
		t.Fatalf("重试成功响应应改回原 id 放行，got %q", got)
	}
	if !h.hasLog("TURN-RETRY-OUTCOME saved") {
		t.Fatalf("重试 turn 以 end_turn 结束应记 OUTCOME saved，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// TestTurnRetrier500Scheduled：500 新增可重试码，排期 rule=code:500。
func TestTurnRetrier500Scheduled(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("API Error: 500 Internal Server Error"))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("500 的 rejected 应扣住，got %q", got)
	}
	if !h.hasLog("rule=code:500") {
		t.Fatalf("排期应记 rule=code:500，现有日志：%v", h.logs)
	}
	h.waitInject(t)
}

// TestTurnRetrierExhaustedOutcome：3 次重试 turn 全部 rejected 后，
// 原 rejected 放行（id 改回 7）且记 OUTCOME exhausted。
func TestTurnRetrierExhaustedOutcome(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("第 1 次 rejected 应扣住，got %q", got)
	}
	var last []byte
	for i := 1; i <= 3; i++ {
		h.waitInject(t)
		h.tr.ObserveServerLine([]byte(chunk504))
		resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-" + string(rune('0'+i)) + "\",\"result\":{\"stopReason\":\"rejected\"}}\n"
		last = h.tr.ObserveServerLine([]byte(resp))
		if i < 3 && last != nil {
			t.Fatalf("第 %d 次重试 rejected 应扣住，got %q", i, last)
		}
	}
	if last == nil || !bytes.Contains(last, []byte(`"id":7`)) {
		t.Fatalf("预算用尽后应放行改回原 id 的响应，got %q", last)
	}
	if !h.hasLog("TURN-RETRY-OUTCOME exhausted") {
		t.Fatalf("预算用尽应记 OUTCOME exhausted，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// TestTurnRetrierSkipRules：D §7 阴性对照——401/403、402、上下文耗尽否决、
// 预算耗尽否决、unknown 一律 SKIP（带 rule=）+ OUTCOME skipped，不注入。
func TestTurnRetrierSkipRules(t *testing.T) {
	cases := []struct {
		name     string
		errText  string
		wantRule string
	}{
		{"401", "API Error: 401 Unauthorized", "non-retryable:401"},
		{"403", "API Error: 403 Forbidden", "non-retryable:403"},
		{"402 新增", "API Error: 402 Payment Required", "non-retryable:402"},
		{"上下文耗尽否决", "API Error: 504 context window exceeded", "veto:context-window"},
		{"预算耗尽否决", "API Error: 429 Budget exhausted", "veto:budget-exhausted"},
		{"unknown 无信号", "something unexpected happened", "no-signal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newRetryHarness(t, 3)
			h.tr.SetTraceID("trace-1")
			h.tr.ObserveClientLine([]byte(promptReq))
			h.tr.ObserveServerLine(chunkTextLine(c.errText))
			got := h.tr.ObserveServerLine([]byte(rejected7))
			if got == nil || string(got) != rejected7 {
				t.Fatalf("不可重试的 rejected 应原样放行，got %q", got)
			}
			if !h.hasLog("TURN-RETRY-SKIP") || !h.hasLog("rule="+c.wantRule) {
				t.Fatalf("应记 SKIP rule=%s，现有日志：%v", c.wantRule, h.logs)
			}
			if !h.hasLog("TURN-RETRY-OUTCOME skipped") {
				t.Fatalf("应记 OUTCOME skipped，现有日志：%v", h.logs)
			}
			if !h.hasLog("trace=trace-1") {
				t.Fatalf("决策日志应带 trace=trace-1，现有日志：%v", h.logs)
			}
			h.noInject(t, 100*time.Millisecond)
		})
	}
}

// TestTurnRetrierEndTurnOutcomeSkipped：正常 end_turn 不重试，记 OUTCOME skipped。
func TestTurnRetrierEndTurnOutcomeSkipped(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("Done. Crawl is running in the background."))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("end_turn 应原样放行，got %q", got)
	}
	if h.hasLog("TURN-RETRY-SCHEDULED") {
		t.Fatalf("end_turn 不应排期，现有日志：%v", h.logs)
	}
	if !h.hasLog("TURN-RETRY-OUTCOME skipped") {
		t.Fatalf("正常 end_turn 应记 OUTCOME skipped，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// A-v1：无 unknown 清单时继续 prompt 文案与原来完全一致（防回归）。
func TestContinuePromptTextWithUnknownNoList(t *testing.T) {
	if got, want := ContinuePromptTextWithUnknown("HTTP 504", nil), continuePromptText("HTTP 504"); got != want {
		t.Fatalf("无清单时文案变了：\n got %q\nwant %q", got, want)
	}
	if got, want := ContinuePromptTextWithUnknown("HTTP 504", []string{}), continuePromptText("HTTP 504"); got != want {
		t.Fatalf("空清单时文案变了：\n got %q\nwant %q", got, want)
	}
}

// A-v1：有 unknown 清单时 prompt 首段即 unknown 通知，再接继续文案。
func TestContinuePromptTextWithUnknown(t *testing.T) {
	items := []string{"tool_call abc (rm -rf /tmp/x)", "tool_call def"}
	got := ContinuePromptTextWithUnknown("HTTP 504", items)
	if !strings.HasPrefix(got, "上一次执行在传输中断时丢失联系") {
		t.Fatalf("首段不是 unknown 通知：%q", got)
	}
	for _, it := range items {
		if !strings.Contains(got, it) {
			t.Fatalf("unknown 通知缺清单项 %q：%q", it, got)
		}
	}
	for _, want := range []string{"只读核查", "哪些已完成", "哪些未完成", "哪些无法确认", "禁止在 unknown 状态下凭推测重做", "请从停下的地方继续"} {
		if !strings.Contains(got, want) {
			t.Fatalf("unknown 通知缺 %q：%q", want, got)
		}
	}
	if got := UnknownNoticeText(nil); got != "" {
		t.Fatalf("无清单的 unknown 通知应为空，got %q", got)
	}
}

// A-v1：SetUnknown 后注入的继续 prompt 带 unknown 通知。
func TestTurnRetrierUnknownInjected(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.SetUnknown([]string{"tool_call abc (rm -rf /tmp/x)"})
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("可重试的 rejected 响应应被扣住，got %q", got)
	}
	injected := h.waitInject(t)
	if !strings.Contains(injected, "可能已经执行、结果未知") || !strings.Contains(injected, "tool_call abc") {
		t.Fatalf("注入的继续 prompt 应带 unknown 通知：%s", injected)
	}
	if !strings.HasPrefix(extractPromptText(t, injected), "上一次执行在传输中断时丢失联系") {
		t.Fatalf("unknown 通知应在 prompt 首段：%s", injected)
	}
}

func extractPromptText(t *testing.T, line string) string {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		t.Fatalf("注入的行不是 JSON：%v", err)
	}
	params := req["params"].(map[string]any)
	return params["prompt"].([]any)[0].(map[string]any)["text"].(string)
}

// A-v1：注入前否决（已有收据）时不扣响应、不排期，原响应直接放行。
func TestTurnRetrierOnBeforeInjectVeto(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.SetOnBeforeInject(func(attempt int) bool { return false })
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); string(got) != rejected7 {
		t.Fatalf("否决后 rejected 响应应原样放行，got %q", got)
	}
	if !h.hasLog("注入前否决") {
		t.Fatalf("应记注入前否决日志，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// A-v1：注入排期成功回调拿到 attempt 与原因（ledger turn_retry 落盘用）。
func TestTurnRetrierOnRetryScheduled(t *testing.T) {
	h := newRetryHarness(t, 3)
	var scheduled []int
	h.tr.SetOnRetryScheduled(func(attempt int, cause string) {
		scheduled = append(scheduled, attempt)
		if cause != "HTTP 504" {
			t.Errorf("排期回调原因 = %q，想要 HTTP 504", cause)
		}
	})
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("可重试的 rejected 响应应被扣住，got %q", got)
	}
	h.waitInject(t)
	if len(scheduled) != 1 || scheduled[0] != 1 {
		t.Fatalf("排期回调 = %v，想要 [1]", scheduled)
	}
}

// A-v1：从 ledger 恢复 attempts=3（已达上限）后不再注入；
// 恢复 attempts=2 后只注入 1 次即用尽。
func TestTurnRetrierRestoreAttempts(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.RestoreAttempts(3)
	if got := h.tr.Attempts(); got != 3 {
		t.Fatalf("恢复后 attempts=%d，想要 3", got)
	}
	h.tr.ObserveServerLine([]byte(chunk504))
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got == nil {
		t.Fatal("恢复 3 次后 rejected 应直接放行，不再扣住")
	}
	h.noInject(t, 100*time.Millisecond)

	h2 := newRetryHarness(t, 3)
	h2.tr.ObserveClientLine([]byte(promptReq))
	h2.tr.RestoreAttempts(2)
	h2.tr.ObserveServerLine([]byte(chunk504))
	if got := h2.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("恢复 2 次后第 1 次 rejected 应扣住（第 3 次注入），got %q", got)
	}
	injected := h2.waitInject(t)
	if !strings.Contains(injected, "bridge-turn-retry-3") {
		t.Fatalf("恢复 2 次后的注入 id 应为 bridge-turn-retry-3：%s", injected)
	}
	h2.noInject(t, 100*time.Millisecond)
}

// T5 回归：504 重试、401 不重试（B 层判定不变）。
func TestIsRetryableTurnFailureDispatchRegression(t *testing.T) {
	if !IsRetryableTurnFailure("rejected", "API Error: 504 Gateway time-out") {
		t.Fatal("504 rejected 应重试")
	}
	if IsRetryableTurnFailure("rejected", "API Error: 401 Unauthorized") {
		t.Fatal("401 rejected 不应重试")
	}
	if !IsRetryableTurnFailure("end_turn", "API Error: 504 Gateway time-out") {
		t.Fatal("end_turn 带明确 504 文本应重试（Step 7/8，live 已证实）")
	}
	if IsRetryableTurnFailure("end_turn", "Done. Crawl is running in the background.") {
		t.Fatal("end_turn 普通总结不应重试")
	}
}

// ---- L4：end_turn 零产出 + 供应商瞬断证据（2026-12-01 网关瞬断死亡） ----

// pi 式死亡序列：适配器把 pi 的 auto_retry_start/auto_retry_end 翻成
// agent_message_chunk（"Retrying (attempt N/M, waiting Ns)..." /
// "Retry finished, resuming."），重试耗尽后 turn 以 end_turn 零产出结束。
// 这类 turn 必须触发重发 continue：提示文本非空但不是产出。
func TestTurnRetrierEndTurnSilentGatewayRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("Retrying (attempt 1/3, waiting 4s)..."))
	h.tr.ObserveServerLine(chunkTextLine("Retrying (attempt 2/3, waiting 8s)..."))
	// 注意：pi 耗尽前的 end 事件也可能只留 "Retry finished, resuming."；
	// 两种提示都不算实质产出。
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("零产出 + 重试标记的 end_turn 应扣住重试，got %q", got)
	}
	injected := h.waitInject(t)
	var req map[string]any
	if err := json.Unmarshal([]byte(injected), &req); err != nil {
		t.Fatalf("注入的行不是 JSON：%v", err)
	}
	if req["id"] != "bridge-turn-retry-1" {
		t.Fatalf("注入 id 不对：%v", req)
	}
	params := req["params"].(map[string]any)
	if params["sessionId"] != "sess-1" {
		t.Fatalf("注入的 sessionId 不对：%v", params)
	}
	prompt := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(prompt, "pi 重试标记") || !strings.Contains(prompt, "继续") {
		t.Fatalf("继续 prompt 应提及原因与继续语义：%q", prompt)
	}
	if strings.Contains(prompt, "do work") {
		t.Fatalf("继续 prompt 不应原样重放原 prompt：%q", prompt)
	}
	// 重试 turn 产出正常文本后正常结束：改回原 id 放行。
	h.tr.ObserveServerLine(chunkTextLine("Work finished."))
	resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(resp))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) {
		t.Fatalf("重试成功响应应改回原 id 放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 零产出 + 429 证据：continue prompt 里带 HTTP 429 原因。
func TestTurnRetrierEndTurnSilent429Retried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("API Error: 429 Too Many Requests"))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("零产出 + 429 的 end_turn 应扣住重试，got %q", got)
	}
	if !h.hasLog("rule=end_turn_silent_code:429") || !h.hasLog("delay=") {
		t.Fatalf("429 应按退避排期（rule=end_turn_silent_code:429 且带 delay），现有日志：%v", h.logs)
	}
	injected := h.waitInject(t)
	if !strings.Contains(injected, "HTTP 429") || !strings.Contains(injected, "继续") {
		t.Fatalf("继续 prompt 应提及 HTTP 429：%s", injected)
	}
}

// 正常 end_turn（有简短文本、无证据）：不重试。
func TestTurnRetrierEndTurnSilentTextNotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("Done. Crawl is running in the background."))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("有文本的正常 end_turn 应原样放行，got %q", got)
	}
	if h.hasLog("TURN-RETRY-SCHEDULED") {
		t.Fatalf("有文本的正常 end_turn 不应排期，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 零产出但无任何瞬断证据：不重试（正常空 turn 不能被打扰）。
func TestTurnRetrierEndTurnSilentNoEvidenceNotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("无证据的零产出 end_turn 应原样放行，got %q", got)
	}
	if h.hasLog("TURN-RETRY-SCHEDULED") {
		t.Fatalf("无证据不应排期，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 零产出 + 400：确定性客户端错误不重试。
func TestTurnRetrierEndTurnSilent400NotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("API Error: 400 Bad Request"))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("零产出 + 400 应原样放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 零产出 + 401/403：同样不重试（任务规格明确要求）。
func TestTurnRetrierEndTurnSilent401And403NotRetried(t *testing.T) {
	for _, text := range []string{"API Error: 401 Unauthorized", "API Error: 403 Forbidden"} {
		h := newRetryHarness(t, 3)
		h.tr.ObserveClientLine([]byte(promptReq))
		h.tr.ObserveServerLine(chunkTextLine(text))
		endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
		if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
			t.Fatalf("%q 应原样放行，got %q", text, got)
		}
		h.noInject(t, 100*time.Millisecond)
	}
}

// 有 tool_call 的 turn 即使带 503 证据也不算零产出：不重试。
func TestTurnRetrierEndTurnSilentToolCallNotRetried(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	tool := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"tool_call\",\"toolCallId\":\"t1\",\"title\":\"bash\"}}}\n"
	h.tr.ObserveServerLine([]byte(tool))
	h.tr.ObserveServerLine(chunkTextLine("DEBUG upstream said 503 Service Unavailable"))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("有 tool_call 的 end_turn 应原样放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 预算耗尽后不再触发：3 次重试 turn 全部零产出 + 429。
func TestTurnRetrierEndTurnSilentExhausts(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("API Error: 503 Service Unavailable"))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("第 1 次零产出 + 503 应扣住，got %q", got)
	}
	for i := 1; i <= 3; i++ {
		injected := h.waitInject(t)
		if !strings.Contains(injected, "bridge-turn-retry-"+string(rune('0'+i))) {
			t.Fatalf("第 %d 次注入 id 不对：%s", i, injected)
		}
		h.tr.ObserveServerLine(chunkTextLine("API Error: 503 Service Unavailable"))
		resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-" + string(rune('0'+i)) + "\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
		got := h.tr.ObserveServerLine([]byte(resp))
		if i < 3 && got != nil {
			t.Fatalf("第 %d 次重试仍零产出应扣住，got %q", i, got)
		}
		if i == 3 && got == nil {
			t.Fatal("预算用尽后应放行，不应再扣")
		}
		if i == 3 && !bytes.Contains(got, []byte(`"id":7`)) {
			t.Fatalf("用尽后放行的响应应改回原 id，got %q", got)
		}
	}
	h.noInject(t, 100*time.Millisecond)
}

// 预算用尽后同一 turn 内不会再次扣住（不再是第一个 turn 的重试）。
func TestTurnRetrierEndTurnSilentBudgetExhaustedReleases(t *testing.T) {
	h := newRetryHarness(t, 1)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("Retrying (attempt 1/3, waiting 4s)..."))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("第 1 次应扣住，got %q", got)
	}
	h.waitInject(t)
	// 重试 turn 再次零产出 + 标记：预算（1 次）已用尽，放行。
	h.tr.ObserveServerLine(chunkTextLine("Retrying (attempt 1/3, waiting 4s)..."))
	resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(resp))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) {
		t.Fatalf("预算用尽后应改回原 id 放行，got %q", got)
	}
	if !h.hasLog("TURN-RETRY-OUTCOME exhausted") {
		t.Fatalf("应记 exhausted，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// 新 prompt 到达后状态必须清零：上一个 turn 的重试标记不能污染下一个 turn。
func TestTurnRetrierEndTurnSilentStateResetsPerPrompt(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	h.tr.ObserveServerLine(chunkTextLine("Retrying (attempt 1/3, waiting 4s)..."))
	// 先用 submitted prompt 结束（有文本 → 不重试）。
	h.tr.ObserveServerLine(chunkTextLine("first turn done."))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("第 1 个 turn 有文本应放行，got %q", got)
	}
	// 第 2 个 prompt：零产出、无证据 → 不能因为上一个 turn 的标记而重试。
	h.tr.ObserveClientLine([]byte(promptReq))
	if got := h.tr.ObserveServerLine([]byte(endTurn)); string(got) != endTurn {
		t.Fatalf("新 prompt 的零产出无证据 turn 应放行，got %q", got)
	}
	h.noInject(t, 100*time.Millisecond)
}

// isSubstantiveAgentText 的边界：只认提示行时不算产出。
func TestIsSubstantiveAgentText(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"", false},
		{"   \n\t\n", false},
		{"Retrying (attempt 1/3, waiting 4s)...", false},
		{"Retrying (2/3) in 8s...", false},
		{"Retry finished, resuming.", false},
		{"API Error: 503 Service Unavailable", false},
		{"503 Service Unavailable", false},
		{"Retrying (attempt 1/3, waiting 4s)...\nRetry finished, resuming.", false},
		{"Done.", true},
		{"Retrying (attempt 1/3, waiting 4s)...\n继续完成任务。", true},
		{"The gateway returned 503 yesterday.", true},
	}
	for _, c := range cases {
		if got := isSubstantiveAgentText(c.text); got != c.want {
			t.Errorf("isSubstantiveAgentText(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// decideSilentEndTurnRetry 的判定表。
func TestDecideSilentEndTurnRetry(t *testing.T) {
	cases := []struct {
		name     string
		agent    string
		evidence string
		retry    bool
		rule     string
		cause    string
	}{
		{"no evidence", "", "", false, "no-signal", ""},
		{"code 503", "", "503", true, "end_turn_silent_code:503", "HTTP 503"},
		{"code 429", "", "429 Too Many Requests", true, "end_turn_silent_code:429", "HTTP 429"},
		{"overloaded", "", "overloaded", true, "end_turn_silent_keyword:overloaded", "overloaded"},
		{"retry marker", "", "Retrying (attempt 1/3", true, "end_turn_silent_retry_marker", "pi 重试标记"},
		{"400 veto", "", "400 Bad Request", false, "end_turn_silent_non-retryable:400", ""},
		{"401 veto", "", "401", false, "end_turn_silent_non-retryable:401", ""},
		{"403 veto", "", "403", false, "end_turn_silent_non-retryable:403", ""},
		{"context window veto", "prompt too long: context window", "503", false, "veto:context-window", ""},
		{"budget veto", "", "429 insufficient_quota", false, "veto:budget-exhausted", ""},
		{"413 veto", "", "413 payload too large", false, "veto:payload-too-large", ""},
	}
	for _, c := range cases {
		dec := decideSilentEndTurnRetry(c.agent, c.evidence)
		if dec.retry != c.retry || dec.rule != c.rule || dec.cause != c.cause {
			t.Errorf("%s: got {%v %q %q}, want {%v %q %q}",
				c.name, dec.retry, dec.rule, dec.cause, c.retry, c.rule, c.cause)
		}
	}
}

func TestTurnRetrierResumeInterruptedTurnRewritesID(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	if !h.tr.ResumeInterruptedTurn("会话迁移：旧租约传输中断", "do work") {
		t.Fatal("有原 prompt 时应允许迁移后继续")
	}
	injected := h.waitInject(t)
	if !strings.Contains(injected, "bridge-turn-retry-migrate") || !strings.Contains(injected, "do work") {
		t.Fatalf("注入的迁移继续 prompt 不对：%s", injected)
	}
	resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-migrate\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(resp))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) {
		t.Fatalf("迁移 continue 的响应应改回原 prompt id 7，got %q", got)
	}
	if !bytes.Contains(got, []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("turn_end 应原样到达 codeg：%s", got)
	}
}

func TestTurnRetrierResumeWorksWhenRetryDisabled(t *testing.T) {
	var injected []string
	tr := NewTurnRetrier(TurnRetryConfig{Attempts: 0}, nil, func(line []byte) {
		injected = append(injected, string(line))
	})
	tr.ObserveClientLine([]byte(promptReq))
	if !tr.ResumeInterruptedTurn("会话迁移", "") {
		t.Fatal("重试关闭时迁移继续仍应工作")
	}
	if len(injected) != 1 || !strings.Contains(injected[0], "bridge-turn-retry-migrate") {
		t.Fatalf("应注入迁移 continue：%v", injected)
	}
	resp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-migrate\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := tr.ObserveServerLine([]byte(resp))
	if got == nil || !bytes.Contains(got, []byte(`"id":7`)) {
		t.Fatalf("关闭重试时也应改写 id，got %q", got)
	}
}

func TestTurnRetrierResumeRequiresPrompt(t *testing.T) {
	h := newRetryHarness(t, 3)
	if h.tr.ResumeInterruptedTurn("x", "y") {
		t.Fatal("没有原 prompt 时不应注入")
	}
	h.noInject(t, 50*time.Millisecond)
}

const emptyPromptResponse = "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"empty\"}}\n"

func TestTurnRetrierEmptyRetriesOnlyWithoutOutput(t *testing.T) {
	for _, tc := range []struct{ name, output string }{
		{"empty", ""},
		{"text", string(chunkTextLine("working"))},
		{"tool", `{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRetryHarness(t, 3)
			h.tr.ObserveClientLine([]byte(promptReq))
			if tc.output != "" {
				h.tr.ObserveServerLine([]byte(tc.output))
			}
			got := h.tr.ObserveServerLine([]byte(emptyPromptResponse))
			if tc.output == "" {
				if got != nil || !h.hasLog("delay=") {
					t.Fatalf("expected backoff and held response, got %s", got)
				}
				h.waitInject(t)
			} else if string(got) != emptyPromptResponse || h.tr.Attempts() != 0 {
				t.Fatalf("turn with output should pass through, got %s", got)
			}
		})
	}
}

// TestTurnRetrierEmptyBoundedAtThreeThenVisibleError（扩容 A，12-05 证据）：
// 退避期连续 empty。empty 重试有界 ≤3 次；三次重试都回来 empty 时不得
// 静默放行（end_turn/empty），必须显形一条可见错误文本。
func TestTurnRetrierEmptyBoundedAtThreeThenVisibleError(t *testing.T) {
	h := newRetryHarness(t, 5) // cfg 5 → empty 上限被 EmptyRetryLimit=3 夹住
	h.tr.cfg.EmptyBackoffFloor = 20 * time.Millisecond
	h.tr.ObserveClientLine([]byte(promptReq))
	response := []byte(emptyPromptResponse)
	for attempt := 1; attempt <= EmptyRetryLimit; attempt++ {
		h.tr.ObserveServerLine(chunkTextLine(piRetryingMarker))
		if got := h.tr.ObserveServerLine(response); got != nil {
			t.Fatalf("attempt %d 应扣住响应排期重试，却提前放行：%s", attempt, got)
		}
		if !h.hasLog("pi-backoff-floor") {
			t.Fatalf("退避期 empty 应记 pi-backoff-floor，现有日志：%v", h.logs)
		}
		req, ok := parseClientRequest([]byte(h.waitInject(t)))
		if !ok {
			t.Fatal("invalid retry prompt")
		}
		response = rewriteResponseID([]byte(emptyPromptResponse), "7", req.id)
	}
	if h.tr.Attempts() != EmptyRetryLimit {
		t.Fatalf("empty 重试应被夹到 %d 次，got %d", EmptyRetryLimit, h.tr.Attempts())
	}
	// 第 %d 次重试也回来 empty：预算耗尽，必须显形。
	h.tr.ObserveServerLine(chunkTextLine(piRetryingMarker))
	got := h.tr.ObserveServerLine(response)
	notice, rest, ok := strings.Cut(string(got), "\n")
	text, parsed := parseAgentMessageChunk([]byte(notice))
	if !ok || !parsed || !strings.Contains(text, "empty_turn_exhausted") {
		t.Fatalf("预算耗尽应先发可见错误文本，got %q", got)
	}
	if resp, ok := parseServerResponse([]byte(rest)); !ok || resp.id != "7" || resp.stopReason != "empty" {
		t.Fatalf("可见错误后应把原响应（id 改回 7）放行，got %q", rest)
	}
	if !h.hasLog("TURN-RETRY-VISIBLE-ERROR code=empty_turn_exhausted") {
		t.Fatalf("应记可见错误日志，现有日志：%v", h.logs)
	}
	h.noInject(t, 100*time.Millisecond)
}

// piRetryingMarker 是 pi-acp 适配器在 Pi auto_retry 退避期间发的那行提示。
const piRetryingMarker = "Retrying (attempt 1/3, waiting 30s)..."

// TestTurnRetrierEmptyWaitsPastPiBackoffThenRetrySucceeds（扩容 A，12-05 证据）：
// 退避期 empty → continue 注入要等过 Pi 的 30s 退避档（≥EmptyBackoffFloor），
// 等完之后的重试 turn 正常结束。
func TestTurnRetrierEmptyWaitsPastPiBackoffThenRetrySucceeds(t *testing.T) {
	h := newRetryHarness(t, 3)
	floor := 80 * time.Millisecond
	h.tr.cfg.EmptyBackoffFloor = floor
	h.tr.ObserveClientLine([]byte(promptReq))
	// 本回合转录里有 Pi 自己的重试标记：它还在退避里。
	h.tr.ObserveServerLine(chunkTextLine(piRetryingMarker))
	start := time.Now()
	if got := h.tr.ObserveServerLine([]byte(emptyPromptResponse)); got != nil {
		t.Fatalf("退避期 empty 应扣住响应排期重试，got %s", got)
	}
	if !h.hasLog("pi-backoff-floor") {
		t.Fatalf("应把等待抬到 pi-backoff-floor，现有日志：%v", h.logs)
	}
	select {
	case line := <-h.ch:
		t.Fatalf("退避未满就注入了：%s", line)
	case <-time.After(floor / 2):
	}
	injected := h.waitInject(t)
	if elapsed := time.Since(start); elapsed < floor {
		t.Fatalf("continue 注入前应等满 ≥%s，实际 %s", floor, elapsed)
	}
	req, ok := parseClientRequest([]byte(injected))
	if !ok {
		t.Fatal("invalid retry prompt")
	}
	// 重试 turn 正常完成：视为这次重试救了 turn，id 改回原 prompt。
	endTurn := rewriteResponseID([]byte("{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"), "7", req.id)
	resp, ok := parseServerResponse(h.tr.ObserveServerLine(endTurn))
	if !ok || resp.id != "7" || resp.stopReason != "end_turn" {
		t.Fatalf("重试 turn 应以原 prompt id 正常结束，got %+v", resp)
	}
	if !h.hasLog("TURN-RETRY-OUTCOME saved") {
		t.Fatalf("应记 OUTCOME saved，现有日志：%v", h.logs)
	}
}

// TestTurnRetrierEmptyRetryInBackoffDeducesDefaultFloor：默认配置下（无 env
// 覆盖）退避期 floor 必须是 35s，覆盖 Pi 的 30s 退避档；非退避期不抬。
func TestTurnRetrierEmptyBackoffFloorDefault(t *testing.T) {
	cfg := DefaultTurnRetryConfig()
	if cfg.emptyBackoffFloor() != 35*time.Second {
		t.Fatalf("默认 empty 退避下限应为 35s，got %s", cfg.emptyBackoffFloor())
	}
	if EmptyRetryLimit != 3 {
		t.Fatalf("empty 重试上限应为 3，got %d", EmptyRetryLimit)
	}
	if d, rule := applyEmptyBackoffFloor(cfg, 5*time.Second, "empty-turn", true); d != 35*time.Second || !strings.Contains(rule, "pi-backoff-floor") {
		t.Fatalf("退避期 5s 应抬到 35s，got %s rule=%s", d, rule)
	}
	if d, rule := applyEmptyBackoffFloor(cfg, 96*time.Second, "empty-turn", true); d != 96*time.Second || rule != "empty-turn" {
		t.Fatalf("已超过下限时不改写，got %s rule=%s", d, rule)
	}
	if d, rule := applyEmptyBackoffFloor(cfg, 5*time.Second, "empty-turn", false); d != 5*time.Second || rule != "empty-turn" {
		t.Fatalf("非退避期不抬，got %s rule=%s", d, rule)
	}
	if got := TurnRetryConfigFromEnv(func(k string) (string, bool) {
		return map[string]string{"BRIDGE_TURN_RETRY_EMPTY_FLOOR": "40s"}[k], true
	}); got.EmptyBackoffFloor != 40*time.Second {
		t.Fatalf("env 覆盖应生效，got %s", got.EmptyBackoffFloor)
	}
}

func TestTurnRetrierEmptyHighContextUsageVeto(t *testing.T) {
	for _, used := range []int{90, 91} {
		t.Run(fmt.Sprint(used), func(t *testing.T) {
			h := newRetryHarness(t, 3)
			h.tr.ObserveServerLine(fmt.Appendf(nil, `{"method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"usage_update","used":%d,"size":100}}}`, used))
			h.tr.ObserveClientLine([]byte(promptReq))
			h.tr.ObserveServerLine(fmt.Appendf(nil, `{"method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"usage_update","used":%d,"size":100}}}`, used))
			got := h.tr.ObserveServerLine([]byte(emptyPromptResponse))
			if used == 90 {
				if got != nil || h.tr.Attempts() != 1 {
					t.Fatalf("90%% should allow the retry, got %s", got)
				}
				return
			}
			notice, response, _ := strings.Cut(string(got), "\n")
			text, ok := parseAgentMessageChunk([]byte(notice))
			if !ok || !strings.Contains(text, "压缩上下文或新建会话") || !strings.Contains(notice, `"sessionId":"sess-1"`) || response != emptyPromptResponse || h.tr.Attempts() != 0 {
				t.Fatalf("expected visible context veto before prompt response, got %s", got)
			}
			// 扩容 A：>90% 上下文不重试，且不得注入。
			h.noInject(t, 100*time.Millisecond)
		})
	}
}

// ---- 扩容 B（12-04 证据）：freeblock / billing 类失败显形 ----

// TestTurnRetrierFreeblockNoticeSurfacesVisibleFatal：上游 HTTP 200 freeblock
// 通知（model=notice / id 前缀 chatcmpl-freeblock / 正文「当前客户端不支持」）
// 必须显形为可见 fatal，并以停止重试循环收尾，不得静默放行 end_turn。
func TestTurnRetrierFreeblockNoticeSurfacesVisibleFatal(t *testing.T) {
	cases := []struct {
		name string
		line []byte
	}{
		{"正文 当前客户端不支持", chunkTextLine("当前客户端不支持该模型，请升级客户端后再试。")},
		{"id 前缀 chatcmpl-freeblock", []byte("{\"id\":\"chatcmpl-freeblock-7f31\",\"model\":\"notice\",\"choices\":[{\"message\":{\"content\":\"freeblock\"}}]}\n")},
		{"model=notice", []byte("{\"model\":\"notice\",\"content\":\"当前会话已被网关限流\"}\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRetryHarness(t, 3)
			h.tr.ObserveClientLine([]byte(promptReq))
			got := h.tr.ObserveServerLine(tc.line)
			first, rest, _ := strings.Cut(string(got), "\n")
			text, ok := parseAgentMessageChunk([]byte(first))
			if !ok || !strings.Contains(text, "provider_freeblock") {
				t.Fatalf("freeblock 通知应先显形为可见错误文本，got %q", got)
			}
			if !strings.Contains(rest, strings.TrimSpace(string(tc.line))) {
				t.Fatalf("显形后原行仍应放行，got %q", rest)
			}
			// 停止重试循环：end_turn 不得再补一条判断/扣住响应。
			endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
			if g := h.tr.ObserveServerLine([]byte(endTurn)); string(g) != endTurn {
				t.Fatalf("end_turn 应原样放行，got %q", g)
			}
			h.noInject(t, 100*time.Millisecond)
			if h.hasLog("TURN-RETRY-SCHEDULED") {
				t.Fatalf("freeblock 不得进入重试循环，现有日志：%v", h.logs)
			}
			if !h.hasLog("TURN-RETRY-VISIBLE-ERROR code=provider_freeblock") {
				t.Fatalf("应记可见 fatal 日志，现有日志：%v", h.logs)
			}
		})
	}
}

// TestTurnRetrierBillingSurfacesVisibleFatal：billing 类 402/403/401 必须显形，
// 且不进入重试循环（响应照常放行，绝不静默）。
func TestTurnRetrierBillingSurfacesVisibleFatal(t *testing.T) {
	for _, tc := range []struct{ name, errText string }{
		{"402 计费", "API Error: 402 Payment Required"},
		{"403 明确配额不足", "API Error: 403 Forbidden: insufficient_quota"},
		{"401 凭据", "API Error: 401 Unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRetryHarness(t, 3)
			h.tr.ObserveClientLine([]byte(promptReq))
			got := h.tr.ObserveServerLine(chunkTextLine(tc.errText))
			first, rest, _ := strings.Cut(string(got), "\n")
			text, ok := parseAgentMessageChunk([]byte(first))
			if !ok || !strings.Contains(text, "provider_billing_blocked") {
				t.Fatalf("billing 失败应先显形为可见错误文本，got %q", got)
			}
			if !strings.Contains(rest, strings.TrimSpace(tc.errText)) {
				t.Fatalf("显形后原 chunk 仍应放行，got %q", rest)
			}
			if g := h.tr.ObserveServerLine([]byte(rejected7)); string(g) != rejected7 {
				t.Fatalf("可见 fatal 后 rejected 应原样放行，got %q", g)
			}
			h.noInject(t, 100*time.Millisecond)
			if h.hasLog("TURN-RETRY-SCHEDULED") {
				t.Fatalf("billing 失败不得进入重试循环，现有日志：%v", h.logs)
			}
			if !h.hasLog("TURN-RETRY-VISIBLE-ERROR code=provider_billing_blocked") {
				t.Fatalf("应记可见 fatal 日志，现有日志：%v", h.logs)
			}
		})
	}
}

// TestTurnRetrierBillingVisibleEvenWhenHolding：已扣着待重试响应时识别到
// billing fatal，要作废排期、把扣住的响应放行（不能让 codeg 等不到响应）。
func TestTurnRetrierBillingVisibleReleasesHeldResponse(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.ObserveClientLine([]byte(promptReq))
	// 先来一次可重试的 504 排期（响应被扣住）。
	if got := h.tr.ObserveServerLine([]byte(chunk504)); got == nil {
		t.Fatal("504 chunk 应原样放行")
	}
	if got := h.tr.ObserveServerLine([]byte(rejected7)); got != nil {
		t.Fatalf("504 rejected 应被扣住排期，got %q", got)
	}
	// 排期期间识别到 billing fatal：显形 + 放行扣住的响应。
	got := h.tr.ObserveServerLine(chunkTextLine("API Error: 402 Payment Required"))
	notice, rest, _ := strings.Cut(string(got), "\n")
	text, ok := parseAgentMessageChunk([]byte(notice))
	if !ok || !strings.Contains(text, "provider_billing_blocked") {
		t.Fatalf("应先显形，got %q", got)
	}
	if !strings.Contains(rest, `"id":7`) || !strings.Contains(rest, `"rejected"`) {
		t.Fatalf("扣住的响应应被放行，got %q", rest)
	}
	h.noInject(t, 150*time.Millisecond)
}

// TestClassifyProviderFatal：分类器的正/负样本（避免正常文本误判）。
func TestClassifyProviderFatal(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"当前客户端不支持该模型，请升级客户端后再试。", ProviderFatalFreeblock},
		{`{"id":"chatcmpl-freeblock-9","model":"notice"}`, ProviderFatalFreeblock},
		{"API Error: 402 Payment Required", ProviderFatalBilling},
		{"API Error: 401 Unauthorized", ProviderFatalBilling},
		{`{"status":402,"error":{"message":"insufficient_quota"}}`, ProviderFatalBilling},
		{`{"status_code":403,"error":{"code":"insufficient_quota"}}`, ProviderFatalBilling},
		{"API Error: 403 Forbidden", ""},
		{"credential broker: 403 repo-not-allowed", ""},
		{`{"status":403,"error":{"code":"repo-not-allowed","message":"cannot access repo billing-disabled"}}`, ""},
		{"API Error: 403 Forbidden: permission denied (billing access required)", ""},
		{"Done. Crawl is running in the background.", ""},
		{"we returned 403 rows from the API", ""},
		{"API Error: 504 Gateway time-out", ""},
		// 429/503 是瞬断/限流，不是 billing：只有真正的配额/计费语义
		// （insufficient_quota 等）才允许标成 ProviderFatalBilling。
		{"API Error: 429 Too Many Requests", ""},
		{"API Error: 503 Service Unavailable", ""},
		{"429 rate limit exceeded; retry later", ""},
		{"API Error: 429 insufficient_quota", ProviderFatalBilling},
		{"", ""},
	}
	for _, c := range cases {
		got, ok := ClassifyProviderFatal(c.text)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("ClassifyProviderFatal(%q) = (%q,%v), want (%q)", c.text, got, ok, c.want)
		}
	}
}

// A broker/policy denial is a normal, non-retryable error, not a fatal
// provider notice. Check the streamed and structured error paths separately.
func TestTurnRetrierPermission403PassesThrough(t *testing.T) {
	for _, attempts := range []int{0, 3} {
		for _, tc := range []struct {
			name  string
			lines [][]byte
		}{
			{"broker chunk", [][]byte{chunkTextLine("credential broker: 403 Forbidden repo-not-allowed"), []byte(rejected7)}},
			{"permission chunk", [][]byte{chunkTextLine("API Error: 403 Forbidden: permission denied"), []byte(rejected7)}},
			{"bare 403", [][]byte{chunkTextLine("API Error: 403 Forbidden"), []byte(rejected7)}},
			{"structured broker error", [][]byte{[]byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"Forbidden","data":{"status":403,"reason":"repo-not-allowed"}}}` + "\n")}},
		} {
			t.Run(fmt.Sprintf("attempts=%d/%s", attempts, tc.name), func(t *testing.T) {
				h := newRetryHarness(t, attempts)
				h.tr.ObserveClientLine([]byte(promptReq))
				for _, line := range tc.lines {
					if got := h.tr.ObserveServerLine(line); !bytes.Equal(got, line) {
						t.Fatalf("403 response must pass through unchanged: got %q, want %q", got, line)
					}
				}
				if h.hasLog("TURN-RETRY-VISIBLE-ERROR") || h.hasLog("TURN-RETRY-SCHEDULED") {
					t.Fatalf("403 triggered fatal handling or a retry: %v", h.logs)
				}
				// A later prompt on the same session can still complete normally.
				h.tr.ObserveClientLine([]byte(promptReq))
				line := chunkTextLine("The session is still working.")
				if got := h.tr.ObserveServerLine(line); !bytes.Equal(got, line) {
					t.Fatalf("next prompt text changed: %q", got)
				}
				end := []byte("{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n")
				if got := h.tr.ObserveServerLine(end); !bytes.Equal(got, end) {
					t.Fatalf("next prompt did not complete: %q", got)
				}
			})
		}
	}
}

func TestTurnRetrierBillingVisibleWhenRetryDisabled(t *testing.T) {
	for _, status := range []string{"401 Unauthorized", "402 Payment Required"} {
		tr := NewTurnRetrier(TurnRetryConfig{Attempts: 0}, nil, nil)
		line := chunkTextLine("API Error: " + status)
		got := tr.ObserveServerLine(line)
		if !bytes.Contains(got, []byte(ProviderFatalBilling)) || !bytes.HasSuffix(got, line) {
			t.Fatalf("%s should still surface a billing notice: %q", status, got)
		}
	}
}

// TestTurnRetrierFreeblockSurfacedWhenRetryDisabled：turn 重试关闭时也要显形
// （扩容 B 的显形与重试开关无关）。
func TestTurnRetrierFreeblockSurfacedWhenRetryDisabled(t *testing.T) {
	tr := NewTurnRetrier(TurnRetryConfig{Attempts: 0}, nil, nil)
	tr.ObserveClientLine([]byte(promptReq))
	got := tr.ObserveServerLine(chunkTextLine("当前客户端不支持该模型，请升级客户端后再试。"))
	first, rest, _ := strings.Cut(string(got), "\n")
	text, ok := parseAgentMessageChunk([]byte(first))
	if !ok || !strings.Contains(text, "provider_freeblock") {
		t.Fatalf("重试关闭时也应显形，got %q", got)
	}
	if !strings.Contains(rest, "当前客户端不支持") {
		t.Fatalf("显形后原行仍应放行，got %q", rest)
	}
	// 同一会话只显形一次。
	again := tr.ObserveServerLine(chunkTextLine("当前客户端不支持"))
	if strings.Contains(string(again), "provider_freeblock") {
		t.Fatalf("同一会话不应重复显形，got %q", again)
	}
}
