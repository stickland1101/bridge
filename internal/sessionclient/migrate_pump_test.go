package sessionclient

// ROOTFIX-L3：跨租约迁移在 pump 层需要的三个能力。
//   1. Takeover：迁移后的首条连接上同步重建 ACP 会话（不重放旧 stdin）；
//   2. StdinBase / Input.Rebase：新执行端 stdin 偏移从 0 开始，要能对齐；
//   3. Result.Migratable：区分“租约级传输死亡”与正常退出/协议错误。

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/server"
)

// 迁移接管：握手后执行一次 Takeover，接管期间的帧不转发；
// 接管结束后继续双向转发（codeg 仍是同一条 ACP 会话）。
func TestPumpTakeoverThenForward(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 20)
	out := &syncBuf{}
	lg := &logSink{}
	// sh -c cat：把 stdin 原样回显到 stdout，模拟一个接受 initialize /
	// session/load 并能继续应答的 adapter。
	cfg := h.config(true, []string{"/bin/sh", "-c", "cat"}, in, out, lg)

	var got string
	cfg.Takeover = func(tio TakeoverIO) error {
		if err := tio.WriteLine([]byte(`{"id":1,"method":"initialize"}`)); err != nil {
			return err
		}
		line, err := tio.ReadLine(5 * time.Second)
		if err != nil {
			return err
		}
		got = string(line)
		if err := tio.WriteLine([]byte(`{"id":2,"method":"session/load"}`)); err != nil {
			return err
		}
		_, err = tio.ReadLine(5 * time.Second)
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, cfg) }()

	feed(in, "hello\n")
	waitFor(t, 5*time.Second, "接管后的转发", func() bool {
		return strings.Contains(out.String(), "hello")
	})
	if strings.Contains(out.String(), "initialize") || strings.Contains(out.String(), "session/load") {
		t.Fatalf("接管期间的帧不该转发给上游：%q", out.String())
	}
	if !strings.Contains(got, "initialize") {
		t.Fatalf("接管读到的应是 initialize 的响应：%q", got)
	}
	if lg.count("SESSION-TAKEOVER-OK") != 1 {
		t.Fatalf("接管应只执行一次：%s", lg.dump())
	}
	cancel()
	res := <-done
	if res.Migratable {
		t.Fatalf("主动取消不可迁移：%+v", res)
	}
}

// 接管失败要给出专用错误码，且不重拨同一租约、不判可迁移。
func TestPumpTakeoverFailureIsNotMigratable(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: 10 * time.Second})
	in := NewInput(1 << 16)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(true, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	calls := 0
	cfg.Takeover = func(tio TakeoverIO) error {
		calls++
		return context.DeadlineExceeded
	}
	res := Run(context.Background(), cfg)
	if calls != 1 {
		t.Fatalf("接管失败应立刻结束，不该重拨：calls=%d res=%+v log=%s", calls, res, lg.dump())
	}
	if res.ErrorCode != "migration_takeover_failed" {
		t.Fatalf("错误码应为 migration_takeover_failed：%+v", res)
	}
	if res.Migratable {
		t.Fatalf("接管失败不该再判可迁移：%+v", res)
	}
}

