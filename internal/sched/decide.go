package sched

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
	"github.com/stickland1101/bridge/internal/kit"
)

// 决策结果。
const (
	DecisionLocal   = "local"
	DecisionRemote  = "remote"
	DecisionQueue   = "queue"
	DecisionFail    = "fail"
	DecisionObserve = "observe"
)

// waitReason 原因码（B §3.1）：Decision.WaitReason / RejectedCode /
// ColabAdmission.Code 的取值。只读可解释化：Reason 中文串与 Rejected 的
// 自由文本逐字不动，这些码只供日志检索与面板过滤；A/C 两路复用同一套枚举，
// 不许再发明新码。
const (
	WaitReasonOK                  = "ok"
	WaitReasonResourcePressureMem = "resource_pressure_mem"
	WaitReasonResourcePressurePsi = "resource_pressure_psi"
	WaitReasonResourcePressureCPU = "resource_pressure_cpu"
	WaitReasonExecutionSlot       = "execution_slot"
	WaitReasonAdapterBudget       = "adapter_budget"
	// 平台期账本新增码（HIB-SCHED-ACCT）。
	WaitReasonPlateauBudget        = AdmitReasonPlateauBudget
	WaitReasonTokenBucket          = AdmitReasonTokenBucket
	WaitReasonHeadroomGate         = AdmitReasonHeadroomGate
	WaitReasonBackendUnhealthy     = "backend_unhealthy"
	WaitReasonBackendOffline       = "backend_offline"
	WaitReasonBackendNotConfigured = "backend_not_configured"
	WaitReasonLeaseUnknown         = "lease_unknown"
	WaitReasonLeaseExpired         = "lease_expired"
	WaitReasonLeaseExpiring        = "lease_expiring"
	WaitReasonLeaseDraining        = "lease_draining"
	WaitReasonLeaseDegraded        = "lease_degraded"
	// 放置前 checkout 就绪门：目标工作区缺 .git/origin/HEAD 或 origin 不可达。
	WaitReasonCheckoutNotReady = "checkout_not_ready"
	WaitReasonCooldown         = "cooldown"
	// WaitReasonEmptyBackend：relay 空载（无执行端注册），确定不可用，
	// 入队前跳过换候选；不计失败率、不触发 failure cooldown。
	WaitReasonEmptyBackend     = FailureClassEmptyBackend
	WaitReasonMemoryOverflow   = "memory_overflow"
	WaitReasonAgentUnsupported = "agent_unsupported"
	WaitReasonRemoteDisabled   = "remote_disabled"
	WaitReasonControlPlane     = "control_plane_excluded"
	WaitReasonAffinityWait     = "affinity_wait"
	// WaitReasonCanaryPending：执行端 canary 未 PASS（pending/fail/未知），
	// 在候选准入处直接排除，不进入打分。
	WaitReasonCanaryPending = "canary_pending"
	// PIN-1 pin 原因码：strict 候选过滤未命中 / 代次不符 / strict 排队超时。
	WaitReasonPinMismatch   = "pin_mismatch"
	WaitReasonPinGeneration = "pin_generation_mismatch"
	WaitReasonPinTimeout    = "pin_timeout"
)

// waitReasonText 是原因码的一句话中文说明（sched why 的 wait_reason 行用）。
func WaitReasonText(code string) string {
	switch code {
	case WaitReasonOK:
		return "无需等待，可直接运行"
	case WaitReasonResourcePressureMem:
		return "内存余量不足"
	case WaitReasonResourcePressurePsi:
		return "内存压力过高"
	case WaitReasonResourcePressureCPU:
		return "负载过高"
	case WaitReasonExecutionSlot:
		return "名额/槽位已满"
	case WaitReasonAdapterBudget:
		return "本机连一个 adapter 都摆不下"
	case WaitReasonPlateauBudget:
		return "适配器平台期在途成本占满余量"
	case WaitReasonTokenBucket:
		return "唤醒令牌桶暂无令牌"
	case WaitReasonHeadroomGate:
		return "本机余量低于 184MB 门限"
	case WaitReasonBackendUnhealthy:
		return "后端本次探测不健康"
	case WaitReasonBackendOffline:
		return "后端已确认离线"
	case WaitReasonBackendNotConfigured:
		return "没有配置任何执行端"
	case WaitReasonLeaseUnknown:
		return "Colab 租约未知"
	case WaitReasonLeaseExpired:
		return "Colab 租约已过期"
	case WaitReasonLeaseExpiring:
		return "Colab 租约临期"
	case WaitReasonLeaseDraining:
		return "Colab 租约正在排空"
	case WaitReasonLeaseDegraded:
		return "Colab 租约已降级"
	case WaitReasonCheckoutNotReady:
		return "工作区结账未就绪（缺 .git/origin/HEAD 或 origin 不可达）"
	case WaitReasonCooldown:
		return "后端冷却中"
	case WaitReasonEmptyBackend:
		return "relay 空载（无执行端注册），跳过换候选"
	case WaitReasonMemoryOverflow:
		return "连续内存溢出，已降级等待冷却/半开探测"
	case WaitReasonAgentUnsupported:
		return "后端跑不了该 agent"
	case WaitReasonRemoteDisabled:
		return "远端已被禁用"
	case WaitReasonControlPlane:
		return "控制平面本机后端不参与执行端分级派发"
	case WaitReasonAffinityWait:
		return "在等 affinity 后端恢复"
	case WaitReasonCanaryPending:
		return "执行端 canary 未通过，暂不派发"
	case WaitReasonPinMismatch:
		return "pin 目标租约不在当前候选集（strict 候选过滤未命中）"
	case WaitReasonPinGeneration:
		return "pin 代次与租约当前代次不符，pin 失效"
	case WaitReasonPinTimeout:
		return "strict pin 排队超时，目标租约一直未通过硬门"
	default:
		return "未知原因"
	}
}

// waitReasonPriority 是 Decision.WaitReason 的取值优先级（B §3.1 第 3 条，
// 只取一个主因）：本机原因先于远端原因；remote_disabled 与
// backend_not_configured 不在 B 的原表里，排在末尾（只有它们是唯一原因时才胜出）。
var waitReasonPriority = []string{
	WaitReasonAdapterBudget,
	WaitReasonPlateauBudget,
	WaitReasonHeadroomGate,
	WaitReasonTokenBucket,
	WaitReasonResourcePressurePsi,
	WaitReasonResourcePressureMem,
	WaitReasonResourcePressureCPU,
	WaitReasonExecutionSlot,
	WaitReasonBackendOffline,
	WaitReasonBackendUnhealthy,
	WaitReasonLeaseUnknown,
	WaitReasonLeaseExpired,
	WaitReasonLeaseExpiring,
	WaitReasonLeaseDraining,
	WaitReasonLeaseDegraded,
	WaitReasonCheckoutNotReady,
	WaitReasonCooldown,
	WaitReasonMemoryOverflow,
	WaitReasonRemoteDisabled,
	WaitReasonControlPlane,
	WaitReasonAgentUnsupported,
	WaitReasonBackendNotConfigured,
	// pin 原因码排在末尾：pin 只是候选过滤/等待附加因，真正的硬门原因
	// （租约临期/排空/冷却等）优先级更高，仍由既有顺序裁决。
	WaitReasonPinMismatch,
	WaitReasonPinGeneration,
	WaitReasonPinTimeout,
}

// pickWaitReasonCode 按优先级从一组原因码里取主因；没有码时返回 ""。
func pickWaitReasonCode(codes map[string]bool) string {
	for _, c := range waitReasonPriority {
		if codes[c] {
			return c
		}
	}
	return ""
}

// queueLocalCode 把 queueReason 的四个本地分支映射成原因码。
// 条件与 queueReason 逐行对应（queueReason 本身不动），只取码不改文案。
func queueLocalCode(pol Policy, g localGate) string {
	if g.PressureHigh {
		return WaitReasonResourcePressurePsi
	}
	if !g.AdapterFits && !localMemFits(g.HeadroomMB, g.AdapterCostMB) {
		return WaitReasonAdapterBudget
	}
	if g.BudgetCode != "" {
		return g.BudgetCode
	}
	if !g.LocalFits && g.PlateauReason != "" {
		return g.PlateauReason
	}
	if !g.LocalFits && !localMemFits(g.HeadroomMB, g.LocalNeedMB) {
		return WaitReasonResourcePressureMem
	}
	if !g.LocalFits && pol.Local.MaxLocalCLI > 0 {
		return WaitReasonExecutionSlot
	}
	return ""
}

// Candidate 是一个执行端候选（由 shim 从 router 的 health 构造）。
type Candidate struct {
	Name         string
	Healthy      bool
	Saturated    bool
	Priority     int
	CanSession   bool
	CanAgent     bool // 该后端是否具备运行本 agent 的条件（如 claude 二进制/MCP 模式）
	MemTotalMB   int64
	MemAvailMB   int64
	MemWorkingMB int64
	MemHighMB    int64
	MemMaxMB     int64
	// CgroupKnown 表示执行端真的读到了自己的 cgroup。false 时 MemWorkingMB
	// 等数字不可信（旧执行端不报或容器内解析失败），展示要写 "-"。
	CgroupKnown bool
	// InstanceID/BootID 是去重身份：同一台机器即使有多个 backend 别名
	// （colab/colab-e、kaggle 三名两台）也只算一次。任一为空时不参与
	// 去重（UNKNOWN 不等于同一台）。
	InstanceID string
	BootID     string
	// Aliases 是去重时合并进来的其它 backend 名，仅作别名展示。
	Aliases []string
	// MemSource 是内存帧来源（cgroup/meminfo/windows/...）。MemStale=true
	// 表示帧已过期：数字视为 UNKNOWN，准入保守放行而不是拿旧值拒绝。
	MemSource string
	MemStale  bool
	Load1     float64
	CPU       int
	// LoadPerCPU 是 load1/CPU 的归一化值（帧原样上报）。
	LoadPerCPU  float64
	Sessions    int64
	MaxSessions int
	// FreeSessions 是执行端自报的动态空闲会话数（新执行端才报；旧执行端为 0）。
	// MaxSessions 为 0 时 pool 打分用它算 free；MaxSessions 有值时以
	// MaxSessions-Sessions 为准（见 poolScore）。
	FreeSessions   int
	PressureFull10 float64
	// PressureSome10 / PressureCPUSome10 / PressureCPUFull10 是 PSI 帧字段；
	// 缺失保持 0（旧执行端），准入只把已上报的值当证据。
	PressureSome10    float64
	PressureCPUSome10 float64
	PressureCPUFull10 float64
	// MemOOMKills 是执行端自报的累计 cgroup OOM kill 计数，用于连续溢出
	// 降级（新 kill 才推进计数，历史累计不重复计）。
	MemOOMKills uint64
	// Tier 是执行端档位（T1..T4），来自 executors/*.json 的可选 tier 字段。
	// 缺失/未知时 tierWeight 取 1.0（不报错）。只供广义成本派发（影子）打分。
	Tier string

	// RuntimeTier 是执行端分级（resident > colab > kaggle），用于 -backend auto
	// 的严格分层选择；与上面的成本档位 Tier（T1..T4）正交。
	RuntimeTier string

	// LeaseStartedAt 是租约开始时间（Unix 秒），来自租约文件 started 字段。
	// 用于广义成本派发的存活年龄/危害判定；0 表示未知（按年龄 0 处理）。
	LeaseStartedAt int64

	// —— 临时运行时（Colab）——
	// Kind 来自 backends.json；其余来自执行端自报的 runtime 租约。
	Kind           string
	Provider       string // 厂商名（backends.json 的 provider），resident 展示用
	RuntimeKind    string
	RuntimeID      string
	LeaseStatus    string
	LeaseExpiresAt int64
	// LeaseStarted 是租约 bootstrap 完成（READY）的 unix 秒；0=未知（旧文件/
	// 健康自报）。poolScore 用它区分“已稳定运行 ≥900s 的租约”和“刚建好
	// 还没接过会话的租约”：后者很可能 300s 就被 Google 回收，派发过去只会
	// 白跑一次 bootstrap（P0-5 打分反转）。
	LeaseStarted int64
	Accelerator  string
	// PinAffinity 是 PIN-1 prefer 模式给该候选附加的亲和奖励（分钟等价的
	// 成本项，越大越倾向选中）。0 表示无亲和；由调用方在装配候选时按 pin
	// 目标租约填入。pin 本身是候选过滤，不混进这个字段。
	PinAffinity float64
	// Draining 是租约文件里的排空标志（热轮转）：该租约不再接新会话，
	// 但已有会话的接续不受影响。由 buildSchedCandidates 从租约文件打上；
	// 准入本身仍以 ColabAdmission 读 lease 文件为准，这里只做展示/排障。
	Draining bool
	// Repo is the requested workspace/repo path for this dispatch. Checkout
	// quarantine is repo-scoped, so a bad repo never blocks other repos on the
	// same backend/instance. Empty during identity-less preflight.
	Repo string
}

