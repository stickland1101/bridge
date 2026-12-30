// ROOTFIX-L5R5-ITEM4：冷启动分级预算（qoder 冷启动 vs codeg 60s Initialize 硬截止）。
//
// 现象（L5R5 复验 r2 / conv 2390 §4）：窗口内 4×
// `Initialize TIMED OUT after 60.000904412s` → 会话 cancelled 且
// `external_id=NULL`（空壳 2396–2399）。机制裁决为 (b)：qoder adapter 冷启动
// 耗时跨越 codeg `/acp_connect` 的 60s 硬截止（同 agent 有时 37.5s 成功）。
//
// 定位（本仓）：
//   - 60s 截止在 codeg 一侧（本仓外），不可改；
//   - acp-remote 已有「本地替远端应答 initialize/session/new」的延迟绑定机制，
//     但它**只在预检后没有可准入租约时**启用（main.go dispatchPlan → deferQueue
//     → enableDeferredHandshake）。机制 (b) 是有租约、adapter 冷启动慢，走的
//     是普通 runSession 路径：codeg 的 initialize 被原样转发给远端 adapter，
//     codeg 只能干等 qoder 冷启动，超过 60s 就是空壳。
//
// 修法（分级 deadline，最小改动、纯 acp-remote 进程内、可用环境变量关闭）：
//
//	阶段 A（冷启动预算 coldStartInitBudget，默认 20s）
//	    adapter 还没回 initialize → 用缓存 profile（或最小静态 profile）**本地
//	    应答 initialize**，codeg 立刻拿到 capabilities 与 sessionId 之外的一切，
//	    60s 硬截止不再暴露给 qoder 冷启动。adapter 之后真正的 initialize 应答
//	    按 id 丢弃（codeg 只看到一条，不会重复完成同一请求）。
//	阶段 B（稳态/就绪 deadline coldStartReadyBudget，默认 45s，< 60s）
//	    adapter 迟迟不就绪（连 initialize 都没回）→ 主动收场：给所有未应答请求
//	    回显式 JSON-RPC 错误 + 会话级错误通知，取消 ctx 让 sessionclient 立刻
//	    回收远端会话，交还在途预留。**不产生 external_id=NULL 的 60s 空壳**，
//	    也不把这条会话挂在槽上等对方超时。
//	心跳（coldStartProgressEvery，默认 10s）
//	    冷启动窗口内周期性发 `$/progress` 通知：codeg 侧可见进度，且超时前
//	    始终有字节在流动（不是「沉默 60s」）。
//
// 关闭：`BRIDGE_COLDSTART=0/off`，或把两个 budget 任一设为 0 → 行为与修复前
// 完全一致（纯透传，不做本地应答）。默认开启，因为冷启动是线上常见路径。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

const (
	coldStartInitBudgetDefault    = 20 * time.Second
	coldStartReadyBudgetDefault   = 45 * time.Second
	coldStartProgressEveryDefault = 10 * time.Second
	// coldStartErrCode 是冷启动预算耗尽时回给 codeg 的 JSON-RPC 错误码
	//（-32001 与排队耗尽的 -32000 区分开，便于日志/面板归因）。
	coldStartErrCode = -32001
)

// coldStartBudget 读一个时间预算：未设置取默认值；显式 0/off 关闭（返回 0）。
func coldStartBudget(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	switch strings.ToLower(v) {
	case "0", "off", "false", "no", "disable", "disabled":
		return 0
	}
	if d := durationEnv(key); d > 0 {
		return d
	}
	return def
}

// coldStartConfig 是分级预算的生效配置。
type coldStartConfig struct {
	initBudget    time.Duration // 阶段 A：本地应答 initialize 的时点
	readyBudget   time.Duration // 阶段 B：主动收场的时点（须 < codeg 的 60s）
	progressEvery time.Duration // 心跳周期（0=不发）
}

