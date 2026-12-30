// ROOTFIX-L3FIX5：连接期排队 + 延迟绑定（消除 60s 空壳 cancelled）。
//
// 现象（L5R3 conv 1911/1913/1922）：没有可用租约（serviceable=2 /
// min_serving_unmet）时派发出去的会话，60 秒后一律变成 cancelled，且
// external_id=NULL——codeg 那条会话从来没拿到 sessionId。
//
// 机制（代码 + 文档定位，不是猜的）：
//  1. 桥这一侧：runAcp 在预检为空时进入连接期排队（waitForTargets，默认
//     10 分钟预算，BRIDGE_DISPATCH_WAIT 可调）。排队期间 acp-remote 活着、
//     也在读 stdin，但没有任何人会去应答 codeg 的 initialize / session/new
//     ——远端 adapter 还不存在，sessionclient 的泵要等 runTargets 才启动。
//  2. codeg 那一侧：/acp_connect 等 ACP 握手有自己的固定 60s 上限
//     （docs/codeg-old-session-restore.md 记录的 dedup_wait 60s 超时；
//     deploy/codeg-adapter-noresume.sh 注释同样说明它在 /acp_connect 上
//     60s 超时）。握手一直没有应答 → 60s 到点 codeg 放弃并取消会话，
//     所以 external_id=NULL、时长精确 60s。
//     （不是 sched.InflightTTL=60s：那是在途预留的 TTL，不取消任何会话；
//     也不是 migrate.loadBudget=60s：那是迁移加载预算，只在迁移里用。）
//
// 修法：把「等租约」和「握手」解耦。没有租约时不再沉默排队，而是先在本地
// 替远端应答握手（initialize + session/new），codeg 立刻拿到
// Connected + sessionId；prompt 留在可重放的 stdin 日志里不发给任何人。
// 租约一到位再做延迟绑定：
//   - 用这条 sid 写一份（空/已有的）会话文件到新租约；
//   - 新 adapter 上 initialize + session/load 重建同一条 ACP 会话；
//   - 从 session/new 之后的偏移重放 stdin（队列期间到达的 prompt 原样发出，
//     id 不变，codeg 看到的就是它自己那条请求的正常响应）。
//
// 排队预算耗尽时不再留空壳：给 codeg 回一条明确的 JSON-RPC 错误再以非 0
// 退出（error_code=dispatch_queue_exhausted），不静默等对方 60s 超时。
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// deferBindLoadBudgetDefault 是延迟绑定时 session/load 的预算。
// 绑定目标是一条刚推上去的会话文件，正常远快于这个值；给 60s 是让冷启动/
// 大 transcript 也有余量，与迁移的 loadBudget 同量级。
const deferBindLoadBudgetDefault = 60 * time.Second

// deferredSIDPrefix 让延迟生成的 sessionId 一眼能认出来（技能/排障用）。
// pi 只要求 session 文件 header 的 id 与之相等，格式本身不敏感。
const deferredSIDPrefix = "acp-"

// dispatchDeferEnabled 读 BRIDGE_DISPATCH_DEFER（默认开，0/off 关闭）。
//
// 关掉就回到老语义：无租约时沉默排队（codeg 60s 超时 → 空壳 cancelled）。
// 保留开关是为了线上能一键回退。
func dispatchDeferEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("BRIDGE_DISPATCH_DEFER")))
	switch v {
	case "0", "off", "false", "no", "disable", "disabled":
		return false
	}
	return true
}

// deferBindLoadBudget 读 BRIDGE_DISPATCH_BIND_TIMEOUT（默认 60s）。
func deferBindLoadBudget() time.Duration {
	if d := durationEnv("BRIDGE_DISPATCH_BIND_TIMEOUT"); d > 0 {
		return d
	}
	return deferBindLoadBudgetDefault
}