// 执行端分级（executor tier grading）：严格顺序 resident > colab > kaggle。
// 边界固定、未知类别（如未来的 modelscope）排在租约类之后；同一级内再按
// 既有评分/优先级/路由顺序决策。
const (
	RuntimeTierResident = "resident"
	RuntimeTierColab    = "colab"
	RuntimeTierKaggle   = "kaggle"
	RuntimeTierOther    = "other"
)

// RuntimeTierOfKind 把后端配置 kind + 执行端自报 runtime_kind 映射为分级。
// kind 为空/plain/resident 视为常驻执行端；kind=leased 时看自报 runtime_kind。
func RuntimeTierOfKind(kind, runtimeKind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	rk := strings.ToLower(strings.TrimSpace(runtimeKind))
	if k == "" || k == "leased" {
		k = rk
	}
	switch k {
	case "", "resident", "plain":
		return RuntimeTierResident
	case "colab":
		return RuntimeTierColab
	case "kaggle":
		return RuntimeTierKaggle
	default:
		return RuntimeTierOther
	}
}

// RuntimeTierRank 返回分级排序名次，越小越优先。
func RuntimeTierRank(tier string) int {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case RuntimeTierResident:
		return 0
	case RuntimeTierColab:
		return 1
	case RuntimeTierKaggle:
		return 2
	default:
		return 3
	}
}

// Request 是一次放置请求。
type Request struct {
	Key   string // sid:<id> 或 cwd:<path>
	Agent string
	Cwd   string
	Pin   string // "" | "local" | 后端名（来自 placement.json）
	// RemoteCapable 表示当前 agent 是否具备远端运行能力（例如 claude 需要
	// 远端二进制/模式；pi 为 true）。
	RemoteCapable bool
	Candidates    []Candidate
	// ConfiguredBackends 是 backends.json 里当前配置的全部远端后端名。
	// 用来区分“后端被移除（退役）”和“后端暂时离线”：候选列表为空时
	// 单看 Candidates 无法区分，误判会让所有会话一直排队。
	ConfiguredBackends []string
	// IgnoreAffinity 让本次决策跳过持久 affinity（排队超时后的软回落、
	// 用户显式要求本地时使用）。
	IgnoreAffinity bool
	// EstLocalMB/EstRemoteMB 覆盖策略里的估计值（0 表示用策略默认）。
	EstLocalMB  int64
	EstRemoteMB int64
	// Resume 表示这是对已有会话的恢复（--resume），不是新会话。
	Resume bool
	// Now 用于测试注入；零值取 time.Now()。
	Now time.Time
}

// Decision 是放置结论。Mode=observe 时 Predicted* 是“如果用 enforce 会怎么选”。
type Decision struct {
	Mode             string
	Backend          string
	Reason           string
	PredictedMode    string
	PredictedBackend string
	// Ordered 是远端候选的优先顺序（第一个是首选）。
	Ordered []string
	// Rejected 记录每个不可用候选的原因（后端名 -> 人类可读原因）。
	// "为什么没去 Colab"是运维最常问的问题，不能只留一个空列表。
	Rejected map[string]string
	// RejectedCode 与 Rejected 并存：后端名 -> waitReason 原因码（B §3.1）。
	// Reason/Rejected 的中文/自由文本逐字不动，码只供日志检索与面板过滤。
	RejectedCode map[string]string
	// WaitReason 是本次决策的排队原因码（B §3.1 枚举）；"" 表示不排队。
	// WaitSeconds 是建议等待秒数，与 WaitFor() 一致；0 表示未排队/未计算。
	WaitReason  string
	WaitSeconds int
	Lease       Lease
	// 观测数据，写进 shim 日志/面板。
	LocalHeadroomMB int64
	LocalCLICount   int
	LocalAdapters   int
	LocalWorkingMB  int64
	// LocalWorkingKnown 表示 LocalWorkingMB 是实测还是读不到。读不到时
	// 展示要写 "-"，不能把"没读到"显示成 0MB。
	LocalWorkingKnown bool
	LocalWeightedMB   int64
	LocalCPUCores     float64
	// ForgetAffinity 表示本次决策认定持久 affinity 已失效（后端退役、
	// 不具备运行该 agent 的能力、或用户 pin 到本地），调用方应删除记录。
	ForgetAffinity bool
}

// Manager 把策略、本机画像与租约文件组合起来做决策。
type Manager struct {
	Policy Policy
	Store  *Store
	// Affinity 是跨 shim/跨 codeg 重启的落点记忆；nil 表示关闭。
	Affinity *AffinityStore
	// Colab 是临时执行端的租约/排空/冷却状态；nil 表示不读取。
	Colab *ColabRuntimeState
	// Usage 可注入本机画像（测试用）；nil 时用 SnapshotLocal。
	Usage func() LocalUsage
	// Admission 可注入平台期账本（测试用）；nil 时按租约目录懒初始化。
	Admission *AdmissionLedger
	// Lifecyclef 接收生命周期日志（排空/恢复等，schema 见 lifecycle.go）；
	// nil 表示不发（默认，行为与从前一致）。由 CLI 层接日志通道。
	Lifecyclef func(LifecycleLog)
	// WarmPool 是可选的 warm pool 复用门禁（PLAN P1）；nil 表示不启用，
	// 既有租约默认回收/轮转策略保持不变。
	WarmPool *WarmPool

	admissionOnce sync.Once
	admission     *AdmissionLedger
}

// NewManager 构造调度器。
func NewManager(p Policy, store *Store) *Manager {
	if store == nil {
		store = OpenStore("")
	}
	return &Manager{
		Policy:   p,
		Store:    store,
		Affinity: OpenAffinityStore(affinityPathForStore(store.Path())),
		Colab:    LoadColabRuntimeState(),
	}
}

func (m *Manager) usage() LocalUsage {
	if m.Usage != nil {
		return m.Usage()
	}
	return SnapshotLocal(m.Policy.Local.CgroupPath)
}

// Decide 返回一次放置决策。enforce 模式下会写租约；observe/off 只读。
func (m *Manager) Decide(req Request) (Decision, error) {
	if req.Now.IsZero() {
		req.Now = time.Now()
	}
	if m.Policy.Mode == ModeOff {
		return Decision{Mode: DecisionObserve, Reason: "sched off"}, nil
	}
	usage := m.usage()
	mode := m.Policy.Mode

	// 先取 affinity 快照，再拿 leases 锁：两把锁不嵌套，避免 ABBA 死锁。
	aff, hasAff, affExpired := m.lookupAffinity(req)

	var d Decision
	if mode == ModeEnforce {
		err := m.Store.Update(func(lf *leasesFile) error {
			d = m.decideLocked(lf, req, usage, aff, hasAff)
			if d.Mode == DecisionQueue || d.Mode == DecisionFail || d.Mode == DecisionObserve {
				return errNoWrite
			}
			if d.Lease.Key != "" && (d.Mode == DecisionLocal || d.Mode == DecisionRemote) {
				lf.Leases[d.Lease.Key] = d.Lease
			}
			return nil
		})
		m.applyAffinity(req, d, aff, affExpired)
		if err != nil {
			return d, fmt.Errorf("decide %s: %w", req.Key, err)
		}
		return d, nil
	}

	// observe：用快照里的租约算“会怎么选”，但不写。
	list, _, err := m.Store.Snapshot()
	if err != nil {
		// 读不到租约不应阻塞会话；按空表预测。
		list = nil
	}
	lf := &leasesFile{Version: 1, Leases: map[string]Lease{}}
	for _, l := range list {
		lf.Leases[l.Key] = l
	}
	pred := m.decideLocked(lf, req, usage, aff, hasAff)
	d = pred
	d.PredictedMode = pred.Mode
	d.PredictedBackend = pred.Backend
	d.Mode = DecisionObserve
	d.Reason = "observe: " + pred.Reason
	if d.Backend == "" {
		d.Backend = pred.Backend
	}
	return d, nil
}

// lookupAffinity 读取本次决策可用的持久 affinity。
//
// 只认 sid: 键：cwd: 会被同一目录下的多条会话共享，拿它恢复执行端身份会串会话。
func (m *Manager) lookupAffinity(req Request) (Affinity, bool, bool) {
	if m.Affinity == nil || req.IgnoreAffinity || !isSessionKey(req.Key) || !m.Policy.Affinity.IsEnabled() {
		return Affinity{}, false, false
	}
	a, ok, err := m.Affinity.Get(req.Key)
	if err != nil || !ok || a.Backend == "" {
		return Affinity{}, false, false
	}
	ttl := m.Policy.Affinity.TTL()
	updated := a.UpdatedAt
	if updated <= 0 {
		updated = a.CreatedAt
	}
	if ttl > 0 && updated > 0 && req.Now.Sub(time.Unix(updated, 0)) > ttl {
		return a, false, true
	}
	return a, true, false
}

