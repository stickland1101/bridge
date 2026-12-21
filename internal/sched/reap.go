package sched

// Codeg ACP adapter 残留回收。
//
// 背景：codeg 的 idle sweep 只断开 ACP 连接，不会 kill adapter/CLI/shim。
// 这些进程父进程是 codeg-server、与 codeg 同 PGID，bridge 原有的 session-idle
// 回收够不到它们，最终把本机内存吃紧，连远端候选也被 adapterFits 全局闸门拒绝。
//
// 判定依据（2026-11-22 在 codeg 0.47.0 上实测）：
//   - 每个活跃连接在 codeg-server 里都有一个线程 acp-conn-<uuid 前 6 位>；
//   - adapter 及其后代的环境变量里都有 CODEG_CLI_CALLER=<完整 connection UUID>。
//
// 安全策略：只有“曾经被观察到活跃、现在线程消失、存活超过阈值”的连接才回收；
// 永远保留最新创建的 KeepNewest 个 adapter；扫描/状态任何异常都 fail-closed。
//
// 远端 adapter（agent_type 含 remote，如 custom:claude-remote）不适用
// “本地 agent 进程是否存在”的判定：agent 在 Colab 上，本地永远没有 agent
// 进程，旧的 queued 规则会在 QueuedTimeout 后误杀正在跑的远端会话
// （2026-11-23 的 3 次断连）。远端连接改看 adapter 的 /proc io 计数，
// 只有 IO 持续静默满 RemoteQueuedTimeout 才断开。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/metrics"
	"github.com/stickland1101/bridge/internal/procutil"
)

const (
	ReapScopeWrapper = "wrapper"
	ReapScopeTree    = "tree"

	DefaultReapCgroup                  = "system.slice/codeg.service"
	defaultReapMinAge                  = 300 * time.Second
	defaultReapGrace                   = 5 * time.Second
	defaultReapMaxKills                = 0
	defaultReapZombieMinAge            = 120 * time.Second
	reapMinZombieMinAge                = 60 * time.Second
	defaultReapQueuedTimeout           = 600 * time.Second
	reapMinQueuedTimeout               = 120 * time.Second
	defaultReapProbeMinAge             = 600 * time.Second
	reapMinProbeMinAge                 = 300 * time.Second
	defaultReapRemoteQueuedTimeout     = 1800 * time.Second
	reapMinRemoteQueuedTimeout         = 300 * time.Second
	reapStateVersion                   = 1
	reapClockTicks                     = 100 // Linux x86_64 常见 USER_HZ
	reapStateTTL                       = 24 * time.Hour
	reapStateMaxEntries                = 4096
	reapCallerEnv                      = "CODEG_CLI_CALLER"
	reapThreadPrefix                   = "acp-conn-"
	reapIdentityHopLimit               = 64
	reapUnlimitedKill              int = int(^uint(0) >> 1)
)

// 只有这些状态属于“adapter 正在 spawn / 握手”，此时线程存在是正常的，不碰。
// 其余状态（connected/prompting/idle/error/stopped/…）一律按“可能有僵尸线程”
// 处理：安全边界不靠状态白名单，而靠 reapAdapterAlive——只要该 UUID 的 adapter
// 还活着就不动。用白名单的话，codeg 新增一个状态名就会让僵尸线程重新把整组
// 钉在 Active 上，defect-B 的死锁原样复发。
var reapZombieSpawningStatus = map[string]bool{
	"connecting":   true,
	"initializing": true,
	"starting":     true,
}

var (
	reapThreadRe = regexp.MustCompile(`(?i)^acp-conn-([0-9a-f]{6})$`)
	reapUUIDRe   = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ReapConfig 控制一次回收。零值可用：ProcRoot=/proc、CgroupPath=codeg.service、
// MinAge=300s、StatePath=~/.local/state/bridge/reap-state.json。
type ReapConfig struct {
	CgroupPath string
	ProcRoot   string

	MinAge     time.Duration
	KeepNewest int
	Scope      string

	DryRun           bool
	BootstrapOrphans bool
	Grace            time.Duration
	Sigkill          bool
	MaxKills         int

	StatePath string

	// DisconnectZombies 对“codeg 线程还在、但 adapter 进程已经没了”的连接
	// 调用 codeg /api/acp_disconnect。这类僵尸线程通常由 adapter 的后代继承了
	// ACP stdout 管道、adapter 被 kill 后后代仍存活造成；codeg 自己不会回收。
	// CodegAPI 为 nil 时从 codeg 进程环境自动发现；测试可注入假实现。
	DisconnectZombies bool
	ZombieMinAge      time.Duration

	// DisconnectQueued 对“adapter 还活着、但它拉起的 agent 进程已经退出”的
	// 连接调用 /api/acp_disconnect。排队超时后 agentwrap 会 os.Exit(1)，adapter
	// 却继续挂着，前端不断重试，本地 adapter 名额被占满。健康会话的 agent 在
	// 两次 prompt 之间仍然存活，因此不会被误判。
	//
	// 远端 adapter（agent_type 含 remote，如 custom:claude-remote）不走这条：
	// agent 在 Colab 上，本地永远没有 agent 进程，“agent 已退出”恒成立，
	// 按本地规则会在 QueuedTimeout 后误杀正在跑的远端会话（2026-11-23）。
	// 远端连接改走 RemoteQueuedTimeout + adapter IO 静默判定，见 reclaimQueueTimeouts。
	DisconnectQueued bool
	QueuedTimeout    time.Duration

	// DisconnectProbes 对“describe 探针残留”调用 /api/acp_disconnect：
	// 连接 connected、线程已超时、adapter 与 agent 都还活着，但快照显示
	// 从未挂会话（conversation_id 为空）且零消耗（usage.used == 0）。
	// 这类连接不承载任何用户工作，却占着本地 agent 的唯一名额与内存；
	// 前端下次 describe 会重建它，断开是安全的。只针对本地 agent。
	DisconnectProbes bool
	ProbeMinAge      time.Duration
	// RemoteQueuedTimeout 是远端连接的排队超时阈值：只有 adapter 的 /proc io
	// 计数在整个窗口内都没动（远端 agent 既没发输出、也没收输入），且线程年龄
	// 也超过该值，才断开。默认 1800s，不低于 300s。
	RemoteQueuedTimeout time.Duration
	CodegAPI            CodegConnectionAPI

	// 测试注入点。
	Now         time.Time
	Signaler    ReapSignaler
	SelfPID     int
	ProtectPIDs []int

	// LeaseAdapterPIDs 是活跃租约里的 adapter PID -> lease key，仅用于日志。
	// 注意：bridge 的本地租约在 shim 存活期间不会过期，残留 shim 会留下“假活租约”，
	// 所以租约不能作为保护性否决；真正的权威信号是 codeg 的 acp-conn 线程。
	LeaseAdapterPIDs map[int]string
}

// ReapSignaler 让单测可以注入信号记录器。
type ReapSignaler interface {
	Kill(pid int, sig syscall.Signal) error
}

type osReapSignaler struct{}

func (osReapSignaler) Kill(pid int, sig syscall.Signal) error { return procutil.SignalPID(pid, sig) }

// ReapAction 是一个进程级动作，写进日志便于审计。
type ReapAction struct {
	UUID     string `json:"uuid"`
	PID      int    `json:"pid"`
	TID      int    `json:"tid,omitempty"`
	Comm     string `json:"comm"`
	AgeS     int64  `json:"age_s"`
	Reason   string `json:"reason"`
	Signal   string `json:"signal,omitempty"`
	LeaseKey string `json:"lease_key,omitempty"`
}

// ReapReport 是一次回收的结果。命令层再补 headroom/adapter 计数。
type ReapReport struct {
	CodegPID         int    `json:"codeg_pid"`
	Cgroup           string `json:"cgroup,omitempty"` // 实际扫描的 cgroup（Docker 部署下由 codeg 进程反查得到）
	Scanned          int    `json:"scanned"`
	Adapters         int    `json:"adapters"`
	Groups           int    `json:"groups"`
	Active           int    `json:"active"`
	Kept             int    `json:"kept"`
	Eligible         int    `json:"eligible"`
	Killed           int    `json:"killed"`
	Sigkilled        int    `json:"sigkilled"`
	Skipped          int    `json:"skipped"`
	Zombies          int    `json:"zombies"`
	Queued           int    `json:"queued"`
	RemoteQueued     int    `json:"remote_queued"`
	WaitToken        int    `json:"wait_token"`
	WaitExec         int    `json:"wait_exec"`
	Executing        int    `json:"executing"`
	WaitTokenExempt  int    `json:"wait_token_exempt"`
	phaseSeen        map[string]bool
	Probes           int          `json:"probes"`
	Disconnected     int          `json:"disconnected"`
	Actions          []ReapAction `json:"actions,omitempty"`
	Warnings         []string     `json:"warnings,omitempty"`
	HeadroomBeforeMB int64        `json:"headroom_before_mb"`
	HeadroomAfterMB  int64        `json:"headroom_after_mb"`
	AdapterBefore    int          `json:"adapter_count_before"`
	AdapterAfter     int          `json:"adapter_count_after"`
	CLIBefore        int          `json:"cli_count_before"`
	CLIAfter         int          `json:"cli_count_after"`
	DryRun           bool         `json:"dry_run"`
	Error            string       `json:"error,omitempty"`
}

type reapProc struct {
	PID        int
	PPID       int
	UID        uint32
	State      string
	Comm       string
	Argv       []string
	Cgroup     string
	StartTicks uint64
	RawCaller  string
	Caller     string
	Adapter    bool
	Wrapper    bool
	Descendant bool
}

// reapThread 是 codeg-server 的 acp-conn-<uuid[:6]> 线程。
// StartTicks 用于判断僵尸连接已经挂了多久（线程创建时间）。
type reapThread struct {
	Prefix     string
	TID        int
	StartTicks uint64
}

type reapGroup struct {
	UUID              string
	Procs             []*reapProc
	EligiblePIDs      []*reapProc
	AdapterStartTicks uint64
	Active            bool
	Newest            bool
	LeaseKeys         []string
}

type termTarget struct {
	proc   *reapProc
	action ReapAction
	age    int64
}

// DefaultReapStatePath 返回回收状态文件路径。
func DefaultReapStatePath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REAP_STATE")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/bridge-reap-state.json"
	}
	return filepath.Join(home, ".local", "state", "bridge", "reap-state.json")
}

