// Package sched 决定“一条 agent 会话现在应该在本机还是执行端运行”。
//
// 它不常驻：shim 与 claude wrapper 在会话启动时调用同一个库，跨进程状态
// 放在一个 0600 的 leases.json 里，用 flock 串行化。这样控制面上不需要
// 新增守护进程，也不会出现多个“大脑”各自决策。
//
// 边界：
//   - 只决定新建/接续时在哪跑，不迁移正在运行的进程；
//   - 只对经过 shim/wrapper 的 agent 有强制力；其他 agent 只能观测/告警；
//   - 本机名额按“本地 CLI + 本地 adapter”分别记账：远端会话仍会在控制面
//     留一个 node adapter，不能被忽略。
package sched

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
)

// Mode 是调度总开关。
const (
	ModeOff     = "off"     // 完全退回旧行为
	ModeObserve = "observe" // 只记录“会怎么选”，不改变选路
	ModeEnforce = "enforce" // 执行决策
)

// AgentPolicy 是单个 agent 类型的默认落点。
type AgentPolicy struct {
	Home       string `json:"home"`        // local | remote
	Spill      string `json:"spill"`       // remote | local | none
	RemoteMode string `json:"remote_mode"` // autonomous | transparent | none
}

// LocalPolicy 是控制面本机的预算。
type LocalPolicy struct {
	// CgroupPath 是可选覆盖：留空（推荐）时按 /proc/self/cgroup + mountinfo
	// 动态解析当前进程所属的 cgroup。**不要写死 scope id**——systemd 的
	// codeg.service 或 docker 的 docker-<id>.scope 会随重启变化，写死会指向
	// 一个不存在的路径，读出来是全 0 的假象（2026-11-26 事故）。
	// 显式给出的路径不存在时也自动回退到动态解析，并在 sched status 里提示。
	CgroupPath string `json:"cgroup"`
	// MemReserveMB 是留给 codeg/web/OS 的余量；从 MemAvailable 里扣。
	MemReserveMB int64 `json:"mem_reserve_mb"`
	// SafetyMB 是每次准入额外留的缓冲。
	SafetyMB int64 `json:"safety_mb"`
	// MaxLocalCLI 是本地 agent CLI 名额（“本地只留一个”）。
	MaxLocalCLI int `json:"max_local_cli"`
	// MaxLocalMB 是本地加权 MB 预算（按租约成本/AgentCostMB 求和，而非个数）；
	// 0 表示不限。预算为显式配置，默认不设自设上限。
	MaxLocalMB int64 `json:"max_local_mb"`
	// AgentWeightMB 是加权预算里每个 agent 类别的 MB 权重；缺省回落到
	// AgentCostMB/默认本地成本。
	AgentWeightMB map[string]int64 `json:"agent_weight_mb"`
	// MaxLocalCPUCores 是本地 CPU 核预算：按 lease 的 agent 权重求和，
	// 0 表示不限。
	MaxLocalCPUCores float64 `json:"max_local_cpu_cores"`
	// AgentCPUCores 是每个 agent 类别占用的 CPU 核权重；缺省 1 核。
	AgentCPUCores map[string]float64 `json:"agent_cpu_cores"`
	// AdapterCPUCores 是每个本地 adapter 占用的 CPU 核权重；缺省 0（只看 CLI）。
	AdapterCPUCores float64 `json:"adapter_cpu_cores"`
	// MaxLocalAdapters 已废弃：2026-11-24 起 adapter 预算只看内存（headroom + PSI），
	// 不再按个数限制。字段保留只为兼容旧配置文件；adapter 个数仍会统计进观测。
	MaxLocalAdapters int `json:"max_local_adapters"`
	// AgentCostMB 是 agent 本地 CLI 的预算（含 CLI 自身）。
	AgentCostMB map[string]int64 `json:"agent_cost_mb"`
	// AdapterCostMB 是每个会话本地 adapter 的预算（远端时只算这部分）。
	AdapterCostMB map[string]int64 `json:"adapter_cost_mb"`
	// PressureFullLimit 是 PSI full avg10 的上限（百分比）。超过就拒绝新本地会话。
	PressureFullLimit float64 `json:"pressure_full_limit"`
	// ResumeCostMB 是“恢复会话”在本地追加一个 CLI 的预算。恢复不新增 adapter，
	// 所以只看 CLI 增量；用内存而不是名额约束，避免 codeg 反复重试排队。
	ResumeCostMB   int64 `json:"resume_cost_mb"`
	ResumeSafetyMB int64 `json:"resume_safety_mb"`
	// OverflowNoExecutor：没有任何执行端挂载时，允许超过本地名额回落本地。
	// 这是 P2“空载即失效”的兜底；默认 true。
	OverflowNoExecutor *bool `json:"overflow_no_executor"`
	// PinOverflowMax：pin:local 等不到名额时，只要不越过 cgroup memory.max
	// 就强行落地（high 只节流）。关闭后回到"排队到超时→退出码 1"的旧行为。
	// 默认 true：用户已显式指定本地，让会话死掉比短暂变慢更糟。
	PinOverflowMax *bool `json:"pin_overflow_max"`
}

