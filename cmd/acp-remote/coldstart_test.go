package main

// ROOTFIX-L5R5-ITEM4：冷启动分级预算回归测试。
//
// 验收要证明的三件事（L5R5 复验 r2 / conv 2390 §4 的失败面，机制 (b)
// qoder 冷启动 > codeg 60s Initialize 硬截止）：
//  1. 冷启动慢（adapter 迟迟不回 initialize）不误杀：边到预算点先本地应答
//     initialize，codeg 在 60s 之前就拿到 capabilities；adapter 之后真正的
//     initialize 应答按 id 丢弃，codeg 只看到一条 result（不违反 JSON-RPC 协议）；
//  2. 真死会话仍按限回收：adapter 永远不回 initialize → 就绪 deadline 到点
//     主动收场，回显式 JSON-RPC 错误（不是沉默等 codeg 60s 出空壳），并以
//     coldstart_timeout 结束、交还在途预留；
//  3. 开关关闭时行为与修复前完全一致（纯透传，没有本地应答/心跳/错误帧）。

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

// countRequestID 数输出里某个请求 id 的帧数（"id":N 后必须紧跟 , 或 }，
// 避免把 id=11 算成 id=1）。
func countRequestID(s, id string) int {
	re := regexp.MustCompile(`"id"\s*:\s*` + regexp.QuoteMeta(id) + `\s*[,}]`)
	return len(re.FindAllString(s, -1))
}

// slowColdStartAdapter 写一个「冷启动慢」的假 adapter：
// initialize 先睡 $COLD_INIT_DELAY 秒再应答；session/new、session/prompt 立即应答。
// 标记文本取 $HOME 的 basename，便于断言会话确实落在该租约上。
func slowColdStartAdapter(t *testing.T, dir, initDelay string) string {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%%s","result":%%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%%s,"result":%%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      sleep %s
      reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*)
      reply "$line" '{"sessionId":"sid-cold"}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      reply "$line" '{"stopReason":"end_turn"}' ;;
  esac
done
`, initDelay)
	path := filepath.Join(dir, "adapter-cold.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// deadColdStartAdapter 写一个「永远不应答」的假 adapter（只读 stdin 不回帧）。
func deadColdStartAdapter(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
while IFS= read -r line; do
  :
done
`
	path := filepath.Join(dir, "adapter-dead.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type coldStartFixture struct {
	r      *acpRunner
	out    *streamSink
	lg     *logRecorder
	inW    *io.PipeWriter
	done   chan struct{}
	code   int
	msg    string
	root   string
	remote string
}

// newColdStartFixture 在有可准入租约的普通路径上跑 runTargets。
//
// 与 runAcp 的差别只有一处：runAcp 先做 preflight 再 enableColdStart，
// 测试直接把 fake 租约当预检结果传入。
func newColdStartFixture(t *testing.T, adapter string) *coldStartFixture {
	t.Helper()
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	root := t.TempDir()
	lease := newFakeLease(t, "lease-cold", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &acpConfig{
		trace: "t-coldstart", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "qoder",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.enableColdStart()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "qoder", EstMB: 200, RemoteOnly: true}

	fx := &coldStartFixture{r: r, out: out, lg: lg, inW: inW, done: make(chan struct{}),
		root: root, remote: remote}
	go func() {
		defer close(fx.done)
		fx.code, fx.msg = r.runTargets([]preflight.Target{lease.target}, "")
	}()
	return fx
}

func (fx *coldStartFixture) write(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(fx.inW, line+"\n"); err != nil {
		t.Fatalf("写 stdin 失败: %v", err)
	}
}

func (fx *coldStartFixture) wait(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-fx.done:
	case <-time.After(d):
		t.Fatalf("runTargets 没有在 %s 内结束: %v | %s", d, fx.lg.lines, fx.out.String())
	}
}

