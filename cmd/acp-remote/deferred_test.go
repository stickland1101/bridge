package main

// ROOTFIX-L3FIX5：连接期排队 + 延迟绑定的回归测试。
//
// 验收要证明的三件事（L5R3 conv 1911/1913/1922 的失败面）：
//  1. 没有可用租约时，codeg 的 initialize / session/new 在秒级就拿到应答
//     （不是 60s 沉默；60s 沉默 + codeg /acp_connect 60s 上限 =
//     external_id=NULL 的空壳 cancelled）；
//  2. 排队期间的 prompt 不丢、不改：租约到位后原样重放，id 不变；
//  3. 预算耗尽不是空壳：回一条明确的 JSON-RPC 错误 + 非 0 退出
//     （error_code=dispatch_queue_exhausted），而不是等 codeg 60s 超时。

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/tasklog"
)

type deferredFixture struct {
	r      *acpRunner
	out    *streamSink
	lg     *logRecorder
	inW    *io.PipeWriter
	done   chan struct{}
	lease  *fakeLease
	root   string
	local  string
	remote string
	code   int
	msg    string
}

// newDeferredFixture 建一个「一开始没有租约」的派发环境并跑延迟绑定循环。
//
// admit(call, lease) 第 call 次被调用时返回本次准入的落点（nil = 仍然没容量）。
// leaseTarget 由 fixture 传入，避免测试闭包回头读 fixture（会与 fixture 的
// 写形成数据竞争）。
func newDeferredFixture(t *testing.T, adapter string, admit func(call int, leaseTarget preflight.Target) []preflight.Target) *deferredFixture {
	return newDeferredFixtureWithInitial(t, adapter, admit, nil, "insufficient serviceable=2 min_serving_unmet")
}