// RemotePolicy 是执行端的准入预算。
type RemotePolicy struct {
	MemReserveMB  int64   `json:"mem_reserve_mb"`
	Safety        float64 `json:"safety"`
	MaxLoadPerCPU float64 `json:"max_load_per_cpu"`
	QueueWaitS    int     `json:"queue_wait_s"`
	// EstMB 是远端进程的预算；执行端自己的 cgroup 才是硬约束。
	EstMB map[string]int64 `json:"est_mb"`
}

// AffinityPolicy 是“会话上次在哪个执行端”的持久记忆策略。
//
// 它不迁移正在运行的进程，只影响下次新建/接续的选路；默认开启、软约束：
// 目标执行端暂时不可用时先等 wait_s，仍不可用则回默认选路（通常是本地），
// 并把原因写进事件。strict=true 时宁可失败也不悄悄换地方。
type AffinityPolicy struct {
	Enabled    *bool `json:"enabled"`
	TTLHours   int   `json:"ttl_hours"`
	MaxEntries int   `json:"max_entries"`
	WaitS      int   `json:"wait_s"`
	Strict     *bool `json:"strict"`
}

// IsEnabled 默认开启。
func (p AffinityPolicy) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

// IsStrict 默认软约束。
func (p AffinityPolicy) IsStrict() bool { return p.Strict != nil && *p.Strict }

// ColabPolicy 是临时执行端（Colab CPU runtime）的专用准入策略。
//
// Colab 和普通执行端有四个本质差别，通用调度规则看不到：
//  1. 它挂在一个有 TTL 的 runtime 上，到期/被回收时进程会直接消失；
//  2. 一个账号只有一个 runtime 槽位，不能像常驻机器那样横向扩；
//  3. 它只有 2 vCPU，交互型负载放上去只会变慢；
//  4. runtime 换代后，旧的会话文件/上下文可能已经不在了。
//
// 因此这里只做"何时不该把新会话放上去"：租约必须 active、剩余时间要够、
// 必须给应急/接续留槽位、临期排空、连续连不上要冷却、affinity 按租约隔离。
type ColabPolicy struct {
	Enabled      *bool `json:"enabled"`       // 默认 true
	RequireLease *bool `json:"require_lease"` // 默认 true：没有租约元数据就不接新活
	// DrainBeforeS 是"临期排空窗口"：剩余租约时间小于它就不再接新会话。
	DrainBeforeS int `json:"drain_before_s"`
	// MinRemainingS 是接新会话所需的最小剩余时间（比排空窗口更保守）。
	MinRemainingS int `json:"min_remaining_s"`
	// ReserveSlots 是保留的会话槽位数；0 表示不额外预留（默认不设自设保留）。
	ReserveSlots int `json:"reserve_slots"`
	// MaxLoadPerCPU / MaxMemUsedPct 是比通用阈值更保守的 Colab 门槛。
	MaxLoadPerCPU float64 `json:"max_load_per_cpu"`
	MaxMemUsedPct float64 `json:"max_mem_used_pct"`
	// 连续失败达到阈值后冷却 FailureCooldownS；避免反复往上送会话再失败。
	FailureThreshold int `json:"failure_threshold"`
	FailureCooldownS int `json:"failure_cooldown_s"`
	// RotationLeadS 是热轮转的 lead 窗口（秒）：active 剩余时间小于它时，
	// 控制器开始拉 warm（默认 3600，与 colab-lab rotation.json 的 lead_s
	// 一致，即用户拍板的“排空期 1 小时”）。bridge 只用它判断 warm 是否
	// “应已存在”（RotationView.WarmExpected，排障提示），不直接用它拒绝
	// 新会话——排空仍以租约文件的 draining 标志为准；drain_timeout_s
	// 仍是 300s（观察后再放宽），不要把 DrainBeforeS 也改成 3600，
	// 否则轮转前单租约会在到期前 1 小时就无故停接新会话。
	RotationLeadS int `json:"rotation_lead_s"`
	// AffinityScope：lease（默认）表示 runtime 换代即忘掉 affinity；
	// backend 表示沿用原来的"只看后端名"语义。
	AffinityScope string `json:"affinity_scope"`
	// PreferStable 默认 true：只要还有常驻执行端能接，就不把会话优先送到
	// Colab。Colab 是"溢出/保底"层，2 vCPU 且随时可能被回收，不应仅因为
	// 内存数字好看就压过稳定的 agent 后端。
	PreferStable *bool `json:"prefer_stable"`
}