// DefaultReapDisabledPath 是“一键关闭”开关文件；存在即不执行任何清理。
func DefaultReapDisabledPath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REAP_DISABLED")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/bridge-reap.disabled"
	}
	return filepath.Join(home, ".local", "state", "bridge", "reaper.disabled")
}

// DefaultReapLogPath 是回收审计日志路径。
func DefaultReapLogPath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REAP_LOG")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/bridge-reap.log"
	}
	return filepath.Join(home, ".local", "state", "bridge", "reaper.log")
}

func normalizeReapConfig(cfg ReapConfig) ReapConfig {
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	if cfg.CgroupPath == "" {
		cfg.CgroupPath = DefaultReapCgroup
	}
	if cfg.MinAge <= 0 {
		cfg.MinAge = defaultReapMinAge
	}
	if cfg.KeepNewest < 0 {
		cfg.KeepNewest = 0
	}
	if cfg.Scope == "" {
		cfg.Scope = ReapScopeWrapper
	}
	if cfg.Grace < 0 {
		cfg.Grace = 0
	}
	if cfg.ZombieMinAge <= 0 {
		cfg.ZombieMinAge = defaultReapZombieMinAge
	}
	if cfg.ZombieMinAge < reapMinZombieMinAge {
		cfg.ZombieMinAge = reapMinZombieMinAge
	}
	if cfg.QueuedTimeout <= 0 {
		cfg.QueuedTimeout = defaultReapQueuedTimeout
	}
	if cfg.QueuedTimeout < reapMinQueuedTimeout {
		cfg.QueuedTimeout = reapMinQueuedTimeout
	}
	if cfg.RemoteQueuedTimeout <= 0 {
		cfg.RemoteQueuedTimeout = defaultReapRemoteQueuedTimeout
	}
	if cfg.RemoteQueuedTimeout < reapMinRemoteQueuedTimeout {
		cfg.RemoteQueuedTimeout = reapMinRemoteQueuedTimeout
	}
	if cfg.ProbeMinAge <= 0 {
		cfg.ProbeMinAge = defaultReapProbeMinAge
	}
	if cfg.ProbeMinAge < reapMinProbeMinAge {
		cfg.ProbeMinAge = reapMinProbeMinAge
	}
	if cfg.MaxKills < 0 {
		cfg.MaxKills = 0
	}
	if cfg.StatePath == "" {
		cfg.StatePath = DefaultReapStatePath()
	}
	if cfg.Now.IsZero() {
		cfg.Now = time.Now()
	}
	if cfg.Signaler == nil {
		cfg.Signaler = osReapSignaler{}
	}
	if cfg.SelfPID == 0 {
		cfg.SelfPID = os.Getpid()
	}
	return cfg
}

// ReapCodegAdapters 扫描 codeg cgroup，回收已断连且超过阈值的 adapter 进程组。
//
// 这是“单次”操作：命令层用 cron/timer 每分钟调用。并发由状态文件 flock 串行化。
func ReapCodegAdapters(cfg ReapConfig) (ReapReport, error) {
	cfg = normalizeReapConfig(cfg)
	rep := ReapReport{DryRun: cfg.DryRun}

	procs, codegPID, codegStart, threads, effCgroup, err := scanReapProcs(cfg.ProcRoot, cfg.CgroupPath)
	if err != nil {
		rep.Error = err.Error()
		return rep, err
	}
	rep.CodegPID = codegPID
	rep.Cgroup = effCgroup
	rep.Scanned = len(procs)
	if codegPID == 0 {
		rep.Warnings = append(rep.Warnings, "codeg-server not found in cgroup; nothing to do")
		return rep, nil
	}
	rep.Adapters = countReapAdapters(procs)

	st, unlock, err := loadReapStateLocked(cfg.StatePath, codegPID, codegStart)
	if err != nil {
		rep.Error = err.Error()
		return rep, err
	}
	defer unlock()

	ages, ageOK := reapAges(cfg.ProcRoot, cfg.Now, procs)
	if !ageOK {
		rep.Warnings = append(rep.Warnings, "cannot determine boot time; refusing to kill")
	}
	// 僵尸 acp-conn（adapter 已死、只有 codeg 线程还挂着）必须先于分组回收：
	// 分组是否“活跃”完全由线程是否存在决定，僵尸线程会让整组永远 Active、
	// eligible 恒为 0，回收器形同虚设。这里先断开僵尸连接并把线程从集合里摘掉，
	// 后续分组/判定看到的才是真实状态。
	reclaimZombieConnections(cfg, codegPID, procs, threads, &rep)
	// 排队超时留下的“adapter 空转”连接：僵尸回收之后再做，二者条件互斥。
	reclaimQueueTimeouts(cfg, codegPID, procs, threads, st, &rep)
	// describe 探针残留：adapter 与 agent 都活着，但从未挂会话、零消耗。
	reclaimProbeLeftovers(cfg, codegPID, procs, threads, &rep)

	groups := groupReapProcs(procs, codegPID, threads, cfg, ages)
	rep.Groups = len(groups)
	rep.Warnings = append(rep.Warnings, reapPrefixCollisions(groups)...)

	var eligible []*reapGroup
	for _, g := range groups {
		if g.Active {
			rep.Active++
			rep.Kept++
			st.markActive(g.UUID, g.AdapterStartTicks, cfg.Now)
			continue
		}
		if g.Newest && cfg.KeepNewest > 0 {
			rep.Kept++
			continue
		}
		if len(g.EligiblePIDs) == 0 {
			rep.Kept++
			continue
		}
		if !st.seenActive(g.UUID) && !cfg.BootstrapOrphans {
			// 从没见过它活跃过：可能是本次安装前就存在的孤儿（需要 bootstrap），
			// 也可能是 codeg 升级后线程命名变了。后者绝不能误杀。
			rep.Kept++
			rep.Skipped++
			continue
		}
		eligible = append(eligible, g)
	}

	// 越老越先处理，保证内存压力大时先把最占地方的清掉。
	sort.SliceStable(eligible, func(i, j int) bool {
		return oldestEligibleAge(eligible[i], ages) > oldestEligibleAge(eligible[j], ages)
	})

	remaining := cfg.MaxKills
	var terminated []termTarget
	for _, g := range eligible {
		for _, p := range g.EligiblePIDs {
			rep.Eligible++
			if cfg.MaxKills > 0 && remaining <= 0 {
				rep.Skipped++
				continue
			}
			if !reapIdentityOK(cfg.ProcRoot, effCgroup, p) {
				rep.Skipped++
				continue
			}
			age := int64(ages[p.PID].Seconds())
			action := ReapAction{
				UUID:   g.UUID,
				PID:    p.PID,
				Comm:   reapDisplayName(p),
				AgeS:   age,
				Reason: "disconnected",
			}
			if len(g.LeaseKeys) > 0 {
				action.LeaseKey = strings.Join(g.LeaseKeys, ",")
			}
			if cfg.DryRun {
				action.Signal = "DRY-RUN"
				rep.Actions = append(rep.Actions, action)
				continue
			}
			if err := cfg.Signaler.Kill(p.PID, syscall.SIGTERM); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("SIGTERM %d: %v", p.PID, err))
				rep.Skipped++
				continue
			}
			action.Signal = "TERM"
			rep.Actions = append(rep.Actions, action)
			rep.Killed++
			remaining--
			terminated = append(terminated, termTarget{proc: p, action: action, age: age})
		}
	}

	// SIGTERM 后给 5s 优雅退出；只有存活者才 SIGKILL 兜底。
	if !cfg.DryRun && cfg.Sigkill && len(terminated) > 0 {
		if cfg.Grace > 0 {
			time.Sleep(cfg.Grace)
		}
		for _, t := range terminated {
			if !reapIdentityOK(cfg.ProcRoot, effCgroup, t.proc) {
				continue
			}
			if err := cfg.Signaler.Kill(t.proc.PID, syscall.SIGKILL); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("SIGKILL %d: %v", t.proc.PID, err))
				continue
			}
			rep.Sigkilled++
			ka := t.action
			ka.Signal = "KILL"
			ka.AgeS = t.age
			rep.Actions = append(rep.Actions, ka)
		}
	}

	if err := st.save(cfg.StatePath, groups, cfg.Now); err != nil {
		rep.Warnings = append(rep.Warnings, "save reap state: "+err.Error())
	}
	return rep, nil
}