// applyAffinity 在决策之后维护持久记录。
//
// enforce 之外绝不写；排队/失败只做“删除失效记录”，不影响选路结果。
// 远端落点优先于删除：过期/退役记录回落到另一个执行端时，也要把新的落点
// 记下来，否则下次 resume 又不知道上下文在哪。
func (m *Manager) applyAffinity(req Request, d Decision, aff Affinity, expired bool) {
	if m.Affinity == nil || m.Policy.Mode != ModeEnforce || !m.Policy.Affinity.IsEnabled() {
		return
	}
	if d.Mode == DecisionRemote && isSessionKey(req.Key) && d.Backend != "" {
		runtimeID := ""
		if c, ok := findCandidate(req.Candidates, d.Backend); ok {
			runtimeID = c.RuntimeID
		}
		m.rememberAffinity(req, d.Backend, runtimeID, aff)
		return
	}
	if expired || d.ForgetAffinity {
		// 版本 CAS：决策后若别的进程刷新过记录，不能拿旧快照删除。
		// pin:local 是用户显式意图，无条件删除。
		expect := aff.Revision
		if strings.HasPrefix(d.Reason, "pin:local") {
			expect = 0
		}
		_ = m.Affinity.DeleteStale(req.Key, expect)
	}
}

func (m *Manager) rememberAffinity(req Request, backend, runtimeID string, snapshot Affinity) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	a := Affinity{
		Key:       req.Key,
		Agent:     Class(req.Agent),
		Backend:   backend,
		RuntimeID: runtimeID,
		Cwd:       req.Cwd,
		UpdatedAt: now.Unix(),
		// 决策基于这个版本；期间被别人改过就让对方赢（故障转移优先）。
		Revision: snapshot.Revision,
	}
	if err := m.Affinity.UpsertCAS(a); err != nil {
		return
	}
	_, _ = m.Affinity.Prune(now, m.Policy.Affinity.TTL(), m.Policy.Affinity.MaxEntries, req.Key)
}

// decideLocked 是唯一的决策实现；调用方保证 lf 已在锁内（或只读快照）。
func (m *Manager) decideLocked(lf *leasesFile, req Request, usage LocalUsage, aff Affinity, hasAff bool) Decision {
	s := newDecideState(m, lf, req, usage, aff, hasAff)
	d := s.run()
	// 准入时写了在途预留，但最终没派发（排队/失败）：立即释放，否则会
	// 以幽灵成本占账本一个 TTL，把后面的正常派发挡在门外。
	if s.reservationID != "" && (s.reusedAdapter ||
		(d.Mode != DecisionLocal && d.Mode != DecisionRemote)) {
		m.AdmissionLedger().ReleaseReservation(s.reservationID)
	}
	return d
}

func (s *decideState) run() Decision {
	if d, ok := s.activeLease(); ok {
		return d
	}
	if d, ok := s.pin(); ok {
		return d
	}
	if d, ok := s.affinity(); ok {
		return d
	}
	return s.fallback()
}

// decideState 是一次决策的共享状态：各阶段（活跃租约 / pin / affinity /
// 默认落点）按顺序读它、往 d 里写结果。拆 decideLocked 用，不新增行为。
type decideState struct {
	m      *Manager
	lf     *leasesFile
	req    Request
	usage  LocalUsage
	aff    Affinity
	hasAff bool

	pol                                Policy
	now                                time.Time
	cls                                string
	localCost, adapterCost, remoteCost int64
	cliCount, adapterCount             int
	localWeightMB                      int64
	localCPUCores                      float64
	budgetCode                         string
	headroom                           int64
	localNeed                          int64 // 本地落点要的 headroom（新建：localCost+safety；恢复：resumeCost+resumeSafety）
	pressureHigh                       bool
	adapterWhy                         string
	adapterFits, localFits             bool
	// 平台期账本的拒绝原因（HIB-SCHED-ACCT）；非空表示旧闸门之外多了一层拒绝。
	plateauWhy, plateauReason string
	reservationID             string
	reusedAdapter             bool

	d Decision
}

// newDecideState 算好各阶段共用的量：成本、名额、余量、闸门、拒绝原因表。
func newDecideState(m *Manager, lf *leasesFile, req Request, usage LocalUsage, aff Affinity, hasAff bool) *decideState {
	pol := m.Policy
	now := req.Now
	// Propagate the dispatch repo/cwd onto a copy of candidates so repo-scoped
	// checkout quarantines only block the damaged repo, not the whole backend.
	if strings.TrimSpace(req.Cwd) != "" && len(req.Candidates) > 0 {
		cs := make([]Candidate, len(req.Candidates))
		copy(cs, req.Candidates)
		for i := range cs {
			if strings.TrimSpace(cs[i].Repo) == "" {
				cs[i].Repo = req.Cwd
			}
		}
		req.Candidates = cs
	}
	reap(lf, now)

	cls := Class(req.Agent)
	localCost := req.EstLocalMB
	if localCost <= 0 {
		localCost = pol.localCost(req.Agent)
	}
	adapterCost := pol.adapterCost(req.Agent)
	remoteCost := req.EstRemoteMB
	if remoteCost <= 0 {
		remoteCost = pol.remoteCost(req.Agent)
	}

	_, adapterLeases := countLiveLeases(lf)
	// 本地 CLI 名额按 agent 类别分开算：pi 会话不占用 claude 的名额。
	cliCount := usage.CLIFor(cls)
	if n := countLiveLocalLeasesFor(lf, cls); n > cliCount {
		cliCount = n
	}
	adapterCount := usage.AdapterCount
	if adapterLeases > adapterCount {
		adapterCount = adapterLeases
	}
	headroom := usage.HeadroomMB(pol.Local.MemReserveMB)

	s := &decideState{
		m: m, lf: lf, req: req, usage: usage, aff: aff, hasAff: hasAff,
		pol: pol, now: now, cls: cls,
		localCost: localCost, adapterCost: adapterCost, remoteCost: remoteCost,
		cliCount: cliCount, adapterCount: adapterCount, headroom: headroom,
	}
	s.d = Decision{
		LocalHeadroomMB:   headroom,
		LocalCLICount:     cliCount,
		LocalAdapters:     adapterCount,
		LocalWorkingMB:    usage.Cgroup.WorkingMB,
		LocalWorkingKnown: usage.Cgroup.Readable(),
		LocalWeightedMB:   s.localWeightMB,
		LocalCPUCores:     s.localCPUCores,
	}

	s.pressureHigh = pol.Local.PressureFullLimit > 0 &&
		usage.Cgroup.PressureFull10 > pol.Local.PressureFullLimit
	// 远端会话只在本地加一个 adapter + shim，不需要按完整 CLI 的 safety 预留；
	// 留 64MB 给 adapter 启动抖动即可，CLI 的大头在执行端。
	// 2026-11-24 改：adapter 预算只看内存（headroom + PSI 压力），不再看 adapter 个数——
	// 个数是人为上限，实际每个 acp-remote 只有约 3MB RSS，6 个远端会话就能顶满上限 4。
	s.adapterWhy = adapterBudgetWhy(headroom, adapterCost,
		s.pressureHigh, usage.Cgroup.PressureFull10)
	s.adapterFits = s.adapterWhy == ""
	// 平台期账本只在 enforce 下参与准入；observe 保持纯观测，off 不动。
	// 派发与唤醒共用同一账本，但派发不受令牌桶限制（这里只调账本）。
	pp := pol.plateau()
	if pol.Mode == ModeEnforce && pp.IsEnabled() && usage.MemAvailMB > 0 {
		cost := pp.CostForAge(0) // 新 adapter：按平台期成本
		if req.Resume {          // 恢复会话不新增 adapter
			cost = pp.steadyMB()
		}
		ar := m.AdmissionLedger().Admit(AdmitRequest{
			Kind: AdmissionKindDispatch, ID: req.Key, CostMB: cost,
			ReserveMB: pol.Local.MemReserveMB, QueueWait: m.QueueWait(), Now: now,
		}, usage)
		if !ar.Admitted {
			s.plateauWhy, s.plateauReason = ar.Message, ar.Reason
			if s.adapterWhy == "" {
				s.adapterWhy = ar.Message
			} else {
				s.adapterWhy += "；" + ar.Message
			}
			s.adapterFits = false
		} else {
			s.reservationID = ar.ReservationID
		}
	}
	s.localWeightMB, s.localCPUCores, s.budgetCode =
		localBudgetCheck(pol, lf, usage, cls, localCost, req.Resume, s.now)
	s.localFits = s.adapterFits && s.budgetCode == "" &&
		(pol.Local.MaxLocalCLI <= 0 || cliCount < pol.Local.MaxLocalCLI) &&
		localMemFits(headroom, localCost+pol.Local.SafetyMB)
	if req.Resume {
		// 恢复会话不新增 adapter，只追加一个 CLI；按内存而不是名额判断，
		// 否则 codeg 会对被拒的恢复会话反复重试。
		s.localFits = s.adapterFits && s.budgetCode == "" &&
			localMemFits(headroom, pol.Local.ResumeCostMB+pol.Local.ResumeSafetyMB)
	}

	// localNeed 是本地落点要的 headroom：新建按完整 CLI 预算，恢复只按 CLI 增量。
	// 只用于排队原因的文案——内存不够时要报内存，不能报成“名额已满”。
	s.localNeed = localCost + pol.Local.SafetyMB
	if req.Resume {
		s.localNeed = pol.Local.ResumeCostMB + pol.Local.ResumeSafetyMB
	}

	// 先把"每个候选为什么不可用"算出来。即使最终能走远端，这份表也会
	// 写进日志/why 输出，解释"为什么没选另一个后端"。
	// 注意不要写成 req.RemoteCapable && adapterFits：adapterFits 是独立条件，
	// 提前与运算会把「本机内存连 adapter 都放不下」错报成「没有执行端」，
	// 排查时会照着错误方向去查 relay/后端（2026-11-22 实战踩到）。
	// 连续溢出：常驻候选按资源快照推进实例级状态；open 会在准入/排序中
	// 被降级，但不会触碰任何正在运行的会话。
	if m != nil && m.Colab != nil {
		for _, c := range req.Candidates {
			if c.IsResidentRuntime() {
				m.ObserveCandidateOverflow(c, now)
			}
		}
	}
	s.d.Rejected, s.d.RejectedCode = m.rejectReasons(req.Candidates, req.RemoteCapable,
		remoteCost, s.adapterFits, s.adapterRejectCode(), s.adapterWhy, now)
	return s
}

