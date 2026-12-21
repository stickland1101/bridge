//go:build !windows

package server

import (
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/metrics"
)

// 直接销毁测试（A 级，destroy 内同步补杀逃逸进程）。
// 策略：
//   - destroy() 集成用真实 WS 会话（dialResumableCmd，见 resumable_test），
//     会话命令带一个 setsid 逃逸 sleep，模拟 codeg-mcp。
//   - destroyEscaped 单元测试直接调函数，用 startOrphanTree 的真实进程树 + 手工快照。
// 所有测试进程都以 sleep 为叶节点，测试结束即 SIGKILL 回收，不留残留。

func destroyTestConfig(dryRun bool, maxPgids int) Config {
	cfg := orphanTestConfig(false, 10)
	cfg.DestroyDryRun = dryRun
	cfg.DestroyMaxPgids = maxPgids
	return cfg
}

// waitSessionTree 等会话的进程树长全（leader + 至少 n 个活进程），返回快照。
func waitSessionTree(t *testing.T, sess *session, n int) *tombstoneData {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if snap := snapshotSessionTree(sess.p.pid); snap != nil && len(snap.pids) >= n {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话进程树没长全 (pid=%d)", sess.p.pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// escapedPidsOf 从快照里找出逃出 leader 进程组的 pid（pgid != leader）。
func escapedPidsOf(t *testing.T, snap *tombstoneData, leader int) []int {
	t.Helper()
	table := scanProcTable()
	var out []int
	for pid := range snap.pids {
		if pid == leader {
			continue
		}
		if pe, ok := table[pid]; ok && pe.pgid != leader {
			out = append(out, pid)
		}
	}
	return out
}

// TestDestroyKillsEscapedProcess：enforce 下 destroy() 杀干净整棵树，
// 包括自己 setsid 逃出 leader 进程组的 sleep（模拟 codeg-mcp）。
func TestDestroyKillsEscapedProcess(t *testing.T) {
	ts, srv := newResumableTestServer(t, destroyTestConfig(false, 10))
	conn := dialResumableCmd(t, ts.URL, t.TempDir(), "", "", 0, "setsid sleep 120 & sleep 30; wait")
	w := readWelcome(t, conn)
	sess := waitSession(t, srv, w.SessionID)
	snap := waitSessionTree(t, sess, 3)
	pids := make([]int, 0, len(snap.pids))
	for pid := range snap.pids {
		pids = append(pids, pid)
	}
	before := metrics.Default.Snapshot()
	sess.destroy("test")
	waitPidsDead(t, pids, "会话进程树")
	if got := metrics.Default.Snapshot().DestroysKilled - before.DestroysKilled; got < 1 {
		t.Fatalf("DestroysKilled 应至少 +1（逃逸进程），实际 +%d", got)
	}
	if got := metrics.Default.Snapshot().DestroysTotal - before.DestroysTotal; got != 1 {
		t.Fatalf("DestroysTotal 应 +1，实际 +%d", got)
	}
	_ = conn.Close()
}

// TestDestroyDryRunSparesEscaped：dry-run 下 destroy() 不补杀逃逸进程，
// 逃逸 sleep 存活；leader 组照旧由 terminateGroup 杀掉（那是会话生命周期的一部分，
// 不受 DestroyDryRun 影响）。
func TestDestroyDryRunSparesEscaped(t *testing.T) {
	ts, srv := newResumableTestServer(t, destroyTestConfig(true, 10))
	conn := dialResumableCmd(t, ts.URL, t.TempDir(), "", "", 0, "setsid sleep 120 & sleep 30; wait")
	w := readWelcome(t, conn)
	sess := waitSession(t, srv, w.SessionID)
	snap := waitSessionTree(t, sess, 3)
	escaped := escapedPidsOf(t, snap, sess.p.pid)
	if len(escaped) != 1 {
		t.Fatalf("应恰有 1 个逃逸进程，实际 %v", escaped)
	}
	before := metrics.Default.Snapshot()
	sess.destroy("test")
	time.Sleep(500 * time.Millisecond)
	// 逃逸进程在 dry-run 下必须存活。
	if !procAlive(escaped[0]) {
		t.Fatalf("dry-run 下逃逸进程 pid=%d 不应被杀", escaped[0])
	}
	if got := metrics.Default.Snapshot().DestroysKilled - before.DestroysKilled; got != 0 {
		t.Fatalf("dry-run 下 DestroysKilled 应 +0，实际 +%d", got)
	}
	if got := metrics.Default.Snapshot().DestroysSkipped - before.DestroysSkipped; got < 1 {
		t.Fatalf("dry-run 下 DestroysSkipped 应至少 +1，实际 +%d", got)
	}
	// 清理：逃逸进程是 dry-run 故意留下的，测试结束手动杀掉。
	_ = syscall.Kill(escaped[0], syscall.SIGKILL)
	_ = conn.Close()
}

// TestDestroyEscapedSkipsPIDReuse：快照里的 pid 活着、但 starttime 对不上
// （已被别的进程复用），补杀必须跳过，不能杀。
func TestDestroyEscapedSkipsPIDReuse(t *testing.T) {
	_, srv := newResumableTestServer(t, destroyTestConfig(false, 10))
	leader, _, cleanup := startOrphanTree(t, "setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	escaped := escapedPidsOf(t, snap, leader)
	if len(escaped) != 1 {
		t.Fatalf("应恰有 1 个逃逸进程，实际 %v", escaped)
	}
	// 把逃逸 pid 的 starttime 写错，模拟 pid 被复用。
	snap.pids[escaped[0]]++
	before := metrics.Default.Snapshot()
	killed, _, _ := srv.destroyEscaped("reuse", leader, snap, scanProcTable())
	if killed != 0 {
		t.Fatalf("PID 复用时补杀应为 0，实际 %d", killed)
	}
	time.Sleep(500 * time.Millisecond)
	if !procAlive(escaped[0]) {
		t.Fatalf("starttime 对不上的 pid 应被跳过、不应被杀 (pid=%d)", escaped[0])
	}
	if got := metrics.Default.Snapshot().DestroysKilled - before.DestroysKilled; got != 0 {
		t.Fatalf("PID 复用时 DestroysKilled 应 +0，实际 +%d", got)
	}
}

// TestDestroyEscapedSkipsShared8787：逃逸进程的 cmdline 含 8787，补杀必须跳过。
// （GNU sleep 接受多个时长参数并求和，sleep 120 8787 的 cmdline 含 8787 且一直活着。）
func TestDestroyEscapedSkipsShared8787(t *testing.T) {
	_, srv := newResumableTestServer(t, destroyTestConfig(false, 10))
	leader, _, cleanup := startOrphanTree(t, "setsid sleep 120 8787 & sleep 120; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	escaped := escapedPidsOf(t, snap, leader)
	if len(escaped) != 1 {
		t.Fatalf("应恰有 1 个逃逸进程，实际 %v", escaped)
	}
	before := metrics.Default.Snapshot()
	killed, skipped, _ := srv.destroyEscaped("s8787", leader, snap, scanProcTable())
	if killed != 0 {
		t.Fatalf("含 8787 的逃逸进程不应被杀，实际 killed=%d", killed)
	}
	if skipped < 1 {
		t.Fatalf("含 8787 的逃逸进程应计入 skipped，实际 %d", skipped)
	}
	time.Sleep(500 * time.Millisecond)
	if !procAlive(escaped[0]) {
		t.Fatalf("含 8787 的逃逸进程 pid=%d 不应被杀", escaped[0])
	}
	if got := metrics.Default.Snapshot().DestroysKilled - before.DestroysKilled; got != 0 {
		t.Fatalf("8787 豁免时 DestroysKilled 应 +0，实际 +%d", got)
	}
}

// TestDestroyEscapedTruncates：逃逸进程数超过上限时截断，只杀到上限，
// 其余留给 60 秒扫描；truncated 必须为 true。
func TestDestroyEscapedTruncates(t *testing.T) {
	_, srv := newResumableTestServer(t, destroyTestConfig(false, 1)) // maxPgids=1 → 最多 5 个 pid
	leader, _, cleanup := startOrphanTree(t, "setsid sleep 120 & setsid sleep 120 & setsid sleep 120 & setsid sleep 120 & setsid sleep 120 & setsid sleep 120 & setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	// 等整棵树长全：leader + 1 个同组 sleep + 7 个逃逸 sleep = 9 个。
	deadline := time.Now().Add(5 * time.Second)
	var snap *tombstoneData
	for {
		snap = snapshotSessionTree(leader)
		if snap != nil && len(snap.pids) >= 9 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("树没长全 (leader=%d): %+v", leader, snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
	escaped := escapedPidsOf(t, snap, leader)
	if len(escaped) != 7 {
		t.Fatalf("应恰有 7 个逃逸进程，实际 %v", escaped)
	}
	killed, _, truncated := srv.destroyEscaped("trunc", leader, snap, scanProcTable())
	if !truncated {
		t.Fatalf("超过上限时 truncated 应为 true")
	}
	if killed != 5 {
		t.Fatalf("上限 5 时应杀 5 个，实际 %d", killed)
	}
	// 等 KILL 落地：恰好 5 个死、2 个活。
	deadline = time.Now().Add(10 * time.Second)
	for {
		dead := 0
		for _, pid := range escaped {
			if !procAlive(pid) {
				dead++
			}
		}
		if dead == 5 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("应恰好 5 个逃逸进程死亡，实际 %d 个", dead)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestDestroyDefaults：零配置时直接销毁默认 dry-run + 上限 10，
// 保证零配置的调用方也不会一上来就杀进程。
func TestDestroyDefaults(t *testing.T) {
	srv := New(Config{})
	if !srv.cfg.DestroyDryRun {
		t.Fatalf("零配置时 DestroyDryRun 应默认 true")
	}
	if srv.cfg.DestroyMaxPgids != 0 {
		t.Fatalf("零配置时 DestroyMaxPgids 应默认 0(不限)，实际 %d", srv.cfg.DestroyMaxPgids)
	}
}

// TestDestroyEscapedSkipsLiveSession：逃逸 pid 如今属于另一个未销毁会话
// （被 live 会话认领），补杀必须跳过。
func TestDestroyEscapedSkipsLiveSession(t *testing.T) {
	ts, srv := newResumableTestServer(t, destroyTestConfig(false, 10))
	// 先建一个 live 会话（它的进程树在 live 集合里）。
	conn := dialResumableCmd(t, ts.URL, t.TempDir(), "", "", 0, "setsid sleep 120 & sleep 30; wait")
	w := readWelcome(t, conn)
	live := waitSession(t, srv, w.SessionID)
	snap := waitSessionTree(t, live, 3)
	escaped := escapedPidsOf(t, snap, live.p.pid)
	if len(escaped) != 1 {
		t.Fatalf("应恰有 1 个逃逸进程，实际 %v", escaped)
	}
	// 假装这是另一个已销毁会话的墓碑：快照指向 live 会话的逃逸进程。
	// destroyEscaped 重读 live 集合后必须跳过它（它属于未销毁会话）。
	fakeSnap := &tombstoneData{
		pids:  map[int]uint64{escaped[0]: snap.pids[escaped[0]]},
		pgids: map[int]bool{},
	}
	before := metrics.Default.Snapshot()
	killed, _, _ := srv.destroyEscaped("live", 999999, fakeSnap, scanProcTable())
	if killed != 0 {
		t.Fatalf("属于 live 会话的 pid 不应被杀，实际 killed=%d", killed)
	}
	time.Sleep(500 * time.Millisecond)
	if !procAlive(escaped[0]) {
		t.Fatalf("属于 live 会话的逃逸进程 pid=%d 不应被杀", escaped[0])
	}
	if got := metrics.Default.Snapshot().DestroysKilled - before.DestroysKilled; got != 0 {
		t.Fatalf("live 会话豁免时 DestroysKilled 应 +0，实际 +%d", got)
	}
	// 清理 live 会话（destroy 会杀掉整棵树）。
	live.destroy("test cleanup")
	_ = conn.Close()
}