// coldStartConfigFromEnv 读配置。enabled=false 表示完全关闭（纯透传）。
func coldStartConfigFromEnv() (coldStartConfig, bool) {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("BRIDGE_COLDSTART"))); v != "" {
		switch v {
		case "0", "off", "false", "no", "disable", "disabled":
			return coldStartConfig{}, false
		}
	}
	cfg := coldStartConfig{
		initBudget:    coldStartBudget("BRIDGE_COLDSTART_INIT_BUDGET", coldStartInitBudgetDefault),
		readyBudget:   coldStartBudget("BRIDGE_COLDSTART_READY_BUDGET", coldStartReadyBudgetDefault),
		progressEvery: coldStartBudget("BRIDGE_COLDSTART_PROGRESS_EVERY", coldStartProgressEveryDefault),
	}
	if cfg.initBudget <= 0 || cfg.readyBudget <= 0 {
		return coldStartConfig{}, false
	}
	// 就绪 deadline 必须晚于本地应答时点，否则预算写反了就没有意义。
	if cfg.readyBudget <= cfg.initBudget {
		cfg.readyBudget = cfg.initBudget + 5*time.Second
	}
	return cfg, true
}

// coldStart 是一条会话的冷启动分级预算状态。
//
// 只观测、不改写既有字节流：它在「adapter 还没应答 initialize」的窗口里做
// 两件桥侧本来就能做的事（本地应答握手、显式失败），adapter 就绪后立即退场。
type coldStart struct {
	r   *acpRunner
	cfg coldStartConfig

	start    time.Time
	deadline time.Time

	mu           sync.Mutex
	armed        bool              // 本次候选会话已进入 runSession，预算计时开始
	initSeen     bool              // adapter 自己回了 initialize（真就绪）
	localInit    bool              // 我们已经本地回过 initialize
	localInitIDs map[string]bool   // 已本地应答过的 initialize 请求 id（重复应答按 id 丢弃）
	pending      map[string]string // 未应答请求 id -> method（超时收场时逐条回错误）
	order        []string          // pending 的插入顺序（保证错误帧顺序稳定，测试可断言）
	closedIDs    map[string]bool   // teardown 已回错误的 id（adapter 迟到的同名应答必须丢弃）
	prompts      int
	progressN    int
	stopped      bool
	expired      bool
	expireMsg    string

	stopOnce sync.Once
	done     chan struct{}
}

func newColdStart(r *acpRunner, cfg coldStartConfig) *coldStart {
	return &coldStart{
		r: r, cfg: cfg,
		localInitIDs: map[string]bool{},
		pending:      map[string]string{},
		closedIDs:    map[string]bool{},
		done:         make(chan struct{}),
	}
}

// arm starts this candidate's cold-start clock when runTargets is about to
// enter its session. Pre-session preparation (artifact/config push, MCP
// tunnel, checkout, credential refresh) must not consume the handshake
// budget: otherwise a slow first candidate expires coldstart while still
// preparing, cancels the shared ctx, and every later step is falsely
// recorded as artifact/cred/MCP fatal. Called again before a later candidate's
// session, it gives that candidate an independent ready budget and clears
// only the previous adapter's readiness observation (initSeen). Client-side
// pending/order and ids already answered/closed on this connection belong to
// the client protocol, not to one candidate, so they must survive failover
// (e.g. a session/new still awaiting a reply when the first repo probe fails).
func (c *coldStart) arm() bool {
	if c == nil {
		return false
	}
	now := time.Now()
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return false
	}
	if c.armed {
		c.initSeen = false
		c.expired = false
		c.expireMsg = ""
	}
	c.armed = true
	c.start = now
	c.deadline = now.Add(c.cfg.readyBudget)
	cfg := c.cfg
	c.mu.Unlock()
	c.r.logf("DISPATCH-COLDSTART-ARM trace=%s init_budget=%s ready_budget=%s",
		c.r.cfg.trace, cfg.initBudget, cfg.readyBudget)
	return true
}

// enableColdStart 在「有可准入租约」的普通派发路径上开冷启动分级预算。
func (r *acpRunner) enableColdStart() {
	if r == nil || r.cold != nil {
		return
	}
	cfg, ok := coldStartConfigFromEnv()
	if !ok {
		return
	}
	r.cold = newColdStart(r, cfg)
	r.logf("DISPATCH-COLDSTART-ON trace=%s agent=%s init_budget=%s ready_budget=%s progress=%s"+
		"：adapter 冷启动慢时先本地应答 initialize，超预算主动收场（不产生 60s 空壳）",
		r.cfg.trace, r.cfg.agent, cfg.initBudget, cfg.readyBudget, cfg.progressEvery)
	go r.cold.watch()
}

// stopColdStart 收尾看门狗（runTargets 返回时调用；幂等）。
func (r *acpRunner) stopColdStart() {
	if r == nil || r.cold == nil {
		return
	}
	r.cold.stop()
}