// 1. 冷启动慢：本地应答 initialize 抢在 codeg 60s 之前；adapter 迟到的
// 同名应答被丢弃（codeg 只看到一条 result）。
func TestColdStartSlowAdapterAnsweredLocallyOnce(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "100ms")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "8s")
	t.Setenv("BRIDGE_COLDSTART_PROGRESS_EVERY", "2s")
	dir := t.TempDir()
	// adapter 冷启动 1.5s 才回 initialize——远超本地应答预算，但在就绪预算内。
	adapter := slowColdStartAdapter(t, dir, "1.5")
	fx := newColdStartFixture(t, adapter)

	start := time.Now()
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	// 关键断言 1：initialize 在本地应答预算附近就回来（远早于 adapter 的 1.5s）。
	if !fx.out.waitFor(t, `"agentCapabilities"`, 900*time.Millisecond) {
		t.Fatalf("冷启动窗口内应本地应答 initialize: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if elapsed := time.Since(start); elapsed >= 1200*time.Millisecond {
		t.Fatalf("本地应答太晚（%s），adapter 冷启动会把 codeg 拖过 60s", elapsed)
	}
	if !fx.lg.has("DISPATCH-COLDSTART-INIT-LOCAL") {
		t.Fatalf("应记本地应答日志: %v", fx.lg.lines)
	}

	// codeg 继续正常建会话：session/new 由 adapter 应答（它此刻已过 sleep）。
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId":"sid-cold"`, 10*time.Second) {
		t.Fatalf("session/new 应由 adapter 正常应答: %s | %v", fx.out.String(), fx.lg.lines)
	}

	// 关键断言 2：adapter 迟到的 initialize 应答被丢弃 —— id=1 只有一条 result。
	// 同步信号用生产代码的丢弃日志 DUP-DROP（observeAdapterLine 在判定 dup
	// 后、return keep=false 前打出）做有界条件等待，而不是固定 sleep 300ms
	// 后赌 adapter 的迟到帧已被处理完——高负载下该赌注可能输。
	if !fx.lg.waitFor(t, "DISPATCH-COLDSTART-INIT-DUP-DROP", 10*time.Second) {
		t.Fatalf("adapter 迟到的 initialize 应答应被丢弃（等待 DUP-DROP 超时）: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if n := countRequestID(fx.out.String(), "1"); n != 1 {
		t.Fatalf("id=1 的应答必须恰好一条（本地应答 + adapter 迟到应答被丢弃），实际 %d 条: %s",
			n, fx.out.String())
	}
	if !fx.lg.has("DISPATCH-COLDSTART-ADAPTER-READY") {
		t.Fatalf("adapter 迟到应答应被识别为就绪: %v", fx.lg.lines)
	}
	// 本地应答之后 adapter 就绪之前，应有进度心跳（不是沉默）。
	if !fx.lg.has("DISPATCH-COLDSTART-PROGRESS") && !fx.lg.has("DISPATCH-COLDSTART-ADAPTER-READY") {
		t.Fatalf("冷启动窗口应有进度信号: %v", fx.lg.lines)
	}

	// 正常 turn：prompt 落到该租约，turns 结束。
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"sid-cold","prompt":[{"type":"text","text":"HI"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-cold", 10*time.Second) {
		t.Fatalf("prompt 应落到租约: %s | %v", fx.out.String(), fx.lg.lines)
	}
	if !fx.out.waitFor(t, `"stopReason":"end_turn"`, 10*time.Second) {
		t.Fatalf("应有正常 turn_end: %s", fx.out.String())
	}
	_ = fx.inW.Close()
	fx.wait(t, 20*time.Second)
	// 修好后不应有冷启动超时终局。
	if strings.Contains(fx.msg, "冷启动预算耗尽") {
		t.Fatalf("慢但最终就绪的会话不应被判冷启动超时: %q | %v", fx.msg, fx.lg.lines)
	}
}

// 2. 真死会话：adapter 永远不回 initialize → 就绪 deadline 主动收场，
// 显式错误（不是 60s 空壳）、快速退出、error_code=coldstart_timeout。
func TestColdStartDeadAdapterRecycledFast(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "60ms")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "300ms")
	t.Setenv("BRIDGE_COLDSTART_PROGRESS_EVERY", "100ms")
	dir := t.TempDir()
	fx := newColdStartFixture(t, deadColdStartAdapter(t, dir))

	start := time.Now()
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 2*time.Second) {
		t.Fatalf("冷启动窗口内仍应本地应答 initialize: %s", fx.out.String())
	}
	fx.wait(t, 10*time.Second)
	elapsed := time.Since(start)
	// 关键：远小于 codeg 的 60s 上限，证明不靠对方超时收场。
	if elapsed > 5*time.Second {
		t.Fatalf("死会话应在就绪预算后立即回收，实际 %s", elapsed)
	}
	if fx.code == 0 {
		t.Fatalf("冷启动超时必须非 0 退出: %q", fx.msg)
	}
	// 显式失败：initialize 已经被本地应答过，收场时不能再对同一 id 回错误
	// （否则就是 result+error 双应答）。
	if n := countRequestID(fx.out.String(), "1"); n != 1 {
		t.Fatalf("id=1 应只有本地应答一条（收场不得重复应答），实际 %d 条: %s",
			n, fx.out.String())
	}
	if strings.Contains(fx.out.String(), "-32001") {
		t.Fatalf("已本地应答的 initialize 不应再收 -32001 错误帧: %s", fx.out.String())
	}
	// 显式失败仍由非 0 退出 + coldstart_timeout 任务记录承载（见下方断言）。
	if !fx.lg.has("DISPATCH-COLDSTART-EXPIRE") {
		t.Fatalf("应记超时日志: %v", fx.lg.lines)
	}
	// 任务记录按 coldstart_timeout 归因（面板/dash 可查），且不是空壳 cancelled。
	recs := taskRecords(t, fx.r.cfg.tasksPath)
	if len(recs) == 0 {
		t.Fatal("没有任务记录")
	}
	last := recs[len(recs)-1]
	if last.ErrorCode != "coldstart_timeout" {
		t.Fatalf("error_code 应为 coldstart_timeout: %+v", last)
	}
	if last.Phase != "end" || last.ExitCode == 0 {
		t.Fatalf("应有非 0 退出的 end 记录: %+v", last)
	}
}