// newDeferredFixtureWithInitial 允许指定「预检已经给出、但实际不可准入」的
// 初始目标（ROOTFIX-L5FIX F1：draining 全后端时 targets 非空）。生产里这些
// 目标会被 dispatchPlan 过滤成空再进入排队，这里直接把过滤后的结果传入。
func newDeferredFixtureWithInitial(t *testing.T, adapter string, admit func(call int, leaseTarget preflight.Target) []preflight.Target, initial []preflight.Target, rejected string) *deferredFixture {
	t.Helper()
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_DISPATCH_RECHECK", "50ms")
	// 隔离冷启动/快速失败计时器: 它们不是 deferred 握手的对象, 全量套件
	// 里残留 env/协程会抢先写终局帧污染应答快照 (0.06s flake)。
	t.Setenv("BRIDGE_COLDSTART", "0")
	t.Setenv("BRIDGE_DISPATCH_FASTFAIL", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	root := t.TempDir()
	lease := newFakeLease(t, "lease-a", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &acpConfig{
		trace: "t-l3fix5", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	var admitMu sync.Mutex
	var admitCalls int
	r.admitFn = func(preflight.Options) []preflight.Target {
		admitMu.Lock()
		defer admitMu.Unlock()
		admitCalls++
		return admit(admitCalls, lease.target)
	}
	// 生产里这一步在 runAcp 中完成：一开始 targets 为空 -> 延迟绑定。
	r.enableDeferredHandshake()
	fx := &deferredFixture{r: r, out: out, lg: lg, inW: inW, done: make(chan struct{}),
		lease: lease, root: root, local: local, remote: remote}
	go func() {
		defer close(fx.done)
		fx.code, fx.msg = r.runQueuedDispatch(initial, rejected)
	}()
	return fx
}

func (fx *deferredFixture) write(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(fx.inW, line+"\n"); err != nil {
		t.Fatalf("写 stdin 失败: %v", err)
	}
}

func (fx *deferredFixture) finish(t *testing.T) {
	t.Helper()
	select {
	case <-fx.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("延迟绑定循环没有结束: %v", fx.lg.lines)
	}
}

// stop 收尾：关 stdin 让输入 EOF（会话正常结束），必要时回收租约。
func (fx *deferredFixture) stop(t *testing.T) {
	t.Helper()
	_ = fx.inW.Close()
	select {
	case <-fx.done:
		return
	case <-time.After(20 * time.Second):
	}
	fx.lease.kill()
	select {
	case <-fx.done:
	case <-time.After(20 * time.Second):
		t.Fatalf("延迟绑定循环没有结束: %v", fx.lg.lines)
	}
}

// 正常队列：没租约 -> 握手立刻完成 -> 租约出现 -> 绑定重放 -> turn 正常结束。
func TestDeferredHandshakeBindsWhenLeaseAppears(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "20s")
	adapter := deferredAdapterScript(t, t.TempDir())
	// 准入由测试用原子闸门控制（开闸前恒无容量）。旧实现按 admit 调用次数
	// 计门（call<15）+ sleep 150ms 证明 prompt 未应答：高负载下测试自身在
	// 写 prompt 前被调度延迟，计数可已越过门限、租约提前绑定，prompt 的
	// 「合法应答」被误判为排队期不应答——典型的计数门时序 flake。
	var admitOpen atomic.Bool
	fx := newDeferredFixture(t, adapter, func(call int, lease preflight.Target) []preflight.Target {
		if !admitOpen.Load() {
			return nil
		}
		return []preflight.Target{lease}
	})
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	// 关键断言：排队期 initialize 必须立刻有应答（不是 60s 沉默）。
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
		t.Fatalf("排队期 initialize 应立即应答: %s | %v", fx.out.String(), fx.lg.lines)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId"`, 5*time.Second) {
		t.Fatalf("排队期 session/new 应立即应答: %s", fx.out.String())
	}
	// sid 由我们生成（acp- 前缀）：这就是 codeg 侧不会再拿到 NULL 的
	// external_id 来源。
	if !fx.out.waitFor(t, `"sessionId":"acp-`, 5*time.Second) {
		t.Fatalf("sessionId 应是延迟生成的 acp- sid: %s", fx.out.String())
	}
	sid := fx.r.dh.sessionID()
	if sid == "" {
		t.Fatal("runner 没有记住延迟 sid")
	}
	// 排队期 prompt：不能立刻应答（还没人跑）。同步信号：runner 记下
	// DISPATCH-DEFER-PROMPT 即证明已排队；闸门未开时绑定不可能发生，
	// 此刻断言无 id=7 应答是确定性的（不再 sleep 赌窗口）。
	fx.write(t, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-QUEUED"}]}}`)
	if !fx.lg.waitFor(t, "DISPATCH-DEFER-PROMPT", 10*time.Second) {
		t.Fatalf("排队期 prompt 应被 runner 记录（等待 DEFER-PROMPT 超时）: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if strings.Contains(fx.out.String(), `"id":7`) {
		t.Fatalf("排队期 prompt 不该有应答: %s", fx.out.String())
	}
	admitOpen.Store(true) // 开闸：租约到位后才许绑定重放

	// 租约到位后：绑定 + 重放，turn 正常结束，响应 id 还是 7。
	if !fx.out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("绑定后 prompt 应重放到新租约: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if !fx.out.waitFor(t, `"id":7`, 20*time.Second) {
		t.Fatalf("prompt 响应 id 必须保持 7: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"stopReason":"end_turn"`, 20*time.Second) {
		t.Fatalf("应有正常 turn_end: %s", fx.out.String())
	}
	// 绑定日志：真的 session/load 了同一个 sid。
	if !fx.lg.has("DISPATCH-DEFER-BIND") {
		t.Fatalf("应记绑定日志: %v", fx.lg.lines)
	}
	if !fx.lg.has("sid=" + sid) {
		t.Fatalf("绑定日志应带 sid=%s: %v", sid, fx.lg.lines)
	}
	if fx.lg.has("DISPATCH-QUEUE-EXHAUSTED") {
		t.Fatalf("拿到租约不应报预算耗尽: %v", fx.lg.lines)
	}
	// 会话事件：排队开始 + 握手完成（面板能看到「在排队」而不是空壳）。
	evs := sessionEventViews(t)
	if !hasSessionEvent(evs, sessionlog.KindRetry, "queue start") {
		t.Fatalf("应有排队事件: %+v", evs)
	}
	if !hasSessionEvent(evs, sessionlog.KindConnect, sid) {
		t.Fatalf("应有延迟 session/new 事件: %+v", evs)
	}
	// 任务记录：落点是 lease-a，且不是空壳 cancelled（记录在会话结束后才写，
	// 所以先收尾再读）。
	fx.stop(t)
	recs := taskRecords(t, fx.r.cfg.tasksPath)
	if len(recs) == 0 {
		t.Fatal("没有任务记录")
	}
	onLease := false
	for _, rec := range recs {
		if rec.ErrorCode == "cancelled" {
			t.Fatalf("不应是空壳 cancelled: %+v", rec)
		}
		if rec.Backend == "lease-a" {
			onLease = true
		}
	}
	if !onLease {
		t.Fatalf("任务记录应有 lease-a 落点: %+v", recs)
	}
}

// 预算耗尽：显式错误 + 非 0 退出，绝不静默等 codeg 60s。
func TestDeferredQueueExhaustedIsExplicit(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "700ms")
	adapter := deferredAdapterScript(t, t.TempDir())
	fx := newDeferredFixture(t, adapter, func(int, preflight.Target) []preflight.Target {
		return nil // 一直没有容量
	})
	t.Cleanup(func() { _ = fx.inW.Close() })

	start := time.Now()
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
		t.Fatalf("排队期 initialize 应立即应答: %s", fx.out.String())
	}
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId"`, 5*time.Second) {
		t.Fatalf("排队期 session/new 应立即应答: %s", fx.out.String())
	}
	sid := fx.r.dh.sessionID()
	fx.write(t, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-QUEUED"}]}}`)

	fx.finish(t)
	// 700ms 预算：必须远小于 codeg 的 60s（证明不是靠对方超时收场）。
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("预算耗尽应立即收场，实际 %s", elapsed)
	}
	if fx.code == 0 {
		t.Fatalf("预算耗尽必须非 0 退出: %q", fx.msg)
	}
	// prompt 拿到显式 JSON-RPC 错误（id 保持 7）。
	if !strings.Contains(fx.out.String(), `"id":7`) {
		t.Fatalf("错误应答应带原 prompt id 7: %s", fx.out.String())
	}
	if !strings.Contains(fx.out.String(), "-32000") {
		t.Fatalf("错误码应为 -32000: %s", fx.out.String())
	}
	if !strings.Contains(fx.out.String(), "排队预算耗尽") {
		t.Fatalf("错误文案应说明预算耗尽: %s", fx.out.String())
	}
	recs := taskRecords(t, fx.r.cfg.tasksPath)
	if len(recs) == 0 {
		t.Fatal("没有任务记录")
	}
	last := recs[len(recs)-1]
	if last.ErrorCode != "dispatch_queue_exhausted" {
		t.Fatalf("error_code 应为 dispatch_queue_exhausted: %+v", last)
	}
	if last.Phase != "end" || last.ExitCode == 0 {
		t.Fatalf("应有非 0 退出的 end 记录: %+v", last)
	}
	if !hasSessionEvent(sessionEventViews(t), sessionlog.KindEnd, "queue exhausted") {
		t.Fatalf("应有排队耗尽事件: %+v", sessionEventViews(t))
	}
}

// 绑定失败（第一条租约上没建起会话）要回到排队态，而不是判死。
func TestDeferredBindFailureRequeues(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "4s")
	dir := t.TempDir()
	// adapter 对 session/load 一律回 -32602：永远绑不上。
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}\n' "$id" ;;
    *'"session/load"'*)
      printf '{"jsonrpc":"2.0","id":"bridge-migrate-load","error":{"code":-32602,"message":"Invalid params"}}\n' ;;
  esac