// IsEnabled 默认开启。
func (p ColabPolicy) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

// RequiresLease 默认要求租约元数据。执行端会自报，admin 也会发布租约文件；
// 两者都没有时宁可不接新活，也不要把会话送到一个身份不明的临时机器上。
func (p ColabPolicy) RequiresLease() bool { return p.RequireLease == nil || *p.RequireLease }

// AffinityByLease 默认按租约隔离。
func (p ColabPolicy) AffinityByLease() bool { return p.AffinityScope != "backend" }

// PrefersStable 默认把 Colab 当溢出层，常驻执行端优先。
func (p ColabPolicy) PrefersStable() bool { return p.PreferStable == nil || *p.PreferStable }

// Reserved 返回实际保留的槽位数。
func (p ColabPolicy) Reserved() int {
	if p.ReserveSlots <= 0 {
		return 0
	}
	return p.ReserveSlots
}

// TTL 返回记录有效期。normalize 会把配置里的缺省/非正数填成 168h；
// <=0 只在直接构造 Policy（测试/内部）时表示不过期。
func (p AffinityPolicy) TTL() time.Duration {
	if p.TTLHours <= 0 {
		return 0
	}
	return time.Duration(p.TTLHours) * time.Hour
}

// ReapPolicy 是 codeg 残留 adapter 自动回收策略。
//
// 默认值刻意保守：300s 起步、永远保留最新 1 个 adapter、先 SIGTERM。
// 真正的“活跃”判断来自 codeg-server 的 acp-conn 线程，见 reap.go。
type ReapPolicy struct {
	Enabled    *bool  `json:"enabled"`
	DryRun     bool   `json:"dry_run"`
	MinAgeS    int    `json:"min_age_s"`
	KeepNewest *int   `json:"keep_newest"`
	Scope      string `json:"scope"` // wrapper | tree
	Sigkill    *bool  `json:"sigkill"`
	MaxKills   int    `json:"max_kills"`
	GraceS     int    `json:"grace_s"`

	// 僵尸 acp-conn：adapter 已死但 codeg 线程仍在时，调用 acp_disconnect。
	DisconnectZombies *bool `json:"disconnect_zombies"`
	ZombieMinAgeS     int   `json:"zombie_min_age_s"`

	// 排队超时兜底：adapter 还在、但它拉起的 agent 已退出时断开连接，
	// 停止前端无限重试。QueuedTimeoutS 默认 600s（不低于 120s）。
	// 远端连接不走这条（本地永远没有 agent 进程），改看 adapter IO 静默：
	// RemoteQueuedTimeoutS 默认 1800s（不低于 300s）。
	DisconnectQueued     *bool `json:"disconnect_queued"`
	QueuedTimeoutS       int   `json:"queued_timeout_s"`
	RemoteQueuedTimeoutS int   `json:"remote_queued_timeout_s"`

	// describe 探针残留：连接 connected、adapter 与 agent 都活着，但从未
	// 挂会话且零消耗，占着本地 agent 名额。ProbeMinAgeS 默认 600s（不低于 300s）。
	DisconnectProbes *bool `json:"disconnect_probes"`
	ProbeMinAgeS     int   `json:"probe_min_age_s"`
}

// 分流模式。
const (
	// RoutingModePriority 是执行端优先：按 Order（或 backends.json priority）
	// 分层，层内再按余量/负载打分。
	RoutingModePriority = "priority"
	// RoutingModeBalance 是负载均衡：不分层，全体后端按 BalanceMetric 打分。
	RoutingModeBalance = "balance"
)

// 均衡口径。
const (
	// BalanceMetricScore 沿用 ratio-10*load 的综合分（默认）。
	BalanceMetricScore = "score"
	// BalanceMetricSessions 选会话占用率最低的后端。
	BalanceMetricSessions = "sessions"
	// BalanceMetricLoad 选每核负载最低的后端。
	BalanceMetricLoad = "load"
)