// activeLease 处理阶段 1：活跃租约，同一会话回原处。运行中的进程不能迁移。
func (s *decideState) activeLease() (Decision, bool) {
	d, req := &s.d, s.req
	if l, ok := s.lf.Leases[req.Key]; ok && pidAlive(l.PID, l.StartTicks) {
		if l.Mode == "local" {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "affinity:local"
			s.reusedAdapter = true
			return *d, true
		}
		if c, ok := findCandidate(req.Candidates, l.Backend); ok && c.Healthy {
			d.Mode = DecisionRemote
			d.Backend = c.Name
			d.Reason = "affinity:remote"
			d.Lease = l
			s.reusedAdapter = true
			return *d, true
		}
		// 远端后端暂时不可用：不悄悄换地方跑，等它重连。
		if !isLocalPin(req.Pin) {
			d.Mode = DecisionQueue
			d.Backend = l.Backend
			d.Reason = "affinity backend unavailable"
			d.WaitReason = WaitReasonAffinityWait
			d.WaitSeconds = s.m.affinityWaitSeconds()
			return *d, true
		}
	}
	return *d, false
}

// pin 处理阶段 2：硬放置规则。
func (s *decideState) pin() (Decision, bool) {
	d, req, pol := &s.d, s.req, s.pol
	if req.Pin == "" {
		return *d, false
	}
	if isLocalPin(req.Pin) {
		// 用户明确要求本地：持久 affinity 同时作废，避免将来删掉 pin 后
		// 又被旧记录拉回执行端。
		d.ForgetAffinity = true
		if s.localFits {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "pin:local"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d, true
		}
		// 名额不足，但还没顶到 cgroup 硬上限：直接放行。
		// 队列只会在超时后 os.Exit(1)，上层（ACP）只看到一个进程退出码，
		// 而 pin 是用户显式意图，让会话死掉比短暂慢一点更糟。
		// memory.high 只做节流（慢但不死），memory.max 才会 OOM 杀进程。
		if pinLocalOverflowAllowed(pol, s.usage, s.localCost) {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "pin:local over budget (under max)"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d, true
		}
		if len(req.Candidates) == 0 && overflowNoExecutor(pol) {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "pin:local no-executor overflow"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d, true
		}
		d.Mode = DecisionQueue
		d.Reason = "pin:local local full"
		d.WaitReason = s.queueWaitReason()
		d.WaitSeconds = s.queueWaitSeconds(d.WaitReason)
		return *d, true
	}
	if !req.RemoteCapable {
		// 用户想钉到执行端，但当前 agent 不具备远端运行条件（典型是
		// claude resume 的 transcript 还没就绪）。宁可明确失败，也不要把
		// 会话送上去再以 code=1 退出。
		d.Mode = DecisionFail
		d.Backend = req.Pin
		d.Reason = "pin backend: agent cannot run remotely"
		d.WaitReason = WaitReasonAgentUnsupported
		return *d, true
	}
	c, ok := findCandidate(req.Candidates, req.Pin)
	if ok {
		fit, code, why := s.m.candidateAdmission(c, true, s.remoteCost, s.adapterFits, s.adapterRejectCode(), s.adapterWhy, s.now)
		if fit {
			d.Mode = DecisionRemote
			d.Backend = c.Name
			d.Reason = "pin:" + c.Name
			d.Lease = s.m.newLease(req, s.cls, c.Name, "remote", s.adapterCost, s.remoteCost, s.now)
			return *d, true
		}
		d.Rejected = map[string]string{c.Name: why}
		d.RejectedCode = map[string]string{c.Name: code}
		d.WaitReason = code
	} else {
		// pin 指向的后端不在候选列表里：调度侧看来它没有挂载/配置。
		d.WaitReason = WaitReasonBackendNotConfigured
	}
	d.Mode = DecisionFail
	d.Backend = req.Pin
	d.Reason = "pin backend unavailable or full"
	return *d, true
}

// affinity 处理阶段 2.5：持久 affinity。上次这条会话确实在某个执行端跑过
// （租约已随 shim 消失，但执行端上的会话文件/transcript 还在）。它比用户
// pin 弱、比默认排序强：能回去就回去；后端暂时不可用就先等；后端退役/
// 不具备能力则忘掉。
func (s *decideState) affinity() (Decision, bool) {
	d, req, pol, aff := &s.d, s.req, s.pol, s.aff
	if !s.hasAff || req.IgnoreAffinity || !isSessionKey(req.Key) || aff.Backend == "" || isLocalPin(aff.Backend) {
		return *d, false
	}
	c, found := findCandidate(req.Candidates, aff.Backend)
	// Colab 的上下文绑在具体 runtime 上：租约换代后旧会话文件可能已经不
	// 在了，继续按 backend 名接续会把空上下文喂给 agent。这里直接忘掉，
	// 回默认选路（通常还是同一个后端，只是按全新会话处理）。
	staleRuntime := false
	if found && c.IsLeasedRuntime() && pol.LeasedRuntime(c.LeaseKind()).AffinityByLease() &&
		aff.RuntimeID != "" && c.RuntimeID != "" && aff.RuntimeID != c.RuntimeID {
		d.ForgetAffinity = true
		staleRuntime = true
	}
	if !staleRuntime {
		switch {
		case !found && req.ConfiguredBackends != nil && !kit.ContainsString(req.ConfiguredBackends, aff.Backend):
			// 后端已从 backends.json 移除（ConfiguredBackends 为空也表示没有远端）：
			// 记录失效，回默认选路。nil 表示调用方没提供配置，按“暂时离线”处理。
			d.ForgetAffinity = true
		case !found:
			// 仍配置着，但现在没有候选（执行端离线/正在重连）。
			if pol.Routing.FailoverOnDropEnabled() {
				// 故障转移：忘掉 affinity，回默认选路重选下一个在线后端。
				// 只影响启动前/恢复时；运行中的会话不迁移（换后端会丢上下文）。
				d.ForgetAffinity = true
			} else if req.RemoteCapable {
				// 默认：等它重连，不悄悄换地方。
				d.Mode = DecisionQueue
				d.Backend = aff.Backend
				d.Reason = "affinity:backend offline"
				d.WaitReason = WaitReasonAffinityWait
				d.WaitSeconds = s.m.affinityWaitSeconds()
				return *d, true
			}
		case !c.CanSession || !c.CanAgent:
			// 这个后端永远跑不了该 agent（能力声明变了）：忘掉。
			d.ForgetAffinity = true
		case !req.RemoteCapable:
			// 当前不能远端（例如 claude transcript 还没就绪）：回默认本地。
		case !s.m.fitForAffinity(c, s.remoteCost, s.adapterFits, s.now):
			// 暂时没容量/链路不健康：等一下，不要因为一次抖动把上下文拉回本地。
			d.Mode = DecisionQueue
			d.Backend = aff.Backend
			d.Reason = "affinity:backend busy"
			d.WaitReason = WaitReasonAffinityWait
			d.WaitSeconds = s.m.affinityWaitSeconds()
			return *d, true
		default:
			d.Mode = DecisionRemote
			d.Backend = c.Name
			d.Reason = "affinity:remote"
			// 必须写一条当前进程的租约：否则 countLiveLeases 会少算一个 adapter，
			// 观测里的 adapter 数和排队原因都会对不上。
			d.Lease = s.m.newLease(req, s.cls, c.Name, "remote", s.adapterCost, s.remoteCost, s.now)
			return *d, true
		}
	}
	return *d, false
}

// queueGate 返回与 queued() 共用的本地闸门快照。
// adapterRejectCode 给“本机 adapter 进不去”配原因码：旧口径不够时保持
// adapter_budget；旧口径够、只是平台期账本拒绝时用账本的 code。
func (s *decideState) adapterRejectCode() string {
	if s.plateauReason != "" && localMemFits(s.headroom, s.adapterCost) {
		return s.plateauReason
	}
	return WaitReasonAdapterBudget
}

func (s *decideState) queueGate() localGate {
	return localGate{
		CliCount:       s.cliCount,
		HeadroomMB:     s.headroom,
		AdapterCostMB:  s.adapterCost,
		PressureFull10: s.usage.Cgroup.PressureFull10,
		PressureHigh:   s.pressureHigh,
		AdapterFits:    s.adapterFits,
		LocalNeedMB:    s.localNeed,
		LocalFits:      s.localFits,
		PlateauReason:  s.plateauReason,
		PlateauWhy:     s.plateauWhy,
		BudgetCode:     s.budgetCode,
	}
}

// queueWaitReason 按 B §3.1 的优先级，从本地闸门 + 各后端拒绝码里取主因。
// 注意：本地码永远先于远端码（2026-11-23 教训：先报本机原因），所以
// Colab 冷却/临期只在本地没有更高优先级的闸门时才成为 WaitReason；
// 远端码本身仍进 RejectedCode，sched why 的 rejected/backend 行照常展示。
func (s *decideState) queueWaitReason() string {
	codes := map[string]bool{}
	if c := queueLocalCode(s.pol, s.queueGate()); c != "" {
		codes[c] = true
	}
	for _, c := range s.d.RejectedCode {
		codes[c] = true
	}
	if len(s.req.Candidates) == 0 {
		codes[WaitReasonBackendNotConfigured] = true
	}
	return pickWaitReasonCode(codes)
}

// queueWaitSeconds 按 B §3.1 把等待时长与原因绑定：affinity 15s、普通排队
// 30s 不变；cooldown 取 min(剩余冷却秒, 300)；lease_expiring/draining 且
// warm 未就绪取 60s（warm 没有预计就绪时间字段，未知时取 60s）；其余 30s。
func (s *decideState) queueWaitSeconds(code string) int {
	switch code {
	case WaitReasonAffinityWait:
		return s.m.affinityWaitSeconds()
	case WaitReasonCooldown:
		if left := s.cooldownLeftSeconds(); left > 0 {
			if left > 300 {
				return 300
			}
			return left
		}
	case WaitReasonLeaseExpiring, WaitReasonLeaseDraining:
		if !s.warmReady() {
			return 60
		}
	}
	if q := s.m.QueueWait(); q > 0 {
		return int(q.Seconds())
	}
	return 30
}

// cooldownLeftSeconds 返回被拒的 leased-runtime 候选中最长的剩余冷却秒数；
// 没有冷却返回 0。
func (s *decideState) cooldownLeftSeconds() int {
	left := 0
	for _, c := range s.req.Candidates {
		if !c.IsLeasedRuntime() {
			continue
		}
		adm := s.m.ColabAdmission(c, s.now)
		if adm.Health.CooldownUntil > s.now.Unix() {
			if n := int(adm.Health.CooldownUntil - s.now.Unix()); n > left {
				left = n
			}
		}
	}
	return left
}

// warmReady 报告轮转 warm 是否已能接新会话；没有轮转状态时返回 false。
func (s *decideState) warmReady() bool {
	if s.m.Colab == nil {
		return false
	}
	return s.m.Colab.RotationView(s.now, s.pol.Colab.RotationLeadS).WarmReady(s.now)
}

