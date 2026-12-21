package sessionclient

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// stopReason 合法性守卫的定向测试（2026-12-06）。
//
// 契约（与 codeg 反序列化器、pi-acp bundle 的 ACP_LEGAL_STOP_REASONS 一致）：
//   - 合法集 end_turn/max_tokens/max_turn_requests/refusal/cancelled 原样放行；
//   - "empty"（历史遗留值）就地改写为 "end_turn"；
//   - 其余非法值（error/rejected/unknown/...）整行改写为同 id 的 JSON-RPC
//     error 响应（code -32603），codeg 永远看不到非法 stopReason；
//   - 非 JSON-RPC 响应 / 无 stopReason 的 result / JSON-RPC error 响应原样放行。
//
// 守卫只作用于 TurnRetryWriter 的最终下游写出口，不影响 TurnRetrier 内部的
// 扣留与重试分类。

// TestGuardStopReasonLineTable 覆盖 guardStopReasonLine 的判定表：
// 合法集、empty 映射、非法值改写、以及各类应原样放行的行。
func TestGuardStopReasonLineTable(t *testing.T) {
	// 合法集：原样放行、不改写。
	for _, sr := range []string{"end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled"} {
		line := `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"` + sr + `"}}` + "\n"
		out, changed := guardStopReasonLine([]byte(line))
		if changed {
			t.Errorf("合法 stopReason %q 不应改写", sr)
		}
		if string(out) != line {
			t.Errorf("合法 stopReason %q 应原样放行：got %q want %q", sr, out, line)
		}
	}

	// empty → end_turn：只改取值字节，其余不动。
	emptyLine := `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"empty"}}` + "\n"
	wantEndTurn := `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"end_turn"}}` + "\n"
	if out, changed := guardStopReasonLine([]byte(emptyLine)); !changed || string(out) != wantEndTurn {
		t.Errorf("empty 应改写为 end_turn：changed=%v got %q want %q", changed, out, wantEndTurn)
	}

	// 非法值：整行改写为同 id 的 JSON-RPC error（-32603）。
	for _, sr := range []string{"error", "rejected", "unknown", "weird"} {
		line := `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"` + sr + `"}}` + "\n"
		out, changed := guardStopReasonLine([]byte(line))
		if !changed {
			t.Errorf("非法 stopReason %q 应改写", sr)
			continue
		}
		var resp struct {
			ID    json.RawMessage `json:"id"`
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(out), &resp); err != nil {
			t.Errorf("非法 stopReason %q 改写结果非 JSON：%q（%v）", sr, out, err)
			continue
		}
		if resp.Error == nil || resp.Error.Code != -32603 {
			t.Errorf("非法 stopReason %q 应改写为 -32603：%q", sr, out)
		}
		if string(resp.ID) != "7" {
			t.Errorf("非法 stopReason %q 改写后 id 应保持不变：%q", sr, out)
		}
		if len(resp.Result) != 0 {
			t.Errorf("非法 stopReason %q 改写后不应保留 result：%q", sr, out)
		}
		if !strings.Contains(resp.Error.Message, sr) {
			t.Errorf("非法 stopReason %q 改写 message 应含原值：%q", sr, resp.Error.Message)
		}
	}

	// 非法值 + 响应自带 error.message：message 优先取 errMsg 并附原 stopReason。
	line := `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"error"},"error":{"message":"boom"}}` + "\n"
	out, changed := guardStopReasonLine([]byte(line))
	if !changed {
		t.Fatalf("非法 stopReason + errMsg 应改写：%q", out)
	}
	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &resp); err != nil || resp.Error == nil {
		t.Fatalf("改写结果解析失败：%q（%v）", out, err)
	}
	if resp.Error.Code != -32603 || !strings.Contains(resp.Error.Message, "boom") ||
		!strings.Contains(resp.Error.Message, "error") {
		t.Errorf("errMsg 透传不对：%q", out)
	}

	// 应原样放行的行：请求 / 通知 / JSON-RPC error 响应 / 非 JSON / 无 stopReason。
	pass := []string{
		`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"sess-1"}}` + "\n",
		`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk"}}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"error":{"code":-32000,"message":"boom"}}` + "\n",
		`not json at all` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{"foo":"bar"}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{}}` + "\n",
	}
	for _, line := range pass {
		out, changed := guardStopReasonLine([]byte(line))
		if changed || string(out) != line {
			t.Errorf("应原样放行：changed=%v got %q want %q", changed, out, line)
		}
	}
}

// TestTurnRetryWriterGuardForwardsLegal 断言合法帧（含通知与 JSON-RPC error
// 响应）经 TurnRetryWriter 出口后逐字节不变。
func TestTurnRetryWriterGuardForwardsLegal(t *testing.T) {
	var out bytes.Buffer
	w := NewTurnRetryWriter(&out, nil) // nil retrier：纯透传 + 守卫
	frames := []string{
		`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"end_turn"}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"max_tokens"}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"max_turn_requests"}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"refusal"}}` + "\n",
		`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"cancelled"}}` + "\n",
		`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk"}}}` + "\n",
		`{"jsonrpc":"2.0","id":9,"error":{"code":-32000,"message":"boom"}}` + "\n",
	}
	var want strings.Builder
	for _, f := range frames {
		if _, err := w.Write([]byte(f)); err != nil {
			t.Fatalf("写失败：%v", err)
		}
		want.WriteString(f)
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush 失败：%v", err)
	}
	if out.String() != want.String() {
		t.Fatalf("合法帧应逐字节不变：\ngot  %q\nwant %q", out.String(), want.String())
	}
}

// TestTurnRetryWriterGuardRewritesHeldOnFlush 断言被 TurnRetrier 扣住的非法
// 响应在 Flush 放行时经守卫改写为同 id 的 JSON-RPC error（-32603），
// codeg 不会看到非法 stopReason。
func TestTurnRetryWriterGuardRewritesHeldOnFlush(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	var injected []string
	tr := NewTurnRetrier(
		TurnRetryConfig{Attempts: 3, BaseDelay: 120 * time.Second, MaxDelay: 480 * time.Second},
		func(string, ...any) {},
		func(line []byte) {
			mu.Lock()
			injected = append(injected, string(line))
			mu.Unlock()
		},
	)
	w := NewTurnRetryWriter(&out, tr)

	if fwd := tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应产生放行字节：%q", fwd)
	}
	// 可重试的 rejected：先有 504 文本证据，再到达 rejected 响应 → 扣住。
	if _, err := w.Write([]byte(chunk504)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(rejected7)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `"stopReason":"rejected"`) {
		t.Fatalf("rejected 应被扣住，不得出现在下游：%q", out.String())
	}

	// Flush 放行扣住的响应：守卫必须把它改写为 -32603。
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, `"stopReason":"rejected"`) {
		t.Fatalf("Flush 后下游不得出现非法 stopReason：%q", got)
	}
	if !strings.Contains(got, `"code":-32603`) {
		t.Fatalf("Flush 放行应改写为 -32603：%q", got)
	}
	if !strings.Contains(got, `"id":7`) {
		t.Fatalf("改写后 id 应保持不变（7）：%q", got)
	}

	// 120s 退避未到期且 Flush 已停表：不得注入继续 prompt。
	mu.Lock()
	n := len(injected)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("Flush 放行不应触发重试注入：%v", injected)
	}
}