func countReapAdapters(procs []reapProc) int {
	n := 0
	for i := range procs {
		if procs[i].Adapter && procs[i].Caller != "" {
			n++
		}
	}
	return n
}

func oldestEligibleAge(g *reapGroup, ages map[int]time.Duration) time.Duration {
	var out time.Duration
	for _, p := range g.EligiblePIDs {
		if a := ages[p.PID]; a > out {
			out = a
		}
	}
	return out
}

func reapPrefixCollisions(groups []*reapGroup) []string {
	seen := map[string]string{}
	var out []string
	for _, g := range groups {
		if len(g.UUID) < 6 {
			continue
		}
		pref := strings.ToLower(g.UUID[:6])
		if other, ok := seen[pref]; ok && other != g.UUID {
			out = append(out, fmt.Sprintf("connection prefix collision %s: %s / %s（按活跃处理，偏保守）", pref, other, g.UUID))
			continue
		}
		seen[pref] = g.UUID
	}
	return out
}

func reapDisplayName(p *reapProc) string {
	if len(p.Argv) > 0 {
		base := filepath.Base(p.Argv[0])
		if base == "node" && len(p.Argv) > 1 {
			return filepath.Base(p.Argv[1])
		}
		return base
	}
	return p.Comm
}

// collectReapProcs 收集属于目标 cgroup（含嵌套子 cgroup）的 /proc 进程。
func collectReapProcs(procRoot, cgroup string) ([]reapProc, error) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	procs := make([]reapProc, 0, len(ents))
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		cg, err := reapCgroupPathAt(procRoot, pid)
		if err != nil || !reapCgroupMatch(cg, cgroup) {
			continue
		}
		argv, err := reapArgvAt(procRoot, pid)
		if err != nil || len(argv) == 0 {
			continue
		}
		ppid, state, ticks, err := reapStatAt(procRoot, pid)
		if err != nil {
			continue
		}
		uid, err := reapUIDAt(procRoot, pid)
		if err != nil {
			continue
		}
		comm, _ := reapCommAt(procRoot, pid)
		caller, _ := reapCallerAt(procRoot, pid)
		p := reapProc{
			PID:        pid,
			PPID:       ppid,
			UID:        uid,
			State:      state,
			Comm:       comm,
			Argv:       argv,
			Cgroup:     cg,
			StartTicks: ticks,
			RawCaller:  caller,
			Caller:     caller,
		}
		p.Adapter = isAdapterArgv(argv)
		p.Wrapper = p.Adapter || isReapWrapperArgv(argv)
		procs = append(procs, p)
	}
	return procs, nil
}

// reapHasConnThreads 判断某个 codeg-server 进程是否持有 acp-conn 线程。
func reapHasConnThreads(procRoot string, pid int) bool {
	taskDir := filepath.Join(procRoot, strconv.Itoa(pid), "task")
	ents, err := os.ReadDir(taskDir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		raw, err := os.ReadFile(filepath.Join(taskDir, e.Name(), "comm"))
		if err != nil {
			continue
		}
		if reapThreadRe.MatchString(strings.TrimSpace(string(raw))) {
			return true
		}
	}
	return false
}

// pickReapCodeg 在已收集的进程里选 codeg-server：优先选持有 acp-conn
// 线程的那一个。--supervise 下 supervisor 与 server 同名，supervisor
// 没有连接线程；锚到它身上会让所有连接都被判不活跃，回收器既看不见
// 活连接、也断不开僵尸连接。都没有线程时沿用旧偏好（PPID=1 优先，
// 否则最老）。
func pickReapCodeg(procRoot string, procs []reapProc) *reapProc {
	var cands []*reapProc
	for i := range procs {
		p := &procs[i]
		if p.Comm != "codeg-server" && filepath.Base(p.Argv[0]) != "codeg-server" {
			continue
		}
		cands = append(cands, p)
	}
	if len(cands) == 0 {
		return nil
	}
	for _, c := range cands {
		if reapHasConnThreads(procRoot, c.PID) {
			return c
		}
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if best.PPID != 1 && c.PPID == 1 {
			best = c
			continue
		}
		if best.PPID == c.PPID && c.StartTicks < best.StartTicks {
			best = c
		}
	}
	return best
}

// findReapCodegCgroup 在配置的 cgroup 里找不到 codeg-server 时，
// 按 comm/argv 在整个 /proc 里定位它，返回它实际所在的 cgroup。
// 只用于确定扫描范围；杀进程的范围仍限于该 cgroup 内。
func findReapCodegCgroup(procRoot string) (string, bool) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return "", false
	}
	var best *reapProc
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		comm, _ := reapCommAt(procRoot, pid)
		if comm != "codeg-server" {
			argv, err := reapArgvAt(procRoot, pid)
			if err != nil || len(argv) == 0 || filepath.Base(argv[0]) != "codeg-server" {
				continue
			}
		}
		cg, err := reapCgroupPathAt(procRoot, pid)
		if err != nil || cg == "" {
			continue
		}
		ppid, _, ticks, err := reapStatAt(procRoot, pid)
		if err != nil {
			continue
		}
		cand := &reapProc{PID: pid, PPID: ppid, StartTicks: ticks, Cgroup: cg}
		if best == nil {
			best = cand
			continue
		}
		if best.PPID != 1 && cand.PPID == 1 {
			best = cand
			continue
		}
		if best.PPID == cand.PPID && cand.StartTicks < best.StartTicks {
			best = cand
		}
	}
	if best == nil {
		return "", false
	}
	return best.Cgroup, true
}