// queued 是 remote-first 与 local-first 两个分支共用的排队结论：用同一个
// queueReason 把真实闸门（内存余量 / PSI 压力 / 执行端不可用）写出来，
// 而不是只有一句 "no backend fits"。
func (s *decideState) queued() Decision {
	s.d.Mode = DecisionQueue
	s.d.Reason = queueReason(s.cls, s.pol, s.queueGate(), s.req.Candidates, s.d.Rejected)
	s.d.WaitReason = s.queueWaitReason()
	s.d.WaitSeconds = s.queueWaitSeconds(s.d.WaitReason)
	return s.d
}

// fallback 处理阶段 3：agent 默认落点。
func (s *decideState) fallback() Decision {
	d, req, pol := &s.d, s.req, s.pol
	ordered := s.m.rankCandidates(req.Candidates, req.RemoteCapable, s.remoteCost,
		s.adapterFits, s.adapterWhy, s.now)
	d.Ordered = names(ordered)

	ap := pol.agentPolicy(req.Agent)
	switch ap.Home {
	case "remote":
		if len(ordered) > 0 {
			c := ordered[0]
			d.Mode = DecisionRemote
			d.Backend = c.Name
			d.Reason = "remote_first"
			d.Lease = s.m.newLease(req, s.cls, c.Name, "remote", s.adapterCost, s.remoteCost, s.now)
			return *d
		}
		if s.localFits {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "remote_first local fallback"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d
		}
		if len(req.Candidates) == 0 && overflowNoExecutor(pol) {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "no executor overflow"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d
		}
		// 原来这里只有 "no backend fits"。2026-11-23 事故里本机 headroom=0MB、
		// adapters=6/8，日志却写"没有后端可用"，排查方向直接被带偏到 relay/执行端。
		// 与下面 local 分支用同一个 queueReason，把真实闸门写出来。
		return s.queued()

	default: // local
		if s.localFits {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "local_first"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d
		}
		if ap.Spill == "remote" && len(ordered) > 0 {
			c := ordered[0]
			d.Mode = DecisionRemote
			d.Backend = c.Name
			d.Reason = "local full, spill remote"
			d.Lease = s.m.newLease(req, s.cls, c.Name, "remote", s.adapterCost, s.remoteCost, s.now)
			return *d
		}
		if len(req.Candidates) == 0 && overflowNoExecutor(pol) {
			d.Mode = DecisionLocal
			d.Backend = "local"
			d.Reason = "no executor overflow"
			d.Lease = s.m.newLease(req, s.cls, "local", "local", s.localCost, s.remoteCost, s.now)
			return *d
		}
		return s.queued()
	}
}

// localGate 是"本地能不能跑"的闸门，queueReason 用它写清楚卡在哪。
// 2026-11-24 改：只剩内存两项（余量、PSI 压力）；adapter 个数不再是闸门，
// 只留在 Decision.LocalAdapters 里作观测。
type localGate struct {
	CliCount       int
	HeadroomMB     int64
	AdapterCostMB  int64
	LocalNeedMB    int64
	PressureFull10 float64
	PressureHigh   bool
	AdapterFits    bool
	LocalFits      bool
	// 平台期账本拒绝原因（reason code + 中文/结构化说明）。
	PlateauReason string
	PlateauWhy    string
	BudgetCode    string
}

// queueReason 把「排队」的真实原因写清楚。
//
// 原来只有一句 "local full, no spill"，实际可能来自四种完全不同的处境：
//   - 本机内存余量不够放 adapter（先看谁在吃内存）
//   - 本机内存压力（PSI）过高，余量够也不该再塞一个（等压力下来）
//   - 没有可用的执行端（查 relay/token/执行端，而不是查本机）
//
// 处理方式各不相同，混成一句等于没写。2026-11-22 实战里就被这句话带偏过：
// 真正原因是 PSI 压力，读起来却像"执行端没了"。
func queueReason(cls string, pol Policy, g localGate, cands []Candidate, rejected map[string]string) string {
	var b strings.Builder
	b.WriteString("local full")
	if g.PressureHigh {
		fmt.Fprintf(&b, "（本机内存压力过高：PSI full avg10=%.1f > 阈值 %.1f）",
			g.PressureFull10, pol.Local.PressureFullLimit)
	} else if !g.AdapterFits && !localMemFits(g.HeadroomMB, g.AdapterCostMB) {
		fmt.Fprintf(&b, "（本机内存余量不足：adapter 需 %dMB，只剩 %dMB）",
			g.AdapterCostMB, g.HeadroomMB)
	} else if !g.AdapterFits && g.PlateauWhy != "" {
		fmt.Fprintf(&b, "（%s）", g.PlateauWhy)
	} else if !g.LocalFits && g.BudgetCode == WaitReasonResourcePressureCPU {
		fmt.Fprintf(&b, "（本机 CPU 核加权预算已满）")
	} else if !g.LocalFits && g.BudgetCode == WaitReasonResourcePressureMem && localMemFits(g.HeadroomMB, g.LocalNeedMB) {
		fmt.Fprintf(&b, "（本机加权 MB 预算已满）")
	} else if !g.LocalFits && !localMemFits(g.HeadroomMB, g.LocalNeedMB) {
		fmt.Fprintf(&b, "（本机内存余量不足：本地 %s 需 %dMB，只剩 %dMB）",
			cls, g.LocalNeedMB, g.HeadroomMB)
	} else if !g.LocalFits && pol.Local.MaxLocalCLI > 0 {
		fmt.Fprintf(&b, "（本地 %s 名额 %d/%d 已满，余量 %dMB）",
			cls, g.CliCount, pol.Local.MaxLocalCLI, g.HeadroomMB)
	}
	if len(cands) == 0 {
		b.WriteString("；没有配置任何执行端")
	} else {
		// 只报第一个原因：候选表可能很长，日志要能一眼看完。
		for _, c := range cands {
			why, ok := rejected[c.Name]
			if !ok {
				continue
			}
			// 本机 adapter 预算不够时，写成"执行端 X 不可用"是错的读法：远端明明
			// 健康，只是远端会话也得在本机占一个 adapter。2026-11-23 就是照着这句
			// 话去查 relay，白花时间。这种情况单独措辞。
			if strings.HasPrefix(why, adapterBudgetPrefix) {
				fmt.Fprintf(&b, "；远端 %s 同样进不去——远端会话仍要在本机占一个 adapter：%s",
					c.Name, why)
			} else {
				fmt.Fprintf(&b, "；执行端 %s 不可用：%s", c.Name, why)
			}
			break
		}
	}
	return b.String()
}

func (m *Manager) newLease(req Request, cls, backend, mode string, estLocal, estRemote int64, now time.Time) Lease {
	return Lease{
		Key:         req.Key,
		Agent:       cls,
		Backend:     backend,
		Mode:        mode,
		PID:         os.Getpid(),
		StartTicks:  SelfStartTicks(),
		AdapterPID:  os.Getppid(),
		CreatedAt:   now.Unix(),
		HeartbeatAt: now.Unix(),
		EstLocalMB:  estLocal,
		EstRemoteMB: estRemote,
	}
}

func overflowNoExecutor(p Policy) bool {
	return p.Local.OverflowNoExecutor == nil || *p.Local.OverflowNoExecutor
}

func isLocalPin(pin string) bool { return pin == "local" }

// isSessionKey 判断是否是稳定的会话键。affinity 只对这种键生效。
func isSessionKey(key string) bool { return strings.HasPrefix(key, "sid:") }

// isAffinityKey 判断这个键能不能承载"上次跑在哪台"的亲和记录。
//
// 除会话键外，cwd 键也必须能记：claude 的新会话在启动前拿不到 sid
// （sid 由 claude 自己生成），只能先按 cwd 记住落点；等用户 --resume
// 报出 sid 时，靠 cwd 亲和反查"这台机器的 transcript 在哪"。原先只允许
// sid: 前缀，等于远端跑过的会话永远无法被恢复（2026-11-22 实测）。
func isAffinityKey(key string) bool {
	return isSessionKey(key) || strings.HasPrefix(key, "cwd:")
}

func kit.ContainsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func countLiveLeases(lf *leasesFile) (local, adapters int) {
	for _, l := range lf.Leases {
		if !pidAlive(l.PID, l.StartTicks) {
			continue
		}
		adapters++
		if l.Mode == "local" {
			local++
		}
	}
	return local, adapters
}

// countLiveLocalLeasesFor 只数同一 agent 类别的本地租约：名额是分开算的。
func countLiveLocalLeasesFor(lf *leasesFile, cls string) int {
	n := 0
	for _, l := range lf.Leases {
		if l.Mode != "local" || l.Agent != cls {
			continue
		}
		if pidAlive(l.PID, l.StartTicks) {
			n++
		}
	}
	return n
}

// pinLocalOverflowAllowed 判断 pin:local 在名额不足时能否强行落地。
//
// 判据是 cgroup 硬上限而不是 high 水位：high 只让内核节流（慢），
// 越过 max 才真的会 OOM 杀进程。没有硬上限时退回宿主可用内存判断；
// 两个数都拿不到就保守拒绝，交回原有排队/失败路径。
//
// 2026-11-26 修复：cgroup 读不到时 MaxMB 是假的 0，以前会落到 MemAvailable
// 分支——那本身不算错，但必须显式写出来，且不能让"读不到"被误读成
// "没有上限"。这里用 Readable() 区分：读不到就只用宿主内存这一条账。
func pinLocalOverflowAllowed(pol Policy, usage LocalUsage, localCost int64) bool {
	if pol.Local.PinOverflowMax != nil && !*pol.Local.PinOverflowMax {
		return false
	}
	if usage.Cgroup.Readable() {
		if max := usage.Cgroup.MaxMB; max > 0 {
			return usage.Cgroup.CurrentMB+localCost <= max
		}
	}
	// cgroup 没有硬上限（或读不到）：退回宿主可用内存。拿不到就拒绝。
	if usage.MemAvailMB <= 0 {
		return false
	}
	return usage.MemAvailMB > localCost
}

func findCandidate(cs []Candidate, name string) (Candidate, bool) {
	for _, c := range cs {
		if backendname.Equal(c.Name, name) {
			return c, true
		}
	}
	return Candidate{}, false
}

