// 孤儿扫描：会话销毁后带走残留进程，不再依赖容器重建。
//
// 为什么必须用墓碑（tombstone）：会话活着时 serve 无法区分“本轮回测正用的
// wrangler”和“上轮泄漏的 wrangler”，唯一可靠的“已死”信号是会话已经
// destroy/exit；而 destroy 之后 smgr 里已无该会话，且逃出 PGID 的进程
// （如 pi 的 codeg-mcp，自己 setsid 成组）被重定父到 PID 1 后连 PPID 链都
// 断了。所以必须在 destroy 尚能看见完整进程树的那一刻，把“这个会话当时拥
// 有的全部 PIDs + PGIDs”快照下来（墓碑），周期扫描只杀墓碑里的幸存者。
//
// 覆盖范围（期望管理）：destroy/exit 之后的残留 + 逃出 PGID 的进程 +
// serve 重启丢 KILL goroutine 的窗口。治不了“会话活着、回测一轮漏一棵”
// 的累积——那是脚本层修复和兜底扫荡的事。
//
// 保守判定（宁可漏杀、不误杀），全部同时满足才杀：
//  1. 归属：pgrp ∈ 墓碑 pgid，或 pid ∈ 墓碑 pids（且 starttime 匹配，防 PID 复用）。
//  2. 已死：destroyedAt 已过去 ≥60s（给 destroy 自身的 TERM→KILL 收尾留时间）。
//  3. 仍活：state 不是 Z/X。
//  4. kill 时刻再验证：重读 smgr.all()，该 pgid/pid 如今属于任何未销毁的会话
//     则跳过；重读 starttime 再比对一次。
//  5. allowlist 任一命中即跳过：live 会话 pgid、冻结会话 pgid（冻结会话仍在
//     smgr 里，天生在 live 集合中）、8787、PID 1、serve 自身。
//
// 刻意不用 argv 特征、etime、CPU/RSS 水位定罪。
//
// 8787：杀之前对目标 PGID 内全体现存成员的 cmdline 做一次检查，任一成员含
// 8787 即跳过整个 PGID，记 skip=shared_8787。8787 树若本身属于已 destroy
// 会话会被永久豁免——是用户约束下的有意取舍，日志显形（每个豁免 pgid 只记一次）。
//
// codeg-mcp 自己成组：不改启动方式，用墓碑 + PPID 快照解决。MCP server 的
// spawn 在执行端 pi 发行物内部，改它意味着 patch 第三方发行物，爆炸半径大。
//
// 不持久化墓碑到磁盘（v1 不做）：serve 重启丢墓碑的窗口由兜底扫荡覆盖。
//
// 直接销毁（A 级，session.destroy 内同步，见 destroyEscaped）：
// destroy() 拍完墓碑、terminateGroup 杀完 leader 进程组后，立即按快照逐 pid
// 补杀逃出 leader 进程组的进程（如自己 setsid 的 codeg-mcp），不等 60 秒扫描。
// 判定与扫描一致（快照归属 + starttime 防复用 + live/8787 allowlist），
// 上限是 DestroyMaxPgids（默认 10 组，PID 上限 5 倍），dry-run 由 DestroyDryRun
// 控制（默认 true）。60 秒扫描降级为验证器：复查墓碑幸存者，死干净即摘除，
// 仍活着按原判定补杀——同步销毁是主力，扫描只负责漏网之鱼。
// destroy() 本就有的 terminateGroup（leader 组 TERM→KILL）不受 DestroyDryRun
// 影响，那是会话生命周期的一部分，不是新功能。
//
// B 级（隔离目录直接删）未实现——缺口说明：
// bridge 仓库里根本没有 ie-verify / wrangler.verify / d1- 这些串
// （全仓库 grep 零命中），隔离目录是 newapi 验证脚本在会话内部创建的，
// bridge 从未登记过它们，session 结构体里也没有任何路径字段。
// 因此 destroy() 里无法证明“这个目录属于这个会话”，B 级不进 destroy()，
// 只做 A 级。bridge 自身的 .bridge-put-* 临时文件也不行：extractInto 用
// defer RemoveAll 自清理，且创建时不记会话 id，同样无法归属。
// B 级落地的前置条件（归属命名契约）：验证脚本创建的全部临时路径必须嵌入
// bridge 会话 id（例如 /tmp/ie-verify/<sessionID>/...、
// wrangler.verify-<sessionID>-<port>.json），bridge 在 destroy() 里只删
// “路径名含本会话 id 且位于允许前缀下”的项；名字对不上的，一律不动，
// 留给兜底 sweep。契约由 newapi 会话侧改命名落地，bridge 侧只加校验。
// 在此之前，不要硬编一个契约、不要按名猜着删。
package server

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/metrics"
	"github.com/stickland1101/bridge/internal/procutil"
)