// 正常退出（有 exit 帧）：不是迁移场景。
//
// 两个子场景都必须判“不可迁移”，它们是 L3 红测的根因：
//   - agent 自己退出（exit 3）：执行端投递 exit 帧，Code 可信；
//   - stdin EOF 导致的退出：输入结束 → 执行端收到 Ctrl{EOF} → cat 读到 EOF
//     退出 0 → 执行端投递 exit code=0 帧。这也是“进程还活着但会话正常
//     收尾”，pump 收到 exit 帧就只能当正常退出处理。
//
// 旧版 TestPumpExecutorDeathIsMigratable 用 feed(in, finite reader) 喂完
// "x\n" 就 EOF，于是 cat 常常在 srv.Close() 之前就带着 exit code=0 收尾，
// 测试变成“谁先到”的竞态：拿到的不是租约死亡，而是正常退出。
func TestPumpNormalExitNotMigratable(t *testing.T) {
	t.Run("agent 自己退出", func(t *testing.T) {
		h := newHarness(t, server.Config{})
		in := NewInput(1 << 16)
		out := &syncBuf{}
		lg := &logSink{}
		cfg := h.config(false, []string{"/bin/sh", "-c", "exit 3"}, in, out, lg)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res := Run(ctx, cfg)
		if !res.Exited || res.Code != 3 {
			t.Fatalf("应正常退出 code=3：%+v", res)
		}
		if res.Migratable {
			t.Fatalf("正常退出不可迁移：%+v", res)
		}
	})

	t.Run("stdin EOF 收尾", func(t *testing.T) {
		h := newHarness(t, server.Config{})
		in := NewInput(1 << 16)
		out := &syncBuf{}
		lg := &logSink{}
		cfg := h.config(false, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
		// Feed 遇到 reader EOF 就把输入标记为结束，pump 随即发 Ctrl{EOF}，
		// 执行端的 cat 读到 EOF 正常退出 0。
		feed(in, "x\n")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res := Run(ctx, cfg)
		if !res.Exited || res.Code != 0 {
			t.Fatalf("stdin EOF 应让进程正常退出 code=0：%+v\n%s", res, lg.dump())
		}
		if res.Migratable {
			t.Fatalf("收到 exit 帧不可迁移：%+v", res)
		}
	})
}

// 执行端整体死亡（租约被回收）：底层 TCP 被 RST、listener 也一并消失。
//
// 关键点：这里不投递 exit 帧，也不让 stdin 结束——否则进程会自己正常退出，
// 测的就不是租约死亡了（见 TestPumpNormalExitNotMigratable）。
func TestPumpExecutorDeathIsMigratable(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe() // 不关写端：远端 cat 不会因为读到 EOF 自己退出
	defer pw.Close()
	go in.Feed(pr)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(false, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	cfg.MaxAttempts = 3
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, cfg) }()
	if _, err := pw.Write([]byte("x\n")); err != nil {
		t.Fatalf("写输入：%v", err)
	}
	waitFor(t, 5*time.Second, "首字节", func() bool { return out.Len() > 0 })
	// 租约没了：连接被 RST（没有 close 帧、没有 exit 帧），随后 listener 消失，
	// 重拨只会得到拨号错误。
	h.proxy.cut()
	h.proxy.ln.Close()
	res := <-done
	if res.Exited {
		t.Fatalf("执行端死亡不是正常退出：%+v\n%s", res, lg.dump())
	}
	if !res.Migratable {
		t.Fatalf("执行端死亡应可迁移：%+v\n%s", res, lg.dump())
	}
}

// 租约死亡 + 重拨失败（acp-remote 的真实形态：Resume=true、MaxAttempts=1、
// 1006 专用预算）：预算耗尽后判可迁移，且原因里保留住 1006 死因。
func TestPumpLeaseDeathMigratableWithAbnormalBudget(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	defer pw.Close()
	go in.Feed(pr)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(true, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	cfg.MaxAttempts = 1
	cfg.AbnormalCloseRetries = 2
	cfg.AbnormalCloseDelays = []time.Duration{5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, cfg) }()
	if _, err := pw.Write([]byte("x\n")); err != nil {
		t.Fatalf("写输入：%v", err)
	}
	waitFor(t, 5*time.Second, "首字节", func() bool { return out.Len() > 0 })
	h.proxy.cut()
	h.proxy.ln.Close()
	res := <-done
	if res.Exited {
		t.Fatalf("租约死亡不是正常退出：%+v\n%s", res, lg.dump())
	}
	if !strings.Contains(res.Reason, "abnormal close") && !strings.Contains(res.Reason, "1006") {
		t.Fatalf("死因应保留 1006 异常断开：%+v\n%s", res, lg.dump())
	}
	if !res.Migratable {
		t.Fatalf("租约死亡应可迁移：%+v\n%s", res, lg.dump())
	}
	if lg.count("SESSION-ABNORMAL-CLOSE") == 0 {
		t.Fatalf("应走进 1006 专用恢复预算：\n%s", lg.dump())
	}
}

// 同上，但关掉 1006 专用预算：预算耗尽时最后一条错误是拨号失败
// （connection refused），真正的死因是前面那次 1006。判定必须还认得出来，
// 否则一次租约死亡会被当成“不可迁移”，迁移通道走不到。
func TestPumpLeaseDeathMigratableAfterRedialFailures(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	defer pw.Close()
	go in.Feed(pr)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(true, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	cfg.MaxAttempts = 2
	cfg.AbnormalCloseRetries = 0 // 只走通用重拨预算
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, cfg) }()
	if _, err := pw.Write([]byte("x\n")); err != nil {
		t.Fatalf("写输入：%v", err)
	}
	waitFor(t, 5*time.Second, "首字节", func() bool { return out.Len() > 0 })
	h.proxy.cut()
	h.proxy.ln.Close()
	res := <-done
	if res.Exited {
		t.Fatalf("租约死亡不是正常退出：%+v\n%s", res, lg.dump())
	}
	if !strings.Contains(res.Reason, "dial") {
		t.Fatalf("预算耗尽时最后一条错误应是拨号失败：%+v\n%s", res, lg.dump())
	}
	if !res.Migratable {
		t.Fatalf("先 1006 再重拨失败仍属租约级死亡，应可迁移：%+v\n%s", res, lg.dump())
	}
}

