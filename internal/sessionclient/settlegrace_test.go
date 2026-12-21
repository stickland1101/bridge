package sessionclient

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// settle 宽限层确定性测试（2026-12-06）：fake clock + 帧注入，禁 sleep
// 冒充同步。推进时钟即同步触发定时器回调（emit 直达下游缓冲），断言
// 在 Advance 返回后即可判读，无任何等待。

// fakeClock 是宽限层时钟注入点的测试实现：AfterFunc 登记到期点，
// Advance 把时钟推过去并按到期顺序同步执行回调。
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock   *fakeClock
	at      time.Time
	fn      func()
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1700000000, 0)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, fn func()) settleTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTimer{clock: c, at: c.now.Add(d), fn: fn}
	c.timers = append(c.timers, ft)
	return ft
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

// Advance 把时钟向前推 d，并同步执行所有到期（at<=now）的定时器回调，
// 按到期点升序；回调内新登记的定时器若也已到期一并执行。
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var due *fakeTimer
		for _, ft := range c.timers {
			if ft.stopped || ft.fired || ft.at.After(c.now) {
				continue
			}
			if due == nil || ft.at.Before(due.at) {
				due = ft
			}
		}
		if due == nil {
			c.mu.Unlock()
			return
		}
		due.fired = true
		fn := due.fn
		c.mu.Unlock()
		fn()
	}
}

// graceHarness 是宽限层测试支架：fake clock 驱动的 TurnRetrier +
// TurnRetryWriter（定时器放行经 emitAsync 写进 out），日志/注入全捕获。
type graceHarness struct {
	tr     *TurnRetrier
	clock  *fakeClock
	mu     sync.Mutex
	inject []string
	logs   []string
	out    bytes.Buffer
	w      *TurnRetryWriter
}

func newGraceHarness(t *testing.T, quiet, capDur time.Duration) *graceHarness {
	t.Helper()
	h := &graceHarness{clock: newFakeClock()}
	cfg := TurnRetryConfig{
		Attempts:         3,
		BaseDelay:        120 * time.Second, // L4 排期不触发真实 inject（用例内长于测试时长）
		MaxDelay:         480 * time.Second,
		SettleGraceQuiet: quiet,
		SettleGraceCap:   capDur,
	}
	h.tr = NewTurnRetrier(cfg, func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}, func(line []byte) {
		h.mu.Lock()
		h.inject = append(h.inject, string(line))
		h.mu.Unlock()
	})
	h.tr.nowFn = h.clock.Now
	h.tr.afterFunc = h.clock.AfterFunc
	h.w = NewTurnRetryWriter(&syncBuffer{b: &h.out}, h.tr)
	t.Cleanup(func() { h.tr.Flush() })
	return h
}

// syncBuffer 给 bytes.Buffer 加锁（定时器回调与测试主协程同协程触发，
// 但 writer 锁已串行；这里再加一层与真实下游一致的并发安全）。
type syncBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (h *graceHarness) hasLog(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.logs {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

func (h *graceHarness) injectCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.inject)
}

func (h *graceHarness) writeLine(t *testing.T, line []byte) {
	t.Helper()
	if _, err := h.w.Write(line); err != nil {
		t.Fatalf("writer 写失败：%v", err)
	}
}

func (h *graceHarness) outString() string {
	return h.out.String()
}

// grace 帧构造器。

const graceEndTurnResp = "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"

var graceToolCallLine = []byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"sess-1\",\"update\":{\"sessionUpdate\":\"tool_call\",\"toolCallId\":\"t1\",\"title\":\"bash\"}}}\n")

func graceTerminalLine(running bool) []byte {
	return []byte(fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"sess-1\",\"update\":{\"sessionUpdate\":\"session_info_update\",\"_meta\":{\"piAcp\":{\"queueDepth\":0,\"running\":%v}}}}}\n", running))
}

// feedBannerTool 喂入「重试横幅 + tool_call」并跟踪原 prompt。
func (h *graceHarness) feedBannerTool(t *testing.T) {
	t.Helper()
	if fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应产生放行字节：%q", fwd)
	}
	h.writeLine(t, chunkTextLine(piRetryingMarker))
	h.writeLine(t, graceToolCallLine)
}

