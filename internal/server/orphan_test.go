//go:build !windows

package server

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/metrics"
)

// 孤儿扫描测试（V7）。策略：
//   - 墓碑/扫描的判定逻辑用 startProc 起的真实进程树验证（与 procactive_test
//     同款做法：sh -c '... & wait' 防止 dash exec 优化吃掉根进程）。
//   - destroy()/run() 埋点用真实 WS 会话验证（dialResumable，见 freeze_test）。
//   - 冻结排除用 freeze_test 的 waitFrozen 流程。
// 所有测试进程都以 sleep 为叶节点，测试结束即 SIGKILL 回收，不留残留。

func orphanTestConfig(dryRun bool, maxKills int) Config {
	return Config{
		AllowSession: true,
		MaxSessions:  2,
		// 可恢复会话：dialResumable 收到的是 Welcome 首帧（与 freeze_test 同款；
		// grace=0 时首帧是 Meta，readWelcome 会报错）。
		SessionDetachGrace: 150 * time.Millisecond,
		SessionSuspendTTL:  10 * time.Second,
		OrphanScanInterval: 60 * time.Second,
		OrphanScanDryRun:   dryRun,
		OrphanScanMaxKills: maxKills,
	}
}

// startOrphanTree 起一棵测试进程树：sh（根）+ 一个同组 sleep + 一个 setsid
// 逃逸 sleep（自己成组，模拟 codeg-mcp）。返回 leader pid 与全部树内 pid，
// 以及一个 defer 用的清理函数（SIGKILL 整棵树并 reap）。
func startOrphanTree(t *testing.T, script string) (leader int, pids []int, cleanup func()) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start tree: %v", err)
	}
	leader = cmd.Process.Pid
	// 等树长全：快照里至少要有根 + 两个 sleep。
	deadline := time.Now().Add(5 * time.Second)
	var snap *tombstoneData
	for {
		snap = snapshotSessionTree(leader)
		if snap != nil && len(snap.pids) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(-leader, syscall.SIGKILL)
			_ = cmd.Wait()
			t.Fatalf("树没长全 (leader=%d): %+v", leader, snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for pid := range snap.pids {
		pids = append(pids, pid)
	}
	cleanup = func() {
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = syscall.Kill(-leader, syscall.SIGKILL)
		_ = cmd.Wait()
	}
	return leader, pids, cleanup
}

// procAlive 判定 pid 是否仍是活进程（存在且非僵尸）。
func procAlive(pid int) bool {
	pe, ok := readProcEntry(pid)
	return ok && !isZombie(pe.state)
}

// waitPidsDead 等全部 pid 消失（或变僵尸），超时则失败。
func waitPidsDead(t *testing.T, pids []int, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		allDead := true
		for _, pid := range pids {
			if procAlive(pid) {
				allDead = false
				break
			}
		}
		if allDead {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 超时未死: %v", what, pids)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ageTombstone 把墓碑的 destroyedAt 往前拨 d，让扫描的 60s 宽限通过。
func ageTombstone(srv *Server, id string, d time.Duration) {
	srv.smgr.mu.Lock()
	defer srv.smgr.mu.Unlock()
	if tb := srv.smgr.tombs[id]; tb != nil {
		tb.destroyedAt = time.Now().Add(-d)
	}
}

// tombstoneOf 取一条墓碑（不存在返回 nil）。
func tombstoneOf(srv *Server, id string) *tombstone {
	srv.smgr.mu.Lock()
	defer srv.smgr.mu.Unlock()
	return srv.smgr.tombs[id]
}

// 快照必须收全整棵树，包括自己成组的后代（两个 pgid）。
func TestSnapshotSessionTreeIncludesSelfGroupedDescendant(t *testing.T) {
	leader, pids, cleanup := startOrphanTree(t, "setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	if snap == nil {
		t.Fatalf("快照为空 (leader=%d)", leader)
	}
	if len(snap.pids) < 3 {
		t.Fatalf("快照应至少含根 + 2 个 sleep，实际 %v", snap.pids)
	}
	if len(snap.pgids) != 2 {
		t.Fatalf("快照应含 2 个 pgid（根组 + setsid 逃逸组），实际 %v", snap.pgids)
	}
	for _, pid := range pids {
		if _, ok := snap.pids[pid]; !ok {
			t.Fatalf("快照缺 pid %d（全部 %v）", pid, snap.pids)
		}
	}
}

// 墓碑幂等（同一 sessionID 只记一次）+ 上限 64 条（超了丢最旧的）。
func TestRecordTombstoneIdempotentAndBounded(t *testing.T) {
	srv := New(orphanTestConfig(true, 10))
	snap := &tombstoneData{pids: map[int]uint64{424242: 7}, pgids: map[int]bool{424242: true}}
	srv.smgr.recordTombstone("dup", 424242, snap)
	snap2 := &tombstoneData{pids: map[int]uint64{434343: 8}, pgids: map[int]bool{434343: true}}
	srv.smgr.recordTombstone("dup", 434343, snap2)
	if tb := tombstoneOf(srv, "dup"); tb == nil || tb.leaderPid != 424242 {
		t.Fatalf("重复记录应保留第一次的墓碑，实际 %+v", tb)
	}
	if n := len(srv.smgr.tombstones()); n != 1 {
		t.Fatalf("重复记录不应新增墓碑，实际 %d 条", n)
	}
	for i := 0; i < 70; i++ {
		pid := 500000 + i
		srv.smgr.recordTombstone(string(rune('a'+i%26))+string(rune('0'+i/26)), pid,
			&tombstoneData{pids: map[int]uint64{pid: 1}, pgids: map[int]bool{pid: true}})
	}
	if n := len(srv.smgr.tombstones()); n != orphanMaxTombstones {
		t.Fatalf("墓碑应封顶 %d 条，实际 %d 条", orphanMaxTombstones, n)
	}
}

// V1：destroy 后残留——同组 sleep + setsid 逃逸 sleep 都在 ≤1 个扫描周期内消失，
// 墓碑随后被摘除。
func TestOrphanScanKillsDestroyedLeftovers(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	leader, pids, cleanup := startOrphanTree(t, "setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	srv.smgr.recordTombstone("t1", leader, snap)
	ageTombstone(srv, "t1", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.scanOrphans()
	waitPidsDead(t, pids, "残留进程")
	if got := metrics.Default.Snapshot().OrphansKilled - before.OrphansKilled; got < int64(len(pids)) {
		t.Fatalf("OrphansKilled 应至少 +%d，实际 +%d", len(pids), got)
	}
	// 下个 tick 死干净的墓碑被摘除。
	srv.scanOrphans()
	if tb := tombstoneOf(srv, "t1"); tb != nil {
		t.Fatalf("残留死干净后墓碑应被摘除")
	}
}

// PID 复用：墓碑里的 pid 活着、但 starttime 对不上（已被别的进程复用），
// 扫描必须跳过，不能杀。
func TestOrphanScanSkipsPIDReuse(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	cmd := exec.Command("sleep", "120")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	pid := cmd.Process.Pid
	defer func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()
	pe, ok := readProcEntry(pid)
	if !ok {
		t.Fatalf("读不到 sleep 的 /proc (pid=%d)", pid)
	}
	// 故意写错 starttime：模拟 pid 被复用。
	srv.smgr.recordTombstone("reuse", pid, &tombstoneData{
		pids:  map[int]uint64{pid: pe.starttime + 1},
		pgids: map[int]bool{pid: true},
	})
	ageTombstone(srv, "reuse", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.scanOrphans()
	time.Sleep(500 * time.Millisecond)
	if !procAlive(pid) {
		t.Fatalf("starttime 对不上的 pid 应被跳过、不应被杀 (pid=%d)", pid)
	}
	if got := metrics.Default.Snapshot().OrphansKilled - before.OrphansKilled; got != 0 {
		t.Fatalf("PID 复用时 OrphansKilled 应 +0，实际 +%d", got)
	}
}

// dry-run：只记日志不杀，进程全部存活，OrphansKilled 不动。
func TestOrphanScanDryRunKillsNothing(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(true, 10))
	leader, pids, cleanup := startOrphanTree(t, "setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	srv.smgr.recordTombstone("dry", leader, snapshotSessionTree(leader))
	ageTombstone(srv, "dry", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.scanOrphans()
	time.Sleep(500 * time.Millisecond)
	for _, pid := range pids {
		if !procAlive(pid) {
			t.Fatalf("dry-run 下 pid=%d 不应被杀", pid)
		}
	}
	if got := metrics.Default.Snapshot().OrphansKilled - before.OrphansKilled; got != 0 {
		t.Fatalf("dry-run 下 OrphansKilled 应 +0，实际 +%d", got)
	}
	if got := metrics.Default.Snapshot().OrphansSkipped - before.OrphansSkipped; got < int64(len(pids)) {
		t.Fatalf("dry-run 下 OrphansSkipped 应至少 +%d，实际 +%d", len(pids), got)
	}
}

// V4：组内任一成员 cmdline 含 8787 即跳过整个 PGID；
// 8787 豁免是永久的，墓碑随后被摘除（不再每 60s 重复记 skip）。
func TestOrphanScanSkipsShared8787(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	// sh 自身的 cmdline 含 8787（模拟共享 wrangler 实例），两个子 sleep 不含；
	// 三者同组，整组都应被跳过。
	leader, pids, cleanup := startOrphanTree(t, "sleep 120 & sleep 120 # 8787; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	if len(snap.pids) < 2 {
		t.Fatalf("测试树没长全：%v", snap.pids)
	}
	srv.smgr.recordTombstone("shared8787", leader, snap)
	ageTombstone(srv, "shared8787", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.scanOrphans()
	time.Sleep(500 * time.Millisecond)
	for _, pid := range pids {
		if !procAlive(pid) {
			t.Fatalf("含 8787 的组 pid=%d 不应被杀", pid)
		}
	}
	if got := metrics.Default.Snapshot().OrphansKilled - before.OrphansKilled; got != 0 {
		t.Fatalf("8787 组 OrphansKilled 应 +0，实际 +%d", got)
	}
	if tb := tombstoneOf(srv, "shared8787"); tb != nil {
		t.Fatalf("全组 8787 豁免后墓碑应被摘除（永久豁免）")
	}
}

// 每 tick 上限截断：MaxKills=1 时一 tick 只杀 1 个 PGID，其余存活。
func TestOrphanScanMaxKillsTruncates(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(false, 1))
	leader, pids, cleanup := startOrphanTree(t, "setsid sleep 120 & setsid sleep 120 & setsid sleep 120; wait")
	defer cleanup()
	snap := snapshotSessionTree(leader)
	if len(snap.pgids) != 4 {
		t.Fatalf("测试树应含 4 个 pgid（根组 + 3 个逃逸组），实际 %v", snap.pgids)
	}
	srv.smgr.recordTombstone("cap", leader, snap)
	ageTombstone(srv, "cap", 61*time.Second)
	srv.scanOrphans()
	// 等恰好 1 个进程死（其余 3 个必须存活）；超过 1 个就是上限没生效。
	deadline := time.Now().Add(10 * time.Second)
	for {
		dead := 0
		for _, pid := range pids {
			if !procAlive(pid) {
				dead++
			}
		}
		if dead == 1 {
			break
		}
		if dead > 1 {
			t.Fatalf("MaxKills=1 时一 tick 只应杀 1 个进程，实际死了 %d 个", dead)
		}
		if time.Now().After(deadline) {
			t.Fatalf("一 tick 内应杀掉 1 个进程，实际死了 0 个")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// 再跑一 tick：又杀 1 个，证明截断是“每 tick 上限”而不是“只杀一次”。
	srv.scanOrphans()
	deadline = time.Now().Add(10 * time.Second)
	for {
		dead := 0
		for _, pid := range pids {
			if !procAlive(pid) {
				dead++
			}
		}
		if dead == 2 {
			break
		}
		if dead > 2 {
			t.Fatalf("第二 tick 应累计死 2 个，实际 %d 个", dead)
		}
		if time.Now().After(deadline) {
			t.Fatalf("第二 tick 应再杀 1 个，实际仍只死了 %d 个", dead)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 过期墓碑（TTL 24h）被丢弃，不引入误杀。
func TestOrphanScanDropsExpiredTombstone(t *testing.T) {
	_, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	srv.smgr.recordTombstone("old", 999999, &tombstoneData{
		pids:  map[int]uint64{999999: 1},
		pgids: map[int]bool{999999: true},
	})
	ageTombstone(srv, "old", 25*time.Hour)
	srv.scanOrphans()
	if tb := tombstoneOf(srv, "old"); tb != nil {
		t.Fatalf("超 TTL 的墓碑应被丢弃")
	}
}

// destroy() 埋点：真实会话 destroy 后墓碑里有 leader + 全部子进程。
func TestDestroyRecordsTombstone(t *testing.T) {
	ts, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	sess := waitSession(t, srv, w.SessionID)
	// 等 sh 的 sleep 子进程长出来（printf A; sleep 1.2; printf B; sleep 30）。
	deadline := time.Now().Add(5 * time.Second)
	var snap *tombstoneData
	for {
		snap = snapshotSessionTree(sess.p.pid)
		if snap != nil && len(snap.pids) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话子进程没长出来 (pid=%d)", sess.p.pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	sess.destroy("test")
	tb := tombstoneOf(srv, w.SessionID)
	if tb == nil {
		t.Fatalf("destroy 后应记录墓碑 (id=%s)", w.SessionID)
	}
	if tb.leaderPid != sess.p.pid {
		t.Fatalf("墓碑 leader 应为 %d，实际 %d", sess.p.pid, tb.leaderPid)
	}
	if len(tb.pids) < 2 {
		t.Fatalf("墓碑应含 leader + 子进程，实际 %v", tb.pids)
	}
	// run() 的埋点是幂等的：同一 sessionID 不会再记一条。
	sess.destroy("test again")
	if n := len(srv.smgr.tombstones()); n != 1 {
		t.Fatalf("重复 destroy 不应新增墓碑，实际 %d 条", n)
	}
	_ = conn.Close()
}

// run() 埋点：根进程被 SIGKILL 后，run() 的快照仍能按 pgid 兜底收同组幸存者。
func TestRunRecordsTombstoneOnExit(t *testing.T) {
	ts, srv := newResumableTestServer(t, orphanTestConfig(false, 10))
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	sess := waitSession(t, srv, w.SessionID)
	// 等会话进入 sleep 30 阶段再杀 leader：sleep 1.2 只有 1.2s 寿命，
	// run() 等 exit 投递要 ~1s，快照时它可能已经跑完、同组无活进程，
	// 墓碑就是空的（这是测试竞态，不是实现问题）。
	time.Sleep(2 * time.Second)
	deadline := time.Now().Add(5 * time.Second)
	var childPid int
	for {
		if snap := snapshotSessionTree(sess.p.pid); snap != nil && len(snap.pids) >= 2 {
			for pid := range snap.pids {
				if pid != sess.p.pid {
					childPid = pid
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话子进程没长出来 (pid=%d)", sess.p.pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(sess.p.pid, syscall.SIGKILL)
	// 等 run() 摘除会话（destroyed + remove 都已走完）。
	deadline = time.Now().Add(5 * time.Second)
	for srv.smgr.get(w.SessionID) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("根进程死后会话应被摘除")
		}
		time.Sleep(20 * time.Millisecond)
	}
	tb := tombstoneOf(srv, w.SessionID)
	if tb == nil {
		t.Fatalf("run() 退出后应记录墓碑 (id=%s)", w.SessionID)
	}
	if _, ok := tb.pids[childPid]; !ok {
		t.Fatalf("墓碑应含同组幸存子进程 %d，实际 %v", childPid, tb.pids)
	}
	// 幸存者已被 run() 的 terminateGroup 收掉（TERM）；墓碑只是记录，
	// 下个 tick 复查时死干净即摘除。
	ageTombstone(srv, w.SessionID, 61*time.Second)
	srv.scanOrphans()
	if tb := tombstoneOf(srv, w.SessionID); tb != nil {
		t.Fatalf("残留死干净后墓碑应被摘除")
	}
	_ = conn.Close()
}

// V3：冻结会话不产生墓碑；即使有一条“过期重叠”的墓碑指着冻结中的进程，
// 扫描也必须跳过（冻结组进程一个不少，仍是 stopped 态）。
func TestOrphanScanSkipsFrozenSession(t *testing.T) {
	ts, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        2,
		SessionDetachGrace: 150 * time.Millisecond,
		SessionSuspendTTL:  10 * time.Second,
		OrphanScanInterval: 60 * time.Second,
		OrphanScanDryRun:   false,
		OrphanScanMaxKills: 10,
	})
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	_ = conn.Close()
	sess := waitSession(t, srv, w.SessionID)
	if !waitFrozen(t, sess) {
		t.Fatal("会话应先被冻结")
	}
	defer sess.destroy("test cleanup")
	if got := stateOf(t, sess.p.pid); got != 'T' {
		t.Fatalf("冻结后进程应为 stopped(T)，实际 %q", got)
	}
	// 冻结本身不产生墓碑。
	for _, tb := range srv.smgr.tombstones() {
		if tb.id == w.SessionID {
			t.Fatalf("冻结会话不应产生墓碑")
		}
	}
	// 人为造一条重叠的旧墓碑（模拟 stale 记录指着冻结中的树），扫描必须跳过。
	snap := snapshotSessionTree(sess.p.pid)
	if snap == nil || len(snap.pids) == 0 {
		t.Fatalf("冻结中的树应能拍快照 (pid=%d)", sess.p.pid)
	}
	srv.smgr.recordTombstone("stale-overlap", sess.p.pid, snap)
	ageTombstone(srv, "stale-overlap", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.scanOrphans()
	time.Sleep(500 * time.Millisecond)
	if got := stateOf(t, sess.p.pid); got != 'T' {
		t.Fatalf("扫描后冻结进程仍应是 stopped(T)，实际 %q", got)
	}
	if !procAlive(sess.p.pid) {
		t.Fatalf("扫描不应杀冻结中的进程 (pid=%d)", sess.p.pid)
	}
	if got := metrics.Default.Snapshot().OrphansKilled - before.OrphansKilled; got != 0 {
		t.Fatalf("冻结重叠时 OrphansKilled 应 +0，实际 +%d", got)
	}
}

// 定期扫描 ticker：StartOrphanSweeper 每 interval 跑一次；
// dry-run 下只记日志不杀；Close() 能停掉它。
func TestStartOrphanSweeperTicks(t *testing.T) {
	_, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        1,
		OrphanScanInterval: 50 * time.Millisecond,
		OrphanScanDryRun:   true,
		OrphanScanMaxKills: 10,
	})
	leader, pids, cleanup := startOrphanTree(t, "setsid sleep 120 & sleep 120; wait")
	defer cleanup()
	srv.smgr.recordTombstone("tick", leader, snapshotSessionTree(leader))
	ageTombstone(srv, "tick", 61*time.Second)
	before := metrics.Default.Snapshot()
	srv.StartOrphanSweeper()
	srv.StartOrphanSweeper() // 重复调用只启动一次，不 panic。
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := metrics.Default.Snapshot().OrphansScanned - before.OrphansScanned; got > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ticker 应在 5s 内至少跑一次扫描")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, pid := range pids {
		if !procAlive(pid) {
			t.Fatalf("dry-run ticker 不应杀进程 (pid=%d)", pid)
		}
	}
	srv.Close()
}

// New() 的孤儿扫描默认值：零配置 = 60s + dry-run + 10。
func TestOrphanScanDefaults(t *testing.T) {
	srv := New(Config{})
	if srv.cfg.OrphanScanInterval != defaultOrphanScanInterval {
		t.Fatalf("默认间隔应为 %v，实际 %v", defaultOrphanScanInterval, srv.cfg.OrphanScanInterval)
	}
	if !srv.cfg.OrphanScanDryRun {
		t.Fatal("默认应为 dry-run（首发只记日志不杀）")
	}
	if srv.cfg.OrphanScanMaxKills != 0 {
		t.Fatalf("默认 MaxKills 应为 0(不限)，实际 %d", srv.cfg.OrphanScanMaxKills)
	}
}