// RoutingPolicy 是“新建/接续会话时在多个执行端之间怎么分流”的策略。
//
// 在线集合的真相源永远是“已挂载 + 健康探测”：backends.json 只列候选，
// 掉线的后端在选路时会被现探测滤掉；这里只决定在线后端之间的先后顺序，
// 不会把会话送给一个已掉线的执行端。
type RoutingPolicy struct {
	// Mode 是分流模式：priority（默认）| balance。
	Mode string `json:"mode"`
	// Order 是优先顺序，如 ["agent","colab","local"]；nil/空表示按
	// backends.json 的 priority 排序（等价于当前 agent>colab>local，
	// 全部后端参与）。Order 非空时即为候选集全集：未列出的后端不参与
	// 派发（也不参与排队）。local 在 sched 的 Home/Spill 语义里是另一条
	// 决策轴，不受 Order 过滤；balance 模式下 local 仍须 IncludeLocal。
	Order []string `json:"order"`
	// IncludeLocal 是 balance 模式下是否把 local 纳入均衡；默认 false
	//（本地只做兜底，不参与均衡）。
	IncludeLocal *bool `json:"include_local"`
	// BalanceMetric 是均衡口径：score（默认）| sessions | load。
	BalanceMetric string `json:"balance_metric"`
	// FailoverOnDrop 是恢复/重连时 affinity 后端离线是否立即换下一个
	// 在线后端而不是排队等它；默认 false（排队等它重连）。
	FailoverOnDrop *bool `json:"failover_on_drop"`
	// AffinityWaitS 是排队等待上限秒数，FailoverOnDrop=false 时生效；
	// 0 表示用 Affinity.WaitS 的现有默认值。
	AffinityWaitS int `json:"affinity_wait_s"`
	// Dynamic 打开动态执行端路由（默认 false，行为与旧逻辑逐字一致）：
	// Order/Priority 只作打分权重，候选集来自当前真实接入的执行端。
	// 环境变量 BRIDGE_ROUTING_DYNAMIC=1/0 可显式覆盖（灰度/逃生）。
	Dynamic *bool `json:"dynamic,omitempty"`
	// UnicomCanary 是 unicom 常驻执行端的单 lane canary 窄门（默认关闭）。
	// 打开后只有配置的唯一 lane 能进 unicom 候选；shadow 有 24h 硬出口。
	// 环境变量 BRIDGE_UNICOM_CANARY=1/0 可显式覆盖（灰度/逃生）。
	UnicomCanary *UnicomCanaryPolicy `json:"unicom_canary,omitempty"`
}

// IsBalance 报告是否为负载均衡模式。
func (r RoutingPolicy) IsBalance() bool { return r.Mode == RoutingModeBalance }

// IncludeLocalEnabled 报告 balance 模式下是否把 local 纳入均衡（默认 false）。
func (r RoutingPolicy) IncludeLocalEnabled() bool {
	return r.IncludeLocal != nil && *r.IncludeLocal
}

// FailoverOnDropEnabled 报告 affinity 后端离线时是否立即故障转移（默认 false）。
func (r RoutingPolicy) FailoverOnDropEnabled() bool {
	return r.FailoverOnDrop != nil && *r.FailoverOnDrop
}

// OrderIndex 返回后端在 Order 中的位置；未列出返回 -1（调用方排最后）。
func (r RoutingPolicy) OrderIndex(name string) int {
	for i, n := range r.Order {
		if backendname.Equal(n, name) {
			return i
		}
	}
	return -1
}

// DynamicPolicy 是动态资源调度期0配置骨架：只描述容量与实测熔断参数，
// 不参与 Decide/Admission。Capacity=0 表示不限；超限值一律由运维显式配置，
// 不从主观估计写死。Breaker 按实测窗口样本/失败比例/冷却配置。
type DynamicPolicy struct {
	Capacity int           `json:"capacity"`
	Breaker  BreakerPolicy `json:"breaker"`
}

// BreakerPolicy 是实测熔断配置骨架（enabled 默认 true）。
type BreakerPolicy struct {
	// Enabled 默认 true（IsEnabled 把 nil 当 true）。用 omitempty：未初始化时
	// 省略而不是输出 null，显式 false/true 仍原样保留。
	Enabled      *bool   `json:"enabled,omitempty"`
	WindowS      int     `json:"window_s"`
	MinSamples   int     `json:"min_samples"`
	FailureRatio float64 `json:"failure_ratio"`
	CooldownS    int     `json:"cooldown_s"`
}

// IsEnabled 默认开启熔断（仅在后续阶段消费，期0不改变行为）。
func (b BreakerPolicy) IsEnabled() bool { return b.Enabled == nil || *b.Enabled }

func defaultDynamicPolicy() DynamicPolicy {
	return DynamicPolicy{
		Capacity: 0,
		Breaker: BreakerPolicy{
			Enabled:      boolPtr(true),
			WindowS:      300,
			MinSamples:   10,
			FailureRatio: 0.5,
			CooldownS:    300,
		},
	}
}

func (d *DynamicPolicy) normalize() {
	def := defaultDynamicPolicy()
	if d.Capacity < 0 {
		d.Capacity = 0
	}
	if d.Breaker.Enabled == nil {
		d.Breaker.Enabled = boolPtr(true)
	}
	if d.Breaker.WindowS <= 0 {
		d.Breaker.WindowS = def.Breaker.WindowS
	}
	if d.Breaker.MinSamples <= 0 {
		d.Breaker.MinSamples = def.Breaker.MinSamples
	}
	if d.Breaker.FailureRatio <= 0 || d.Breaker.FailureRatio > 1 {
		d.Breaker.FailureRatio = def.Breaker.FailureRatio
	}
	if d.Breaker.CooldownS <= 0 {
		d.Breaker.CooldownS = def.Breaker.CooldownS
	}
}