// remoteFits 判断执行端是否能立即接一个会话。返回 (可接, 失败码)：
// ""（通过）、"mem_host"（宿主内存）、"mem_cgroup"（cgroup 余量）、
// "load"（负载）、"slots"（会话数满）、"psi"（PSI 压力）、"unhealthy"
// （不健康）、"session"（跑不了会话）。只拆返回值，不改任何阈值（B §3.3）。
//
// 两本账分开算，不能把 reserve 从“已经扣掉 reserve 的 min(headroom)”里
// 再扣一次：
//   - 宿主 MemAvailable：留 Remote.MemReserveMB 给同机其他 workload；
//   - 执行端 cgroup 的 high/max：留 64MB 作为进程启动抖动。
func remoteFits(c Candidate, estMB int64, pol Policy) (bool, string) {
	if !c.Healthy {
		return false, "unhealthy"
	}
	if c.Saturated {
		return false, "slots"
	}
	if !c.CanSession {
		return false, "session"
	}
	hostHeadroom, cgHeadroom := candidateHeadrooms(c)
	need := int64(float64(estMB) * pol.Remote.Safety)
	if hostHeadroom > 0 && (hostHeadroom-pol.Remote.MemReserveMB <= 0 ||
		hostHeadroom-pol.Remote.MemReserveMB < need) {
		return false, "mem_host"
	}
	if cgHeadroom >= 0 && (cgHeadroom == 0 || cgHeadroom < need) {
		return false, "mem_cgroup"
	}
	if pol.Remote.MaxLoadPerCPU > 0 && c.CPU > 0 && c.Load1 > float64(c.CPU)*pol.Remote.MaxLoadPerCPU {
		return false, "load"
	}
	if c.MaxSessions > 0 && c.Sessions >= int64(c.MaxSessions) {
		return false, "slots"
	}
	if pol.Local.PressureFullLimit > 0 && c.PressureFull10 > pol.Local.PressureFullLimit {
		return false, "psi"
	}
	return true, ""
}

// remoteFitsCode 把 remoteFits 的失败码映射为 waitReason（B §3.3）。
func remoteFitsCode(code string) string {
	switch code {
	case "mem_host", "mem_cgroup":
		return WaitReasonResourcePressureMem
	case "load":
		return WaitReasonResourcePressureCPU
	case "slots":
		return WaitReasonExecutionSlot
	case "psi":
		return WaitReasonResourcePressurePsi
	case "unhealthy":
		return WaitReasonBackendUnhealthy
	case "session":
		return WaitReasonAgentUnsupported
	default:
		return ""
	}
}

func candidateHeadrooms(c Candidate) (host, cg int64) {
	host = c.MemAvailMB
	// 执行端没读到自己的 cgroup 时，mem_working_mb 是不可信的 0；此时
	// 用 high/max 减它会把余量算成"满额"，等于把"未知"当成"无约束"。
	// 返回 -1 让 remoteFits 跳过 cgroup 那道闸，只按宿主 MemAvailable 判。
	if !c.CgroupKnown || (c.MemHighMB <= 0 && c.MemMaxMB <= 0) {
		return host, -1
	}
	switch {
	case c.MemHighMB > 0:
		cg = c.MemHighMB - c.MemWorkingMB
	case c.MemMaxMB > 0:
		cg = c.MemMaxMB - c.MemWorkingMB
	}
	if cg < 0 {
		cg = 0
	}
	return host, cg
}

// localMemFits 用真实余量判断能否再放一个本地会话：未知水位（<0）不设上限，
// 实测 0 表示已耗尽，其余要求余量 >= 需求。
// localBudgetCheck 计算加权 MB 与 CPU 核预算 usage，并返回是否超限的
// 等待原因码。0 表示对应预算不限；权重缺省时 MB 用 AgentCostMB，CPU 用 1 核。
func localBudgetCheck(pol Policy, lf *leasesFile, usage LocalUsage, cls string, localCostMB int64, resume bool, now time.Time) (int64, float64, string) {
	weightMB := func(agent string) int64 {
		agent = Class(agent)
		if v := pol.Local.AgentWeightMB[agent]; v > 0 {
			return v
		}
		if v := pol.Local.AgentCostMB[agent]; v > 0 {
			return v
		}
		return pol.localCost(agent)
	}
	cpuCores := func(agent string) float64 {
		agent = Class(agent)
		if v, ok := pol.Local.AgentCPUCores[agent]; ok && v >= 0 {
			return v
		}
		return 1
	}
	reqMB := weightMB(cls)
	if reqMB <= 0 {
		reqMB = localCostMB
	}
	if resume && pol.Local.ResumeCostMB > 0 {
		reqMB = pol.Local.ResumeCostMB
	}
	totalMB := reqMB
	totalCPU := cpuCores(cls)
	for _, l := range lf.Leases {
		if !pidAlive(l.PID, l.StartTicks) {
			continue
		}
		if l.Mode == "local" {
			cost := l.EstLocalMB
			if cost <= 0 {
				cost = weightMB(l.Agent)
			}
			totalMB += cost
			totalCPU += cpuCores(l.Agent)
		}
	}
	totalCPU += pol.Local.AdapterCPUCores * float64(usage.AdapterCount)
	if pol.Local.MaxLocalMB > 0 && totalMB > pol.Local.MaxLocalMB {
		return totalMB, totalCPU, WaitReasonResourcePressureMem
	}
	if pol.Local.MaxLocalCPUCores > 0 && totalCPU > pol.Local.MaxLocalCPUCores {
		return totalMB, totalCPU, WaitReasonResourcePressureCPU
	}
	return totalMB, totalCPU, ""
}

func localMemFits(headroomMB, needMB int64) bool {
	if headroomMB < 0 {
		return true
	}
	if headroomMB == 0 {
		return false
	}
	return headroomMB >= needMB
}

// adapterBudgetPrefix 是"本机 adapter 预算不够"这类拒绝原因的稳定前缀。
// 消费方（queueReason、面板、日志检索）靠它把"本地没余量"和"后端不可用"分开。
const adapterBudgetPrefix = "local adapter budget"

// adapterBudgetWhy 说明"本机连一个 adapter 都摆不下"的具体原因；返回空串表示放得下。
//
// 只看内存：余量不足，或 PSI 压力过高。adapter 个数不再是拒绝原因——
// 2026-11-24 事故里 6 个远端会话（每个 acp-remote 实际 RSS 约 3MB）就把
// max_local_adapters=4 顶满，内置会话被堵死，但 headroom 仍有 423MB。
// 原因串会进日志、面板和 `bridge sched why`，所以带上数字。
func adapterBudgetWhy(headroomMB, needMB int64, pressureHigh bool, pressureFull10 float64) string {
	var parts []string
	if pressureHigh {
		parts = append(parts, fmt.Sprintf("PSI full10 %.1f", pressureFull10))
	}
	if headroomMB == 0 {
		parts = append(parts, "headroom 0MB (exhausted)")
	} else if headroomMB > 0 && headroomMB < needMB {
		parts = append(parts, fmt.Sprintf("headroom %dMB < need %dMB", headroomMB, needMB))
	}
	if len(parts) == 0 {
		return ""
	}
	return adapterBudgetPrefix + " (" + strings.Join(parts, ", ") + ")"
}

// candidateAdmission 是远端准入的唯一入口：通用资源 + Colab 租约策略。
// 返回 (可接, 原因码, 拒绝原因)。原因会进日志/面板，不能只返回 bool；
// 原因码是 B §3.1 的 waitReason 枚举，详情串保持原样（逐字不动）。
func (m *Manager) candidateAdmission(c Candidate, remoteAllowed bool, estMB int64,
	adapterFits bool, adapterCode, adapterWhy string, now time.Time) (bool, string, string) {
	// remoteFits 是纯计算，提前算好不影响 switch 的检查顺序。
	fit, fcode := remoteFits(c, estMB, m.Policy)
	switch {
	case !remoteAllowed:
		return false, WaitReasonRemoteDisabled, "remote disabled"
	case !c.CanAgent:
		return false, WaitReasonAgentUnsupported, "agent unsupported"
	case !c.CanSession:
		return false, WaitReasonAgentUnsupported, "session unsupported"
	case !adapterFits:
		if adapterWhy == "" {
			adapterWhy = adapterBudgetPrefix
		}
		if adapterCode == "" {
			adapterCode = WaitReasonAdapterBudget
		}
		return false, adapterCode, adapterWhy
	}
	// ROOTFIX-L2：relay 已判死的执行端立刻停止新绑定（不等健康轮询）。
	// 放在 unhealthy 之前：死掉的执行端通常也探不通，但“dead”是更准确的
	// 原因（rejected 文案会进 codeg 的 waitReason，运维一眼能看出不是网络抖动）。
	// 通用行已把租约交棒给具名槽位时，旧名字的标记不算数；按接棒者判死。
	deadCheck := c.Name
	if rebound, ok := m.LiveRebindLease(c, now); ok {
		deadCheck = rebound.Backend
	}
	if mark, dead := m.ExecutorDead(deadCheck, now); dead {
		return false, WaitReasonBackendUnhealthy, DeadReason(mark)
	}
	switch {
	case !c.Healthy:
		return false, WaitReasonBackendUnhealthy, "unhealthy"
	case c.Saturated:
		return false, WaitReasonExecutionSlot, "saturated"
	case !fit:
		return false, remoteFitsCode(fcode), "resource"
	}
	// resident 排空（offboard 的第一步）：只停新会话，已有 affinity 的接续
	// 不受影响（fitForAffinity 不查这里），与 leased 的 manual drain 同语义。
	// 排空开关借 colab-control.json（按后端名键控，与租约无关），leased
	// 候选的排空仍走下面的 ColabAdmission，这里只补 resident 分支。
	if c.IsResidentRuntime() && m.Colab != nil {
		if ctl, ok := m.Colab.Control[c.Name]; ok && ctl.DrainUntil > now.Unix() {
			reason := strings.TrimSpace(ctl.Reason)
			if reason == "" {
				reason = "manual"
			}
			return false, WaitReasonLeaseDraining, "resident drain: " + reason + "（" +
				shortDuration(ctl.DrainUntil-now.Unix()) + " left）"
		}
	}
	if c.IsLeasedRuntime() {
		adm := m.ColabAdmission(c, now)
		if !adm.Admitted {
			return false, adm.Code, adm.Reason
		}
	} else if c.IsResidentRuntime() && m.Colab != nil {
		// 常驻候选连续溢出/连不上：降级等待冷却/半开探测，不杀在跑会话。
		if code, reason := m.residentBlockedReason(c, now); reason != "" {
			return false, code, reason
		}
	}
	return true, WaitReasonOK, ""
}

// residentBlockedReason 统一常驻候选的冷却/溢出判定：准入与 affinity
// 接续共用同一套账本，避免“写入了失败计数但没人读”的假退避。
func (m *Manager) residentBlockedReason(c Candidate, now time.Time) (code, reason string) {
	if m == nil || m.Colab == nil || !c.IsResidentRuntime() {
		return "", ""
	}
	if st := m.OverflowStatusFor(c.Name, c.RuntimeID, now); st.State == OverflowStateOpen {
		return WaitReasonMemoryOverflow, overflowDegradeReason("resident overflow", st)
	}
	h := filterHealthForInstance(m.Colab.Health[c.Name], strings.TrimSpace(c.RuntimeID))
	if h.CooldownUntil > now.Unix() {
		left := shortDuration(h.CooldownUntil - now.Unix())
		return WaitReasonCooldown, fmt.Sprintf("resident cooldown: %s left (failures=%d)", left, h.ConsecutiveFailures)
	}
	return "", ""
}

