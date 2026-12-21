package sessionclient

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 错误路径假关回归（2026-12-07）：pi 的 retry-exhausted / provider_freeblock
// 只是单次 LLM 调用级失败信号，agent 循环随后仍可能继续。这里用 fake clock
// + 逐帧注入做确定性同步，不 sleep、不 retry、不跳过、不放宽断言。
//
// 契约：
//   - 有 pi 重试证据 + tool_call 的 error/rejected 结算先扣留；
//   - 扣留期 running:false 终局行不可信，只刷新静默窗；
//   - 同一 prompt 后续 end_turn 作废扣留，成为唯一且最终结算；
//   - 无后续响应时静默窗到期放行原 error，出口守卫改成合法 JSON-RPC error。

func errPathErrorResponse(id, stopReason, msg string) []byte {
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q},"error":{"message":%q}}`+"\n",
		id, stopReason, msg))
}

// errPathFeedRetryTool 喂入 pi 重试横幅与 tool_call，建立宽限层前置条件。
func errPathFeedRetryTool(t *testing.T, h *graceHarness) {
	t.Helper()
	if fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应产生下游字节：%q", fwd)
	}
	h.writeLine(t, chunkTextLine(piRetryingMarker))
	h.writeLine(t, graceToolCallLine)
}

// errPathSettlements 统计下游结算帧：合法 stopReason 响应或守卫改写后的
// JSON-RPC error（agent_message_chunk 里的文本不算结算）。
func errPathSettlements(out string) int {
	return strings.Count(out, `"stopReason":"`) + strings.Count(out, `"code":-32603`)
}

// TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn：retry-exhausted
// 后 thought/tool 继续、running:false 不可信、第二次终局错误也不结算，
// 最终 end_turn 只结算一次且为最终结果。
func TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	errPathFeedRetryTool(t, h)

	const exhausted = "Pi auto-retry exhausted; the turn failed"
	h.writeLine(t, chunkTextLine(exhausted))
	h.writeLine(t, errPathErrorResponse("7", "error", exhausted))
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("retry-exhausted 不得当场结算：%d，输出 %q", n, h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-HOLD id=7") || !h.hasLog("stopReason=error") {
		t.Fatalf("应记错误路径 HOLD 日志：%v", h.logs)
	}
	if h.injectCount() != 0 {
		t.Fatalf("不得注入 continue 重复驱动：%v", h.inject)
	}

	// 假关现场：pi-acp 同一 settleTurn 就发 running:false，之后循环继续。
	h.writeLine(t, graceTerminalLine(false))
	h.clock.Advance(10 * time.Second)
	h.writeLine(t, chunkTextLine("agent thought after retry exhausted"))
	h.writeLine(t, graceToolCallLine)
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("running:false 与后续 thought/tool 都不得结算：%d，输出 %q", n, h.outString())
	}
	if !strings.Contains(h.outString(), "agent thought after retry exhausted") {
		t.Fatalf("循环中的 thought 应照常落前台：%q", h.outString())
	}

	// 单会话内第二次注入终局错误：替换扣留并重置静默窗，仍不结算。
	h.writeLine(t, errPathErrorResponse("7", "rejected", exhausted))
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("第二次终局错误仍应扣住：%d，输出 %q", n, h.outString())
	}
	h.clock.Advance(10 * time.Second)
	h.writeLine(t, chunkTextLine("still working after second error"))
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("第二次错误后仍不得结算：%d，输出 %q", n, h.outString())
	}

	// 循环真正结束：end_turn 作废之前的 error 扣留，唯一结算为最终结果。
	const final = "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	h.writeLine(t, []byte(final))
	if got := strings.Count(h.outString(), final); got != 1 {
		t.Fatalf("最终 end_turn 应恰好结算一次（%d）：%q", got, h.outString())
	}
	if n := errPathSettlements(h.outString()); n != 1 {
		t.Fatalf("单会话应只结算一次（%d）：%q", n, h.outString())
	}
	if h.hasLog("SETTLE-GRACE-RELEASE reason=terminal") {
		t.Fatalf("错误路径不得由 running:false 放行：%v", h.logs)
	}
	if !h.hasLog("SETTLE-GRACE-DISCARD reason=superseded-final") {
		t.Fatalf("应记最终响应作废 error 扣留的日志：%v", h.logs)
	}
	h.clock.Advance(20 * time.Minute)
	if n := errPathSettlements(h.outString()); n != 1 {
		t.Fatalf("终局后静默窗到期也不得重复结算（%d）：%q", n, h.outString())
	}
}