// observeClientLine 在 stdin 原始行上记录 codeg 的请求（不改写、不丢弃）。
func (c *coldStart) observeClientLine(line []byte) {
	method, id := parseDeferTarget(line)
	if method == "" || len(id) == 0 {
		return
	}
	switch method {
	case "initialize", "session/new", "session/load", "session/prompt":
	default:
		return
	}
	key := string(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped || c.initSeen {
		return // adapter 已就绪：不再需要冷启动观测
	}
	if _, ok := c.pending[key]; !ok {
		c.order = append(c.order, key)
	}
	c.pending[key] = method
	if method == "session/prompt" {
		c.prompts++
	}
}

// watch 是分级预算的定时器：到阶段 A 就本地应答，到阶段 B 就主动收场。
func (c *coldStart) watch() {
	// tick 要显著细于最短预算，测试才能用毫秒级预算稳定复现。
	tick := 50 * time.Millisecond
	for _, d := range []time.Duration{c.cfg.initBudget, c.cfg.readyBudget, c.cfg.progressEvery} {
		if d > 0 && d/4 < tick {
			tick = d / 4
		}
	}
	if tick < 5*time.Millisecond {
		tick = 5 * time.Millisecond
	}
	tr := time.NewTicker(tick)
	defer tr.Stop()
	for {
		select {
		case <-c.done:
			return
		case now := <-tr.C:
			c.tick(now)
		}
	}
}

func (c *coldStart) tick(now time.Time) {
	c.mu.Lock()
	if c.stopped || !c.armed || c.initSeen {
		c.mu.Unlock()
		return
	}
	needLocalInit := !c.localInit && now.Sub(c.start) >= c.cfg.initBudget
	expire := now.After(c.deadline)
	if expire {
		c.expired = true
		c.expireMsg = fmt.Sprintf(
			"冷启动预算耗尽（ready_budget=%s）：adapter 在 %s 内没有完成 initialize 握手（trace=%s）",
			c.cfg.readyBudget, now.Sub(c.start).Round(time.Millisecond), c.r.cfg.trace)
	}
	c.mu.Unlock()

	if needLocalInit {
		c.answerInitializeLocally(now.Sub(c.start))
	}
	if expire {
		c.teardown()
		return
	}
	// 心跳：本地应答之后、adapter 真就绪之前，周期性发进度帧。
	c.mu.Lock()
	progressDue := c.localInit && c.cfg.progressEvery > 0 && !c.initSeen &&
		now.Sub(c.start) >= c.cfg.initBudget+time.Duration(c.progressN+1)*c.cfg.progressEvery
	if progressDue {
		c.progressN++
		n := c.progressN
		c.mu.Unlock()
		c.writeProgress(n, now.Sub(c.start))
		return
	}
	c.mu.Unlock()
}

// answerInitializeLocally 用缓存 profile 本地应答所有未应答的 initialize。
//
// 为什么要按 id 记住：adapter 稍后真正的 initialize 应答必须被丢弃，
// 否则 codeg 会收到同一个请求 id 的两条 result（严格客户端会报协议错误）。
func (c *coldStart) answerInitializeLocally(waited time.Duration) {
	c.mu.Lock()
	if c.localInit || c.initSeen || c.stopped {
		c.mu.Unlock()
		return
	}
	var ids []string
	for _, key := range c.order {
		if c.pending[key] == "initialize" {
			ids = append(ids, key)
		}
	}
	if len(ids) == 0 {
		c.mu.Unlock()
		return // codeg 连 initialize 都还没发：没什么可应答的
	}
	c.localInit = true
	for _, id := range ids {
		c.localInitIDs[id] = true
		// 已本地应答的请求不再算「未应答」：否则就绪 deadline 到点时
		// teardown 会对同一个 id 再回一条错误 → 同一请求 id 双应答
		// （result + error），严格 JSON-RPC 客户端会判协议错误。
		delete(c.pending, id)
	}
	// 同步从顺序表里剔除，保证收场错误帧的顺序与 pending 一致。
	kept := c.order[:0]
	for _, key := range c.order {
		if !c.localInitIDs[key] {
			kept = append(kept, key)
		}
	}
	c.order = kept
	c.mu.Unlock()

	prof, cached := c.r.initializeProfile()
	c.r.logf("DISPATCH-COLDSTART-INIT-LOCAL trace=%s cached=%v waited=%s ids=%d"+
		"（adapter 冷启动未就绪，先本地应答 initialize，避开 codeg 60s 硬截止）",
		c.r.cfg.trace, cached, waited.Round(time.Millisecond), len(ids))
	for _, id := range ids {
		c.r.writeUpstream(jsonRPCResult(json.RawMessage(id), prof))
	}
	c.r.sessionEvent(sessionlog.KindRetry,
		fmt.Sprintf("coldstart: local initialize after %s（adapter 仍在冷启动）", waited.Round(time.Millisecond)), false)
}

// writeProgress 发一条 $/progress 通知（codeg 忽略未知通知，但连接保持活跃）。
func (c *coldStart) writeProgress(n int, elapsed time.Duration) {
	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "$/progress",
		"params": map[string]any{
			"kind":      "bridge/coldstart",
			"seq":       n,
			"elapsedMs": elapsed.Milliseconds(),
			"message":   "adapter 冷启动中，握手已由 bridge 本地应答",
		},
	})
	if err != nil {
		return
	}
	c.r.writeUpstream(frame)
	c.r.logf("DISPATCH-COLDSTART-PROGRESS trace=%s seq=%d elapsed=%s",
		c.r.cfg.trace, n, elapsed.Round(time.Millisecond))
}