// fitForAffinity 用于"会话本来就该回这里"的场景：通用资源仍然要满足，
// 但 Colab 的"临期/排空"只阻止新会话，不应把已有 affinity 的接续赶走。
func (m *Manager) fitForAffinity(c Candidate, estMB int64, adapterFits bool, now time.Time) bool {
	if !c.Healthy || c.Saturated || !adapterFits {
		return false
	}
	// relay 已判死：原处接续也不可能成功（隧道断了，流全 RST）。返回 false
	// 会让 decide 走 affinity 等待队列，而不是换执行端跑一半的会话。
	// 通用行已重绑定时按接棒者的具名租约判死，旧名字不阻断接续。
	deadCheck := c.Name
	if rebound, ok := m.LiveRebindLease(c, now); ok {
		deadCheck = rebound.Backend
	}
	if _, dead := m.ExecutorDead(deadCheck, now); dead {
		return false
	}
	if fit, _ := remoteFits(c, estMB, m.Policy); !fit {
		return false
	}
	// 租约已经失效/到期（不是临期）时，接续也接不上，按不可用处理。
	// 冷却表示"连续连不上"，affinity 也不该继续撞；等它冷却结束再回默认选路。
	if c.IsLeasedRuntime() {
		adm := m.ColabAdmission(c, now)
		if !adm.Admitted && (adm.Fatal || adm.Health.CooldownUntil > now.Unix()) {
			return false
		}
	} else if c.IsResidentRuntime() && m.Colab != nil {
		if _, reason := m.residentBlockedReason(c, now); reason != "" {
			return false
		}
	}
	return true
}

// rejectReasons 返回每个不可用候选的原因与原因码；可用的不出现。
// 两张表并存：Rejected 是人类可读的自由文本（逐字不动），
// RejectedCode 是 B §3.1 的 waitReason 码。
func (m *Manager) rejectReasons(cs []Candidate, remoteAllowed bool, estMB int64,
	adapterFits bool, adapterCode, adapterWhy string, now time.Time) (map[string]string, map[string]string) {
	var out, codes map[string]string
	for _, c := range cs {
		if ok, code, why := m.candidateAdmission(c, remoteAllowed, estMB, adapterFits, adapterCode, adapterWhy, now); !ok {
			if out == nil {
				out = map[string]string{}
				codes = map[string]string{}
			}
			out[c.Name] = why
			codes[c.Name] = code
		}
	}
	return out, codes
}

// orderIndexWithRebind 返回候选在 routing.order 里的档位；通用类别名
// 命中它当前接棒的具名租约时也返回同一个档位。
func (m *Manager) orderIndexWithRebind(c Candidate, order []string, now time.Time) int {
	for i, name := range order {
		if backendname.Equal(name, c.Name) {
			return i
		}
		if !IsGenericLeaseName(name, c.LeaseKind()) || m == nil || m.Colab == nil {
			continue
		}
		if l, ok := m.Colab.LiveRebindLease(c.LeaseKind(), name, c.RuntimeID, now); ok && l.Backend == c.Name {
			return i
		}
	}
	return -1
}

// rankCandidates 过滤出可用的执行端并排序。
//
//   - Order 非空时即为候选集全集：未列出的远端后端不参与派发；
//     Order 为空时按 backends.json 的 priority 排序（全部参与）。
//   - balance 模式：跳过分层，全体候选按 BalanceMetric 打分
//     （score/sessions/load 三种口径）。
//   - priority 模式 + Order 非空：按 Order 的位置分层，组内按现有
//     candidateScore 排。
//   - priority 模式 + Order 为空：保持现有行为（PreferStable 两层 + 层内打分）。
//
// per-agent 的 Home/Spill 语义在 fallback() 里，与全局 Order 正交：
// Order 只决定“远端候选之间的先后”，不改变“本地优先还是远端优先”；
// local 本身也不是这里的候选（fallback 里单独决策），不受 Order 过滤。
// affinity 与 pin 走 findCandidate 直取，也不经过这里。
func (m *Manager) rankCandidates(cs []Candidate, remoteAllowed bool, estMB int64,
	adapterFits bool, adapterWhy string, now time.Time) []Candidate {
	if !remoteAllowed {
		return nil
	}
	var out []Candidate
	for _, c := range cs {
		if ok, _, _ := m.candidateAdmission(c, remoteAllowed, estMB, adapterFits, WaitReasonAdapterBudget, adapterWhy, now); ok {
			out = append(out, c)
		}
	}
	dynamic := m.Policy.Routing.DynamicEnabled()
	pools := m.Policy.Routing.DynamicPoolsNormalized()
	// Order 非空时即为候选集全集：未列出的远端后端不参与派发。
	// 例外：Order 里的通用类别名（colab）也认它当前接棒的具名租约
	//（colab-i），这样轮转后不必同步改 routing.order，`sched why` 也不会
	// 因为只剩具名槽位而误报 local fallback。
	// 全池动态下 Order 只是权重输入，不做白名单过滤；单池 applied 下只有
	// 池成员豁免白名单（动态发现），非池候选仍受固定序白名单约束。
	if order := m.Policy.Routing.Order; len(order) > 0 && (!dynamic || len(pools) > 0) {
		kept := make([]Candidate, 0, len(out))
		for _, c := range out {
			if dynamic && m.Policy.Routing.DynamicPoolApplied(DynamicSource(c.Kind, c.RuntimeKind), false) {
				kept = append(kept, c)
				continue
			}
			if m.orderIndexWithRebind(c, order, now) >= 0 {
				kept = append(kept, c)
			}
		}
		out = kept
	}
	legacyOrder := func() []Candidate {
		list := append([]Candidate(nil), out...)
		byScore := func(l []Candidate) {
			sort.SliceStable(l, func(i, j int) bool {
				return candidateScore(l[i], estMB, m.Policy) > candidateScore(l[j], estMB, m.Policy)
			})
		}
		if m.Policy.Routing.IsBalance() {
			sort.SliceStable(list, func(i, j int) bool {
				return balanceLess(list[i], list[j], estMB, m.Policy)
			})
			return orderByRuntimeTier(list)
		}
		if order := m.Policy.Routing.Order; len(order) > 0 {
			tierOf := func(c Candidate) int {
				if idx := m.orderIndexWithRebind(c, order, now); idx >= 0 {
					return idx
				}
				return len(order)
			}
			sort.SliceStable(list, func(i, j int) bool {
				ti, tj := tierOf(list[i]), tierOf(list[j])
				if ti != tj {
					return ti < tj
				}
				return candidateScore(list[i], estMB, m.Policy) > candidateScore(list[j], estMB, m.Policy)
			})
			return orderByRuntimeTier(list)
		}
		if m.Policy.Colab.PrefersStable() || m.Policy.Kaggle.PrefersStable() || m.Policy.ModelScope.PrefersStable() {
			var stable, ephemeral []Candidate
			for _, c := range list {
				if c.IsLeasedRuntime() && m.Policy.LeasedRuntime(c.LeaseKind()).PrefersStable() {
					ephemeral = append(ephemeral, c)
				} else {
					stable = append(stable, c)
				}
			}
			byScore(stable)
			byScore(ephemeral)
			return orderByRuntimeTier(append(stable, ephemeral...))
		}
		byScore(list)
		return orderByRuntimeTier(list)
	}
	if !dynamic {
		return legacyOrder()
	}
	legacy := legacyOrder()
	inputs := make([]DynamicInput, 0, len(legacy))
	for i, c := range legacy {
		remaining := int64(-1)
		if c.LeaseExpiresAt > 0 {
			remaining = c.LeaseExpiresAt - now.Unix()
		}
		inputs = append(inputs, DynamicInput{
			Index:           i,
			Name:            c.Name,
			Source:          DynamicSource(c.Kind, c.RuntimeKind),
			Priority:        c.Priority,
			OrderIndex:      m.orderIndexWithRebind(c, m.Policy.Routing.Order, now),
			CPUCores:        c.CPU,
			MemTotalMB:      c.MemTotalMB,
			MemAvailMB:      c.MemAvailMB,
			MemBudgetMB:     cgroupBudget(c),
			Load1:           c.Load1,
			Sessions:        c.Sessions,
			MaxSessions:     c.MaxSessions,
			FreeSessions:    c.FreeSessions,
			EstMB:           estMB,
			LeaseRemainingS: remaining,
			LeaseStartedAt:  c.LeaseStarted,
			Draining:        c.Draining,
			SpawnSuccess:    -1,
		})
	}
	if len(pools) > 0 {
		// 单池 applied：池内动态重排回填 legacy 位置，非池固定序不变；
		// DYN-ROUTE + DYN-APPLIED 真行落日志（此前 decide 路径无决策日志）。
		applied := ApplyDynamicPools(inputs, pools, now.Unix())
		applied.LogApplied(DynamicLogf)
		ordered := make([]Candidate, 0, len(applied.Order))
		for _, idx := range applied.Order {
			ordered = append(ordered, legacy[idx])
		}
		return ordered
	}
	decisions := DynamicDispatchable(RankDynamic(inputs, now.Unix()))
	for _, d := range decisions {
		DynamicLogf("%s", d.Line())
	}
	ordered := make([]Candidate, 0, len(decisions))
	for _, d := range decisions {
		ordered = append(ordered, legacy[d.Input.Index])
	}
	return ordered
}

// orderByRuntimeTier 在既有排序之后做稳定的分级分层：resident > colab >
// kaggle > other。只在至少一个候选带分级时生效，旧执行端（不带
// runtime_kind）保持原来的 score/order 行为。这是常驻优先的最后一层，
// 不推翻 Order/balance 组内已有的顺序。
func orderByRuntimeTier(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	any := false
	for _, c := range cs {
		if strings.TrimSpace(c.RuntimeTier) != "" {
			any = true
			break
		}
	}
	if !any {
		return cs
	}
	sort.SliceStable(cs, func(i, j int) bool {
		return RuntimeTierRank(cs[i].RuntimeTier) < RuntimeTierRank(cs[j].RuntimeTier)
	})
	return cs
}

// routingTier 返回后端在 Order 中的层级；未列出的排最后（Order 长度）。
func routingTier(order []string, name string) int {
	for i, n := range order {
		if backendname.Equal(n, name) {
			return i
		}
	}
	return len(order)
}

