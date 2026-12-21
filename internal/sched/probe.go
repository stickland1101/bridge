package sched

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// LocalUsage 是控制面本机的实时资源账本。
type LocalUsage struct {
	Cgroup       sysprobe.CgroupStats
	MemAvailMB   int64
	Load1        float64
	CPU          int
	AdapterCount int   // node adapter 数量（每个会话一个）
	AdapterMB    int64 // adapter + shim 的 RSS 合计
	CLICount     int   // 本地 agent CLI 数量
	CLIMB        int64
	// CLIByAgent 按 agent 类别（claude/pi）分开计数。本地名额是「每个 agent
	// 各自一个」：全局总数会让一个 pi 会话把 claude 的名额吃掉，于是 pin:local
	// 的 claude 会话永远排不上，最后以 code=1 死掉（ACP 只看到进程退出）。
	CLIByAgent map[string]int
	// ScanFilter 记录 scanProcs 用的过滤口径：cgroup 路径，或"全机"。
	// 排障时要能区分"cgroup 里确实没有 agent"和"过滤口径把进程筛掉了"。
	ScanFilter string
	ScanErr    string
	// ScanFailed 仅表示 /proc 扫描本身失败（不是 cgroup 口径回退的提醒）。
	ScanFailed bool
	// Adapters 是本次扫描到的 adapter/shim 进程明细（年龄 + RSS），供
	// 平台期账本使用；AdapterCount/AdapterMB 的旧口径不变。
	Adapters []AdapterProc
}

// SnapshotLocal 采集本机账本。cgroupPath 为空时自动解析当前进程的 cgroup。
//
// 这里不再用 "Path == \"\"" 判断"没解析出来"：根 cgroup 的 Path 是 "/"，
// 是否读到由 Cgroup.Readable() 决定。读不到时 scanProcs 退回全机计数，
// 准入退回宿主内存（见 HeadroomMB），两条路都不把"未知"当成"0"。
func SnapshotLocal(cgroupPath string) LocalUsage {
	return snapshotLocal(cgroupPath, false)
}

// SnapshotLocalAllProcs 采集本机账本，但强制扫描全机 /proc，不走 cgroup
// 进程过滤。仅供 bridge-dash 等 pid:host 只读面板使用：dash 的 /proc 是
// 宿主视图，而它自身容器 cgroup 里通常没有 codeg adapter，按 cgroup 过滤
// 会把 adapter/平台期账本全部筛成 0。调度准入必须继续用 SnapshotLocal 的
// 同 cgroup 口径，不能用此函数改变配额语义。
func SnapshotLocalAllProcs(cgroupPath string) LocalUsage {
	return snapshotLocal(cgroupPath, true)
}

func snapshotLocal(cgroupPath string, allProcs bool) LocalUsage {
	u := LocalUsage{
		Cgroup:     sysprobe.ReadCgroup(cgroupPath),
		MemAvailMB: sysprobe.MemAvailableMB(),
		Load1:      sysprobe.Load1(),
		CPU:        runtime.NumCPU(),
	}
	scanProcsMode(&u, u.Cgroup, allProcs)
	return u
}

// HeadroomMB 返回本机还能安全使用的内存：
// min(cgroup 到 high 的余量, MemAvailable - 调用方传入的 reserve)。
//
// cgroup 读不到或没有设置 high/max 时 cg < 0，只用宿主 MemAvailable；
// 反过来宿主读不到时用 cgroup。两者都拿不到返回 -1（未知），调用方必须
// 把它当成"不能确认有余量"，而不是"没有约束、随便放行"。
func (u LocalUsage) HeadroomMB(reserveMB int64) int64 {
	cg := u.Cgroup.HeadroomMB()
	host := int64(-1)
	if u.MemAvailMB > 0 {
		host = u.MemAvailMB - reserveMB
		if host < 0 {
			host = 0
		}
	}
	switch {
	case cg < 0:
		return host
	case host < 0:
		return cg
	case cg < host:
		return cg
	default:
		return host
	}
}