// teardown 是阶段 B 的显式收场：逐条回错误、通知、取消 ctx（快速回收）。
func (c *coldStart) teardown() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	msg := c.expireMsg
	// 只对真正未应答的请求回错误：已被本地应答（initialize）或已收场过
	// 的 id 跳过，避免同一 id 出现 result 之后又跟 error 的双应答。
	ids := make([]string, 0, len(c.order))
	for _, key := range c.order {
		if c.localInitIDs[key] || c.closedIDs[key] {
			continue
		}
		ids = append(ids, key)
		c.closedIDs[key] = true
	}
	c.mu.Unlock()

	c.r.logf("DISPATCH-COLDSTART-EXPIRE trace=%s %s", c.r.cfg.trace, msg)
	for _, id := range ids {
		c.r.writeUpstream(jsonRPCError(json.RawMessage(id), coldStartErrCode, msg))
	}
	if sid := c.r.currentSID(); sid != "" {
		c.r.writeUpstream(sessionErrorNotice(sid, msg))
	}
	c.r.emitEnd(1, "coldstart expired: "+msg, true)
	if c.r.flushOut != nil {
		_ = c.r.flushOut()
	}
	// 取消 ctx：sessionclient.Run 立刻返回，runTargets 侧统一做收尾记账。
	if c.r.cancelRun != nil {
		c.r.cancelRun()
	}
	c.stop()
}

// observeAdapterLine 观察 adapter 下游行：
//   - 任何请求应答都从 pending 移除（不再算未应答）；
//   - adapter 自己的 initialize 应答表示真正就绪 → 关掉看门狗；
//   - 已被本地应答过的 initialize id 的重复应答丢弃（keep=false）。
//
// 返回 keep=false 表示这一行不要写给 codeg。
func (c *coldStart) observeAdapterLine(line []byte) (keep bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return true
	}
	method, id := parseDeferTarget(trimmed)
	if method != "" || len(id) == 0 {
		return true // 通知/请求/无 id 帧：原样透传
	}
	key := string(id)
	isInit := bytes.Contains(trimmed, []byte("agentCapabilities"))
	c.mu.Lock()
	delete(c.pending, key)
	dup := isInit && c.localInitIDs[key]
	// teardown 已经对这条 id 回过错误，adapter 的迟到应答不能再透传，
	// 否则又是同一 id 双应答。
	closed := c.closedIDs[key]
	if isInit && !c.initSeen {
		c.initSeen = true
	}
	c.mu.Unlock()
	if closed {
		c.r.logf("DISPATCH-COLDSTART-EXPIRE-DUP-DROP trace=%s id=%s（已收场回过错误，丢弃 adapter 迟到应答）",
			c.r.cfg.trace, key)
		return false
	}
	if isInit {
		c.r.logf("DISPATCH-COLDSTART-ADAPTER-READY trace=%s（adapter 自己回了 initialize，冷启动窗口结束）",
			c.r.cfg.trace)
		// Do not close the watcher: another candidate may be armed later in
		// the same runTargets (failover) and needs its own independent budget.
		// tick already exits while initSeen is true; stopColdStart closes it.
	}
	if dup {
		c.r.logf("DISPATCH-COLDSTART-INIT-DUP-DROP trace=%s id=%s（本地已应答过，丢弃 adapter 的重复应答）",
			c.r.cfg.trace, key)
		return false
	}
	return true
}