// scanReapProcs 扫描 codeg 所在 cgroup（含嵌套子 cgroup）的进程，
// 并读取 codeg-server 的 acp-conn 线程集合。返回实际扫描的 cgroup：
// 调用方必须用它做杀进程前的身份校验，绝不能用配置值。
//
// codeg 从 systemd 单元改成 Docker 部署后，配置的 cgroup
// （system.slice/codeg.service）里再也没有 codeg-server，
// 容器进程的 cgroup 是 docker/<id>。此时按 comm/argv 全盘找
// codeg-server，再以它实际所在的 cgroup 为扫描范围重收；
// 找不到才返回“not found”。实测：Docker 部署下旧逻辑每分钟
// 空跑 4521 次、累计 0 次扫描、0 次回收。
func scanReapProcs(procRoot, cgroup string) ([]reapProc, int, uint64, map[string]reapThread, string, error) {
	procs, err := collectReapProcs(procRoot, cgroup)
	if err != nil {
		return nil, 0, 0, nil, strings.Trim(cgroup, "/"), err
	}
	codeg := pickReapCodeg(procRoot, procs)
	if codeg == nil {
		// Docker 部署兜底：配置的 cgroup 里没有 codeg-server 时，
		// 按进程名全盘定位，再以它的 cgroup 重收一次。
		if cg, ok := findReapCodegCgroup(procRoot); ok && cg != "" && cg != strings.Trim(cgroup, "/") {
			procs, err = collectReapProcs(procRoot, cg)
			if err != nil {
				return nil, 0, 0, nil, strings.Trim(cgroup, "/"), err
			}
			codeg = pickReapCodeg(procRoot, procs)
			if codeg != nil {
				cgroup = cg
			}
		}
	}
	if codeg == nil {
		return procs, 0, 0, nil, strings.Trim(cgroup, "/"), nil
	}

	threads := map[string]reapThread{}
	taskDir := filepath.Join(procRoot, strconv.Itoa(codeg.PID), "task")
	tents, err := os.ReadDir(taskDir)
	if err != nil {
		// 读不到 codeg 的线程 = 无法证明谁活跃，必须 fail-closed。
		return nil, 0, 0, nil, strings.Trim(cgroup, "/"), fmt.Errorf("read codeg threads: %w", err)
	}
	for _, e := range tents {
		raw, err := os.ReadFile(filepath.Join(taskDir, e.Name(), "comm"))
		if err != nil {
			continue
		}
		name := strings.TrimSpace(string(raw))
		m := reapThreadRe.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		tid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		prefix := strings.ToLower(m[1])
		ticks, _ := reapThreadStartTicks(filepath.Join(taskDir, e.Name(), "stat"))
		threads[prefix] = reapThread{Prefix: prefix, TID: tid, StartTicks: ticks}
	}

	// 环境变量被清空的子进程，按父链继承最近的 CODEG_CLI_CALLER。
	byPID := make(map[int]*reapProc, len(procs))
	for i := range procs {
		byPID[procs[i].PID] = &procs[i]
	}
	for i := range procs {
		p := &procs[i]
		if p.Caller != "" {
			continue
		}
		cur := p
		for hop := 0; hop < reapIdentityHopLimit && cur.PPID > 1; hop++ {
			parent, ok := byPID[cur.PPID]
			if !ok {
				break
			}
			if parent.Caller != "" {
				p.Caller = parent.Caller
				break
			}
			cur = parent
		}
	}

	// 标记 wrapper 的后代（tree scope 用）。
	children := map[int][]int{}
	for i := range procs {
		children[procs[i].PPID] = append(children[procs[i].PPID], procs[i].PID)
	}
	desc := map[int]bool{}
	var mark func(int)
	mark = func(pid int) {
		for _, c := range children[pid] {
			if desc[c] {
				continue
			}
			desc[c] = true
			mark(c)
		}
	}
	for i := range procs {
		if procs[i].Wrapper {
			mark(procs[i].PID)
		}
	}
	for i := range procs {
		procs[i].Descendant = desc[procs[i].PID] || procs[i].Wrapper
	}

	return procs, codeg.PID, codeg.StartTicks, threads, strings.Trim(cgroup, "/"), nil
}

func groupReapProcs(procs []reapProc, codegPID int, threads map[string]reapThread, cfg ReapConfig, ages map[int]time.Duration) []*reapGroup {
	protected := map[int]bool{codegPID: true, cfg.SelfPID: true}
	for _, pid := range cfg.ProtectPIDs {
		protected[pid] = true
	}
	byPID := make(map[int]*reapProc, len(procs))
	for i := range procs {
		byPID[procs[i].PID] = &procs[i]
	}
	// 保护自己（回收器）的祖先链。
	for pid := cfg.SelfPID; pid > 1; {
		p := byPID[pid]
		if p == nil || p.PPID <= 1 {
			break
		}
		protected[p.PPID] = true
		pid = p.PPID
	}

	newest := newestAdapterUUIDs(procs, cfg.KeepNewest)
	selfUID := uint32(os.Geteuid())

	groups := map[string]*reapGroup{}
	var order []string
	for i := range procs {
		p := &procs[i]
		if p.Caller == "" || p.PID == codegPID || protected[p.PID] {
			continue
		}
		managed := p.Wrapper
		if cfg.Scope == ReapScopeTree {
			managed = p.Wrapper || p.Descendant
		}
		if !managed {
			continue
		}
		g := groups[p.Caller]
		if g == nil {
			g = &reapGroup{UUID: p.Caller}
			groups[p.Caller] = g
			order = append(order, p.Caller)
		}
		g.Procs = append(g.Procs, p)
	}

	sort.Strings(order)
	out := make([]*reapGroup, 0, len(order))
	for _, uuid := range order {
		g := groups[uuid]
		if len(uuid) >= 6 {
			if _, ok := threads[strings.ToLower(uuid[:6])]; ok {
				g.Active = true
			}
		}
		g.Newest = newest[uuid]
		for _, p := range g.Procs {
			if p.Adapter && p.StartTicks > g.AdapterStartTicks {
				g.AdapterStartTicks = p.StartTicks
			}
			if key, ok := cfg.LeaseAdapterPIDs[p.PID]; ok && p.Adapter {
				g.LeaseKeys = append(g.LeaseKeys, key)
			}
			if ages == nil {
				continue
			}
			age, ok := ages[p.PID]
			if !ok || age < cfg.MinAge {
				continue
			}
			if p.UID != selfUID {
				continue
			}
			g.EligiblePIDs = append(g.EligiblePIDs, p)
		}
		out = append(out, g)
	}
	return out
}

// reclaimProbeLeftovers 回收“describe 探针残留”的本地连接。
//
// 复现路径（2026-11-27，本地 Pi）：codeg 0.49 个人助手初始化调
// acp_describe_agent_options 探活，首发探针因本机内存见底排队 30s 后
// 兜底落到本地，连接留在 connected、但 conversation_id 为空、
// usage 为 0——它不承载任何用户工作，却占着“本地 pi 名额 1/1”与内存；
// 此后每发 describe 都排队 30s 后 queue timeout、报 stream destroyed，
// 形成自锁。旧的 queued 规则要求“agent 进程已退出”才断开，探针的 agent
// 还活着，所以它永远够不着这类残留。
//
// 判定（只针对本地 agent）：连接 connected、线程存活超过 ProbeMinAge、
// adapter 与 agent 都活着、快照 conversation_id 为空且 usage.used == 0。
// 前端下次 describe 会重建探针连接，断开不丢工作；一旦挂过会话或消耗过
// token（conversation 非空或 used > 0），一律不动。快照读失败也一律跳过。
func reclaimProbeLeftovers(cfg ReapConfig, codegPID int, procs []reapProc, threads map[string]reapThread, rep *ReapReport) {
	if !cfg.DisconnectProbes || codegPID <= 0 {
		return
	}
	api := cfg.CodegAPI
	if api == nil {
		discovered, err := DiscoverCodegAPI(cfg.ProcRoot, codegPID)
		if err != nil {
			rep.Warnings = append(rep.Warnings, "probe: "+err.Error())
			return
		}
		api = discovered
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conns, err := api.ListConnections(ctx)
	if err != nil {
		rep.Warnings = append(rep.Warnings, "probe: list codeg connections: "+err.Error())
		return
	}
	btime, ageOK := reapBootTime(cfg.ProcRoot, cfg.Now)
	if !ageOK {
		rep.Warnings = append(rep.Warnings, "probe: cannot determine boot time; refusing to disconnect")
		return
	}
	prefixCount := map[string]int{}
	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if reapUUIDRe.MatchString(id) {
			prefixCount[id[:6]]++
		}
	}
	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if !reapUUIDRe.MatchString(id) {
			continue
		}
		if reapZombieSpawningStatus[strings.ToLower(strings.TrimSpace(c.Status))] {
			continue // 正在 spawn/握手的连接可能还没挂会话，不能判为探针残留
		}
		prefix := id[:6]
		if prefixCount[prefix] != 1 {
			continue
		}
		th, ok := threads[prefix]
		if !ok || th.StartTicks == 0 {
			continue
		}
		if reapConnectionIsRemote(codegPID, procs, c.AgentType, id) {
			continue // 远端连接不占本地名额，不归这条管
		}
		if !reapAdapterAlive(procs, codegPID, id) {
			continue // adapter 已死：由 reclaimZombieConnections 处理
		}
		age := int64(cfg.Now.Unix() - btime - int64(th.StartTicks)/reapClockTicks)
		if age < 0 {
			age = 0
		}
		if time.Duration(age)*time.Second < cfg.ProbeMinAge {
			continue
		}
		snap, err := api.GetSessionSnapshot(ctx, id)
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("probe: snapshot %s: %v", id, err))
			continue
		}
		if snap == nil || snap.ConversationID != nil || snap.Usage.Used > 0 {
			continue // 挂过会话或消耗过 token：是真实会话，不动
		}
		rep.Probes++
		action := ReapAction{
			UUID:   id,
			TID:    th.TID,
			Comm:   "acp-conn",
			AgeS:   age,
			Reason: "probe leftover: no conversation, zero usage, holding local slot",
		}
		// 无论是否 dry-run 都摘掉线程：断连后它不会再让该组被判 Active。
		delete(threads, prefix)
		if cfg.DryRun {
			action.Signal = "DRY-RUN"
			rep.Actions = append(rep.Actions, action)
			continue
		}
		if err := api.DisconnectConnection(ctx, id); err != nil {
			threads[prefix] = th
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("probe: disconnect %s: %v", id, err))
			continue
		}
		action.Signal = "DISCONNECT"
		rep.Actions = append(rep.Actions, action)
		rep.Disconnected++
	}
}