// Policy 是 sched.json 的全部内容。
type Policy struct {
	Mode     string         `json:"mode"`
	Local    LocalPolicy    `json:"local"`
	Remote   RemotePolicy   `json:"remote"`
	Affinity AffinityPolicy `json:"affinity"`
	Colab    ColabPolicy    `json:"colab"`
	// Kaggle / ModelScope 是与 colab 同构的 leased-runtime 段：租约剩余门槛、
	// load/mem 门槛、槽位保留等字段与 ColabPolicy 完全一致，只是作用于各自的
	// 租约文件（kaggle-lease.json / modelscope-lease.json）。缺省时按 colab
	// 同样的默认值补齐（见 normalize）。
	Kaggle     ColabPolicy            `json:"kaggle"`
	ModelScope ColabPolicy            `json:"modelscope"`
	Reap       ReapPolicy             `json:"reap"`
	Agents     map[string]AgentPolicy `json:"agents"`
	// Routing 是多执行端分流策略；零值等价于当前行为（priority + priority 序）。
	Routing RoutingPolicy `json:"routing"`
	// Floor 控制 S5 启用门用的 serviceable 计数口径（默认 colab-only）。
	Floor FloorPolicy `json:"floor"`
	// Plateau 是准入记账平台期化参数（HIB-SCHED-ACCT）。
	// 用指针 + omitempty：没有显式配置时 SavePolicy 不新增字段，
	// 保持既有 sched.json 生成器输出逐字不变；nil 时用内置默认值。
	Plateau *PlateauPolicy `json:"plateau,omitempty"`
	// MemProfile 是 MEM-1 内存画像可配覆盖段（agent 类 × lane 类 p90）。
	// nil 时完全用代码常量播种值（memprofile.go），不改变既有行为。
	MemProfile *MemProfilePolicy `json:"mem_profile,omitempty"`
	// Dynamic 是动态调度期0配置骨架；缺省/旧配置按默认值补齐，
	// capacity=0 不限，breaker 只记录配置不改变选路/准入。
	Dynamic *DynamicPolicy `json:"dynamic,omitempty"`
}

// FloorPolicy 是「服务容量地板」的计数口径。
//
// 默认只数 colab 租约，保持既有 floor 语义不变；打开 IncludeLeasedPools 后
// 把 kaggle/modelscope 的活租约也计入跨池 serviceable（供 S5 启用门使用）。
type FloorPolicy struct {
	IncludeLeasedPools *bool `json:"include_leased_pools"`
}

// IncludesLeasedPools 默认 false：用户启用门未翻前不改动现有 colab-only 计数。
func (f FloorPolicy) IncludesLeasedPools() bool {
	return f.IncludeLeasedPools != nil && *f.IncludeLeasedPools
}

// LeasedRuntime 返回某个 leased-runtime kind 对应的策略段。
// 未知/空 kind 回落到 colab（保持旧行为）。
func (p Policy) LeasedRuntime(kind string) ColabPolicy {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "kaggle":
		return p.Kaggle
	case "modelscope":
		return p.ModelScope
	default:
		return p.Colab
	}
}

// DefaultPath 返回策略文件路径（BRIDGE_SCHED 可覆盖）。
func DefaultPath() string {
	if v := os.Getenv("BRIDGE_SCHED"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/sched.json"
	}
	return filepath.Join(home, ".config", "bridge", "sched.json")
}

// DefaultPolicy 返回保守默认值。默认 observe：先观察，再 enforce。
func DefaultPolicy() Policy {
	return Policy{
		Mode: ModeObserve,
		Local: LocalPolicy{
			// 不预置成本估算/内存/名额闸；显式配置后才参与准入估算。
			OverflowNoExecutor: boolPtr(true),
			PinOverflowMax:     boolPtr(true),
		},
		Remote: RemotePolicy{
			MemReserveMB:  0,
			Safety:        1.0,
			MaxLoadPerCPU: 0,
			QueueWaitS:    30,
		},
		Affinity: AffinityPolicy{
			Enabled: boolPtr(true),
			// TTL/条目/等待默认 0（不设自设上限/等待门）；可显式配置。
			Strict: boolPtr(false),
		},
		Colab:      defaultLeasedPolicy(),
		Kaggle:     defaultLeasedPolicy(),
		ModelScope: defaultLeasedPolicy(),
		Reap: ReapPolicy{
			Enabled:           boolPtr(true),
			DryRun:            false,
			MinAgeS:           300,
			KeepNewest:        intPtr(1),
			Scope:             ReapScopeWrapper,
			Sigkill:           boolPtr(true),
			MaxKills:          0,
			GraceS:            5,
			DisconnectZombies: boolPtr(true),
			ZombieMinAgeS:     120,
			DisconnectQueued:  boolPtr(true),
			QueuedTimeoutS:    600,
			DisconnectProbes:  boolPtr(true),
			ProbeMinAgeS:      600,
		},
		Routing: RoutingPolicy{
			Mode:           RoutingModePriority,
			BalanceMetric:  BalanceMetricScore,
			IncludeLocal:   boolPtr(false),
			FailoverOnDrop: boolPtr(false),
		},
		Floor: FloorPolicy{IncludeLeasedPools: boolPtr(false)},
		Agents: map[string]AgentPolicy{
			"claude": {Home: "local", Spill: "remote", RemoteMode: "autonomous"},
			"pi":     {Home: "remote", Spill: "local", RemoteMode: "transparent"},
			// codex 是 ACP 远端 adapter：本地只占 CLI 120MB + adapter 64MB，
			// 不再套 claude 的 450MB CLI + 200MB safety = 650MB 口径。
			"codex":   {Home: "remote", Spill: "local", RemoteMode: "transparent"},
			"default": {Home: "local", Spill: "none", RemoteMode: "none"},
		},
	}
}