// scanProcs 统计同一 cgroup 里的 adapter 与 CLI。
// 这是“本地名额”的兜底：非 bridge 启动的 agent 也会被看见。
//
// 过滤口径（2026-11-26 修复）：
//   - cgroup 读到了：只数同一 cgroup 的进程。
//   - cgroup 读不到（Unknown）：退回全机计数，并在 ScanErr 里注明。
//     绝不能因为"读不到 cgroup"就把所有进程筛掉——那会显示 adapters=0，
//     让 MaxLocalCLI 的门多放一个会话进来（当时 1 个 acp-remote 在跑却
//     显示 0）。
//
// 根 cgroup（"/"）与普通 cgroup 用同一个归一函数比较，避免 "/" vs ""
// 的口径错位。
func scanProcs(u *LocalUsage, cg sysprobe.CgroupStats) {
	scanProcsMode(u, cg, false)
}

func scanProcsMode(u *LocalUsage, cg sysprobe.CgroupStats, forceAll bool) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		u.ScanErr = err.Error()
		u.ScanFailed = true
		return
	}
	filter := ""
	allProcs := false
	switch {
	case forceAll:
		allProcs = true
		u.ScanFilter = "全机（面板宿主口径）"
	case cg.Readable():
		filter = sysprobe.NormalizeCgroupPath(cg.Path)
		u.ScanFilter = filter
	default:
		allProcs = true
		u.ScanFilter = "全机（cgroup 未知：" + cg.Unknown + "）"
		u.ScanErr = "cgroup 读不到，进程计数退回全机口径：" + cg.Unknown
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if !allProcs {
			got, err := procCgroupPath(pid)
			if err != nil || sysprobe.NormalizeCgroupPath(got) != filter {
				continue
			}
		}
		argv, err := procArgv(pid)
		if err != nil || len(argv) == 0 {
			continue
		}
		rss := procRSSMB(pid)
		switch {
		case isAdapterArgv(argv):
			u.AdapterCount++
			u.AdapterMB += rss
			ticks, _ := procStartTicks(pid)
			u.Adapters = append(u.Adapters, AdapterProc{
				PID: pid, StartTicks: ticks, AgeS: procAgeSeconds(pid, ticks), RSSMB: rss,
			})
		case isShimArgv(argv):
			// shim 是远端会话在本地的常驻部分，计入 adapter 预算。它也要
			// 带逐进程明细：只加 AdapterMB 会让账本把它当成 0，出现
			// “colab 活跃但 adapters/ledger_mb 全 0”。
			u.AdapterMB += rss
			ticks, _ := procStartTicks(pid)
			u.Adapters = append(u.Adapters, AdapterProc{
				PID: pid, StartTicks: ticks, AgeS: procAgeSeconds(pid, ticks), RSSMB: rss,
				Shim: true,
			})
		case agentCLIClass(argv[0]) != "":
			cls := agentCLIClass(argv[0])
			u.CLICount++
			u.CLIMB += rss
			if u.CLIByAgent == nil {
				u.CLIByAgent = map[string]int{}
			}
			u.CLIByAgent[cls]++
		}
	}
}

// CLIFor 返回指定 agent 类别的本机 CLI 数量。
// 没有分类信息时（扫描失败、老数据）退回总数：宁可变严，也不放飞名额。
func (u LocalUsage) CLIFor(agent string) int {
	if u.CLIByAgent != nil {
		return u.CLIByAgent[agent]
	}
	return u.CLICount
}

// isAdapterArgv 只看可执行名：claude CLI 的路径里也含 claude-agent-acp，
// 按整条 cmd 匹配会把 CLI 误记成 adapter。acp-remote 是远端 adapter 的
// 本地代理进程，同样计为 adapter（进清理分组、计入 adapter 预算）。
func isAdapterArgv(argv []string) bool {
	argv = stripEnvPrefix(argv)
	if len(argv) == 0 {
		return false
	}
	// 解释器入口常见的实际形态是 `node --flag /work/pi-acp-pkg.cjs`；
	// 只看前两个参数会漏掉带 flag 的部署。对解释器放开整条 argv，
	// 其它可执行文件仍只看前两个，避免把普通参数路径误判成 adapter。
	limit := 2
	if isScriptInterpreter(filepath.Base(argv[0])) {
		limit = len(argv)
	}
	for i := 0; i < len(argv) && i < limit; i++ {
		arg := argv[i]
		base := filepath.Base(arg)
		switch base {
		case "claude-agent-acp", "pi-acp", "pi-acp-pkg.cjs", "pi-acpinator",
			"acp-remote", "codex-acp", "codebuddy", "command-code",
			"agy_acp_server.par", "opencode":
			return true
		}
		// codex-acp 是可执行节点脚本（#!/usr/bin/env node），进程 cmdline 是
		// `node .../node_modules/@agentclientprotocol/codex-acp/dist/index.js`，
		// 基线 index.js 太宽，必须同时限定包路径，避免把任意 node 脚本算进来。
		if base == "index.js" {
			slash := filepath.ToSlash(arg)
			if strings.Contains(slash, "@agentclientprotocol/codex-acp/") {
				return true
			}
		}
	}
	return false
}