// reapAdapterAlive 判断某个连接 UUID 是否仍有存活的 adapter 进程。
//
// codeg 直接 spawn adapter，因此“adapter”的可靠特征是 PPID == codeg-server。
// 自定义 agent 的路径名不在 isAdapterArgv 白名单里，不能只靠 argv 判断；
// 反过来，adapter 的后代（CLI、工具进程、shim）也可能继承 CODEG_CLI_CALLER，
// 但它们不是 adapter，不能用来证明连接还活着。
func reapAdapterAlive(procs []reapProc, codegPID int, uuid string) bool {
	for i := range procs {
		p := &procs[i]
		if p.State == "Z" {
			continue // 僵尸进程不持有 fd，不能算活着
		}
		if p.PPID == codegPID {
			if strings.EqualFold(p.Caller, uuid) {
				return true
			}
			if p.Caller == "" && reapPlausibleAdapter(p) {
				// codeg 直系子进程但读不到 CODEG_CLI_CALLER：无法判断它属于哪条
				// 连接。只能按“活着”处理——误断开会掐断真实会话，漏回收下一轮
				// 还能补。（codeg 还会直接 spawn `bash -l -i` 之类与 ACP 无关的
				// 子进程，所以不能对“任意无 Caller 直系子进程”一律否决。）
				return true
			}
			continue
		}
		if p.Adapter && strings.EqualFold(p.Caller, uuid) {
			return true
		}
	}
	return false
}

// reapPlausibleAdapter 判断一个“拿不到 Caller”的进程是否可能是 adapter。
// 白名单（isAdapterArgv）只覆盖内置 agent；自定义 agent 常是 node/python 起的，
// 所以要按解释器兜底。
func reapPlausibleAdapter(p *reapProc) bool {
	if p.Adapter {
		return true
	}
	if len(p.Argv) == 0 {
		return false
	}
	switch filepath.Base(p.Argv[0]) {
	case "node", "bun", "deno", "python", "python3", "uv", "acp-remote", "bridge":
		return true
	}
	return false
}

// 等待/执行分段常量。waiting_token 表示在模型配额/令牌上等待，连接可能
// 暂时没有任何本地进程活动，但它不是僵尸；waiting_exec 在排队等执行槽位；
// executing 已进入执行态，不能按“排队空转”回收。
const (
	WaitPhaseToken     = "waiting_token"
	WaitPhaseExec      = "waiting_exec"
	WaitPhaseExecuting = "executing"
)

// ClassifyWaitPhase 把 codeg 连接分段为 waiting_token / waiting_exec /
// executing / unknown。显式字段优先，其次 status；未知返回 "" 保持旧判定。
func ClassifyWaitPhase(c CodegConnection) string {
	p := strings.ToLower(strings.TrimSpace(c.WaitPhase))
	if p == "" {
		p = strings.ToLower(strings.TrimSpace(c.Status))
	}
	if c.WaitingToken || p == WaitPhaseToken || strings.HasPrefix(p, "waiting_token") {
		return WaitPhaseToken
	}
	if p == WaitPhaseExec || strings.HasPrefix(p, "waiting_exec") {
		return WaitPhaseExec
	}
	if p == WaitPhaseExecuting || strings.HasPrefix(p, "executing") {
		return WaitPhaseExecuting
	}
	return ""
}

// reclaimZombieConnections 回收“codeg 线程还在、adapter 已死”的连接。
//
// 复现路径：adapter 被 kill 后，它的某个后代（继承了 ACP stdout 管道）仍活着，
// codeg 的读线程永远等不到 EOF，于是 acp-conn-<uuid[:6]> 变成僵尸线程，
// 连接表里仍然是 connected/prompting。UI 之后对这条连接的 prompt/重连会一直
// 转圈。codeg 没有 kill 线程的接口，但 /api/acp_disconnect 能立刻清掉它。
//
// 安全边界：跳过 status=connecting/initializing/starting（spawn 中）、线程不存在、
// codeg 直系子进程里还能找到该 UUID 的 adapter、线程存活不足 ZombieMinAge 的连接；
// 任何信息缺失（读不到 boot time、线程 stat、API）都跳过。状态白名单只用来避开
// spawn 抢跑，真正的安全边界是“adapter 还活着就不动”。
func reclaimZombieConnections(cfg ReapConfig, codegPID int, procs []reapProc, threads map[string]reapThread, rep *ReapReport) {
	if !cfg.DisconnectZombies || codegPID <= 0 {
		return
	}
	api := cfg.CodegAPI
	if api == nil {
		discovered, err := DiscoverCodegAPI(cfg.ProcRoot, codegPID)
		if err != nil {
			rep.Warnings = append(rep.Warnings, "zombie: "+err.Error())
			return
		}
		api = discovered
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conns, err := api.ListConnections(ctx)
	if err != nil {
		rep.Warnings = append(rep.Warnings, "zombie: list codeg connections: "+err.Error())
		return
	}
	btime, ageOK := reapBootTime(cfg.ProcRoot, cfg.Now)
	if !ageOK {
		rep.Warnings = append(rep.Warnings, "zombie: cannot determine boot time; refusing to disconnect")
		return
	}

	// 线程名只有 UUID 前 6 位；前缀冲突时无法安全判断，整组跳过。
	prefixCount := map[string]int{}
	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if reapUUIDRe.MatchString(id) {
			prefixCount[id[:6]]++
		}
	}

	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if !reapUUIDRe.MatchString(id) {
			continue
		}
		if reapZombieSpawningStatus[strings.ToLower(strings.TrimSpace(c.Status))] {
			continue
		}
		phase := ClassifyWaitPhase(c)
		rep.notePhase(id, phase)
		if phase == WaitPhaseToken {
			continue // waiting_token：在等令牌配额，不是僵尸
		}
		prefix := id[:6]
		if prefixCount[prefix] != 1 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("zombie: connection prefix collision %s; skipping", prefix))
			continue
		}
		th, ok := threads[prefix]
		if !ok || th.StartTicks == 0 {
			continue
		}
		if reapAdapterAlive(procs, codegPID, id) {
			continue
		}
		age := int64(cfg.Now.Unix() - btime - int64(th.StartTicks)/reapClockTicks)
		if age < 0 {
			age = 0
		}
		if time.Duration(age)*time.Second < cfg.ZombieMinAge {
			continue
		}
		rep.Zombies++
		action := ReapAction{
			UUID:   id,
			TID:    th.TID,
			Comm:   "acp-conn",
			AgeS:   age,
			Reason: "zombie acp-conn: adapter process gone",
		}
		// 无论是否 dry-run，都把僵尸线程从集合里摘掉：断连之后它就不会再
		// 让这一组被判为 Active。dry-run 也照做，否则报告里的下游判定与
		// 真实运行不一致。
		delete(threads, prefix)
		if cfg.DryRun {
			action.Signal = "DRY-RUN"
			rep.Actions = append(rep.Actions, action)
			continue
		}
		if err := api.DisconnectConnection(ctx, id); err != nil {
			// 断连失败就把它放回去：线程确实还在，不能谎报该组已不活跃。
			threads[prefix] = th
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("zombie: disconnect %s: %v", id, err))
			continue
		}
		action.Signal = "DISCONNECT"
		rep.Actions = append(rep.Actions, action)
		rep.Disconnected++
		metrics.ReapZombie() // 只记真实断开：dry-run 与失败不记
	}
}