const (
	// orphanKillGrace 是 destroy() 之后、扫描动手前的宽限：让 destroy 自身的
	// SIGTERM→SIGKILL 收尾先跑完，避免扫描与它抢同一棵树。
	orphanKillGrace = 60 * time.Second
	// orphanTombstoneTTL 是墓碑的最长保留时间：超过后即使仍有残留也不再追杀
	// （多半是 D 态等杀不掉的），记一条日志后丢弃——丢了只退回现状，不引入误杀。
	orphanTombstoneTTL = 24 * time.Hour
	// orphanMaxTombstones 是墓碑条数上限：只保留最近的，超了丢最旧的。
	orphanMaxTombstones = 64
	// orphanKillPIDGrace 是 killOrphanPID 发 SIGTERM 后、升级 SIGKILL 前的等待。
	orphanKillPIDGrace = 2 * time.Second
	// orphanSweepLogInterval 是同一批残留重复记 killed 日志的最短间隔，
	// 避免 D 态等杀不掉的进程每 60s 刷一条。
	orphanSweepLogInterval = 10 * time.Minute

	// defaultOrphanScanInterval / defaultOrphanMaxKills 是 New() 在调用方未配置
	// 时的默认值；OrphanScanDryRun 同样默认 true（首发 dry-run，只记日志不杀）。
	defaultOrphanScanInterval = 60 * time.Second
	// 0 表示默认不设单次扫描/销毁数量上限；防误伤靠 dry-run/归属复核。
	defaultOrphanMaxKills  = 0
	defaultDestroyMaxPgids = 0
)

// tombstone 是一条已销毁会话在 destroy 时刻的进程树快照。
type tombstone struct {
	id          string
	leaderPid   int
	pgids       map[int]bool   // 快照时刻树内全部进程组（含自成组的后代）
	pids        map[int]uint64 // 快照时刻全部存活进程 pid -> /proc starttime
	destroyedAt time.Time
	// logged8787 是已记过 skip=shared_8787 的 pgid（每个豁免 pgid 只记一次，
	// 避免每 60s 刷一条）。
	logged8787 map[int]bool
	// lastKilled / lastKillLog 是“重复杀同一批残留”的日志节流：
	// D 态等杀不掉的进程会每 tick 都被发信号，集合没变时 10 分钟内只记一次。
	lastKilled  []int
	lastKillLog time.Time
}

// tombstoneData 是 snapshotSessionTree 的返回值（与 tombstone 同构，便于测试）。
type tombstoneData struct {
	pids  map[int]uint64
	pgids map[int]bool
}

// procEntry 是 /proc 全量快照里每个进程的字段（单遍读取，仿 GroupRSSMB）。
// cmdline 只在 8787 组检查时用；rss 不采——没有任何杀的判定用 RSS/CPU 水位。
type procEntry struct {
	pid       int
	ppid      int
	pgid      int
	state     byte
	starttime uint64
	cmdline   string
}

// readProcEntry 读单个进程的 (ppid, pgid, state, starttime, cmdline)。
// stat 的 comm 字段用括号包裹、可能含空格和右括号，必须从最后一个 ')' 后切。
func readProcEntry(pid int) (procEntry, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procEntry{}, false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+2 >= len(s) {
		return procEntry{}, false
	}
	// ')' 之后从 field 3 开始：state(3) ppid(4) pgrp(5) … starttime(22)。
	// field N 的下标是 N-3：state=0，ppid=1，pgrp=2，starttime=19。
	f := strings.Fields(s[end+2:])
	if len(f) < 20 || len(f[0]) == 0 {
		return procEntry{}, false
	}
	ppid, err1 := strconv.Atoi(f[1])
	pgrp, err2 := strconv.Atoi(f[2])
	start, err3 := strconv.ParseUint(f[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return procEntry{}, false
	}
	pe := procEntry{pid: pid, ppid: ppid, pgid: pgrp, state: f[0][0], starttime: start}
	// cmdline 读不到（如内核线程、权限不足）时留空：空 cmdline 不含 8787，
	// 不会因此误判豁免；是否杀的判定本来也不依赖 cmdline。
	if cmd, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		pe.cmdline = strings.Join(strings.FieldsFunc(string(cmd), func(r rune) bool { return r == 0 }), " ")
	}
	return pe, true
}