// stripEnvPrefix 剥掉 `env [VAR=val|-flag]...` 前缀，让
// `env FOO=1 node --flag adapter.js` 仍按 node 解释器识别。
func stripEnvPrefix(argv []string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "env" {
		return argv
	}
	j := 1
	for j < len(argv) && (strings.HasPrefix(argv[j], "-") || strings.Contains(argv[j], "=")) {
		j++
	}
	return argv[j:]
}

func isScriptInterpreter(base string) bool {
	switch base {
	case "node", "nodejs", "bun", "deno":
		return true
	}
	return base == "python" || strings.HasPrefix(base, "python3") || base == "pypy3"
}

func isShimArgv(argv []string) bool {
	if len(argv) == 0 || filepath.Base(argv[0]) != "bridge" {
		return false
	}
	for _, a := range argv[1:] {
		if a == "shim" || a == "--mode" {
			return true
		}
	}
	return false
}

// agentCLIClass 把可执行名归到 agent 类别；空串表示不是 agent CLI。
func agentCLIClass(argv0 string) string {
	switch filepath.Base(argv0) {
	case "claude", "claude-real":
		return "claude"
	case "pi":
		return "pi"
	}
	return ""
}

func isAgentCLI(argv0 string) bool {
	return agentCLIClass(argv0) != ""
}

func procCgroupPath(pid int) (string, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "0::") {
			return strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "0::")), "/"), nil
		}
	}
	return "", nil
}

func procArgv(pid int) ([]string, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil, err
	}
	raw = trimNul(raw)
	if len(raw) == 0 {
		return nil, nil
	}
	return strings.Split(string(raw), "\x00"), nil
}

func trimNul(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

func procRSSMB(pid int) int64 {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		return 0
	}
	return pages * int64(os.Getpagesize()) / (1 << 20)
}

// procStartTicks 读取 /proc/<pid>/stat 的 starttime（字段 22）。
// 返回 0,false 表示进程不存在或解析失败。
func procStartTicks(pid int) (uint64, bool) {
	return procStartTicksAt("/proc", pid)
}

// procAgeSeconds 用 /proc/uptime 减进程 starttime 得到年龄。
// USER_HZ 在 Linux 上固定为 100（starttime 的单位）；读不到时返回 -1，
// 由账本回退到 FirstSeen。
func procAgeSeconds(pid int, ticks uint64) float64 {
	if ticks == 0 {
		return -1
	}
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return -1
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return -1
	}
	up, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return -1
	}
	age := up - float64(ticks)/100.0
	if age < 0 {
		return 0
	}
	return age
}

func procStartTicksAt(procRoot string, pid int) (uint64, bool) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 {
		return 0, false
	}
	fields := strings.Fields(string(raw[i+1:]))
	// comm 之后：state 是 fields[0]，starttime 是第 20 个字段（fields[19]）。
	if len(fields) < 20 {
		return 0, false
	}
	v, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// pidAlive 校验 PID 存活且 starttime 一致，避免 PID 复用把死租约当成活的。
func pidAlive(pid int, startTicks uint64) bool {
	if pid <= 0 {
		return false
	}
	got, ok := procStartTicks(pid)
	if !ok {
		return false
	}
	if startTicks == 0 {
		return true
	}
	return got == startTicks
}