// reclaimQueueTimeouts 回收“adapter 还活着、但它拉起的 agent 已经退出”的连接。
//
// 排队超时的典型后果：agentwrap 等不到名额后 os.Exit(1)，adapter（codeg 直系
// 子进程）却还挂着，连接状态仍是 connected/prompting，前端会不断重试。codeg 的
// 空闲清扫只看“有没有输出”，对这类空转连接无能为力，本地 adapter 名额被占满后
// headroom 归零、整机排队（2026-11-23 死锁）。
//
// 判定（本地）：连接 active、线程存活超过 QueuedTimeout、adapter 仍在、且该 UUID 下
// 找不到任何非 adapter 的存活进程（agent/CLI/shim 全没了）。此时用
// /api/acp_disconnect 断开，停止前端重试。健康会话的 agent 进程在两次 prompt
// 之间仍然存活，因此不会被误判。
//
// 判定（远端，agent_type 含 remote）：agent 在 Colab 上，本地永远没有 agent
// 进程，上述“找不到 agent 进程”恒成立，绝不能按本地规则断开。远端连接改看
// adapter 的 /proc io 计数（reapRemoteSilent）：远端 agent 活着就会持续有
// ACP 流量，rchar/wchar 必然增长；只有计数静默满 RemoteQueuedTimeout、且线程
// 年龄也超过该值，才断开。adapter 死了仍走僵尸回收路径（120s）。
func reclaimQueueTimeouts(cfg ReapConfig, codegPID int, procs []reapProc, threads map[string]reapThread, st *reapState, rep *ReapReport) {
	if !cfg.DisconnectQueued || codegPID <= 0 {
		return
	}
	api := cfg.CodegAPI
	if api == nil {
		discovered, err := DiscoverCodegAPI(cfg.ProcRoot, codegPID)
		if err != nil {
			rep.Warnings = append(rep.Warnings, "queued: "+err.Error())
			return
		}
		api = discovered
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conns, err := api.ListConnections(ctx)
	if err != nil {
		rep.Warnings = append(rep.Warnings, "queued: list codeg connections: "+err.Error())
		return
	}
	btime, ageOK := reapBootTime(cfg.ProcRoot, cfg.Now)
	if !ageOK {
		rep.Warnings = append(rep.Warnings, "queued: cannot determine boot time; refusing to disconnect")
		return
	}
	prefixCount := map[string]int{}
	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if reapUUIDRe.MatchString(id) {
			prefixCount[id[:6]]++
		}
	}
	for _, c := range conns {
		id := strings.ToLower(strings.TrimSpace(c.ID))
		if !reapUUIDRe.MatchString(id) {
			continue
		}
		if reapZombieSpawningStatus[strings.ToLower(strings.TrimSpace(c.Status))] {
			continue // 正在 spawn/握手的连接可能还没拉起 agent，不能判为排队空转
		}
		phase := ClassifyWaitPhase(c)
		rep.notePhase(id, phase)
		switch phase {
		case WaitPhaseToken:
			continue // waiting_token 豁免，不计排队空转
		case WaitPhaseExecuting:
			continue // 正在执行，不按排队空转回收
		}
		prefix := id[:6]
		if prefixCount[prefix] != 1 {
			continue
		}
		th, ok := threads[prefix]
		if !ok || th.StartTicks == 0 {
			continue
		}
		if !reapAdapterAlive(procs, codegPID, id) {
			continue // adapter 已死：由 reclaimZombieConnections 处理
		}
		age := int64(cfg.Now.Unix() - btime - int64(th.StartTicks)/reapClockTicks)
		if age < 0 {
			age = 0
		}
		// 本地与远端用不同的“空转”定义，原因见函数头注释。
		// 远端判定看 agent_type，也看 adapter 二进制（acp-remote），两者任一命中即远端。
		remote := reapConnectionIsRemote(codegPID, procs, c.AgentType, id)
		var reason string
		if remote {
			// 先观测（记基线 / 刷新活动时间），再按“静默时长 + 线程年龄”双条件判定。
			// 观测必须先于年龄门：否则年轻连接永远建不了基线，满阈值那一刻也没有
			// 完整的静默窗口可供判定。
			if !reapRemoteSilent(cfg, codegPID, procs, id, st) {
				continue
			}
			if time.Duration(age)*time.Second < cfg.RemoteQueuedTimeout {
				continue
			}
			reason = fmt.Sprintf("queued(remote,%s): adapter silent %ds, no traffic from remote agent", phaseOrUnknown(phase), cfg.RemoteQueuedTimeout/time.Second)
		} else {
			if reapAgentAlive(procs, codegPID, id) {
				continue // agent 还活着：健康会话
			}
			if time.Duration(age)*time.Second < cfg.QueuedTimeout {
				continue
			}
			reason = fmt.Sprintf("queued(%s): adapter alive but agent process gone", phaseOrUnknown(phase))
		}
		rep.Queued++
		if remote {
			rep.RemoteQueued++
		}
		action := ReapAction{
			UUID:   id,
			TID:    th.TID,
			Comm:   "acp-conn",
			AgeS:   age,
			Reason: reason,
		}
		// 无论是否 dry-run 都摘掉线程：断连后它不会再让该组被判 Active。
		delete(threads, prefix)
		if cfg.DryRun {
			action.Signal = "DRY-RUN"
			rep.Actions = append(rep.Actions, action)
			continue
		}
		if err := api.DisconnectConnection(ctx, id); err != nil {
			threads[prefix] = th
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("queued: disconnect %s: %v", id, err))
			continue
		}
		action.Signal = "DISCONNECT"
		rep.Actions = append(rep.Actions, action)
		rep.Disconnected++
		if remote {
			metrics.ReapRemoteIdle() // 只记真实断开：dry-run 与失败不记
		} else {
			metrics.ReapQueued()
		}
	}
}

// notePhase 记录每条连接只一次的分段计数（僵尸与排队两阶段共用）。
func (r *ReapReport) notePhase(id, phase string) {
	if phase == "" {
		return
	}
	if r.phaseSeen == nil {
		r.phaseSeen = map[string]bool{}
	}
	if r.phaseSeen[id] {
		return
	}
	r.phaseSeen[id] = true
	switch phase {
	case WaitPhaseToken:
		r.WaitToken++
		r.WaitTokenExempt++
	case WaitPhaseExec:
		r.WaitExec++
	case WaitPhaseExecuting:
		r.Executing++
	}
}

func phaseOrUnknown(p string) string {
	if p == "" {
		return "unknown"
	}
	return p
}

// reapAgentAlive 判断某个连接是否还有非 adapter 的存活进程（agent/CLI/shim）。
func reapAgentAlive(procs []reapProc, codegPID int, uuid string) bool {
	for i := range procs {
		p := &procs[i]
		if p.State == "Z" {
			continue
		}
		if !strings.EqualFold(p.Caller, uuid) {
			continue
		}
		if p.PID == codegPID || p.PPID == codegPID || p.Adapter {
			continue // adapter 本身不算 agent
		}
		return true
	}
	return false
}

// isRemoteAgentType 判断 codeg 连接的 agent 类型是否为远端 adapter。
// 实测 API 返回 custom:claude-remote、custom:pi-remote；日志里也出现过
// Custom("claude-remote") 的写法。统一按含 "remote" 判定，未知类型默认本地。
func isRemoteAgentType(agentType string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(agentType)), "remote")
}

// isRemoteAdapterArgv 判断 adapter 命令行是否为远端 adapter 的本地代理进程
// （acp-remote）。二进制名才是执行位置的可靠信号：acp-remote 拉起的 agent
// 一定在远端，跟 agent_type 字符串写什么没关系。
func isRemoteAdapterArgv(argv []string) bool {
	for i := 0; i < len(argv) && i < 2; i++ {
		if filepath.Base(argv[i]) == "acp-remote" {
			return true
		}
	}
	return false
}

// reapConnectionIsRemote 判断一条 codeg 连接是否为远端 adapter。
// 两个信号任一命中即远端：agent_type 含 "remote"，或 adapter 进程的二进制
// 是远端 adapter（acp-remote）。前者是字符串约定，改名就失效；后者是执行
// 位置的可靠信号，两者结合互为兜底。
func reapConnectionIsRemote(codegPID int, procs []reapProc, agentType, id string) bool {
	if isRemoteAgentType(agentType) {
		return true
	}
	if adapter := reapAdapterProc(procs, codegPID, id); adapter != nil && isRemoteAdapterArgv(adapter.Argv) {
		return true
	}
	return false
}

// reapAdapterProc 返回某个连接的 adapter 进程（与 reapAdapterAlive 同一判定，
// 但把进程本身交出来，供远端 IO 观测用）。归属不明的进程返回 nil，调用方
// fail-closed。
func reapAdapterProc(procs []reapProc, codegPID int, uuid string) *reapProc {
	for i := range procs {
		p := &procs[i]
		if p.State == "Z" {
			continue
		}
		if p.PPID == codegPID && strings.EqualFold(p.Caller, uuid) {
			return p
		}
	}
	for i := range procs {
		p := &procs[i]
		if p.State == "Z" {
			continue
		}
		if p.Adapter && strings.EqualFold(p.Caller, uuid) {
			return p
		}
	}
	return nil
}

// reapAdapterIO 读 /proc/<pid>/io 的 rchar/wchar 累计值。
// rchar/wchar 包含所有读写字节（含 pipe/socket），adapter 转发 ACP 消息时
// 必然增长；纯空闲时不动。读不到返回错误（调用方 fail-closed）。
func reapAdapterIO(procRoot string, pid int) (uint64, uint64, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "io"))
	if err != nil {
		return 0, 0, err
	}
	var r, w uint64
	var sawR, sawW bool
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "rchar":
			r, sawR = n, true
		case "wchar":
			w, sawW = n, true
		}
	}
	if !sawR || !sawW {
		return 0, 0, fmt.Errorf("no rchar/wchar in /proc/%d/io", pid)
	}
	return r, w, nil
}