// 从未连上（首拨就失败）：不是租约死亡，不可迁移。
func TestPumpNeverConnectedNotMigratable(t *testing.T) {
	h := newHarness(t, server.Config{})
	in := NewInput(1 << 16)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(false, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	cfg.MaxAttempts = 2
	h.proxy.block(true) // 隧道拒绝一切新连接
	res := Run(context.Background(), cfg)
	if !res.NeverConnected {
		t.Fatalf("应为从未连上：%+v\n%s", res, lg.dump())
	}
	if res.Migratable {
		t.Fatalf("从未连上不构成租约级死亡：%+v\n%s", res, lg.dump())
	}
}

// feed 把一段固定输入灌进 Input（等价于上游写 stdin），等到偏移到位再返回。
func feed(in *Input, s string) {
	start := in.End()
	go in.Feed(strings.NewReader(s))
	for in.End() < start+uint64(len(s)) {
		time.Sleep(time.Millisecond)
	}
}

// Input.Rebase：丢弃旧日志、偏移从 End() 继续。
func TestInputRebaseAdvancesBase(t *testing.T) {
	in := NewInput(1 << 20)
	feed(in, "aaa\n")
	stop := make(chan struct{})
	buf, _, err := in.Read(0, 64, stop)
	if err != nil || string(buf) != "aaa\n" {
		t.Fatalf("Read: %q err=%v", buf, err)
	}
	end := in.End()
	if got := in.Rebase(); got != end {
		t.Fatalf("Rebase 返回值 = %d want %d", got, end)
	}
	if in.Base() != end || in.End() != end {
		t.Fatalf("Rebase 后应无待重放内容：base=%d end=%d want=%d", in.Base(), in.End(), end)
	}
	if _, _, err := in.Read(end-1, 64, stop); err == nil {
		t.Fatal("旧字节不应还能重放")
	}
	feed(in, "bbb\n")
	got, _, err := in.Read(end, 64, stop)
	if err != nil || string(got) != "bbb\n" {
		t.Fatalf("新字节应从 base 读出：%q err=%v", got, err)
	}
}

// 传输类死因 vs 协议错误：迁移判定只看前者。
func TestIsTransportDeathClassification(t *testing.T) {
	yes := []string{
		"resume_expired: unknown_session",
		"session bad_resume_token",
		"websocket: close 1006 (abnormal closure)",
		"ws read: connection reset by peer",
		"ws read: unexpected EOF",
		"read tcp: i/o timeout",
		"write: broken pipe",
	}
	no := []string{
		"exit status 1",
		"stdin offset outside retained range",
		"adapter rejected initialize: -32601",
		"start_failed: fork/exec: no such file",
		"queue_timeout",
		"context canceled",
	}
	for _, r := range yes {
		if !IsTransportDeath(r) {
			t.Errorf("应判传输死亡：%q", r)
		}
	}
	for _, r := range no {
		if IsTransportDeath(r) {
			t.Errorf("不该判传输死亡：%q", r)
		}
	}
}

// 传输断了但调用方主动取消：这是“我们要走了”，不是租约死亡，不可迁移——
// 即使之前已经看到过 1006（取消路径不看历史死因）。
func TestPumpCancelAfterDisconnectNotMigratable(t *testing.T) {
	h := newHarness(t, server.Config{SessionDetachGrace: time.Minute})
	in := NewInput(1 << 20)
	pr, pw := io.Pipe()
	defer pw.Close()
	go in.Feed(pr)
	out := &syncBuf{}
	lg := &logSink{}
	cfg := h.config(true, []string{"/bin/sh", "-c", "cat"}, in, out, lg)
	cfg.MaxAttempts = 50
	cfg.BaseDelay = 400 * time.Millisecond
	cfg.MaxDelay = 400 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, cfg) }()
	if _, err := pw.Write([]byte("x\n")); err != nil {
		t.Fatalf("写输入：%v", err)
	}
	waitFor(t, 5*time.Second, "首字节", func() bool { return out.Len() > 0 })
	h.proxy.cut()
	h.proxy.block(true) // 重拨一律失败，pump 停在退避里
	waitFor(t, 5*time.Second, "看到断开", func() bool { return lg.count("SESSION-DISCONNECT") > 0 })
	cancel()
	res := <-done
	if res.Exited {
		t.Fatalf("不应收到 exit 帧：%+v\n%s", res, lg.dump())
	}
	if res.Reason != "cancelled" {
		t.Fatalf("应以取消收尾：%+v\n%s", res, lg.dump())
	}
	if res.Migratable {
		t.Fatalf("调用方主动取消不可迁移：%+v\n%s", res, lg.dump())
	}
}