// deferredHandshake 是「连接期排队」期间与 codeg 的本地握手状态。
//
// 只覆盖握手三帧（initialize / session/new / session/prompt 的 id 暂存）；
// 一旦拿到租约（leased=true），本地应答立即停止，所有字节原样交给远端。
type deferredHandshake struct {
	mu sync.Mutex
	// leased 为真表示已经有租约接手这条会话：此后不再本地应答。
	leased bool
	// bound 为真表示已经在某条租约上 session/load 成功。
	bound bool
	// initDone 保证 initialize 只应答一次（绑定失败重排队后不再重复应答）。
	initDone bool
	// sid 是延迟生成的 sessionId（codeg 的 external_id）。
	sid string
	// sidReady 在拿到 sid（session/new 应答或 session/load 请求）时关闭：
	// 绑定必须等它——没有 sid 就没有可推的会话文件、也没法 session/load。
	sidReady chan struct{}
	sidOnce  sync.Once
	// promptIDs 是排队期间到达的 session/prompt 请求 id：预算耗尽时用它回
	// 显式错误，而不是让 codeg 干等 60s。
	promptIDs []json.RawMessage
	// prompts 是排队期间到达的 prompt 条数（日志/断言用）。
	prompts int
	// loadRequested 表示 codeg 这次是 session/load（恢复旧会话），不是
	// session/new。延迟绑定时如果控制面拿不出旧会话文件，必须显式失败，
	// 不能提交一个空会话当“恢复成功”（HIB-WAKE-FIX）。
	loadRequested bool
}

func newDeferredHandshake() *deferredHandshake {
	return &deferredHandshake{sidReady: make(chan struct{})}
}

// active 表示当前处于「还没租约」的排队态，可以本地应答。
func (d *deferredHandshake) active() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.leased && !d.bound
}

// markLeased 标记已经拿到租约：停止本地应答。
func (d *deferredHandshake) markLeased() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.leased = true
	d.mu.Unlock()
}

// markQueued 标记绑定失败、回到排队态（本地应答恢复；initialize 不再重答）。
func (d *deferredHandshake) markQueued() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.leased, d.bound = false, false
	d.mu.Unlock()
}

// markBound 记录绑定是否成功。
func (d *deferredHandshake) markBound(ok bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.bound = ok
	d.leased = true
	d.mu.Unlock()
}

func (d *deferredHandshake) markLoad() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.loadRequested = true
	d.mu.Unlock()
}

func (d *deferredHandshake) loadWasRequested() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.loadRequested
}

func (d *deferredHandshake) sessionID() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sid
}

// claimInit 只有第一条 initialize 会拿到 true。
func (d *deferredHandshake) claimInit() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.initDone {
		return false
	}
	d.initDone = true
	return true
}

// assignSession 生成（或复用）sessionId：session/load 与新会话共用同一条。
func (d *deferredHandshake) assignSession() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	sid := d.sid
	d.mu.Unlock()
	if sid != "" {
		return sid
	}
	return d.setSID(newDeferredSessionID())
}

// setSID 记下 sid（不改已有值），并唤醒等绑定的协程。
func (d *deferredHandshake) setSID(sid string) string {
	if d == nil || sid == "" {
		return ""
	}
	d.mu.Lock()
	if d.sid == "" {
		d.sid = sid
	}
	got := d.sid
	d.mu.Unlock()
	if got == sid {
		d.sidOnce.Do(func() { close(d.sidReady) })
	}
	return got
}

// localStarted 表示 codeg 的握手已经由我们应答过（initialize 或 session/new）。
//
// 为假时说明 codeg 连第一帧都还没发：这时没必要延迟绑定，租约一到直接恢复
// 传统远端路径（字节能从头重放，adapter 自己去应答握手）。
func (d *deferredHandshake) localStarted() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.initDone || d.sid != ""
}

// waitSID 等 sid 就绪（绑定前必需）。超时/取消返回 false。
func (d *deferredHandshake) waitSID(timeout time.Duration) (string, bool) {
	if d == nil {
		return "", false
	}
	if d.sessionID() != "" {
		return d.sessionID(), true
	}
	if timeout <= 0 {
		return "", false
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-d.sidReady:
		return d.sessionID(), true
	case <-t.C:
		return "", false
	}
}

// notePrompt 暂存排队期间的 prompt 请求 id。
func (d *deferredHandshake) notePrompt(id json.RawMessage) {
	if d == nil || len(id) == 0 {
		return
	}
	d.mu.Lock()
	d.promptIDs = append(d.promptIDs, id)
	d.prompts++
	d.mu.Unlock()
}

// pendingPrompts 取走排队期间暂存的 prompt id。
func (d *deferredHandshake) pendingPrompts() []json.RawMessage {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.promptIDs
	d.promptIDs = nil
	return out
}