// scanProcTable 一次性扫 /proc，返回 pid -> procEntry。非 Linux 返回 nil。
func scanProcTable() map[int]procEntry {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	table := make(map[int]procEntry, len(ents))
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pe, ok := readProcEntry(pid); ok {
			table[pid] = pe
		}
	}
	return table
}

// isZombie 判定僵尸/已死状态：不算活进程。
func isZombie(state byte) bool {
	return state == 'Z' || state == 'X' || state == 'x'
}

// descendantsOf 从 table 里沿 ppid 向下走，返回 root 的全部存活后代（不含僵尸，
// 不含 root 自身）。root 已死/不存在时返回空。
func descendantsOf(table map[int]procEntry, root int) map[int]procEntry {
	children := make(map[int][]int, len(table))
	for pid, pe := range table {
		children[pe.ppid] = append(children[pe.ppid], pid)
	}
	out := make(map[int]procEntry)
	stack := children[root]
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		pe, ok := table[pid]
		if !ok || isZombie(pe.state) {
			continue
		}
		if _, seen := out[pid]; seen {
			continue
		}
		out[pid] = pe
		stack = append(stack, children[pid]...)
	}
	return out
}

// snapshotSessionTree 给会话的进程树拍快照。必须在 terminateGroup 之前调用：
// 杀完之后后代要么死了、要么被重挂到 PID 1，再按 ppid 就找不到了。
// 根进程活着时沿 ppid 走整棵树（含自己成组的后代，如 codeg-mcp）；
// 根进程已死时退化为按 pgid 兜底（同组幸存者仍在表里，逃出组、已重挂到
// PID 1 的找不回，是已知局限）。树里一个活进程都没有时返回 nil。
func snapshotSessionTree(leaderPid int) *tombstoneData {
	if leaderPid <= 0 {
		return nil
	}
	table := scanProcTable()
	if table == nil {
		return nil
	}
	data := &tombstoneData{
		pids:  make(map[int]uint64),
		pgids: make(map[int]bool),
	}
	if leader, ok := table[leaderPid]; ok && !isZombie(leader.state) {
		data.pids[leaderPid] = leader.starttime
		data.pgids[leader.pgid] = true
		for pid, pe := range descendantsOf(table, leaderPid) {
			data.pids[pid] = pe.starttime
			data.pgids[pe.pgid] = true
		}
	} else {
		// 根进程已不在 /proc 里：按 pgid（= leader pid，Setpgid）收同组幸存者。
		for pid, pe := range table {
			if pe.pgid == leaderPid && !isZombie(pe.state) {
				data.pids[pid] = pe.starttime
				data.pgids[pe.pgid] = true
			}
		}
	}
	if len(data.pids) == 0 {
		return nil
	}
	return data
}

// recordTombstone 把快照登记为墓碑，供孤儿扫描复查。快照为空时不登记；
// 同一 sessionID 只记一次（destroy() 与 run() 两处埋点都调它，幂等）。
// 超过 64 条时丢最旧的。
func (m *sessionManager) recordTombstone(id string, leaderPid int, snap *tombstoneData) {
	if snap == nil || len(snap.pids) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tombs == nil {
		m.tombs = make(map[string]*tombstone)
	}
	if _, ok := m.tombs[id]; ok {
		return
	}
	if len(m.tombs) >= orphanMaxTombstones {
		oldestID := ""
		var oldest time.Time
		for tid, tb := range m.tombs {
			if oldestID == "" || tb.destroyedAt.Before(oldest) {
				oldestID, oldest = tid, tb.destroyedAt
			}
		}
		delete(m.tombs, oldestID)
	}
	m.tombs[id] = &tombstone{
		id:          id,
		leaderPid:   leaderPid,
		pgids:       snap.pgids,
		pids:        snap.pids,
		destroyedAt: time.Now(),
		logged8787:  make(map[int]bool),
	}
}

