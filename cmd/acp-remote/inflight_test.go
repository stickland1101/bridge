package main

// ROOTFIX-L3FIX2：acp-remote 侧的在途预留接线测试。
//
// 现场证据（2026-12-02 05:3x）：colab-f 真实 sessions=10 / max_sessions=58，
// colab-inflight.json 却压着 49–56 条未过期预留（一次派发在 7 行 colab 上
// 各记一笔，绑定失败/重试换端又从不释放，只靠 60s TTL），槽位门限把预留折
// 进 Sessions 后 adj.Sessions ≥ max_sessions，池准入整池全拒，codeg 批量
// cancelled。手工清空预留文件后派发立即恢复，约 8 分钟又涨回 49。
//
// 这一组用例锁死：预留句柄幂等、绑定成功/失败都会交还、重选不重复记账。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// inflightTestManager 造一个带租约状态的 Manager：LeasePath 决定
// colab-inflight.json 落在临时目录，不碰宿主真实状态。
func inflightTestManager(t *testing.T) *sched.Manager {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(dir, "executor-dead.json"))
	leasePath := filepath.Join(dir, "colab-lease.json")
	if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFrom(leasePath,
		filepath.Join(dir, "colab-control.json"),
		filepath.Join(dir, "colab-health.json"))
	return mgr
}

func inflightTotal(mgr *sched.Manager) int {
	total := 0
	for _, n := range mgr.Colab.InflightCounts(time.Now()) {
		total += n
	}
	return total
}

// hold/release 都幂等：重选循环不会重复记账，交还也不会误扣别人的预留。
func TestInflightHoldIdempotent(t *testing.T) {
	mgr := inflightTestManager(t)
	now := time.Now()
	// preflight 记的那一笔（本次派发的预留）。
	if err := mgr.Colab.ReserveInflight("colab-f", sched.InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}

	h := newInflightHold(mgr)
	h.holdTarget(preflight.Target{Inflight: "colab-f"})
	h.holdTarget(preflight.Target{Inflight: "colab-f"})
	h.hold("colab-f") // 重复接手不能变成两笔
	if got := inflightTotal(mgr); got != 1 {
		t.Fatalf("hold 幂等：文件里应仍只有 1 笔，实际 %d", got)
	}
	if names := h.names(); len(names) != 1 || names[0] != "colab-f" {
		t.Fatalf("持有的预留应是 [colab-f]，实际 %v", names)
	}

	h.release("colab-f")
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("交还后应为 0，实际 %d", got)
	}
	// 再次交还（未持有）不能误扣别人的预留。
	if err := mgr.Colab.ReserveInflight("colab-f", sched.InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	h.release("colab-f")
	h.releaseAll()
	if got := inflightTotal(mgr); got != 1 {
		t.Fatalf("未持有时的交还应是 no-op，实际 %d", got)
	}
	mgr.Colab.ReleaseInflight("colab-f")
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("收尾清理失败: %d", got)
	}

	// 空句柄（非池路径）不记账。
	h.holdTarget(preflight.Target{})
	h.hold("")
	if names := h.names(); len(names) != 0 {
		t.Fatalf("空句柄不应持有预留: %v", names)
	}

	// nil 安全：测试里直接构造 &acpRunner{} 也不会 panic。
	var nilHold *inflightHold
	nilHold.hold("colab-f")
	nilHold.release("colab-f")
	nilHold.releaseAll()
	if got := nilHold.names(); got != nil {
		t.Fatalf("nil hold 的 names 应为 nil，实际 %v", got)
	}
}

// 绑定失败（传输起不来）也必须交还：失败尝试不能留在文件里靠 TTL 兜底。
func TestRunTargetsReleasesInflightOnBindFailure(t *testing.T) {
	mgr := inflightTestManager(t)
	root := t.TempDir()
	// 先把「本次 Choose 记下的那笔预留」写进文件。
	if err := mgr.Colab.ReserveInflight("colab-f", sched.InflightTTL, time.Now()); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	dead := newFakeLease(t, "colab-f", root)
	dead.kill() // 端口关掉：绑定必然失败

	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)
	cfg := &acpConfig{
		trace: "t-inflight-fail", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "pi",
		remoteCwd: filepath.Join(root, "remote"), localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, mgr, nil, time.Time{}, nil)
	target := dead.target
	target.Inflight = "colab-f"
	inR, inW := io.Pipe()
	defer inW.Close()
	r.setupIO(inR, &streamSink{})

	code, fatal := r.runTargets([]preflight.Target{target}, "")
	if code == 0 || fatal == "" {
		t.Fatalf("拨号失败应致命退出，得到 code=%d fatal=%q", code, fatal)
	}
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("绑定失败后必须交还预留，实际还剩 %d 笔", got)
	}
	if names := r.inflight.names(); len(names) != 0 {
		t.Fatalf("进程内也应收敛为空: %v", names)
	}
}