done
`
	adapter := filepath.Join(dir, "bindfail.sh")
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fx := newDeferredFixture(t, adapter, func(call int, lease preflight.Target) []preflight.Target {
		if call < 3 {
			return nil // 先排队，让握手走本地应答
		}
		return []preflight.Target{lease}
	})
	t.Cleanup(func() { _ = fx.inW.Close() })

	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
		t.Fatalf("排队期 initialize 应立即应答: %s", fx.out.String())
	}
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId"`, 5*time.Second) {
		t.Fatalf("排队期 session/new 应立即应答: %s", fx.out.String())
	}
	// 绑定失败一次 -> 回到排队态继续等（不 endTask 判死、不空壳退出）。
	if !fx.lg.waitFor(t, "DISPATCH-DEFER-BIND-FAILED", 40*time.Second) {
		t.Fatalf("应记绑定失败: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "DISPATCH-DEFER-REQUEUE", 40*time.Second) {
		t.Fatalf("绑定失败应回到排队态: %v", fx.lg.lines)
	}
	// 预算（4s）到了才结束：期间一直在重试绑定，而不是第一次失败就退出。
	fx.finish(t)
	if !fx.lg.has("DISPATCH-QUEUE-EXHAUSTED") {
		t.Fatalf("预算耗尽应用显式终局: %v", fx.lg.lines)
	}
	if fx.code == 0 {
		t.Fatalf("预算耗尽应非 0 退出: %q", fx.msg)
	}
}