// 规格例 1：重试横幅+tool_call+end_turn → 响应被扣；+10s 更新被转发且仍扣；
// running=false → 只放行一次、id/stopReason 不变。
func TestSettleGraceHoldThenTerminalReleasesOnce(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	h.feedBannerTool(t)
	h.writeLine(t, []byte(graceEndTurnResp))
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("误收尾响应应被宽限层扣住，输出：%q", h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-HOLD id=7") || !h.hasLog("stopReason=end_turn") {
		t.Fatalf("应记 HOLD 日志，现有：%v", h.logs)
	}
	if h.injectCount() != 0 {
		t.Fatalf("宽限层不得注入 continue，注入：%v", h.inject)
	}
	// +10s 更新：仍转发、仍扣住。
	h.clock.Advance(10 * time.Second)
	h.writeLine(t, chunkTextLine("still working after retry"))
	if !strings.Contains(h.outString(), "still working after retry") {
		t.Fatalf("+10s 更新应被转发：%q", h.outString())
	}
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("+10s 后仍应扣住：%q", h.outString())
	}
	// running=true 不是终局：不放行。
	h.writeLine(t, graceTerminalLine(true))
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("running=true 不应放行：%q", h.outString())
	}
	// running=false 终局：放行一次，id/stopReason 原样。
	h.writeLine(t, graceTerminalLine(false))
	out := h.outString()
	if strings.Count(out, graceEndTurnResp) != 1 {
		t.Fatalf("终局应放行恰好一次，输出：%q", out)
	}
	if !h.hasLog("SETTLE-GRACE-RELEASE reason=terminal id=7") {
		t.Fatalf("应记 RELEASE reason=terminal，现有：%v", h.logs)
	}
	// 再来终局信号与静默窗到期都不重复放行。
	h.writeLine(t, graceTerminalLine(false))
	h.clock.Advance(10 * time.Minute)
	if n := strings.Count(h.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("放行必须恰好一次，出现 %d 次：%q", n, h.outString())
	}
}

// 规格例 2：重试横幅+end_turn、无后续更新 → 静默窗到期放行。
func TestSettleGraceQuietWindowReleases(t *testing.T) {
	h := newGraceHarness(t, 30*time.Second, 30*time.Minute)
	h.feedBannerTool(t)
	h.writeLine(t, []byte(graceEndTurnResp))
	h.clock.Advance(29 * time.Second)
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("静默窗未到期不应放行：%q", h.outString())
	}
	h.clock.Advance(1 * time.Second)
	if n := strings.Count(h.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("静默窗到期应放行一次（%d）：%q", n, h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-RELEASE reason=quiet") {
		t.Fatalf("应记 RELEASE reason=quiet，现有：%v", h.logs)
	}
}

// 规格例 3：无重试横幅 → 响应立即直通（零新增延迟）。
func TestSettleGraceNoBannerPassthrough(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	if fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应产生放行字节：%q", fwd)
	}
	h.writeLine(t, graceToolCallLine)
	h.writeLine(t, []byte(graceEndTurnResp))
	if !strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("无横幅响应应立即直通：%q", h.outString())
	}
	if h.hasLog("SETTLE-GRACE-HOLD") {
		t.Fatalf("无横幅不应触发宽限层，日志：%v", h.logs)
	}
}

// 规格例 4：重试横幅+无 tool_call+end_turn → 走既有 L4 continue 路径，
// 宽限层不触发。
func TestSettleGraceNoOutputGoesL4(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	if fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {
		t.Fatalf("首个 prompt 不应产生放行字节：%q", fwd)
	}
	h.writeLine(t, chunkTextLine(piRetryingMarker))
	h.writeLine(t, []byte(graceEndTurnResp))
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("L4 路径应扣住响应排期重试：%q", h.outString())
	}
	if h.hasLog("SETTLE-GRACE-HOLD") {
		t.Fatalf("零产出 turn 不得触发宽限层，日志：%v", h.logs)
	}
	if !h.hasLog("TURN-RETRY-SCHEDULED") {
		t.Fatalf("零产出+横幅应走 L4 排期，日志：%v", h.logs)
	}
	if h.injectCount() != 0 {
		t.Fatalf("退避未到期不应注入（确定性断言）：%v", h.inject)
	}
}