// balanceLess 是 balance 模式的比较：score 口径分高者优先，
// sessions 口径占用率低者优先，load 口径每核负载低者优先。
func balanceLess(a, b Candidate, estMB int64, pol Policy) bool {
	switch pol.Routing.BalanceMetric {
	case BalanceMetricSessions:
		return sessionRatio(a) < sessionRatio(b)
	case BalanceMetricLoad:
		return loadPerCPU(a) < loadPerCPU(b)
	default:
		return candidateScore(a, estMB, pol) > candidateScore(b, estMB, pol)
	}
}

// sessionRatio 是会话占用率；不上报上限时退回会话数本身。
func sessionRatio(c Candidate) float64 {
	if c.MaxSessions > 0 {
		return float64(c.Sessions) / float64(c.MaxSessions)
	}
	return float64(c.Sessions)
}

// loadPerCPU 是每核 1 分钟负载；不上报核数时退回原始 Load1。
func loadPerCPU(c Candidate) float64 {
	if c.CPU > 0 {
		return c.Load1 / float64(c.CPU)
	}
	return c.Load1
}

func candidateScore(c Candidate, estMB int64, pol Policy) float64 {
	host, cg := candidateHeadrooms(c)
	usable := host
	if host > 0 {
		usable = host - pol.Remote.MemReserveMB
	}
	if cg > 0 {
		v := cg
		if usable <= 0 || v < usable {
			usable = v
		}
	}
	ratio := 0.0
	if estMB > 0 && usable > 0 {
		ratio = float64(usable) / float64(estMB)
	}
	load := 0.0
	if c.CPU > 0 {
		load = c.Load1 / float64(c.CPU)
	}
	return ratio - 10*load + float64(c.Priority)/1000
}

func names(cs []Candidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

// SetBackend 在故障转移到另一个后端后更新租约，避免下一次接续回到死后端。
// 租约不存在时是 no-op（observe 模式本来就不写）。
func (m *Manager) SetBackend(key, backend, mode string) error {
	if m.Policy.Mode != ModeEnforce {
		return nil
	}
	err := m.Store.Update(func(lf *leasesFile) error {
		l, ok := lf.Leases[key]
		if !ok {
			return errNoWrite
		}
		l.Backend = backend
		l.Mode = mode
		l.HeartbeatAt = time.Now().Unix()
		lf.Leases[key] = l
		return nil
	})
	// 故障转移后 affinity 必须跟着走，否则下次 resume 又回到刚失败的后端。
	if err == nil && isSessionKey(key) && backend != "" && !isLocalPin(backend) {
		_ = m.Affinity.UpdateBackend(key, backend, time.Now())
	}
	if err != nil {
		return fmt.Errorf("update lease backend for %s: %w", key, err)
	}
	return nil
}

// SetLocal 标记会话已回落本地（或删除远端租约）。
//
// 这是**自动**回落（执行端连不上/不可恢复），不代表用户不要远端了，所以
// 保留持久 affinity：下次执行端恢复后仍优先回去。显式“钉到本地”走 pin，
// 由 Decide 清掉 affinity。
func (m *Manager) SetLocal(key string) error {
	if m.Policy.Mode != ModeEnforce {
		return nil
	}
	err := m.Store.Update(func(lf *leasesFile) error {
		l, ok := lf.Leases[key]
		if !ok {
			return errNoWrite
		}
		l.Backend = "local"
		l.Mode = "local"
		l.HeartbeatAt = time.Now().Unix()
		lf.Leases[key] = l
		return nil
	})
	if err != nil {
		return fmt.Errorf("mark lease %s local: %w", key, err)
	}
	return nil
}

// Clear 删除一条租约和它的持久 affinity（会话彻底结束/放弃分流）。管理操作，不受 mode 限制。
func (m *Manager) Clear(key string) error {
	err := m.Store.Update(func(lf *leasesFile) error {
		if _, ok := lf.Leases[key]; !ok {
			return errNoWrite
		}
		delete(lf.Leases, key)
		return nil
	})
	if aerr := m.Affinity.Delete(key); err == nil {
		err = aerr
	}
	if err != nil {
		return fmt.Errorf("clear lease %s: %w", key, err)
	}
	return nil
}

// ForgetAffinity 只删除持久 affinity，保留租约（运维手动“别再回这个后端”）。
func (m *Manager) ForgetAffinity(key string) error {
	if err := m.Affinity.Delete(key); err != nil {
		return fmt.Errorf("forget affinity %s: %w", key, err)
	}
	return nil
}

// RememberBackend 把某条会话的亲和落点写回指定执行端（安全兜底/手工修复）。
func (m *Manager) RememberBackend(key, backend string) error {
	if m.Affinity == nil || !isAffinityKey(key) || backend == "" || isLocalPin(backend) {
		return nil
	}
	if err := m.Affinity.Put(Affinity{Key: key, Backend: backend, UpdatedAt: time.Now().Unix()}); err != nil {
		return fmt.Errorf("remember backend %s for %s: %w", backend, key, err)
	}
	return nil
}

// RecordedBackend 直接读落点记录，不走会话键/有效期筛选。
//
// 给 --resume 的兜底用：此时只有 cwd 线索（sid 亲和是空的），而调度侧的
// lookupAffinity 只认 sid: 键（避免按目录把新会话钉死在一台机器上）。
// 这里仅用于"上次这个目录跑在哪"，不回写、不影响选路。
func (m *Manager) RecordedBackend(key string) (Affinity, bool) {
	if m.Affinity == nil || key == "" || !isAffinityKey(key) {
		return Affinity{}, false
	}
	a, ok, err := m.Affinity.Get(key)
	if err != nil || !ok || a.Backend == "" {
		return Affinity{}, false
	}
	return a, true
}

// PruneAffinity 清理过期/超量的 affinity 记录；返回剩余条数。
func (m *Manager) PruneAffinity() (int, error) {
	_, err := m.Affinity.Prune(time.Now(), m.Policy.Affinity.TTL(), m.Policy.Affinity.MaxEntries, "")
	list, lerr := m.Affinity.List()
	if err == nil {
		err = lerr
	}
	if err != nil {
		return len(list), fmt.Errorf("prune affinity: %w", err)
	}
	return len(list), nil
}

// Has 报告某个 key 是否还有租约或持久 affinity（CLI 用来避免“清了个不存在的东西
// 还报成功”）。
func (m *Manager) Has(key string) bool {
	if list, _, err := m.Store.Snapshot(); err == nil {
		for _, l := range list {
			if l.Key == key {
				return true
			}
		}
	}
	return m.HasAffinity(key)
}

// HasAffinity 是原始存在性检查：不过滤 TTL/策略开关，供 CLI 的 forget/clear
// 使用（“sched affinity“ 会列出过期记录，forget 必须也能删掉它们）。
func (m *Manager) HasAffinity(key string) bool {
	if m.Affinity == nil {
		return false
	}
	_, ok, _ := m.Affinity.Get(key)
	return ok
}

// AffinityFor 返回某条会话的持久落点；没有或已过期时 ok=false。
func (m *Manager) AffinityFor(key string) (Affinity, bool) {
	req := Request{Key: key, Now: time.Now()}
	a, ok, _ := m.lookupAffinity(req)
	return a, ok
}

// Reap 回收已经不存在的会话租约；返回剩余条数。
func (m *Manager) Reap() (int, error) {
	n := 0
	err := m.Store.Update(func(lf *leasesFile) error {
		reap(lf, time.Now())
		n = len(lf.Leases)
		return nil
	})
	return n, err
}

// QueueWait 返回本地满/无后端时的建议等待时间。
func (m *Manager) QueueWait() time.Duration {
	s := m.Policy.Remote.QueueWaitS
	if s <= 0 {
		return 0
	}
	return time.Duration(s) * time.Second
}

// WaitFor 返回本次决策的排队等待时间。affinity 排队用更短的窗口：
// 超过它仍不可用就回默认选路（软约束），避免 codeg 的每次重试都卡满
// 完整的 queue_wait_s。Routing.AffinityWaitS>0 时覆盖 Affinity.WaitS。
//
// WaitSeconds 优先：Decide 算好的等待秒数（已按 WaitReason 绑定冷却剩余/
// warm 就绪，见 queueWaitSeconds）直接采用；没带的旧决策（例如调用方现造
// 的 Decision{Mode: queue}）仍按原来的规则算，避免等待被意外缩短成 0。
func (m *Manager) WaitFor(d Decision) time.Duration {
	if d.WaitSeconds > 0 {
		return time.Duration(d.WaitSeconds) * time.Second
	}
	if strings.Contains(d.Reason, "affinity:") {
		return time.Duration(m.affinityWaitSeconds()) * time.Second
	}
	return m.QueueWait()
}

// affinityWaitSeconds 返回 affinity 排队的等待秒数：Routing.AffinityWaitS
// 覆盖 Affinity.WaitS；两者都未设时默认 15s（与 WaitFor 的旧行为一致）。
func (m *Manager) affinityWaitSeconds() int {
	if m.Policy.Routing.AffinityWaitS > 0 {
		return m.Policy.Routing.AffinityWaitS
	}
	if m.Policy.Affinity.WaitS > 0 {
		return m.Policy.Affinity.WaitS
	}
	return 15
}

// Status 汇总给 CLI/面板用。
type Status struct {
	Policy       Policy
	Usage        LocalUsage
	Leases       []Lease
	Affinities   []Affinity
	AffinityPath string
	HeadroomMB   int64
	// Admission 是平台期账本 + 唤醒令牌桶快照（HIB-SCHED-ACCT）。
	Admission AdmissionStatus
	Now       int64
}

// Status 返回当前策略、画像与租约快照。
func (m *Manager) Status() Status {
	u := m.usage()
	list, ts, err := m.Store.Snapshot()
	if err != nil {
		list = nil
	}
	var affs []Affinity
	affPath := ""
	if m.Affinity != nil {
		affPath = m.Affinity.Path()
		affs, _ = m.Affinity.List()
	}
	return m.makeStatus(u, list, affs, affPath, ts)
}

// ObserveStatus is the read-only counterpart of Status for observers. The two
// errors describe the lease and affinity files independently; a valid empty
// file returns zero rows and a nil error.
func (m *Manager) ObserveStatus() (Status, error, error) {
	list, leaseErr := m.Store.Observe()
	var affs []Affinity
	var affErr error
	var affPath string
	if m.Affinity != nil {
		affPath = m.Affinity.Path()
		affs, affErr = m.Affinity.Observe()
	}
	return m.makeStatus(m.usage(), list, affs, affPath, time.Now().Unix()), leaseErr, affErr
}

func (m *Manager) makeStatus(u LocalUsage, list []Lease, affs []Affinity, affPath string, ts int64) Status {
	return Status{
		Policy:       m.Policy,
		Usage:        u,
		Leases:       list,
		Affinities:   affs,
		AffinityPath: affPath,
		HeadroomMB:   u.HeadroomMB(m.Policy.Local.MemReserveMB),
		Admission:    m.admissionStatusFor(u, time.Now()),
		Now:          ts,
	}
}