// TestErrorPathFalseCloseProviderFreeblockContinues：provider_freeblock
// 终局消息后循环继续，同型序列只结算最终 end_turn；可见 fatal 文本仍显形。
func TestErrorPathFalseCloseProviderFreeblockContinues(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	errPathFeedRetryTool(t, h)

	const freeblockText = "当前客户端不支持该模型，请升级客户端后再试。"
	h.writeLine(t, chunkTextLine(freeblockText))
	if !strings.Contains(h.outString(), "provider_freeblock") {
		t.Fatalf("freeblock 应显形为可见错误文本：%q", h.outString())
	}
	h.writeLine(t, errPathErrorResponse("7", "error", freeblockText))
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("freeblock 结算不得当场放行：%d，输出 %q", n, h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-HOLD id=7") || !h.hasLog("fatal=provider_freeblock") {
		t.Fatalf("应记错误路径 HOLD + fatal 日志：%v", h.logs)
	}

	h.writeLine(t, graceTerminalLine(false))
	h.clock.Advance(15 * time.Second)
	h.writeLine(t, chunkTextLine("agent keeps working after freeblock notice"))
	h.writeLine(t, graceToolCallLine)
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("freeblock 后循环继续不得结算：%d，输出 %q", n, h.outString())
	}
	h.writeLine(t, errPathErrorResponse("7", "rejected", freeblockText))
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("第二次 freeblock 终局错误仍应扣住：%d，输出 %q", n, h.outString())
	}

	const final = "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	h.writeLine(t, []byte(final))
	if got := strings.Count(h.outString(), final); got != 1 {
		t.Fatalf("最终 end_turn 应恰好结算一次（%d）：%q", got, h.outString())
	}
	if n := errPathSettlements(h.outString()); n != 1 {
		t.Fatalf("单会话应只结算一次（%d）：%q", n, h.outString())
	}
	if strings.Count(h.outString(), "provider_freeblock") != 1 {
		t.Fatalf("可见 fatal 文本应只显形一次：%q", h.outString())
	}
}

// TestErrorPathTrueTerminalStillSettlesLegalError：错误后循环真正结束
// （无后续活动）时，静默窗到期放行原 error，出口守卫改写为合法 -32603；
// 同时确认合法 end_turn 不被守卫误伤（S6 不回归）。
func TestErrorPathTrueTerminalStillSettlesLegalError(t *testing.T) {
	h := newGraceHarness(t, 30*time.Second, 30*time.Minute)
	errPathFeedRetryTool(t, h)

	const exhausted = "Pi auto-retry exhausted; the turn failed"
	h.writeLine(t, errPathErrorResponse("7", "error", exhausted))
	h.writeLine(t, graceTerminalLine(false)) // 错误路径不可信，只刷新静默窗
	h.clock.Advance(29 * time.Second)
	if n := errPathSettlements(h.outString()); n != 0 {
		t.Fatalf("静默窗未到期不应结算：%d，输出 %q", n, h.outString())
	}
	h.clock.Advance(1 * time.Second)
	out := h.outString()
	if !strings.Contains(out, `"code":-32603`) || !strings.Contains(out, `"id":7`) {
		t.Fatalf("真终局应结算合法 JSON-RPC error：%q", out)
	}
	if strings.Contains(out, `"stopReason":"error"`) {
		t.Fatalf("非法 stopReason 不得出下游：%q", out)
	}
	if !h.hasLog("SETTLE-GRACE-RELEASE reason=quiet") || !h.hasLog("STOPREASON-GUARD rewrites=1") {
		t.Fatalf("应记 quiet 放行与守卫改写日志：%v", h.logs)
	}
	h.clock.Advance(10 * time.Minute)
	if n := errPathSettlements(h.outString()); n != 1 {
		t.Fatalf("放行必须恰好一次（%d）：%q", n, h.outString())
	}

	// 会话结束 Flush 不应再造第二条结算。
	if flushed := h.tr.Flush(); flushed != nil {
		t.Fatalf("已放行后 Flush 不得再产字节：%q", flushed)
	}

	// S6 基线：合法 end_turn 经出口逐字节原样放行。
	var legal bytes.Buffer
	w := NewTurnRetryWriter(&syncBuffer{b: &legal}, nil)
	const ok = "{\"jsonrpc\":\"2.0\",\"id\":9,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if _, err := w.Write([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	if legal.String() != ok {
		t.Fatalf("合法 end_turn 不应被改写：got %q want %q", legal.String(), ok)
	}
}