// tombstones 返回墓碑的快照（指针拷贝，调用方不得改 map 本身；
// 各 tombstone 的字段只在扫描 goroutine 内读写）。
func (m *sessionManager) tombstones() []*tombstone {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*tombstone, 0, len(m.tombs))
	for _, tb := range m.tombs {
		out = append(out, tb)
	}
	return out
}

// dropTombstone 摘除一条墓碑。
func (m *sessionManager) dropTombstone(id string) {
	m.mu.Lock()
	delete(m.tombs, id)
	m.mu.Unlock()
}

// killOrphanPID 先礼后兵地终止单个进程（不整组）：SIGTERM，宽限后仍活且仍是
// 同一个进程（starttime 没变）才 SIGKILL。用于残留组里混进别的进程、
// 不能整组杀时，或自成一组的单个逃逸进程。
func killOrphanPID(pid int, starttime uint64) {
	if pid <= 0 {
		return
	}
	_ = procutil.SignalPID(pid, syscall.SIGTERM)
	go func() {
		time.Sleep(orphanKillPIDGrace)
		pe, ok := readProcEntry(pid)
		if ok && !isZombie(pe.state) && pe.starttime == starttime {
			_ = procutil.SignalPID(pid, syscall.SIGKILL)
		}
	}()
}

// liveSets 从当前 /proc 表重读 live 集合：每个未销毁会话的 leader pgid +
// 全部后代，以及 serve 自身。冻结会话仍在 smgr 里，天生在 live 集合中。
// 扫描与 destroy 同用一份判定，免得两边对“活着”各说各话。
func (s *Server) liveSets(table map[int]procEntry) (livePgids, livePids map[int]bool, selfPid, selfPgid int) {
	selfPid = os.Getpid()
	if self, ok := table[selfPid]; ok {
		selfPgid = self.pgid
	}
	livePgids = make(map[int]bool)
	livePids = make(map[int]bool)
	for _, sess := range s.smgr.all() {
		sess.mu.Lock()
		dead := sess.destroyed
		sess.mu.Unlock()
		if dead {
			continue
		}
		livePgids[sess.p.pid] = true // leader pgid == leader pid（Setpgid）
		livePids[sess.p.pid] = true
		for pid := range descendantsOf(table, sess.p.pid) {
			livePids[pid] = true
		}
	}
	livePids[selfPid] = true
	return livePgids, livePids, selfPid, selfPgid
}

// shared8787Pgids 返回 /proc 里 cmdline 含 8787、但不在本会话快照里的进程的 pgid，
// 即共享 8787 实例及其同组进程。本会话自己的 8787 相关进程（快照里的后代，
// 如正在 curl 8787 的子进程、会话自己的隔离 wrangler）不在其中，不会误判。
// 找不到时返回空 map，调用方按“无共享 8787”处理（预检直接通过）。
func shared8787Pgids(table map[int]procEntry, snap *tombstoneData) map[int]bool {
	out := make(map[int]bool)
	for pid, pe := range table {
		if isZombie(pe.state) {
			continue
		}
		if snap != nil {
			if _, inSnap := snap.pids[pid]; inSnap {
				continue
			}
		}
		if strings.Contains(pe.cmdline, "8787") {
			out[pe.pgid] = true
		}
	}
	return out
}