// defaultLeasedPolicy 返回 leased-runtime（colab/kaggle/modelscope）共用默认值。
// 每次返回一份独立的副本，避免三个段共享同一组 *bool 指针。
func defaultLeasedPolicy() ColabPolicy {
	return ColabPolicy{
		Enabled:          boolPtr(true),
		RequireLease:     boolPtr(true),
		DrainBeforeS:     600, // 最后 10 分钟不再接新会话
		MinRemainingS:    900, // 至少还要有 15 分钟
		ReserveSlots:     0,
		MaxLoadPerCPU:    0,
		MaxMemUsedPct:    0,
		FailureThreshold: 2,
		FailureCooldownS: 300,
		AffinityScope:    "lease",
		PreferStable:     boolPtr(true),
	}
}

func boolPtr(v bool) *bool { return &v }

func intPtr(v int) *int { return &v }

// LoadPolicy 读取策略文件；文件不存在时返回默认值，不是错误。
// 部分字段缺失时保留默认值；maps 会整体替换，因此配置里只需写要覆盖的键。
// 调用方需要区分“文件缺失”和“明确配置”时使用 LoadPolicyWithStatus。
func LoadPolicy(path string) (Policy, error) {
	p, _, err := LoadPolicyWithStatus(path)
	return p, err
}