// newDeferredSessionID 生成 UUIDv4 形状的 sessionId（codeg 的 external_id）。
func newDeferredSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 熵不可用也不能退化到可预测值：用时间+pid 兜底（只影响唯一性）。
		now := time.Now().UnixNano()
		return fmt.Sprintf("%s%08x-%04x-4%03x-%04x-%012x", deferredSIDPrefix,
			uint32(now>>32), uint16(now>>16), uint16(now)&0xfff,
			0x8000|uint16(os.Getpid())&0x3fff, uint64(now)&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s%s-%s-%s-%s-%s", deferredSIDPrefix, h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// —— runner 侧接线 ——

// deferHandshakeOn 表示本次运行走「延迟绑定」路径。
func (r *acpRunner) deferHandshakeOn() bool { return r != nil && r.dh != nil }

// enableDeferredHandshake 开启延迟绑定（只在「一开始就没有可用租约」时）。
func (r *acpRunner) enableDeferredHandshake() {
	if r.dh != nil || r.cfg == nil {
		return
	}
	r.dh = newDeferredHandshake()
	r.logf("DISPATCH-DEFER-ON trace=%s agent=%s budget=%s：暂无可用租约，先与 codeg 完成握手，租约到位后延迟绑定",
		r.cfg.trace, r.cfg.agent, r.waitBudget(r.f))
	r.sessionEvent(sessionlog.KindRetry, fmt.Sprintf("queue: deferred handshake (budget=%s)", r.waitBudget(r.f)), false)
}

// observeDeferred 在 stdin 原始行上做排队期的本地握手。
//
// 只应答 initialize / session/new 两帧，并记下 session/prompt 的 id；
// 不修改、不丢弃任何字节——它们仍在可重放的输入日志里，绑定后原样发出。
func (r *acpRunner) observeDeferred(line []byte) {
	d := r.dh
	if !d.active() {
		return
	}
	method, id := parseDeferTarget(line)
	if method == "" {
		return
	}
	switch method {
	case "initialize":
		if !d.claimInit() {
			return
		}
		prof, cached := r.initializeProfile()
		r.logf("DISPATCH-DEFER-INIT trace=%s cached=%v（暂无租约，本地应答 initialize）", r.cfg.trace, cached)
		r.writeUpstream(jsonRPCResult(id, prof))
	case "session/new":
		sid := d.assignSession()
		r.logf("DISPATCH-DEFER-SESSION-NEW trace=%s sid=%s（本地应答，稍后在该租约上 session/load）",
			r.cfg.trace, sid)
		r.writeUpstream(jsonRPCResult(id, mustJSON(map[string]any{"sessionId": sid})))
		// 与正常路径一致：拿到 sid 就建控制面会话副本（header）并启动同步，
		// 这样绑定前 pushSession 一定有文件可推。
		r.noteSessionID(sid)
		r.sessionEvent(sessionlog.KindConnect,
			fmt.Sprintf("deferred session/new sid=%s（等待租约绑定）", sid), false)
	case "session/load":
		// mode=resume：codeg 要求恢复一条已有会话。sid 用它的，本地只应答
		// 一个“已收到”，真正 load 由绑定后的 adapter 执行；失败会在绑定阶段
		// 暴露（那时才可能回错误）。
		sid := deferSessionLoadSID(line)
		if sid != "" {
			d.markLoad()
			d.setSID(sid)
			r.logf("DISPATCH-DEFER-SESSION-LOAD trace=%s sid=%s", r.cfg.trace, sid)
			r.writeUpstream(jsonRPCResult(id, json.RawMessage(`{}`)))
			r.noteSessionID(sid)
		}
	case "session/prompt":
		d.notePrompt(id)
		r.logf("DISPATCH-DEFER-PROMPT trace=%s id=%s（排队中，绑定后再发）", r.cfg.trace, string(id))
	}
}

// runQueuedDispatch 是延迟绑定模式的主循环：
//
//	排队(可本地应答) -> 拿到租约 -> 停止本地应答 -> 绑定
//	  绑定失败：交还预留、回到排队态，预算内继续
//	  预算耗尽：回显式错误并退出（不留空壳）
func (r *acpRunner) runQueuedDispatch(initial []preflight.Target, rejected string) (int, string) {
	if r.dh == nil {
		r.enableDeferredHandshake()
	}
	budget := r.waitBudget(r.f)
	deadline := time.Now().Add(budget)
	r.logf("DISPATCH-QUEUE-START trace=%s budget=%s recheck=%s rejected=%s",
		r.cfg.trace, budget, dispatchRecheck(), rejected)
	r.sessionEvent(sessionlog.KindRetry,
		fmt.Sprintf("queue start budget=%s reason=%s", budget, rejected), false)

	queueStarted, targets, rej := r.awaitAdmission(deadline, initial, rejected)
	r.setQueueStarted(queueStarted)
	for {
		if len(targets) == 0 {
			return r.queueExhausted(rej)
		}
		if !r.dh.localStarted() {
			// codeg 还没发过任何一帧：没必要延迟绑定，恢复传统远端路径
			// （输入一条字节都没裁，adapter 自己应答握手）。
			r.logf("DISPATCH-DEFER-OFF trace=%s（握手尚未开始，租约到了就直接建会话）", r.cfg.trace)
			r.dh = nil
			setAcpTaskTarget(&r.rec, targets[0])
			return r.runTargets(targets, rej)
		}
		// 绑定必须有 sid：codeg 可能只发了 initialize，session/new 还在路上。
		if _, ok := r.dh.waitSID(time.Until(deadline)); !ok {
			return r.queueExhausted(rej + "；等 session/new(sid) 超时")
		}
		r.dh.markLeased()
		code, msg := r.runTargets(targets, rej)
		if !r.requeueWanted || r.ctx.Err() != nil {
			return code, msg
		}
		// 绑定全都没成功（每条租约上都没建起会话）：回到排队态继续等。
		// 这条会话还没在任何人身上跑过，重排不会重复执行 prompt。
		r.requeueWanted = false
		r.dh.markQueued()
		r.logf("DISPATCH-DEFER-REQUEUE trace=%s（%d 条租约都没绑定成功，回到排队）", r.cfg.trace, len(targets))
		queueStarted, targets, rej = r.awaitAdmission(deadline, nil, rej)
		if !queueStarted.IsZero() && r.queueStarted.IsZero() {
			r.setQueueStarted(queueStarted)
		}
	}
}

// awaitAdmission 等一次准入（复用既有队列：跨进程 FIFO 票据 + 15s 再准入）。
//
// 线上走 waitForTargets（与 -wait 完全同一套语义，含 BRIDGE_DISPATCH_RECHECK
// 周期再准入）；测试注入 admitFn 时走同一节奏的本地轮询。
// gateSuspendCap 在挂起会话数达到阈值时阻止新派发继续绑定/拉起新远端会话：
// 在排队预算内按 dispatchRecheck 周期等待挂起数回落；返回 true 表示结束时
// 仍处于超阈值/上下文已取消（调用方应按排队耗尽/取消收场）。
func (r *acpRunner) gateSuspendCap(deadline time.Time) bool {
	if !suspendCapReached() {
		return false
	}
	queued := false
	for suspendCapReached() {
		if r.ctx != nil && r.ctx.Err() != nil {
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}
		if !queued {
			queued = true
			r.logf("DISPATCH-SUSPEND-CAP-QUEUE trace=%s suspended=%d cap=%d",
				r.cfg.trace, liveSuspendedCount(), suspendMaxSessions())
		}
		wait := dispatchRecheck()
		if wait > remaining {
			wait = remaining
		}
		if wait <= 0 {
			return true
		}
		if r.ctx != nil {
			select {
			case <-time.After(wait):
			case <-r.ctx.Done():
				return true
			}
		} else {
			time.Sleep(wait)
		}
	}
	if queued {
		r.logf("DISPATCH-SUSPEND-CAP-RESUME trace=%s suspended=%d cap=%d",
			r.cfg.trace, liveSuspendedCount(), suspendMaxSessions())
	}
	return false
}

func (r *acpRunner) awaitAdmission(deadline time.Time, targets []preflight.Target, rejected string) (time.Time, []preflight.Target, string) {
	// 新一轮准入清掉上一轮的部署窗分型：只有本轮 hold 到期且 cred 面
	// 仍不可用才重新置位（见 holdForCredPlane），不跨轮次粘性。
	r.credDeployWindowExhausted = false
	if r.gateSuspendCap(deadline) && !time.Now().Before(deadline) {
		return time.Time{}, nil, rejected
	}
	// Deploy drain/pause gate: while the credential broker is rebuilding, a
	// queued spawn stays queued (handshake already answered locally) instead
	// of being admitted onto a lease where capability issuance can only fail.
	if !r.holdForCredPlane(deadline) {
		return time.Time{}, nil, rejected
	}
	if len(targets) > 0 {
		return time.Time{}, targets, rejected
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return time.Time{}, nil, rejected
	}
	if r.admitFn != nil {
		started := time.Now()
		recheck := dispatchRecheck()
		for {
			if ts := r.admitFn(r.opts); len(ts) > 0 {
				r.dh.markQueued() // 有租约了：由外层 markLeased
				return started, ts, ""
			}
			if !time.Now().Before(deadline) {
				return started, nil, rejected
			}
			select {
			case <-time.After(recheck):
			case <-r.ctx.Done():
				return started, nil, rejected
			}
		}
	}
	return waitForTargets(r.cfg.rt, r.ctx, r.f, r.opts, r.cfg.agent, r.cfg.estMB,
		r.cfg.trace, nil, rejected, remaining)
}

// queueExhausted 是排队预算耗尽的显式终局：回错误、记任务、非 0 退出。
//
// 为什么不继续静默排队：codeg 的 /acp_connect 有 60s 上限，超时只会得到
// 一条空壳 cancelled（external_id=NULL），看不出任何原因。这里把原因明确
// 回给 codeg（JSON-RPC error），codeg 的 turn 会带着这条错误结束。
func (r *acpRunner) queueExhausted(rejected string) (int, string) {
	msg := fmt.Sprintf("连接期排队预算耗尽（%s）仍未拿到可用租约：%s（trace=%s）",
		r.waitBudget(r.f), rejected, r.cfg.trace)
	r.logf("DISPATCH-QUEUE-EXHAUSTED trace=%s %s", r.cfg.trace, msg)
	// 部署窗分型只认 hold 置位的类型化状态（deadline 到期且 cred 面仍
	// 不可用），禁止匹配 rejected 字符串；ctx 已取消不算部署窗终局。
	// 上游帧 data、任务终局、decision、inbox 四处 error_code 一致。
	deployWindow := r.credDeployWindowExhausted && (r.ctx == nil || r.ctx.Err() == nil)
	errCode := "dispatch_queue_exhausted"
	if deployWindow {
		errCode = credDeployWindowErrorCode
	}
	blockedData := map[string]any{
		"error_code":  errCode,
		"recoverable": false,
		"stop_reason": errCode + "_blocked",
	}
	for _, id := range r.dh.pendingPrompts() {
		r.writeUpstream(jsonRPCErrorData(id, -32000, msg, blockedData))
	}
	// 只有 session/new 已经应答、prompt 还没到：给 codeg 一条会话级错误，
	// 避免它把连接挂在 in_progress 上等 60s。
	if sid := r.dh.sessionID(); sid != "" {
		r.writeUpstream(sessionErrorNotice(sid, msg))
	}
	if r.flushOut != nil {
		_ = r.flushOut()
	}
	r.emitEnd(1, "queue exhausted: "+msg, true)
	r.stopSessionSync()
	r.decisionf("spawn", "fail", errCode, "reason=%s", msg)
	r.endAttempt(1, msg, errCode)
	if deployWindow {
		r.noteMigrationBlockedClassified(errCode, rejected, msg, true, credDeployWindowClassification)
	} else {
		r.noteMigrationBlocked(errCode, rejected, msg)
	}
	return 1, msg
}

// runDeferredSession 在已经替 codeg 完成握手之后，把会话真正绑到一条租约上。
//
// 步骤：推会话文件 -> 在新 adapter 上 initialize + session/load（同 sid）
// -> 从 session/new 之后的偏移重放 stdin。返回 (结果, 是否绑定成功)。
func (r *acpRunner) runDeferredSession(ctx context.Context, c *client.Client, argv []string, envPath, backend string) (sessionclient.Result, bool) {
	sid := r.dh.sessionID()
	in := migrationInputs{
		initLine:   r.captureInitializeLine(),
		mcpServers: r.captureSessionLoadParams(),
		sid:        sid,
	}
	if r.cfg.rt != nil && r.cfg.rt.Config().SyncPiAuth && sched.Class(r.cfg.agent) == "pi" {
		r.logf("DISPATCH-DEFER-AUTH trace=%s（建会话前再同步一次 pi 认证）", r.cfg.trace)
	}
	// 远端工作目录：正常路径由 session/new 钩子建；排队期间没有 client，
	// 绑定前补一次（失败只记日志，adapter 自己也会 chdir 失败得更明确）。
	if err := r.mkdirRemote(ctx, r.cfg.remoteCwd); err != nil {
		r.logf("DISPATCH-DEFER-MKDIR-ERR cwd=%s err=%v（继续绑定）", r.cfg.remoteCwd, err)
	}
	// 延迟绑定绕过 setupIO 里 session/new 的 Transform：这里补做同一套
	// MCP 路径/wrapper 改写，否则隧道 wrapper 不会生效。
	if eff, _ := r.mcpWrapperEffective.Load().(string); eff != "" || len(r.mcpPathMapSnapshot()) > 0 {
		in.mcpServers, _ = rewriteMCPServersValue(in.mcpServers, r.mcpPathMapSnapshot(), r.mcpCanonical, eff, r.logf)
	}
	// 延迟绑定前同样过迁移 MCP 门：wrapper/原生 server 不可用、或清单里
	// 丢了 codeg-mcp（lane_notify 提供方）时显式拒绝绑定，不能把会话降级
	// 成只有原生工具的会话。空清单也要过门，由门判断是否本应带 wrapper。
	if err := r.mcpTakeoverGate(sessionNewLineWithMCPServers(in.mcpServers)); err != nil {
		r.logf("DISPATCH-DEFER-MCP-FAIL trace=%s to=%s err=%v", r.cfg.trace, backend, err)
		return sessionclient.Result{Code: 255, ErrorCode: "mcp_tunnel_unavailable",
			Reason: "MCP 隧道/服务未就绪，拒绝降级绑定: " + err.Error()}, false
	}
	s := r.currentSyncer()
	if s == nil {
		r.logf("DISPATCH-DEFER-NO-SYNCER trace=%s sid=%s", r.cfg.trace, sid)
		return sessionclient.Result{Code: 255, ErrorCode: "deferred_bind_failed",
			Reason: "延迟绑定缺少会话同步器（非 pi 类 agent 不支持延迟绑定）"}, false
	}
	remotePath, degraded, err := s.pushSession(ctx, c, r.cfg.remoteCwd)
	if err != nil {
		r.logf("DISPATCH-DEFER-PUSH-ERR trace=%s to=%s err=%v", r.cfg.trace, backend, err)
		return sessionclient.Result{Code: 255, ErrorCode: "deferred_bind_failed",
			Reason: "延迟绑定推会话文件失败: " + err.Error()}, false
	}
	if degraded && r.dh.loadWasRequested() {
		// session/load 要的是旧上下文；ensureBootstrap 生成的是空 header。
		// 放过去就是“静默新会话”，必须在绑定阶段明确失败。
		r.logf("DISPATCH-DEFER-NO-CONTEXT trace=%s sid=%s", r.cfg.trace, sid)
		return sessionclient.Result{Code: 255, ErrorCode: "deferred_bind_failed",
			Reason: "控制面没有会话 " + sid + " 的 Pi 会话文件，拒绝以空会话恢复"}, false
	}
	r.logf("DISPATCH-DEFER-PUSH trace=%s to=%s path=%s degraded=%v", r.cfg.trace, backend, remotePath, degraded)
	// 只在 session/new 之前 Rebase：之前的 initialize/session/new 已经由我们
	// 本地应答过，不能再发给新 adapter；prompt 及之后必须原样重放。
	in.base = r.rebaseAfterSessionStart()
	r.logf("DISPATCH-DEFER-BIND trace=%s to=%s sid=%s base=%d", r.cfg.trace, backend, sid, in.base)
	mres, _, att := r.runMigratedSession(ctx, c, argv, envPath, backend, in, migrationResume{}, deferBindLoadBudget(), nil)
	if !att.ok {
		r.logf("DISPATCH-DEFER-BIND-FAILED trace=%s to=%s err=%v", r.cfg.trace, backend, att.err)
	}
	r.dh.markBound(att.ok)
	return mres, att.ok
}

// rebaseAfterSessionStart 把 stdin 起点推到「客户端 session/new（或
// session/load）之后」，返回新的绝对偏移。
//
// 绑定前必须做：新 adapter 是全新进程，initialize/session/new 已由本地
// 应答过，重放会造成二次建会话；而 prompt 必须保留（原样重放，id 不变）。
func (r *acpRunner) rebaseAfterSessionStart() uint64 {
	if r.in == nil {
		return 0
	}
	base := r.in.Base()
	stop := make(chan struct{})
	close(stop)
	data, _, err := r.in.Read(base, 8<<20, stop)
	if err != nil {
		return base
	}
	var off, after uint64
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break // 半行：不成行就不是帧，保守不切
		}
		line := data[:i+1]
		off += uint64(len(line))
		if m, _ := parseDeferTarget(line); m == "session/new" || m == "session/load" {
			after = base + off
		}
		data = data[i+1:]
	}
	if after == 0 {
		return base
	}
	r.in.Release(after)
	return r.in.Base()
}