// SelfStartTicks 返回当前进程的 starttime，用于写租约。
func SelfStartTicks() uint64 {
	v, _ := procStartTicks(os.Getpid())
	return v
}

// ——— 健康分源的调度侧账本（P1）———
//
// 与 dash 侧的健康台账口径一致：每源独立 (generation, sequence)，跨源不比较；
// 旧序号迟到直接丢；失败只留失效凭据，成功必须晚于失效时间才清。
// 这里只保留调度准入需要的“这台后端此刻是否探活通过”，不存在线布尔。

// HealthSource 是健康证据来源名（与 dash 侧字符串一致，避免跨包耦合）。
type HealthSource string

const (
	SourceRelayView      HealthSource = "relay_view"
	SourceLeaseProbe     HealthSource = "lease_probe"
	SourceExecutorDialin HealthSource = "executor_dialin"
)

// ProbeObservation 是一条带版本的探活观察。
type ProbeObservation struct {
	Backend    string
	Source     HealthSource
	Generation uint64
	Sequence   uint64
	OK         bool
	At         time.Time
	Failure    string
}

type probeLedgerEntry struct {
	gen, seq   uint64
	seen, ok   bool
	at         time.Time
	invalidAt  time.Time
	invalidWhy string
}

// ProbeLedger 是并发安全的探活账本。
type ProbeLedger struct {
	mu    sync.Mutex
	byKey map[string]map[HealthSource]*probeLedgerEntry
}

// Observe 写入一条观察；false 表示旧序号迟到被丢弃。
func (p *ProbeLedger) Observe(o ProbeObservation) bool {
	if p == nil || o.Backend == "" || o.Source == "" {
		return false
	}
	if o.At.IsZero() {
		o.At = time.Now()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byKey == nil {
		p.byKey = make(map[string]map[HealthSource]*probeLedgerEntry)
	}
	bySrc := p.byKey[o.Backend]
	if bySrc == nil {
		bySrc = make(map[HealthSource]*probeLedgerEntry)
		p.byKey[o.Backend] = bySrc
	}
	e := bySrc[o.Source]
	if e == nil {
		e = &probeLedgerEntry{}
		bySrc[o.Source] = e
	}
	if e.seen {
		if o.Generation < e.gen {
			return false
		}
		if o.Generation > e.gen {
			e.seq = 0
		} else if o.Sequence <= e.seq {
			return false
		}
	}
	e.gen, e.seq, e.seen = o.Generation, o.Sequence, true
	if !o.OK {
		e.invalidAt, e.invalidWhy = o.At, o.Failure
		return true
	}
	if e.invalidAt.IsZero() || o.At.After(e.invalidAt) {
		e.invalidAt, e.invalidWhy = time.Time{}, ""
		e.ok, e.at = true, o.At
	}
	return true
}

// Passed 报告后端是否有一条新鲜、无失效凭据的成功观察。
func (p *ProbeLedger) Passed(backend string, now time.Time, fresh time.Duration) bool {
	if p == nil || backend == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	if fresh <= 0 {
		fresh = 90 * time.Second
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	bySrc := p.byKey[backend]
	if bySrc == nil {
		return false
	}
	// 低优先级源也可以让后端进入候选集：准入只关心“有没有成功探活”，
	// 展示优先级由 dash 的 Derive 决定。
	for _, src := range []HealthSource{SourceExecutorDialin, SourceLeaseProbe, SourceRelayView} {
		e := bySrc[src]
		if e == nil || !e.seen || !e.ok || !e.invalidAt.IsZero() {
			continue
		}
		if now.Sub(e.at) <= fresh {
			return true
		}
	}
	return false
}

// Invalidated 报告后端是否仍带失效凭据。
func (p *ProbeLedger) Invalidated(backend string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.byKey[backend] {
		if !e.invalidAt.IsZero() {
			return true
		}
	}
	return false
}

// probePassedCandidates 在 admission 入口收敛候选集：带租约的后端必须有
// 一次探活通过；离线后端在 dash 置灰可见，但不进候选、不排队等它上线。
func probePassedCandidates(cands []Candidate) []Candidate {
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.IsLeasedRuntime() && !c.Healthy {
			continue
		}
		out = append(out, c)
	}
	return DedupeCandidates(out)
}