// destroyEscaped 是 destroy() 内的 A 级同步销毁：按快照逐 pid 补杀逃出 leader
// 进程组的进程（如自己 setsid 的 codeg-mcp）。terminateGroup 的整组信号打不到
// 它们；不等 60 秒扫描，在 destroy 内直接处理，否则它们会泄漏到扫描才处理。
//
// 判定与孤儿扫描一致（宁可漏杀、不误杀）：
//   - 归属只认快照：pid ∈ 快照 pids 且 starttime 匹配（防 PID 复用）；
//     仍在 leader 组内的（快照后未换组）跳过，terminateGroup 已处理。
//   - allowlist：PID 1、serve 自身、live 会话（含冻结会话）的 pgid/pid 一律跳过。
//   - 8787：逐个检查 cmdline，含 8787 即跳过该 pid。
//   - 上限：最多补杀 5 * DestroyMaxPgids 个 pid，超了记 truncated，剩余的留给 60 秒扫描。
//   - dry-run（DestroyDryRun，默认 true）：只记 would kill 日志不动手，计入 skipped。
//
// 补杀后仍活的（D 态、收不到信号的），不阻塞 destroy() 返回：已记入墓碑，
// 交给 60 秒兜底扫描复查。同步路径只保证“尽力一次杀干净”，不保证“杀不掉就死等”。
// 返回（实际发信号的 pid 数，被跳过的 pid 数，是否因上限截断）。
func (s *Server) destroyEscaped(id string, leaderPid int, snap *tombstoneData, table map[int]procEntry) (killed, skipped int, truncated bool) {
	if snap == nil || len(snap.pids) == 0 || table == nil {
		return 0, 0, false
	}
	livePgids, livePids, selfPid, selfPgid := s.liveSets(table)
	maxPids := 5 * s.cfg.DestroyMaxPgids
	if maxPids < 0 {
		maxPids = 0
	}
	dryRun := s.cfg.DestroyDryRun

	// 逃逸者按 pid 升序处理（截断时行为确定）。
	pids := make([]int, 0, len(snap.pids))
	for pid := range snap.pids {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	for _, pid := range pids {
		if pid == leaderPid {
			continue
		}
		start := snap.pids[pid]
		pe, ok := table[pid]
		if !ok || isZombie(pe.state) || pe.starttime != start {
			continue // 已死，或 pid 被复用
		}
		if pe.pgid == leaderPid {
			continue // 仍在 leader 组内，terminateGroup 已处理
		}
		// allowlist：PID 1、serve 自身、live 会话。
		if pid <= 1 || pid == selfPid || pe.pgid == selfPgid || pe.pgid <= 1 || livePids[pid] || livePgids[pe.pgid] {
			skipped++
			continue
		}
		// 8787：逐个检查 cmdline，含 8787 即跳过该 pid。
		if strings.Contains(pe.cmdline, "8787") {
			logf("destroy: skip=shared_8787 id=%s pid=%d", id, pid)
			skipped++
			continue
		}
		if maxPids > 0 && killed >= maxPids {
			truncated = true
			skipped++
			continue
		}
		if dryRun {
			logf("destroy: dry-run would kill escaped id=%s pid=%d pgid=%d", id, pid, pe.pgid)
			skipped++
			continue
		}
		killOrphanPID(pid, pe.starttime)
		killed++
	}
	if truncated {
		logf("destroy: truncated id=%s leader=%d max_pids=%d", id, leaderPid, maxPids)
	}
	metrics.DestroyKilled(killed)
	metrics.DestroySkipped(skipped)
	return killed, skipped, truncated
}

// StartOrphanSweeper 启动定期孤儿扫描：每 OrphanScanInterval 复查墓碑，
// 仍存活的残留按判定杀掉。interval <= 0 时不启动。重复调用只启动一次；
// Server.Close() 停掉它。
func (s *Server) StartOrphanSweeper() {
	interval := s.cfg.OrphanScanInterval
	if interval <= 0 {
		return
	}
	s.orphanMu.Lock()
	if s.orphanStarted {
		s.orphanMu.Unlock()
		return
	}
	s.orphanStarted = true
	stopCh := s.orphanStop
	s.orphanMu.Unlock()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-t.C:
				s.scanOrphans()
			}
		}
	}()
}

// stopOrphanSweeper 停掉定期扫描（Server.Close 调用）。未启动时是空操作。
func (s *Server) stopOrphanSweeper() {
	s.orphanCloseOnce.Do(func() {
		if s.orphanStop != nil {
			close(s.orphanStop)
		}
	})
}