// writeUpstream 把一行写给 codeg（绕开 pump 与 turn 重试 writer：
// 排队期没有远端会话在跑，这些是我们自己生成的应答）。
//
// 帧必须是单行合法 JSON：codeg 按 NDJSON 逐行解析，一行里混入换行就会得到
// -32700 Parse error 且应答永远不被识别。这里做最后一道兜底紧凑化（脏字节
// 会变成 \n 转义，而不是多行），空帧/坏帧一律不写。
func (r *acpRunner) writeUpstream(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || r.rawOutWriter == nil {
		return
	}
	if !json.Valid(line) {
		if r.logf != nil {
			r.logf("DISPATCH-DEFER-FRAME-DROP trace=%s（坏帧不写出，codeg 会回 -32700）bytes=%d",
				r.cfg.trace, len(line))
		}
		return
	}
	line = compactJSON(line)
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, _ = r.rawOutWriter.Write(append(append([]byte(nil), line...), '\n'))
}

// —— JSON-RPC 小工具 ——

// parseDeferTarget 取 method 与原始 id（不是请求时返回空 method）。
func parseDeferTarget(line []byte) (string, json.RawMessage) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", nil
	}
	var msg struct {
		Method string          `json:"method"`
		ID     json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return "", nil
	}
	return msg.Method, msg.ID
}