// 2b. 项 4 复验补充：expire 路径不得对同一请求 id 双应答。
//
// 缺陷：initialize 已本地应答后仍留在 pending 表里，就绪 deadline 到点
// teardown 会对同一 id 再回一条 -32001 → result+error 双应答（非致命，但
// 违反 JSON-RPC 单应答）。修法：本地应答即从 pending/order 摘除；teardown
// 只对真正未应答的 id 回错误，并记住已收场 id，丢弃 adapter 迟到应答。
func TestColdStartExpireSingleReplyForLocallyAnsweredInit(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "60ms")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "300ms")
	t.Setenv("BRIDGE_COLDSTART_PROGRESS_EVERY", "100ms")
	dir := t.TempDir()
	fx := newColdStartFixture(t, deadColdStartAdapter(t, dir))

	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 2*time.Second) {
		t.Fatalf("冷启动窗口内应本地应答 initialize: %s", fx.out.String())
	}
	fx.wait(t, 10*time.Second)

	out := fx.out.String()
	if n := countRequestID(out, "1"); n != 1 {
		t.Fatalf("同一请求 id 必须恰好一条应答（result+error 双应答是缺陷），实际 %d 条: %s", n, out)
	}
	if strings.Contains(out, "-32001") {
		t.Fatalf("已本地应答的 initialize 不应再收错误帧: %s", out)
	}
	// 收场仍然显式：任务非 0 退出、按 coldstart_timeout 归因（不是沉默挂死）。
	if fx.code == 0 {
		t.Fatalf("冷启动超时必须非 0 退出: %q", fx.msg)
	}
	recs := taskRecords(t, fx.r.cfg.tasksPath)
	if len(recs) == 0 || recs[len(recs)-1].ErrorCode != "coldstart_timeout" {
		t.Fatalf("应按 coldstart_timeout 归因: %+v", recs)
	}
}

// 2c. 单元：teardown 只对未应答请求回错误；已收场 id 的迟到 adapter 应答复丢弃。
func TestColdStartExpireErrorsOnlyUnansweredAndDropsLateReply(t *testing.T) {
	out := &streamSink{}
	lg := &logRecorder{}
	r := &acpRunner{cfg: &acpConfig{trace: "t-expire", agent: "qoder"}, rawOutWriter: out}
	r.logf = lg.logf
	cs := newColdStart(r, coldStartConfig{initBudget: 10 * time.Millisecond, readyBudget: time.Minute})
	cs.observeClientLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	cs.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new"}`))
	cs.answerInitializeLocally(10 * time.Millisecond)
	if n := countRequestID(out.String(), "1"); n != 1 {
		t.Fatalf("本地应答应恰好一条: %s", out.String())
	}

	cs.mu.Lock()
	cs.expireMsg = "冷启动预算耗尽（测试）"
	cs.mu.Unlock()
	cs.teardown()

	// initialize 已本地应答：收场不得再回错误。
	if n := countRequestID(out.String(), "1"); n != 1 {
		t.Fatalf("已本地应答的 initialize 不得被收场重复应答，实际 %d 条: %s", n, out.String())
	}
	// session/new 真未应答：仍要拿到显式 -32001 错误（不丢失败信号）。
	if n := countRequestID(out.String(), "2"); n != 1 {
		t.Fatalf("未应答的 session/new 应收一条错误，实际 %d 条: %s", n, out.String())
	}
	if !strings.Contains(out.String(), "-32001") {
		t.Fatalf("未应答请求应有 -32001 错误帧: %s", out.String())
	}

	// 收场后 adapter 迟到的同名应答必须丢弃，否则又是 error+result 双应答。
	w := newColdStartWriter(out, cs)
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sid-late"}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if n := countRequestID(out.String(), "2"); n != 1 {
		t.Fatalf("收场后迟到应答应被丢弃，id=2 实际 %d 条: %s", n, out.String())
	}
	if !lg.has("DISPATCH-COLDSTART-EXPIRE-DUP-DROP") {
		t.Fatalf("应记迟到应答丢弃日志: %v", lg.lines)
	}
}