// —— 纯函数/小单元 ——

func TestNewDeferredSessionIDShape(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		sid := newDeferredSessionID()
		if !strings.HasPrefix(sid, deferredSIDPrefix) {
			t.Fatalf("sid 前缀不对: %s", sid)
		}
		body := strings.TrimPrefix(sid, deferredSIDPrefix)
		if len(body) != 36 {
			t.Fatalf("sid 应为 UUID 形状: %s", sid)
		}
		if body[14] != '4' {
			t.Fatalf("应为 v4: %s", sid)
		}
		switch body[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("variant 段非法: %s", sid)
		}
		if seen[sid] {
			t.Fatalf("sid 重复: %s", sid)
		}
		seen[sid] = true
	}
}

func TestParseDeferTarget(t *testing.T) {
	method, id := parseDeferTarget([]byte(`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{}}`))
	if method != "session/new" || string(id) != "3" {
		t.Fatalf("解析错: %q %s", method, id)
	}
	method, id = parseDeferTarget([]byte(`{"jsonrpc":"2.0","method":"session/update","params":{}}`))
	if method != "session/update" || id != nil {
		t.Fatalf("通知不该有 id: %q %q", method, id)
	}
	if m, _ := parseDeferTarget([]byte(`not json`)); m != "" {
		t.Fatalf("非 JSON 应返回空 method: %q", m)
	}
	if sid := deferSessionLoadSID([]byte(`{"id":4,"method":"session/load","params":{"sessionId":"sid-x"}}`)); sid != "sid-x" {
		t.Fatalf("session/load sid 解析错: %q", sid)
	}
}