// deferSessionLoadSID 取 session/load 的 params.sessionId。
func deferSessionLoadSID(line []byte) string {
	var msg struct {
		Params struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &msg); err != nil {
		return ""
	}
	return msg.Params.SessionID
}

// jsonRPCResult 拼一条成功应答。
//
// id 与 result 在嵌入前必须紧凑化：它们可能是从缓存文件读回的
// json.RawMessage（loadInitializeProfile 读的就是缩进多行的
// acp-initialize.json），原样拼接会写出多行帧——codeg 的 NDJSON 逐行解析对
// 续行报 -32700 Parse error，initialize 应答永远不被识别，最终 60s 超时得到
// external_id=NULL 的空壳（探针 conv 2255）。
//
// 紧凑化失败（非法 JSON）时返回 nil：宁可不发，也不写出坏帧。
//
// 顺序固定为「先各自紧凑化 → 再手工拼帧」：紧凑化同时充当合法性校验
// （json.Compact 对非法 JSON 报错），输出因此恒为单行合法 JSON。
func jsonRPCResult(id json.RawMessage, result json.RawMessage) []byte {
	id = compactRaw(id, json.RawMessage("null"))
	result = compactRaw(result, json.RawMessage("{}"))
	if id == nil || result == nil {
		return nil
	}
	out := make([]byte, 0, 64+len(result))
	out = append(out, `{"jsonrpc":"2.0","id":`...)
	out = append(out, id...)
	out = append(out, `,"result":`...)
	out = append(out, result...)
	out = append(out, '}')
	return out
}