// 规格例 5：扣留期 cancel → cancel 被转发（ObserveClientLine 不产生下游
// 字节、调用方照常转发 stdin 行）、等终局至多 5s 后放行；终局先到则
// 以 terminal 放行。
func TestSettleGraceCancelWaitsForTerminal(t *testing.T) {
	cancel := []byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/cancel\",\"params\":{\"sessionId\":\"sess-1\"}}\n")

	// 子例 A：cancel 后 5s 终局未到 → cancel 原因放行。
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	h.feedBannerTool(t)
	h.writeLine(t, []byte(graceEndTurnResp))
	if fwd := h.tr.ObserveClientLine(cancel); fwd != nil {
		t.Fatalf("宽限期 cancel 本函数不应产下游字节（由调用方转发 cancel 行本身）：%q", fwd)
	}
	if !h.hasLog("SETTLE-GRACE-CANCEL") {
		t.Fatalf("应记 CANCEL 日志，现有：%v", h.logs)
	}
	h.clock.Advance(4 * time.Second)
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("cancel 后 5s 窗内未到终局不应放行：%q", h.outString())
	}
	h.clock.Advance(1 * time.Second)
	if n := strings.Count(h.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("cancel 等待窗到期应放行一次（%d）：%q", n, h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-RELEASE reason=cancel") {
		t.Fatalf("应记 reason=cancel，现有：%v", h.logs)
	}

	// 子例 B：cancel 后终局信号先到 → terminal 放行，不等满 5s。
	h2 := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	h2.feedBannerTool(t)
	h2.writeLine(t, []byte(graceEndTurnResp))
	if fwd := h2.tr.ObserveClientLine(cancel); fwd != nil {
		t.Fatalf("宽限期 cancel 不应产下游字节：%q", fwd)
	}
	h2.clock.Advance(2 * time.Second)
	h2.writeLine(t, graceTerminalLine(false))
	if n := strings.Count(h2.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("终局先到应立即放行一次（%d）：%q", n, h2.outString())
	}
	if !h2.hasLog("SETTLE-GRACE-RELEASE reason=terminal") {
		t.Fatalf("应记 reason=terminal，现有：%v", h2.logs)
	}
	h2.clock.Advance(10 * time.Second)
	if n := strings.Count(h2.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("cancel 窗到期不得再放行（%d）", n)
	}
}