// scanOrphans 是孤儿扫描的一次执行：复查全部墓碑，仍存活的残留按判定杀掉，
// 死干净的墓碑摘除。可直接调用（测试用），定期执行由 StartOrphanSweeper 驱动。
func (s *Server) scanOrphans() {
	table := scanProcTable()
	if table == nil {
		return
	}
	now := time.Now()
	livePgids, livePids, selfPid, selfPgid := s.liveSets(table)

	for _, tb := range s.smgr.tombstones() {
		age := now.Sub(tb.destroyedAt)
		if age > orphanTombstoneTTL {
			logf("orphan sweep: drop expired tombstone id=%s leader=%d age=%s", tb.id, tb.leaderPid, age.Round(time.Second))
			s.smgr.dropTombstone(tb.id)
			continue
		}
		if age < orphanKillGrace {
			continue
		}
		s.scanTombstone(table, tb, livePgids, livePids, selfPid, selfPgid)
	}
}

// scanTombstone 处理一条墓碑：找出候选残留，按 pgid 分组做 8787 检查与
// 上限截断，然后动手（或 dry-run 只记日志）。
func (s *Server) scanTombstone(table map[int]procEntry, tb *tombstone, livePgids, livePids map[int]bool, selfPid, selfPgid int) {
	cands, skipped := collectOrphanCandidates(table, tb, livePgids, livePids, selfPid, selfPgid)
	metrics.OrphanScanned(len(cands))
	metrics.OrphanSkipped(skipped)
	if len(cands) == 0 {
		// 死干净了（或全部被 allowlist 拦下且无可杀对象）：摘除墓碑。
		// 注意：全是 8787 豁免时也在此分支——8787 豁免是永久的，
		// 墓碑留着只会每 60s 重复记 skip，摘除即“永久豁免”。
		s.smgr.dropTombstone(tb.id)
		return
	}

	// 按 pgid 分组，pgid 升序处理（截断时行为确定）。
	byPgid := make(map[int][]procEntry)
	for _, pe := range cands {
		byPgid[pe.pgid] = append(byPgid[pe.pgid], pe)
	}
	pgids := make([]int, 0, len(byPgid))
	for pgid := range byPgid {
		pgids = append(pgids, pgid)
	}
	sort.Ints(pgids)

	maxPgids := s.cfg.OrphanScanMaxKills
	if maxPgids < 0 {
		maxPgids = 0
	}
	maxPids := 5 * maxPgids
	dryRun := s.cfg.OrphanScanDryRun

	killedPgids, killedPids, skippedNow, truncated := 0, 0, 0, false
	killedList := make([]int, 0)
	// all8787：本 tick 的全部候选都被 8787 豁免时，墓碑可以摘除——
	// 8787 豁免是永久的，留着只会占 64 条名额、每 60s 重复记 skip。
	// dry-run 下不摘除（dry-run 只是观察，enforce 翻过来后还要凭墓碑动手）。
	all8787 := len(cands) > 0 && !dryRun
	for _, pgid := range pgids {
		if maxPgids > 0 && (killedPgids >= maxPgids || killedPids >= maxPids) {
			truncated = true
			break
		}
		members := byPgid[pgid]
		// 8787：目标 PGID 内全体现存成员的 cmdline 任一含 8787 即跳过整个 PGID。
		if groupHas8787(table, pgid) {
			if !tb.logged8787[pgid] {
				logf("orphan sweep: skip=shared_8787 id=%s pgid=%d pids=%v", tb.id, pgid, pidsOf(members))
				tb.logged8787[pgid] = true
			}
			skippedNow += len(members)
			continue
		}
		all8787 = false
		if dryRun {
			logf("orphan sweep: dry-run would kill id=%s pgid=%d pids=%v", tb.id, pgid, pidsOf(members))
			skippedNow += len(members)
			continue
		}
		// 组里是否全是残留？混进别的进程就不能整组杀，只杀残留 pid 本身。
		if groupIsPure(table, pgid, cands) {
			terminateGroup(pgid)
		} else {
			for _, pe := range members {
				killOrphanPID(pe.pid, pe.starttime)
			}
		}
		killedPgids++
		killedPids += len(members)
		killedList = append(killedList, pidsOf(members)...)
	}
	metrics.OrphanKilled(killedPids)
	metrics.OrphanSkipped(skippedNow)
	if all8787 {
		logf("orphan sweep: drop tombstone id=%s leader=%d reason=shared_8787", tb.id, tb.leaderPid)
		s.smgr.dropTombstone(tb.id)
		return
	}
	if killedPids > 0 {
		// 日志节流：同一批残留（D 态等杀不掉的）10 分钟内只记一次。
		sort.Ints(killedList)
		if !equalInts(killedList, tb.lastKilled) || time.Since(tb.lastKillLog) >= orphanSweepLogInterval {
			logf("orphan sweep: killed id=%s leader=%d pgids=%d pids=%d truncated=%v", tb.id, tb.leaderPid, killedPgids, killedPids, truncated)
			tb.lastKilled = killedList
			tb.lastKillLog = time.Now()
		}
	} else if truncated {
		logf("orphan sweep: truncated id=%s leader=%d max_pgids=%d max_pids=%d", tb.id, tb.leaderPid, maxPgids, maxPids)
	}
	// 注意：墓碑不因“杀过”就摘除——terminateGroup/killOrphanPID 的 SIGKILL
	// 是异步的，下个 tick 复查：死干净了再摘除，仍活着再杀一次。
}