// reapRemoteSilent 判断一条远端连接的 adapter 是否已“静默”满 RemoteQueuedTimeout。
//
// 判定只看 adapter 的 /proc io 累计计数：
//   - 计数在动 → 远端 agent 还在收发，刷新状态里的基线并返回 false；
//   - 计数不动 → 以状态里记录的最后活动时间起算，满阈值才返回 true；
//   - 第一次见到该连接、或 adapter 换过（start ticks 变了）→ 只记基线，
//     本轮不判（fail-closed：必须先完整观察一个静默窗口）。
//
// IO 读不到、或找不到可归属的 adapter 进程时返回 false（信息缺失不杀）。
// 本函数会写状态（基线/活动时间），由 ReapCodegAdapters 末尾统一落盘。
func reapRemoteSilent(cfg ReapConfig, codegPID int, procs []reapProc, uuid string, st *reapState) bool {
	adapter := reapAdapterProc(procs, codegPID, uuid)
	if adapter == nil {
		return false
	}
	r, w, err := reapAdapterIO(cfg.ProcRoot, adapter.PID)
	if err != nil {
		return false
	}
	now := cfg.Now.Unix()
	c := st.Connections[uuid]
	if c.RemoteAdapterTicks != adapter.StartTicks || c.RemoteIOLastMove == 0 {
		// 首次观察或 adapter 换过：记基线，本轮不判。
		if c.FirstSeen == 0 {
			c.FirstSeen = now
		}
		c.RemoteIORead = r
		c.RemoteIOWrite = w
		c.RemoteIOLastMove = now
		c.RemoteAdapterTicks = adapter.StartTicks
		c.LastActive = now
		st.Connections[uuid] = c
		return false
	}
	if r != c.RemoteIORead || w != c.RemoteIOWrite {
		// 还有流量：远端 agent 活着，刷新基线。
		c.RemoteIORead = r
		c.RemoteIOWrite = w
		c.RemoteIOLastMove = now
		c.LastActive = now
		st.Connections[uuid] = c
		return false
	}
	return now-c.RemoteIOLastMove >= int64(cfg.RemoteQueuedTimeout/time.Second)
}

// newestAdapterUUIDs 返回最新创建的 N 个 adapter 所在连接 UUID。
func newestAdapterUUIDs(procs []reapProc, n int) map[string]bool {
	out := map[string]bool{}
	if n <= 0 {
		return out
	}
	type cand struct {
		uuid  string
		ticks uint64
		pid   int
	}
	var cs []cand
	for i := range procs {
		p := &procs[i]
		if p.Adapter && p.Caller != "" {
			cs = append(cs, cand{uuid: p.Caller, ticks: p.StartTicks, pid: p.PID})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].ticks != cs[j].ticks {
			return cs[i].ticks > cs[j].ticks
		}
		return cs[i].pid > cs[j].pid
	})
	for _, c := range cs {
		if out[c.uuid] {
			continue
		}
		out[c.uuid] = true
		if len(out) >= n {
			break
		}
	}
	return out
}

func reapAges(procRoot string, now time.Time, procs []reapProc) (map[int]time.Duration, bool) {
	btime, ok := reapBootTime(procRoot, now)
	if !ok {
		return nil, false
	}
	ages := make(map[int]time.Duration, len(procs))
	for i := range procs {
		p := &procs[i]
		start := int64(p.StartTicks) / reapClockTicks
		age := now.Unix() - btime - start
		if age < 0 {
			age = 0
		}
		ages[p.PID] = time.Duration(age) * time.Second
	}
	return ages, true
}

func reapBootTime(procRoot string, now time.Time) (int64, bool) {
	if raw, err := os.ReadFile(filepath.Join(procRoot, "stat")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "btime ") {
				v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
				if err == nil && v > 0 {
					return v, true
				}
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(procRoot, "uptime")); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			up, err := strconv.ParseFloat(fields[0], 64)
			if err == nil && up >= 0 {
				return now.Unix() - int64(up), true
			}
		}
	}
	return 0, false
}

// reapIdentityOK 在真正发信号前重新核对 PID 身份，防 PID 复用。
func reapIdentityOK(procRoot, cgroup string, p *reapProc) bool {
	cg, err := reapCgroupPathAt(procRoot, p.PID)
	if err != nil || !reapCgroupMatch(cg, cgroup) {
		return false
	}
	ticks, ok := procStartTicksAt(procRoot, p.PID)
	if !ok || ticks != p.StartTicks {
		return false
	}
	uid, err := reapUIDAt(procRoot, p.PID)
	if err != nil || uid != uint32(os.Geteuid()) {
		return false
	}
	if p.RawCaller != "" {
		caller, _ := reapCallerAt(procRoot, p.PID)
		if caller != p.RawCaller {
			return false
		}
	}
	return true
}

func reapCgroupMatch(got, want string) bool {
	got = strings.Trim(got, "/")
	want = strings.Trim(want, "/")
	return got == want || strings.HasPrefix(got, want+"/")
}

func reapCgroupPathAt(procRoot string, pid int) (string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"))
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

func reapArgvAt(procRoot string, pid int) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	raw = trimNul(raw)
	if len(raw) == 0 {
		return nil, nil
	}
	return strings.Split(string(raw), "\x00"), nil
}

func reapCommAt(procRoot string, pid int) (string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func reapStatAt(procRoot string, pid int) (int, string, uint64, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, "", 0, err
	}
	return parseReapStat(string(raw))
}

// parseReapStat 解析 /proc/<pid>/stat（或 task/<tid>/stat），返回
// (ppid, state, starttime ticks)。state 为 R/S/D/Z/... 单字符。
func parseReapStat(raw string) (int, string, uint64, error) {
	i := strings.LastIndexByte(raw, ')')
	if i < 0 {
		return 0, "", 0, errors.New("bad stat: no comm")
	}
	fields := strings.Fields(raw[i+1:])
	if len(fields) < 20 {
		return 0, "", 0, errors.New("bad stat: short")
	}
	state := fields[0]
	ppid, _ := strconv.Atoi(fields[1])
	ticks, _ := strconv.ParseUint(fields[19], 10, 64)
	return ppid, state, ticks, nil
}

func reapThreadStartTicks(statPath string) (uint64, error) {
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return 0, err
	}
	_, _, ticks, err := parseReapStat(string(raw))
	return ticks, err
}

func reapUIDAt(procRoot string, pid int) (uint32, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, err := strconv.ParseUint(fields[1], 10, 32)
				if err == nil {
					return uint32(v), nil
				}
			}
		}
	}
	return 0, errors.New("no Uid in status")
}

func reapCallerAt(procRoot string, pid int) (string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "environ"))
	if err != nil {
		return "", err
	}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if strings.HasPrefix(kv, reapCallerEnv+"=") {
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(kv, reapCallerEnv+"=")))
			if reapUUIDRe.MatchString(v) {
				return v, nil
			}
			return "", nil
		}
	}
	return "", nil
}

func isReapWrapperArgv(argv []string) bool {
	if isAdapterArgv(argv) {
		return true
	}
	if len(argv) == 0 {
		return false
	}
	switch filepath.Base(argv[0]) {
	case "claude", "claude-real", "pi", "bridge", "codeg-mcp", "acp-remote":
		return true
	}
	return false
}

// ---- 状态文件 ----

type reapState struct {
	Version         int                      `json:"version"`
	CodegPID        int                      `json:"codeg_pid"`
	CodegStartTicks uint64                   `json:"codeg_start_ticks"`
	UpdatedAt       int64                    `json:"updated_at"`
	Connections     map[string]reapStateConn `json:"connections"`
}

type reapStateConn struct {
	FirstSeen         int64  `json:"first_seen"`
	LastActive        int64  `json:"last_active"`
	AdapterStartTicks uint64 `json:"adapter_start_ticks,omitempty"`
	// RemoteIO* 只用于远端连接：adapter 的 /proc io 累计计数与最后一次
	// “计数还在动”的时间。远端 agent 活着时 adapter 会持续转发 ACP 消息，
	// rchar/wchar 必然增长；计数长期不动 = 远端 agent 已死或链路已断。
	RemoteIORead       uint64 `json:"remote_io_read,omitempty"`
	RemoteIOWrite      uint64 `json:"remote_io_write,omitempty"`
	RemoteIOLastMove   int64  `json:"remote_io_last_move,omitempty"`
	RemoteAdapterTicks uint64 `json:"remote_adapter_ticks,omitempty"`
}