// LoadPolicyWithStatus 读取策略文件，并返回 floor.include_leased_pools
// 是否在文件中被明确配置为布尔值。文件缺失仍沿用 LoadPolicy 的默认策略
// 语义，但 known 为 false，供只读展示层避免把默认值当成用户配置。
func LoadPolicyWithStatus(path string) (Policy, bool, error) {
	p := DefaultPolicy()
	if path == "" {
		return p, false, nil
	}
	// 运维/测试的快速关闭开关：BRIDGE_SCHED=off|0|false。
	switch strings.ToLower(strings.TrimSpace(path)) {
	case "off", "0", "false", "none":
		p.Mode = ModeOff
		return p, false, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		p.normalize()
		return p, false, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return DefaultPolicy(), false, err
	}
	p.normalize()

	var fields struct {
		Floor struct {
			IncludeLeasedPools *bool `json:"include_leased_pools"`
		} `json:"floor"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return DefaultPolicy(), false, err
	}
	return p, fields.Floor.IncludeLeasedPools != nil, nil
}

// SavePolicy 原子落盘策略文件：临时文件 + rename，0600。
// 只做纯写：调用方负责先备份、并用 LoadPolicy 校验一遍再落盘。
func SavePolicy(path string, p Policy) error {
	if path == "" {
		return fmt.Errorf("缺少策略文件路径")
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".sched-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (p *Policy) normalize() {
	switch p.Mode {
	case ModeOff, ModeObserve, ModeEnforce:
	default:
		p.Mode = ModeObserve
	}
	if p.Local.MemReserveMB < 0 {
		p.Local.MemReserveMB = 0
	}
	if p.Local.SafetyMB < 0 {
		p.Local.SafetyMB = 0
	}
	if p.Local.PressureFullLimit < 0 {
		p.Local.PressureFullLimit = 0
	}
	if p.Local.MaxLocalCLI < 0 {
		p.Local.MaxLocalCLI = 0
	}
	if p.Local.MaxLocalMB < 0 {
		p.Local.MaxLocalMB = 0
	}
	if p.Local.MaxLocalCPUCores < 0 {
		p.Local.MaxLocalCPUCores = 0
	}
	if p.Local.AdapterCPUCores < 0 {
		p.Local.AdapterCPUCores = 0
	}
	if p.Local.MaxLocalAdapters < 0 {
		p.Local.MaxLocalAdapters = 0
	}
	if p.Local.ResumeCostMB < 0 {
		p.Local.ResumeCostMB = 0
	}
	if p.Local.ResumeSafetyMB < 0 {
		p.Local.ResumeSafetyMB = 0
	}
	if p.Local.AgentCostMB == nil {
		p.Local.AgentCostMB = map[string]int64{}
	}
	if p.Local.AgentWeightMB == nil {
		p.Local.AgentWeightMB = map[string]int64{}
	}
	if p.Local.AgentCPUCores == nil {
		p.Local.AgentCPUCores = map[string]float64{}
	}
	if p.Local.AdapterCostMB == nil {
		p.Local.AdapterCostMB = map[string]int64{}
	}
	if p.Local.OverflowNoExecutor == nil {
		p.Local.OverflowNoExecutor = boolPtr(true)
	}
	if p.Local.PinOverflowMax == nil {
		p.Local.PinOverflowMax = boolPtr(true)
	}
	if p.Remote.MemReserveMB < 0 {
		p.Remote.MemReserveMB = 0
	}
	if p.Remote.Safety < 1 {
		p.Remote.Safety = 1.0
	}
	if p.Remote.MaxLoadPerCPU < 0 {
		p.Remote.MaxLoadPerCPU = 0
	}
	if p.Remote.EstMB == nil {
		p.Remote.EstMB = map[string]int64{}
	}
	if p.Affinity.Enabled == nil {
		p.Affinity.Enabled = boolPtr(true)
	}
	if p.Affinity.TTLHours < 0 {
		p.Affinity.TTLHours = 0
	}
	if p.Affinity.MaxEntries < 0 {
		p.Affinity.MaxEntries = 0
	}
	if p.Affinity.WaitS < 0 {
		p.Affinity.WaitS = 0
	}
	if p.Affinity.Strict == nil {
		p.Affinity.Strict = boolPtr(false)
	}
	normalizeLeasedPolicy(&p.Colab)
	normalizeLeasedPolicy(&p.Kaggle)
	normalizeLeasedPolicy(&p.ModelScope)
	if p.Plateau != nil {
		p.Plateau.normalize()
	}
	if p.Dynamic != nil {
		p.Dynamic.normalize()
	}
	if p.Reap.Enabled == nil {
		p.Reap.Enabled = boolPtr(true)
	}
	// 保守下限：配置/命令都不能把阈值调到 300s 以下。
	if p.Reap.MinAgeS < 300 {
		p.Reap.MinAgeS = 300
	}
	if p.Reap.KeepNewest == nil {
		p.Reap.KeepNewest = intPtr(1)
	}
	if *p.Reap.KeepNewest < 0 {
		*p.Reap.KeepNewest = 0
	}
	switch p.Reap.Scope {
	case ReapScopeTree:
	default:
		p.Reap.Scope = ReapScopeWrapper
	}
	if p.Reap.Sigkill == nil {
		p.Reap.Sigkill = boolPtr(true)
	}
	if p.Reap.MaxKills < 0 {
		p.Reap.MaxKills = 0
	}
	if p.Reap.GraceS <= 0 {
		p.Reap.GraceS = 5
	}
	if p.Reap.DisconnectZombies == nil {
		p.Reap.DisconnectZombies = boolPtr(true)
	}
	if p.Reap.ZombieMinAgeS < 60 {
		p.Reap.ZombieMinAgeS = 120
	}
	if p.Reap.DisconnectQueued == nil {
		p.Reap.DisconnectQueued = boolPtr(true)
	}
	if p.Reap.QueuedTimeoutS < 120 {
		p.Reap.QueuedTimeoutS = 600
	}
	if p.Reap.DisconnectProbes == nil {
		p.Reap.DisconnectProbes = boolPtr(true)
	}
	if p.Reap.ProbeMinAgeS < 300 {
		p.Reap.ProbeMinAgeS = 600
	}
	// routing：非法值回落默认值（不要静默吞掉——这里是显式纠正，
	// 调用方读回文件时能看到纠正后的值）。
	switch p.Routing.Mode {
	case "", RoutingModePriority:
		p.Routing.Mode = RoutingModePriority
	case RoutingModeBalance:
	default:
		p.Routing.Mode = RoutingModePriority
	}
	switch p.Routing.BalanceMetric {
	case "", BalanceMetricScore:
		p.Routing.BalanceMetric = BalanceMetricScore
	case BalanceMetricSessions, BalanceMetricLoad:
	default:
		p.Routing.BalanceMetric = BalanceMetricScore
	}
	{
		seen := map[string]bool{}
		order := make([]string, 0, len(p.Routing.Order))
		for _, n := range p.Routing.Order {
			n = strings.TrimSpace(n)
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			order = append(order, n)
		}
		p.Routing.Order = order
	}
	if p.Routing.AffinityWaitS < 0 {
		p.Routing.AffinityWaitS = 0
	}
	if p.Agents == nil {
		p.Agents = map[string]AgentPolicy{}
	}
	def := DefaultPolicy()
	for k, v := range def.Agents {
		if _, ok := p.Agents[k]; !ok {
			p.Agents[k] = v
		}
	}
	for k, v := range def.Local.AgentCostMB {
		if _, ok := p.Local.AgentCostMB[k]; !ok {
			p.Local.AgentCostMB[k] = v
		}
	}
	for k, v := range def.Local.AdapterCostMB {
		if _, ok := p.Local.AdapterCostMB[k]; !ok {
			p.Local.AdapterCostMB[k] = v
		}
	}
	for k, v := range def.Remote.EstMB {
		if _, ok := p.Remote.EstMB[k]; !ok {
			p.Remote.EstMB[k] = v
		}
	}
}

// normalizeLeasedPolicy 补齐一段 leased-runtime 策略的默认值。colab/kaggle/
// modelscope 三段同构，共用这一份缺省逻辑。
func normalizeLeasedPolicy(cp *ColabPolicy) {
	if cp.Enabled == nil {
		cp.Enabled = boolPtr(true)
	}
	if cp.RequireLease == nil {
		cp.RequireLease = boolPtr(true)
	}
	if cp.DrainBeforeS <= 0 {
		cp.DrainBeforeS = 600
	}
	if cp.MinRemainingS <= 0 {
		cp.MinRemainingS = 900
	}
	if cp.ReserveSlots < 0 {
		cp.ReserveSlots = 0
	}
	if cp.MaxLoadPerCPU < 0 {
		cp.MaxLoadPerCPU = 0
	}
	if cp.MaxMemUsedPct < 0 {
		cp.MaxMemUsedPct = 0
	}
	if cp.FailureThreshold <= 0 {
		cp.FailureThreshold = 2
	}
	if cp.FailureCooldownS <= 0 {
		cp.FailureCooldownS = 300
	}
	if cp.RotationLeadS <= 0 {
		cp.RotationLeadS = 3600
	}
	switch cp.AffinityScope {
	case "backend":
	default:
		cp.AffinityScope = "lease"
	}
	if cp.PreferStable == nil {
		cp.PreferStable = boolPtr(true)
	}
}

// plateau 返回生效的平台期策略（nil 时补默认值）。
func (p Policy) plateau() PlateauPolicy {
	q := PlateauPolicy{}
	if p.Plateau != nil {
		q = *p.Plateau
	}
	q.normalize()
	return q
}

// PlateauPolicy 返回生效的平台期策略（给 shim/status 用）。
func (p Policy) PlateauPolicy() PlateauPolicy { return p.plateau() }

// EffectiveDynamic 返回生效的动态调度期0策略：未配置时返回默认值
// （capacity=0 不限 + 实测熔断默认参数），不写回 Policy.Dynamic，保证
// 默认 sched.json 序列化仍不出现 dynamic 段。
func (p Policy) EffectiveDynamic() DynamicPolicy {
	d := defaultDynamicPolicy()
	if p.Dynamic != nil {
		d = *p.Dynamic
		d.normalize()
	}
	return d
}

// Class 把 codeg/bridge 里各种 agent 名字归一化成策略键。
func Class(agent string) string {
	a := strings.ToLower(strings.TrimSpace(agent))
	switch {
	case a == "":
		return "default"
	case strings.HasPrefix(a, "claude"):
		return "claude"
	case strings.HasPrefix(a, "codex"):
		return "codex"
	case strings.HasPrefix(a, "pi"):
		return "pi"
	}
	return a
}

func (p Policy) agentPolicy(agent string) AgentPolicy {
	cls := Class(agent)
	if ap, ok := p.Agents[cls]; ok {
		return ap
	}
	if ap, ok := p.Agents["default"]; ok {
		return ap
	}
	return AgentPolicy{Home: "local", Spill: "none", RemoteMode: "none"}
}

func (p Policy) localCost(agent string) int64 {
	return mapCost(p.Local.AgentCostMB, Class(agent))
}

func (p Policy) adapterCost(agent string) int64 {
	return mapCost(p.Local.AdapterCostMB, Class(agent))
}

func (p Policy) remoteCost(agent string) int64 {
	return mapCost(p.Remote.EstMB, Class(agent))
}

// LocalCost/AdapterCost/RemoteCost 是给 shim/wrapper 用的导出版本。
func (p Policy) LocalCost(agent string) int64   { return p.localCost(agent) }
func (p Policy) AdapterCost(agent string) int64 { return p.adapterCost(agent) }
func (p Policy) RemoteCost(agent string) int64  { return p.remoteCost(agent) }

func mapCost(m map[string]int64, cls string) int64 {
	if v, ok := m[cls]; ok && v > 0 {
		return v
	}
	if v, ok := m["default"]; ok && v > 0 {
		return v
	}
	return 0
}