// compactRaw 把一段 JSON 压成单行；空值用 fallback；非法 JSON 返回 nil。
func compactRaw(raw json.RawMessage, fallback json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = fallback
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil
	}
	return buf.Bytes()
}

// compactJSON 是 compactRaw 的「失败保持原样」版本，用于 stdout 兜底。
func compactJSON(b []byte) []byte {
	out := compactRaw(b, nil)
	if out == nil {
		return b
	}
	return out
}

// jsonRPCError 拼一条错误应答（排队预算耗尽时用）。
func jsonRPCError(id json.RawMessage, code int, msg string) []byte {
	return jsonRPCErrorData(id, code, msg, nil)
}

func jsonRPCErrorData(id json.RawMessage, code int, msg string, data map[string]any) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	errObj := map[string]any{"code": code, "message": msg}
	if data != nil {
		errObj["data"] = data
	}
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": errObj,
	})
	return b
}

// sessionErrorNotice 在「只应答了 session/new、prompt 还没到」时补一条会话
// 级错误通知，避免 codeg 把连接挂在 in_progress 上等 60s。
func sessionErrorNotice(sid, msg string) []byte {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{
			"sessionId": sid,
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "bridge: " + msg},
			},
		},
	})
	return b
}

// —— initialize 应答（缓存上一轮真实 adapter 的 profile）——