func loadReapStateLocked(path string, codegPID int, codegStart uint64) (*reapState, func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, func() {}, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, func() {}, err
	}
	if err := flockTimeout(lock, true, 2*time.Second); err != nil {
		lock.Close()
		return nil, func() {}, err
	}
	unlock := func() {
		_ = fslock.Unlock(lock)
		_ = lock.Close()
	}

	st := &reapState{Version: reapStateVersion, Connections: map[string]reapStateConn{}}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		unlock()
		return nil, func() {}, err
	}
	if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, st); err != nil {
			unlock()
			return nil, func() {}, fmt.Errorf("parse reap state %s: %w", path, err)
		}
	}
	if st.Version != reapStateVersion || st.CodegPID != codegPID || st.CodegStartTicks != codegStart {
		// codeg 重启后旧子进程一定随 cgroup 一起没了；清空状态，重新观察。
		st = &reapState{
			Version:         reapStateVersion,
			CodegPID:        codegPID,
			CodegStartTicks: codegStart,
			Connections:     map[string]reapStateConn{},
		}
	}
	if st.Connections == nil {
		st.Connections = map[string]reapStateConn{}
	}
	return st, unlock, nil
}

func (s *reapState) markActive(uuid string, adapterStart uint64, now time.Time) {
	c, ok := s.Connections[uuid]
	if !ok {
		c.FirstSeen = now.Unix()
	}
	c.LastActive = now.Unix()
	if adapterStart > c.AdapterStartTicks {
		c.AdapterStartTicks = adapterStart
	}
	s.Connections[uuid] = c
}

func (s *reapState) seenActive(uuid string) bool {
	c, ok := s.Connections[uuid]
	return ok && c.LastActive > 0
}

func (s *reapState) save(path string, groups []*reapGroup, now time.Time) error {
	s.Version = reapStateVersion
	s.UpdatedAt = now.Unix()

	present := map[string]bool{}
	for _, g := range groups {
		present[g.UUID] = true
	}
	// 清理长期不出现的连接，防止状态文件无限增长。
	for uuid, c := range s.Connections {
		if present[uuid] {
			continue
		}
		if now.Unix()-c.LastActive > int64(reapStateTTL.Seconds()) {
			delete(s.Connections, uuid)
		}
	}
	if len(s.Connections) > reapStateMaxEntries {
		type kv struct {
			uuid string
			last int64
		}
		var all []kv
		for uuid, c := range s.Connections {
			all = append(all, kv{uuid, c.LastActive})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].last > all[j].last })
		keep := map[string]reapStateConn{}
		for i := 0; i < reapStateMaxEntries && i < len(all); i++ {
			keep[all[i].uuid] = s.Connections[all[i].uuid]
		}
		s.Connections = keep
	}

	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".reap-state-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ——— 租约回收守卫（P0-4）———
//
// 有活会话绑定的租约默认不回收、不删。要连会话一起迁移，必须同时给出
// 显式 cascade=true 与二次确认 token；两者缺一即阻断，并留下可审计原因。
// 每次级联迁移消耗一份会话迁移预算，预算耗尽后剩下的租约同样阻断。

// SessionBinding 是一条活会话到租约的绑定。
type SessionBinding struct {
	SessionID string `json:"session_id"`
	Backend   string `json:"backend,omitempty"`
	LeaseKey  string `json:"lease_key,omitempty"`
}

// MigrationBudget 是一次回收演练允许级联迁移的额度。
type MigrationBudget struct {
	MaxPerCycle int `json:"max_per_cycle"`
	Used        int `json:"used,omitempty"`
}

// Available 返回剩余额度。
func (b *MigrationBudget) Available() int {
	if b == nil {
		return 0
	}
	n := b.MaxPerCycle - b.Used
	if n < 0 {
		return 0
	}
	return n
}

// Consume 消耗一个额度；返回 false 表示预算不足。
func (b *MigrationBudget) Consume() bool {
	if b == nil || b.Available() <= 0 {
		return false
	}
	b.Used++
	return true
}

// ReclaimOptions 是回收一次租约的显式选项。
type ReclaimOptions struct {
	Cascade      bool             // 显式级联：连活会话一起迁移
	ConfirmToken string           // 二次确认 token
	Budget       *MigrationBudget // 会话迁移预算（nil=不允许级联）
}

// LeaseReclaimGuard 把活会话绑定与回收选项绑在一起。
type LeaseReclaimGuard struct {
	Bindings map[string][]SessionBinding // lease key → 活会话
	Opts     ReclaimOptions
	// ConfirmExpected 为空时任何非空 ConfirmToken 都算二次确认；
	// 设置了则必须严格相等（演练里由调用方下发）。
	ConfirmExpected string
}

// CanReclaim 给出一条租约能否回收，以及阻断原因。
func (g LeaseReclaimGuard) CanReclaim(key string) (bool, string) {
	bindings := g.Bindings[key]
	if len(bindings) == 0 {
		return true, ""
	}
	if !g.Opts.Cascade {
		return false, fmt.Sprintf("lease %s 绑定了 %d 条活会话；默认不回收，需显式 cascade + 二次确认", key, len(bindings))
	}
	if strings.TrimSpace(g.Opts.ConfirmToken) == "" {
		return false, fmt.Sprintf("lease %s 级联回收缺二次确认 token", key)
	}
	if g.ConfirmExpected != "" && g.Opts.ConfirmToken != g.ConfirmExpected {
		return false, fmt.Sprintf("lease %s 二次确认 token 不匹配", key)
	}
	if g.Opts.Budget == nil {
		return false, fmt.Sprintf("lease %s 级联回收缺会话迁移预算", key)
	}
	if g.Opts.Budget.Available() <= 0 {
		return false, fmt.Sprintf("lease %s 级联回收超出本次会话迁移预算", key)
	}
	return true, ""
}

// leaseReclaimCandidate 判断一条租约是否已到回收时机（不看会话绑定）。
func leaseReclaimCandidate(l ColabLease, now time.Time) bool {
	s := strings.ToLower(strings.TrimSpace(l.Status))
	switch s {
	case "reclaiming", "reclaimed", "released", "stopped", "lost", "expired":
		return true
	}
	return l.ExpiresAt > 0 && l.ExpiresAt <= now.Unix()
}

// ReapColabLeasesWithGuard 按守卫回收租约：返回被回收的 key 与被阻断的 key/原因。
// 不改原文件，由调用方在持有锁时把结果写回。
func ReapColabLeasesWithGuard(f *colabLeaseFile, now time.Time, guard LeaseReclaimGuard) (reclaimed []string, blocked []string) {
	if f == nil {
		return nil, nil
	}
	kept := make([]ColabLease, 0, len(f.Leases))
	for _, l := range f.Leases {
		key := strings.TrimSpace(l.Backend)
		if key == "" {
			key = strings.TrimSpace(l.Relay)
		}
		if key == "" {
			key = l.ID
		}
		if !leaseReclaimCandidate(l, now) {
			kept = append(kept, l)
			continue
		}
		ok, why := guard.CanReclaim(key)
		if !ok {
			blocked = append(blocked, why)
			kept = append(kept, l)
			continue
		}
		if len(guard.Bindings[key]) > 0 {
			// 有活会话的级联回收才消耗迁移预算。
			guard.Opts.Budget.Consume()
		}
		reclaimed = append(reclaimed, key)
	}
	f.Leases = kept
	return reclaimed, blocked
}

// ReapColabLeasesWithGuard 是 Manager 侧的守卫入口：把内存租约视图转成
// 一次带守卫的回收演练，回收结果同步回 m.Colab.Leases。默认不级联、不确认
// 时一条有活会话的租约都不会删。
func (m *Manager) ReapColabLeasesWithGuard(now time.Time, guard LeaseReclaimGuard) (reclaimed []string, blocked []string) {
	if m == nil || m.Colab == nil {
		return nil, nil
	}
	f := &colabLeaseFile{Version: 1, Leases: make([]ColabLease, 0, len(m.Colab.Leases))}
	keys := make([]string, 0, len(m.Colab.Leases))
	backendByKey := make(map[string]string, len(m.Colab.Leases))
	for k, l := range m.Colab.Leases {
		f.Leases = append(f.Leases, l)
		keys = append(keys, k)
		backendByKey[k] = l.Backend
	}
	reclaimed, blocked = ReapColabLeasesWithGuard(f, now, guard)
	reclaimedSet := make(map[string]bool, len(reclaimed))
	for _, k := range reclaimed {
		reclaimedSet[k] = true
	}
	for _, k := range keys {
		if reclaimedSet[k] || reclaimedSet[backendByKey[k]] {
			delete(m.Colab.Leases, k)
		}
	}
	return reclaimed, blocked
}