// 绑定成功（首个 Welcome）立刻交还：会话已由执行端 sessions 计数，预留的
// 使命结束，不能在 60s 窗口里双重占槽。
func TestRunTargetsReleasesInflightOnBindSuccess(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0") // 收尾走老语义，runTargets 能返回
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)

	mgr := inflightTestManager(t)
	if err := mgr.Colab.ReserveInflight("lease-a", sched.InflightTTL, time.Now()); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	root := t.TempDir()
	lease := newFakeLease(t, "lease-a", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)
	cfg := &acpConfig{
		trace: "t-inflight-ok", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, mgr, nil, time.Time{}, nil)
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}

	target := lease.target
	target.Inflight = "lease-a"
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.runTargets([]preflight.Target{target}, "")
	}()
	write := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("写 stdin 失败: %v", err)
		}
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	write(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + remote + `","mcpServers":[]}}`)
	if !out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new 没有应答: %s", out.String())
	}
	// 会话已建立：预留必须已经交还（不等 TTL、不等会话结束）。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if inflightTotal(mgr) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("绑定成功后应立即交还预留，实际还剩 %d 笔", got)
	}
	if !strings.Contains(out.String(), "sessionId") {
		t.Fatalf("会话输出异常: %s", out.String())
	}

	// 收尾：租约死掉且迁移关闭 → runTargets 返回。
	lease.kill()
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatalf("runTargets 没有结束")
	}
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("进程退出后不应遗留预留: %d", got)
	}
}

// 重选/换端不重复记账：多个目标共享同一笔预留时，换端过程中计数始终 ≤1，
// 结束时归零。
func TestRunTargetsReselectDoesNotDoubleCount(t *testing.T) {
	mgr := inflightTestManager(t)
	root := t.TempDir()
	if err := mgr.Colab.ReserveInflight("colab-f", sched.InflightTTL, time.Now()); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	dead1 := newFakeLease(t, "colab-f", root)
	dead2 := newFakeLease(t, "colab-f", root)
	dead1.kill()
	dead2.kill()
	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)
	cfg := &acpConfig{
		trace: "t-inflight-reselect", tasksPath: filepath.Join(root, "tasks.jsonl"), agent: "pi",
		remoteCwd: filepath.Join(root, "remote"), localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, mgr, nil, time.Time{}, nil)
	inR, inW := io.Pipe()
	defer inW.Close()
	r.setupIO(inR, &streamSink{})

	// 两个目标都带着同一个预留句柄（换端后重选到同一租约的情形）。
	t1, t2 := dead1.target, dead2.target
	t1.Inflight, t2.Inflight = "colab-f", "colab-f"
	_, fatal := r.runTargets([]preflight.Target{t1, t2}, "")
	if fatal == "" {
		t.Fatalf("两个落点都拨号失败时应致命退出")
	}
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("换端后不应遗留预留，实际 %d 笔", got)
	}
}

// 迁移改选：本次 Choose 记的那笔预留如果落在「不能用」的目标上（已被试过），
// 必须当场交还；被选中的目标带走自己的预留。
func TestMigrationTargetReleasesUnusedInflight(t *testing.T) {
	mgr := inflightTestManager(t)
	now := time.Now()
	r := &acpRunner{ctx: context.Background(), mgr: mgr, inflight: newInflightHold(mgr),
		f: &acpFlags{}, cfg: &acpConfig{trace: "t-inflight-migrate"}}
	r.logf = func(string, ...any) {}

	// 情形一：唯一候选已被试过（预留挂在它身上）→ 放弃并交还。
	if err := mgr.Colab.ReserveInflight("lease-a", sched.InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{{
			Backend: client.Backend{Name: "lease-a"}, Lease: schedLease("lease-a"), Inflight: "lease-a",
		}}
	}
	if _, ok := r.migrationTarget(time.Now().Add(120*time.Millisecond), &migrationTried{source: leaseGeneration{identity: "lease:lease-a"}}, 30*time.Millisecond); ok {
		t.Fatal("候选都被试过时应放弃")
	}
	if got := inflightTotal(mgr); got != 0 {
		t.Fatalf("弃用的目标必须交还预留，实际还剩 %d 笔", got)
	}

	// 情形二：预留挂在被试过的 a 上，实际选 b → a 的预留交还，b 不重复记账。
	if err := mgr.Colab.ReserveInflight("lease-a", sched.InflightTTL, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{
			{Backend: client.Backend{Name: "lease-a"}, Lease: schedLease("lease-a"), Inflight: "lease-a"},
			{Backend: client.Backend{Name: "lease-b"}, Lease: schedLease("lease-b")},
		}
	}
	got, ok := r.migrationTarget(time.Now().Add(5*time.Second), &migrationTried{source: leaseGeneration{identity: "lease:lease-a"}}, 10*time.Millisecond)
	if !ok || got.Backend.Name != "lease-b" {
		t.Fatalf("应改选 b: %+v ok=%v", got, ok)
	}
	if n := inflightTotal(mgr); n != 0 {
		t.Fatalf("弃用的 a 的预留应已交还，实际还剩 %d 笔", n)
	}
	if got.Inflight != "" {
		t.Fatalf("未记预留的目标不应带句柄: %q", got.Inflight)
	}
}