// 绑定前 Rebase：initialize/session/new 丢掉，prompt 之后的字节全留。
func TestRebaseAfterSessionStartKeepsPrompts(t *testing.T) {
	r := &acpRunner{}
	r.in = sessionclient.NewInput(1 << 20)
	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{}}`,
		`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"acp-x"}}`,
	}
	var want uint64
	for _, l := range lines {
		r.in.Append([]byte(l + "\n"))
		want += uint64(len(l) + 1)
	}
	base := r.rebaseAfterSessionStart()
	promptLen := uint64(len(lines[2]) + 1)
	if base != want-promptLen {
		t.Fatalf("base=%d 应等于 prompt 偏移 %d", base, want-promptLen)
	}
	stop := make(chan struct{})
	close(stop)
	got, _, err := r.in.Read(base, 1<<20, stop)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if !strings.Contains(string(got), `"session/prompt"`) {
		t.Fatalf("重放内容应含 prompt: %q", got)
	}
	if strings.Contains(string(got), `"session/new"`) || strings.Contains(string(got), `"initialize"`) {
		t.Fatalf("重放不该含握手帧: %q", got)
	}
	// 幂等：再调一次不前进（已经没有新的 session/new 了）。
	if again := r.rebaseAfterSessionStart(); again != base {
		t.Fatalf("再次调用应保持 base=%d，实得 %d", base, again)
	}
}

// 在途预留的续期：持有期内计数不掉、有效期被推后；交还后不再复活。
func TestInflightKeepaliveHoldsReservation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(""))
	if mgr.Colab == nil {
		t.Fatal("没有 colab 预留存储")
	}
	// 用很短的首笔 TTL：不续期的话 60ms 后就过期了。
	now := time.Now()
	if err := mgr.Colab.ReserveInflight("lease-a", 60*time.Millisecond, now); err != nil {
		t.Fatal(err)
	}
	prev := inflightRenewEvery
	inflightRenewEvery = 20 * time.Millisecond
	t.Cleanup(func() { inflightRenewEvery = prev })

	h := newInflightHold(mgr)
	h.hold("lease-a")
	// 同步到稳态信号：sched 按 Unix 秒粒度算过期（colab_pool.go
	// InflightCounts 用 now.Unix()），60ms 首笔 TTL 的条目在首次续期 tick
	// 前可能被读为未过期、跨秒界后又读为过期。须等 ≥3 个续期周期过去且
	// 计数==1（此时必为续期/重记落地的满 TTL 条目），才进入窗口断言。
	for wdeadline := time.Now().Add(2 * time.Second); ; {
		got := mgr.Colab.InflightCounts(time.Now())
		if time.Since(now) >= 3*inflightRenewEvery && got["lease-a"] == 1 {
			break
		}
		if time.Now().After(wdeadline) {
			t.Fatalf("续期未能建立稳定预留（等待 3 周期后计数==1 超时）: %v", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// 在首笔 TTL 的 3 倍窗口内轮询：续期若工作计数全程不掉；窗口内任一
	// 时刻掉 0 即失败（比「睡完再查一次」更能抓住续期失效的瞬时过期，
	// 全程有界）。
	for deadline := now.Add(250 * time.Millisecond); time.Now().Before(deadline); {
		if got := mgr.Colab.InflightCounts(time.Now()); got["lease-a"] != 1 {
			t.Fatalf("续期窗口内预留掉落（now=%v 起始=%v）: %v", time.Now(), now, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := mgr.Colab.InflightCounts(time.Now()); got["lease-a"] != 1 {
		t.Fatalf("续期后应仍持有 1 笔，实得 %v", got)
	}
	// 重复 hold 同一租约不叠加预留。
	h.hold("lease-a")
	if got := mgr.Colab.InflightCounts(time.Now()); got["lease-a"] != 1 {
		t.Fatalf("重复 hold 不该叠加，实得 %v", got)
	}
	h.release("lease-a")
	if got := mgr.Colab.InflightCounts(time.Now()); got["lease-a"] != 0 {
		t.Fatalf("交还后应为 0，实得 %v", got)
	}
	// 交还后续期协程必须已退出：release() 同步 wg.Wait() 等协程退出后才
	// 交还记账（见 inflight.go release），故返回后计数为 0 是确定性事实，
	// 不需要再 sleep 赌协程已停。
	if got := mgr.Colab.InflightCounts(time.Now()); got["lease-a"] != 0 {
		t.Fatalf("交还后被续期复活了: %v", got)
	}
	h.release("lease-a") // 幂等
}

// —— fixture 小工具 ——

type sessionEventView struct{ Kind, SID, Reason string }

func sessionEventViews(t *testing.T) []sessionEventView {
	t.Helper()
	var out []sessionEventView
	for _, e := range sessionlog.ReadTail(sessionlog.DefaultPath(), 500) {
		out = append(out, sessionEventView{Kind: e.Kind, SID: e.SID, Reason: e.Reason})
	}
	return out
}

func hasSessionEvent(evs []sessionEventView, kind, substr string) bool {
	for _, e := range evs {
		if e.Kind != kind {
			continue
		}
		if substr == "" || strings.Contains(e.SID+e.Reason, substr) {
			return true
		}
	}
	return false
}

func taskRecords(t *testing.T, path string) []tasklog.Record {
	t.Helper()
	recs, err := tasklog.Read(path, 0)
	if err != nil {
		t.Fatalf("读任务记录: %v", err)
	}
	return recs
}

// —— adapters ——

// deferredAdapterScript 是延迟绑定用的假 adapter：initialize / session/load /
// session/prompt 都正常应答，prompt 回 from-<租约> + turn_end。
func deferredAdapterScript(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%s","result":%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*) reply "$line" '{"sessionId":"sid-new"}' ;;
    *'"session/load"'*)
      printf '%s\n' "$line" >> "$HOME/loadlines.log"
      reply "$line" '{}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"stopReason":"end_turn"}' ;;
  esac
done
`
	path := filepath.Join(dir, "deferred-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// —— 任务 4：MIGRATE 日志的 to=/dur= 必须是真值 ——

func TestMigrateEventFillsToAndDur(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	r := &acpRunner{cfg: &acpConfig{trace: "t-l3fix5-msg", localCwd: cwd}, logf: func(string, ...any) {}}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(cwd, "sessions"))
	r.sesslog = sessionlog.NewWriter(sessionlog.DefaultPath(), sessionlog.NewSessionID(), cwd)
	r.sesslog.SetTrace(r.cfg.trace)
	// 没有目标时必须写成 "-"，不要留空字段。
	r.migrateEvent("start", "lease-a", "", 0, "transport_abnormal_close", false)
	// 有目标时 to= 是真租约名，dur= 是实测耗时。
	r.migrateEvent("done", "lease-a", "lease-b", 3*time.Second, "resumed", false)

	var lines []string
	for _, e := range sessionlog.ReadTail(sessionlog.DefaultPath(), 100) {
		if e.Kind == sessionlog.KindMigrate {
			lines = append(lines, e.Reason)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("应写 2 条迁移事件，实得 %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "to=-") {
		t.Fatalf("空目标应写成 to=-: %s", lines[0])
	}
	if !strings.Contains(lines[1], "to=lease-b") {
		t.Fatalf("目标租约名缺失: %s", lines[1])
	}
	if !strings.Contains(lines[1], "dur=3s") {
		t.Fatalf("耗时必须是真值: %s", lines[1])
	}
}

// 延迟绑定的总开关：默认开，显式关掉后回到老语义（r.dh 保持 nil）。
func TestDispatchDeferSwitch(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_DEFER", "")
	if !dispatchDeferEnabled() {
		t.Fatal("默认应开启延迟绑定")
	}
	for _, v := range []string{"0", "off", "false", "no", "disable"} {
		t.Setenv("BRIDGE_DISPATCH_DEFER", v)
		if dispatchDeferEnabled() {
			t.Fatalf("BRIDGE_DISPATCH_DEFER=%s 应关闭延迟绑定", v)
		}
	}
	t.Setenv("BRIDGE_DISPATCH_DEFER", "1")
	r := &acpRunner{cfg: &acpConfig{trace: "t-l3fix5-sw"}, logf: func(string, ...any) {},
		f: &acpFlags{}}
	r.enableDeferredHandshake()
	if r.dh == nil {
		t.Fatal("开启后应有延迟绑定态")
	}
	if _, ok := r.dh.waitSID(10 * time.Millisecond); ok {
		t.Fatal("没有 sid 时 waitSID 应超时")
	}
	sid := r.dh.assignSession()
	if got, ok := r.dh.waitSID(time.Second); !ok || got != sid {
		t.Fatalf("拿到 sid 后应立刻就绪: %q %v", got, ok)
	}
	if !r.dh.localStarted() {
		t.Fatal("应答过 session/new 后 localStarted 应为真")
	}
}