// 规格例 6：总扣留上限到期 → 放行（静默窗被持续更新推后时上限兜底）。
func TestSettleGraceCapReleases(t *testing.T) {
	h := newGraceHarness(t, 10*time.Hour, 60*time.Second)
	h.feedBannerTool(t)
	h.writeLine(t, []byte(graceEndTurnResp))
	h.clock.Advance(30 * time.Second)
	h.writeLine(t, chunkTextLine("agent still working")) // 刷新静默窗
	h.clock.Advance(29 * time.Second)
	if strings.Contains(h.outString(), graceEndTurnResp) {
		t.Fatalf("总上限未到期不应放行：%q", h.outString())
	}
	h.clock.Advance(1 * time.Second)
	if n := strings.Count(h.outString(), graceEndTurnResp); n != 1 {
		t.Fatalf("总上限到期应放行一次（%d）：%q", n, h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-RELEASE reason=cap") {
		t.Fatalf("应记 reason=cap，现有：%v", h.logs)
	}
}

// 规格例 7：empty + 横幅 + tool_call → 同样扣留，终局放行且 stopReason 不变。
func TestSettleGraceEmptyHeld(t *testing.T) {
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	h.feedBannerTool(t)
	h.writeLine(t, []byte(emptyPromptResponse))
	if strings.Contains(h.outString(), emptyPromptResponse) {
		t.Fatalf("empty 误收尾应被扣住：%q", h.outString())
	}
	if !h.hasLog("SETTLE-GRACE-HOLD") || !h.hasLog("stopReason=empty") {
		t.Fatalf("应记 HOLD stopReason=empty，现有：%v", h.logs)
	}
	h.writeLine(t, graceTerminalLine(false))
	// 守卫契约：empty 在下游出口就地改写为 end_turn（codeg 只认合法集）。
	wantEndTurn := strings.Replace(emptyPromptResponse, `"stopReason":"empty"`, `"stopReason":"end_turn"`, 1)
	if n := strings.Count(h.outString(), wantEndTurn); n != 1 {
		t.Fatalf("终局应改写为 end_turn 放行一次（%d）：%q", n, h.outString())
	}
	if strings.Contains(h.outString(), emptyPromptResponse) {
		t.Fatalf("empty 不得原样出现在下游：%q", h.outString())
	}
}

// 规格例 8：扣留期 serve 重连 → 状态存活（状态在 TurnRetrier 上，不在 serve 局部）、不重复放行。重连以「新 writer 段 + 同一个 TurnRetrier」模拟 pump 的 serve→serve 重连（acp-remote 复用同一 writer/retrier）。\nfunc TestSettleGraceSurvivesServeReconnect(t *testing.T) {\n\th := newGraceHarness(t, 180*time.Second, 30*time.Minute)\n\th.feedBannerTool(t)\n\th.writeLine(t, []byte(graceEndTurnResp))\n\tif strings.Contains(h.outString(), graceEndTurnResp) {\n\t\tt.Fatalf("重连前应已扣住：%q", h.outString())\n\t}\n\t// serve 重连：新 writer 段（新下游缓冲），同一 TurnRetrier 状态存活。\n\tvar out2 syncBuffer\n\tout2.b = &bytes.Buffer{}\n\tw2 := NewTurnRetryWriter(&out2, h.tr)\n\tif _, err := w2.Write(chunkTextLine("after reconnect update")); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif !strings.Contains(out2.b.String(), "after reconnect update") {\n\t\tt.Fatalf("重连后更新应转发：%q", out2.b.String())\n\t}\n\tif strings.Contains(out2.b.String(), graceEndTurnResp) {\n\t\tt.Fatalf("重连后仍应扣住：%q", out2.b.String())\n\t}\n\tif _, err := w2.Write(graceTerminalLine(false)); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif n := strings.Count(out2.b.String(), graceEndTurnResp); n != 1 {\n\t\tt.Fatalf("重连后终局应放行恰好一次（%d）：%q", n, out2.b.String())\n\t}\n\t// 整段重连重放终局 + 静默窗到期：不得重复放行到任一段下游。\n\tif _, err := w2.Write(graceTerminalLine(false)); err != nil {\n\t\tt.Fatal(err)\n\t}\n\th.clock.Advance(10 * time.Minute)\n\tif n := strings.Count(out2.b.String(), graceEndTurnResp); n != 1 {\n\t\tt.Fatalf("重连后不得重复放行（%d）", n)\n\t}\n\tif strings.Contains(h.outString(), graceEndTurnResp) {\n\t\tt.Fatalf("第一段下游不得收到扣住响应：%q", h.outString())\n\t}\n\tif flushed := h.tr.Flush(); flushed != nil {\n\t\tt.Fatalf("已放行后 Flush 不应再产字节：%q", flushed)\n\t}\n}\n\n// 迁移共存：扣留期 ResumeInterruptedTurn 注入迁移 continue 时，扣住响应\n// 丢弃不转发，continue 的响应改回原 id 到达后恰好一次（不重复放行）。\nfunc TestSettleGraceMigrateResumeDiscardsHeld(t *testing.T) {\n\th := newGraceHarness(t, 180*time.Second, 30*time.Minute)\n\th.feedBannerTool(t)\n\th.writeLine(t, []byte(graceEndTurnResp))\n\tif !h.tr.ResumeInterruptedTurn(\"会话迁移：旧租约传输中断\", \"do work\") {\n\t\tt.Fatal("应允许迁移 continue 注入")\n\t}\n\tif h.injectCount() != 1 || !strings.Contains(h.inject[0], \"bridge-turn-retry-migrate\") {\n\t\tt.Fatalf("应注入迁移 continue：%v", h.inject)\n\t}\n\tif !h.hasLog("SETTLE-GRACE-DISCARD reason=migrate-resume") {\n\t\tt.Fatalf("应记 DISCARD 日志，现有：%v", h.logs)\n\t}\n\th.writeLine(t, []byte(\"{\\\"jsonrpc\\\":\\\"2.0\\\",\\\"id\\\":\\\"bridge-turn-retry-migrate\\\",\\\"result\\\":{\\\"stopReason\\\":\\\"end_turn\\\"}}\\n\"))\n\th.clock.Advance(10 * time.Minute)\n\tout := h.outString()\n\tif n := strings.Count(out, `\"stopReason\":\"end_turn\"`); n != 1 {\n\t\tt.Fatalf("迁移共存时 end_turn 响应必须恰好一次（%d）：%q", n, out)\n\t}\n\tif !strings.Contains(out, `\"id\":7`) {\n\t\tt.Fatalf("迁移 continue 响应应改回原 id 7：%q", out)\n\t}\n}\n\n// _meta.piAcp 重试字段证据（无文本横幅时）：piAcp 对象带 retr* 键亦触发扣留。\nfunc TestSettleGracePiAcpMetaEvidence(t *testing.T) {\n\th := newGraceHarness(t, 180*time.Second, 30*time.Minute)\n\tif fwd := h.tr.ObserveClientLine([]byte(promptReq)); fwd != nil {\n\t\tt.Fatalf(\"首个 prompt 不应产生放行字节：%q\", fwd)\n\t}\n\tmeta := []byte(\"{\\\"jsonrpc\\\":\\\"2.0\\\",\\\"method\\\":\\\"session/update\\\",\\\"params\\\":{\\\"sessionId\\\":\\\"sess-1\\\",\\\"update\\\":{\\\"sessionUpdate\\\":\\\"session_info_update\\\",\\\"_meta\\\":{\\\"piAcp\\\":{\\\"running\\\":true,\\\"autoRetry\\\":{\\\"attempt\\\":2}}}}}}\\n\")\n\th.writeLine(t, meta)\n\th.writeLine(t, graceToolCallLine)\n\th.writeLine(t, []byte(graceEndTurnResp))\n\tif strings.Contains(h.outString(), graceEndTurnResp) {\n\t\tt.Fatalf(\"_meta 重试证据应触发扣留：%q\", h.outString())\n\t}\n\tif !h.hasLog(\"SETTLE-GRACE-HOLD\") {\n\t\tt.Fatalf(\"应记 HOLD，现有：%v\", h.logs)\n\t}\n}\n\n// 宽限开关 env：合法值生效、非法值退默认（180s / 30min）。\nfunc TestSettleGraceConfigFromEnv(t *testing.T) {\n\tif def := DefaultTurnRetryConfig(); def.SettleGraceQuiet != 180*time.Second || def.SettleGraceCap != 30*time.Minute {\n\t\tt.Fatalf(\"默认宽限窗不对：%+v\", def)\n\t}\n\tget := func(m map[string]string) func(string) (string, bool) {\n\t\treturn func(k string) (string, bool) { v, ok := m[k]; return v, ok }\n\t}\n\tcfg := TurnRetryConfigFromEnv(get(map[string]string{\n\t\t\"BRIDGE_SETTLE_GRACE_QUIET\": \"45s\",\n\t\t\"BRIDGE_SETTLE_GRACE_CAP\":   \"90\",\n\t}))\n\tif cfg.SettleGraceQuiet != 45*time.Second || cfg.SettleGraceCap != 90*time.Second {\n\t\tt.Fatalf(\"env 解析不对：quiet=%s cap=%s\", cfg.SettleGraceQuiet, cfg.SettleGraceCap)\n\t}\n\tcfg = TurnRetryConfigFromEnv(get(map[string]string{\n\t\t\"BRIDGE_SETTLE_GRACE_QUIET\": \"nope\",\n\t\t\"BRIDGE_SETTLE_GRACE_CAP\":   \"-5s\",\n\t}))\n\tif cfg.SettleGraceQuiet != DefaultSettleGraceQuiet || cfg.SettleGraceCap != DefaultSettleGraceCap {\n\t\tt.Fatalf(\"非法值应退默认：quiet=%s cap=%s\", cfg.SettleGraceQuiet, cfg.SettleGraceCap)\n\t}\n}\n"