// acpInitializeCachePath 是 adapter initialize 应答的缓存文件。
func acpInitializeCachePath() string {
	return filepath.Join(filepath.Dir(sessionlog.DefaultPath()), "acp-initialize.json")
}

// initializeProfileKey 标识一套 adapter/agent 组合。
func (r *acpRunner) initializeProfileKey() string {
	adapter := ""
	if r.f != nil {
		adapter = filepath.Base(r.f.adapter)
	}
	agent := ""
	if r.cfg != nil {
		agent = r.cfg.agent
	}
	return adapter + "|" + agent
}

// initializeProfile 返回 initialize 的 result（排队期本地应答用）。
//
// 优先用上一轮同一 adapter/agent 真实应答缓存下来的 profile（capabilities
// 完全一致，codeg 侧行为与直连无差别）；没有缓存时退回最小静态 profile
// （protocolVersion=1 + loadSession），并大声记日志——这只会在该 adapter
// 第一次就撞上排队窗口时发生。
func (r *acpRunner) initializeProfile() (json.RawMessage, bool) {
	if prof := loadInitializeProfile(r.initializeProfileKey()); len(prof) > 0 {
		return prof, true
	}
	r.logf("DISPATCH-DEFER-INIT-STATIC trace=%s key=%s（无缓存 profile，用最小静态 capabilities）",
		r.cfg.trace, r.initializeProfileKey())
	return json.RawMessage(`{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}`), false
}