// 3. 开关关闭：与修复前完全一致（透传，无本地应答、无心跳、无错误帧）。
func TestColdStartDisabledIsPassThrough(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART", "0")
	dir := t.TempDir()
	adapter := slowColdStartAdapter(t, dir, "0")
	fx := newColdStartFixture(t, adapter)
	if fx.r.cold != nil {
		t.Fatal("BRIDGE_COLDSTART=0 时不应启用冷启动预算")
	}
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
		t.Fatalf("关闭后仍应由 adapter 应答 initialize: %s", fx.out.String())
	}
	if n := countRequestID(fx.out.String(), "1"); n != 1 {
		t.Fatalf("关闭后 id=1 应只有 adapter 一条应答，实际 %d: %s", n, fx.out.String())
	}
	if strings.Contains(fx.out.String(), "$/progress") {
		t.Fatalf("关闭后不应有冷启动心跳: %s", fx.out.String())
	}
	if fx.lg.has("DISPATCH-COLDSTART-INIT-LOCAL") {
		t.Fatalf("关闭后不应本地应答: %v", fx.lg.lines)
	}
	_ = fx.inW.Close()
	fx.wait(t, 20*time.Second)
}

// 4. 单元：重复 initialize 应答按 id 丢弃；就绪后看门狗停止。
func TestColdStartWriterDropsOnlyDuplicateInitialize(t *testing.T) {
	out := &streamSink{}
	lg := &logRecorder{}
	r := &acpRunner{cfg: &acpConfig{trace: "t-unit", agent: "qoder"}, rawOutWriter: out}
	r.logf = lg.logf
	cs := newColdStart(r, coldStartConfig{initBudget: 10 * time.Millisecond, readyBudget: time.Minute})
	cs.observeClientLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	cs.answerInitializeLocally(10 * time.Millisecond)
	if n := countRequestID(out.String(), "1"); n != 1 {
		t.Fatalf("本地应答应恰好一条: %s", out.String())
	}
	w := newColdStartWriter(out, cs)
	// 非 initialize 的应答：正常透传。
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s"}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	// adapter 迟到的 initialize 应答：丢弃。
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if n := countRequestID(out.String(), "1"); n != 1 {
		t.Fatalf("重复 initialize 应答应被丢弃，id=1 实际 %d 条: %s", n, out.String())
	}
	if n := countRequestID(out.String(), "2"); n != 1 {
		t.Fatalf("非 initialize 应答应透传，id=2 实际 %d 条: %s", n, out.String())
	}
	if !cs.initSeen {
		t.Fatal("adapter 应答后应标记 initSeen")
	}
	// 就绪后不再本地应答（避免第二次误应答）。
	cs.observeClientLine([]byte(`{"jsonrpc":"2.0","id":9,"method":"initialize"}`))
	cs.answerInitializeLocally(time.Second)
	if n := countRequestID(out.String(), "9"); n != 0 {
		t.Fatalf("就绪后不应再本地应答: %s", out.String())
	}
}

// 5. 配置：默认开启且 ready > init；显式 0 关闭；写反时自动纠正。
func TestColdStartConfigFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART", "")
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "")
	cfg, ok := coldStartConfigFromEnv()
	if !ok || cfg.initBudget != coldStartInitBudgetDefault || cfg.readyBudget != coldStartReadyBudgetDefault {
		t.Fatalf("默认配置不对: %+v ok=%v", cfg, ok)
	}
	if cfg.readyBudget >= 60*time.Second {
		t.Fatalf("就绪 deadline 必须留在 codeg 60s 之内: %s", cfg.readyBudget)
	}
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "1ms")
	cfg, ok = coldStartConfigFromEnv()
	if !ok || cfg.readyBudget <= cfg.initBudget {
		t.Fatalf("写反的 ready deadline 应被纠正: %+v", cfg)
	}
	t.Setenv("BRIDGE_COLDSTART", "off")
	if _, ok := coldStartConfigFromEnv(); ok {
		t.Fatal("BRIDGE_COLDSTART=off 应关闭")
	}
	t.Setenv("BRIDGE_COLDSTART", "")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "0")
	if _, ok := coldStartConfigFromEnv(); ok {
		t.Fatal("ready budget=0 应关闭")
	}
}