// collectOrphanCandidates 从当前 /proc 表里找出墓碑对应的候选残留。
// 返回（候选，allowlist 跳过的个数）。判定（1）归属 +（3）仍活 +（4）
// kill 时刻再验证（live 集合、starttime）+（5）allowlist 都在这里做。
func collectOrphanCandidates(table map[int]procEntry, tb *tombstone, livePgids, livePids map[int]bool, selfPid, selfPgid int) (map[int]procEntry, int) {
	cands := make(map[int]procEntry)
	skipped := 0
	allowlisted := func(pid, pgid int) bool {
		if pid <= 1 || pid == selfPid {
			return true
		}
		if pgid == selfPgid || pgid <= 1 {
			return true
		}
		if livePids[pid] || livePgids[pgid] {
			return true
		}
		return false
	}

	// (a) pid ∈ 墓碑 pids（且 starttime 匹配，防 PID 复用）。
	for pid, start := range tb.pids {
		pe, ok := table[pid]
		if !ok || isZombie(pe.state) || pe.starttime != start {
			continue // 死了，或 pid 被复用
		}
		if allowlisted(pid, pe.pgid) {
			skipped++
			continue
		}
		cands[pid] = pe
	}
	// (b) pgrp ∈ 墓碑 pgid：组里在 destroy 之后新 fork 的子进程（同组）也要收。
	// pgid 复用防线：若该 pgid 的 leader（pid==pgid）活着、却不是墓碑里的
	// 同一个进程（starttime 对不上），说明整个 pgid 已被别的进程复用，跳过。
	for pid, pe := range table {
		if isZombie(pe.state) || !tb.pgids[pe.pgid] {
			continue
		}
		if _, ok := cands[pid]; ok {
			continue
		}
		if leader, ok := table[pe.pgid]; ok && !isZombie(leader.state) {
			if ts, inTomb := tb.pids[pe.pgid]; !inTomb || leader.starttime != ts {
				continue
			}
		}
		if allowlisted(pid, pe.pgid) {
			skipped++
			continue
		}
		cands[pid] = pe
	}
	return cands, skipped
}

// groupHas8787 检查目标 PGID 内全体现存成员（不只是候选残留）的 cmdline，
// 任一含 8787 即认为该组与共享 wrangler 实例有关。
func groupHas8787(table map[int]procEntry, pgid int) bool {
	for _, pe := range table {
		if pe.pgid != pgid || isZombie(pe.state) {
			continue
		}
		if strings.Contains(pe.cmdline, "8787") {
			return true
		}
	}
	return false
}

// groupIsPure 检查进程组内全部存活成员是否都是本次的候选残留；
// 混进了别的进程时返回 false（调用方改走逐个 killOrphanPID）。
func groupIsPure(table map[int]procEntry, pgid int, cands map[int]procEntry) bool {
	for pid, pe := range table {
		if pe.pgid != pgid || isZombie(pe.state) {
			continue
		}
		if _, ok := cands[pid]; !ok {
			return false
		}
	}
	return true
}

func pidsOf(members []procEntry) []int {
	out := make([]int, 0, len(members))
	for _, pe := range members {
		out = append(out, pe.pid)
	}
	sort.Ints(out)
	return out
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