type initializeProfileFile struct {
	Version  int                        `json:"version"`
	Profiles map[string]json.RawMessage `json:"profiles"`
}

// loadInitializeProfile 读缓存（缺失/损坏返回 nil）。
//
// 返回值一定是紧凑单行 JSON：盘上的缓存可能是历史版本用 MarshalIndent
// 写的缩进多行格式（控制面现存 acp-initialize.json 即是），而调用方会把它
// 直接嵌进应答帧。这里做加载侧紧凑化，与保存侧的紧凑写形成双保险。
func loadInitializeProfile(key string) json.RawMessage {
	if key == "" {
		return nil
	}
	raw, err := os.ReadFile(acpInitializeCachePath())
	if err != nil {
		return nil
	}
	var f initializeProfileFile
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	prof := f.Profiles[key]
	if len(bytes.TrimSpace(prof)) == 0 {
		return nil
	}
	compact := compactJSON(prof)
	if !json.Valid(compact) {
		return nil
	}
	return compact
}

// rememberInitializeProfile 记下真实 adapter 的 initialize 应答（供下次排队期
// 本地应答用）。只做「结果变了才写」，写失败只记日志、不影响会话。
func (r *acpRunner) rememberInitializeProfile(line []byte) {
	if r == nil || r.cfg == nil {
		return
	}
	if !bytes.Contains(line, []byte("agentCapabilities")) {
		return
	}
	var msg struct {
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &msg) != nil {
		return
	}
	if msg.Method != "" || len(msg.Result) == 0 {
		return // 通知或别的响应，不是 initialize 应答
	}
	var probe struct {
		AgentCapabilities json.RawMessage `json:"agentCapabilities"`
	}
	if json.Unmarshal(msg.Result, &probe) != nil || len(probe.AgentCapabilities) == 0 {
		return
	}
	key := r.initializeProfileKey()
	if prev := loadInitializeProfile(key); bytes.Equal(prev, msg.Result) {
		return
	}
	path := acpInitializeCachePath()
	var f initializeProfileFile
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &f)
	}
	if f.Profiles == nil {
		f.Profiles = map[string]json.RawMessage{}
	}
	f.Version = 1
	// 紧凑写：缩进多行 JSON 一旦被读回嵌进应答帧就会造成多行帧（本次缺陷）。
	f.Profiles[key] = compactJSON(msg.Result)
	out, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.logf("DISPATCH-DEFER-INIT-CACHE-ERR path=%s err=%v", path, err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".acp-init-*")
	if err != nil {
		r.logf("DISPATCH-DEFER-INIT-CACHE-ERR path=%s err=%v", path, err)
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(out, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(name, path) != nil {
		_ = os.Remove(name)
		return
	}
	r.logf("DISPATCH-DEFER-INIT-CACHE trace=%s key=%s bytes=%d", r.cfg.trace, key, len(out))
}