// markLocalInitAnswered records an initialize id answered by the dispatch cwd
// gate before the adapter started. Cold-start must not answer the same id
// again on its own budget, and must drop the adapter's matching response.
func (c *coldStart) markLocalInitAnswered(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped || c.initSeen {
		return
	}
	if c.localInitIDs == nil {
		c.localInitIDs = map[string]bool{}
	}
	c.localInitIDs[key] = true
	if _, ok := c.pending[key]; ok {
		delete(c.pending, key)
		out := c.order[:0]
		for _, id := range c.order {
			if id != key {
				out = append(out, id)
			}
		}
		c.order = out
	}
}

// disarmForRetry stops the current candidate's ready clock while a transient
// post-Welcome repo probe backs off between attempts. The failed attempt has
// no live adapter to handshake; the next candidate's arm() starts a fresh
// budget. An already-expired watchdog stays expired so its cancellation wins.
func (c *coldStart) disarmForRetry() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.stopped && !c.expired {
		c.armed = false
	}
	c.mu.Unlock()
}

func (c *coldStart) stop() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.stopOnce.Do(func() { close(c.done) })
}

// drainPendingForFatal 取走尚未应答的请求 id（插入序），并逐条标记已收场。
//
// 给「握手完成前就终局」的失败路径用（fatal.go surfaceFatal）：codeg 只
// 发了 initialize/session/new、还没到 prompt 时，pendingPrompt 与 sid
// 都不存在，旧逻辑什么都回不了、进程 EOF 后 codeg 只剩一条静默
// cancelled。把这些 id 显式回错误，codeg 的连接失败才带得上原因。
// 与 teardown 共用 closedIDs 标记：同一 id 绝不二次应答（本函数与
// teardown 谁先拿到锁谁负责回，另一方看到 closedIDs 后跳过）。
func (c *coldStart) drainPendingForFatal() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.order))
	for _, key := range c.order {
		// pending 里已无此 id = adapter 已应答过，绝不能再回一条错误。
		if _, ok := c.pending[key]; !ok || c.localInitIDs[key] || c.closedIDs[key] {
			continue
		}
		c.closedIDs[key] = true
		out = append(out, key)
	}
	c.order = nil
	c.pending = map[string]string{}
	return out
}

// timedOut 表示阶段 B 已触发（runTargets 据此做终局记账）。
func (c *coldStart) timedOut() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expired
}

func (c *coldStart) timeoutMessage() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.expireMsg != "" {
		return c.expireMsg
	}
	return "冷启动预算耗尽（trace=" + c.r.cfg.trace + "）"
}

// coldStartWriter 在 downstream 侧做重复 initialize 应答抑制。
//
// 帧是 NDJSON：按行缓冲，凑齐一整行再判定（半行留到下一次 Flush/Write）。
type coldStartWriter struct {
	w   io.Writer
	cs  *coldStart
	buf bytes.Buffer
}

func newColdStartWriter(w io.Writer, cs *coldStart) *coldStartWriter {
	return &coldStartWriter{w: w, cs: cs}
}

func (c *coldStartWriter) Write(p []byte) (int, error) {
	c.buf.Write(p)
	for {
		line, err := c.buf.ReadBytes('\n')
		if err != nil {
			c.buf.Write(line) // 半行：留到下一次
			return len(p), nil
		}
		if c.cs.observeAdapterLine(line) {
			if _, werr := c.w.Write(line); werr != nil {
				return len(p), werr
			}
		}
	}
}

func (c *coldStartWriter) Flush() error {
	if c.buf.Len() > 0 {
		line := append([]byte(nil), c.buf.Bytes()...)
		c.buf.Reset()
		if c.cs.observeAdapterLine(line) {
			if _, err := c.w.Write(line); err != nil {
				return err
			}
		}
	}
	return nil
}

// coldStartContext 让 newAcpRunner 建一个可取消的根 ctx（阶段 B 快速回收用）。
func coldStartContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

// initSeenObserved reports whether the adapter itself answered initialize
// (real readiness) for the current candidate.
func (c *coldStart) initSeenObserved() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initSeen
}
