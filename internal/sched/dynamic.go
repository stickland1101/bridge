package sched

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
)

// 动态执行端路由（DYNAMIC-EXECUTOR-ROUTING）。
//
// routing.order / priority 只是**权重输入**，不是候选集白名单：候选集来自
// 当前真实接入的执行端（backends.json 列出、健康探测在线），新执行端接入
// 自动进入候选，下线自动退出，无需改 order。打分只使用执行端自报或控制面
// 已有的实测字段；缺字段标 UNKNOWN 并小幅降权，绝不排除、也不猜数字。
//
// 开关：RoutingPolicy.Dynamic（默认 false）或环境变量
// BRIDGE_ROUTING_DYNAMIC=1/0（显式覆盖，用于灰度与逃生）。关闭时调用方走
// 完全旧的 order/priority 逻辑，行为逐字不变。

// 动态输入来源类型。
const (
	DynamicSourceResident  = "resident"
	DynamicSourceLocal     = "local"
	DynamicSourceInstaBox  = "instabox"
	DynamicSourceUnknown   = "unknown"
	DynamicUnknownValueS   = "UNKNOWN"
	dynamicUnknownPenalty  = 0.10
	dynamicUnknownMaxPenal = 3
)

// cgroupBudget 是 sched 候选用 cgroup 余量：与 router.cgroupHeadroom 同口径，
// 未知（旧执行端未报 cgroup 或一个限制都没设）返回 0，表示“没有约束”。
func cgroupBudget(c Candidate) int64 {
	if !c.CgroupKnown {
		return 0
	}
	var limit int64
	switch {
	case c.MemHighMB > 0:
		limit = c.MemHighMB
	case c.MemMaxMB > 0:
		limit = c.MemMaxMB
	default:
		return 0
	}
	v := limit - c.MemWorkingMB
	if v < 0 {
		v = 0
	}
	return v
}

// DynamicSource 把执行端 kind/runtime kind 归一成来源类型：
// 常驻机器（云服务器/云电脑）是 resident，Colab/Kaggle/ModelScope 是租约。
func DynamicSource(kind, runtimeKind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" || k == "leased" {
		k = strings.ToLower(strings.TrimSpace(runtimeKind))
	}
	switch k {
	case "colab", "kaggle", "modelscope", DynamicSourceInstaBox:
		return k
	case "", "resident", "plain":
		return DynamicSourceResident
	default:
		return k
	}
}

// IsLeasedDynamicSource 报告来源是否是带 TTL 的租约执行端。
func IsLeasedDynamicSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "colab", "kaggle", "modelscope", DynamicSourceInstaBox:
		return true
	}
	return false
}

// DynamicInput 是一台执行端在一次选路时的可解释输入快照。
// 零值字段代表“控制面/执行端没报”，打分时标 UNKNOWN，不当成 0 资源。
type DynamicInput struct {
	Index int // 调用方下标，排序后原样带回，便于把决策映射回原候选
	Name  string
	// Source 是 resident / colab / kaggle / modelscope / local / 其它。
	Source string
	Local  bool

	// 配置输入：只作权重，不作白名单。
	Priority   int
	OrderIndex int // routing.order 中的位置；-1=未列出
	Wanted     bool

	// 资源：执行端实时自报。
	CPUCores   int
	MemTotalMB int64
	MemAvailMB int64
	// MemBudgetMB 是 cgroup 余量（有则与 MemAvailMB 取小）。
	MemBudgetMB  int64
	Load1        float64
	Sessions     int64
	MaxSessions  int
	FreeSessions int
	EstMB        int64

	// 稳定性。
	UptimeS         int
	LeaseRemainingS int64 // <0=未知/无常驻租约；>=0 是剩余秒数
	LeaseStartedAt  int64
	Draining        bool
	Failures        int
	CooldownUntil   int64   // unix 秒；0=无冷却
	SpawnSuccess    float64 // 0..1；<0=UNKNOWN

	// 能力。
	OS          string
	EnvTier     string
	AdapterFits bool
}

// DynamicDecision 是一台执行端的打分结果：总分 + 分项权重 + 输入摘要 +
// UNKNOWN/降权原因。Line 的输出是稳定 key=value 单行，便于日志检索与回放。
type DynamicDecision struct {
	Input DynamicInput

	Score      float64
	Resource   float64
	Stability  float64
	Capability float64
	PriorityW  float64
	OrderW     float64
	WantW      float64
	UnknownPen float64

	Unknown    []string
	Downweight []string
	Why        []string
}

// DynamicEnabled 报告本次选路是否启用动态候选/打分。环境变量显式覆盖配置，
// 让灰度与逃生不需要改 sched.json：BRIDGE_ROUTING_DYNAMIC=0 立即回到旧逻辑。
func (r RoutingPolicy) DynamicEnabled() bool {
	if v, ok := os.LookupEnv("BRIDGE_ROUTING_DYNAMIC"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "0", "false", "off", "no":
			return false
		case "1", "true", "on", "yes":
			return true
		}
	}
	return r.Dynamic != nil && *r.Dynamic
}

// RankDynamic 对全部候选打分并降序排列。它不做准入/排除：调用方先过健康、
// 槽位、内存、路径等硬门，这里只在可用候选之间排序。
func RankDynamic(inputs []DynamicInput, now int64) []DynamicDecision {
	out := make([]DynamicDecision, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, scoreDynamic(in, now))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Input.Index < out[j].Input.Index
	})
	return out
}

func scoreDynamic(in DynamicInput, now int64) DynamicDecision {
	d := DynamicDecision{Input: in}
	unknown := func(field string) { d.Unknown = append(d.Unknown, field) }
	down := func(reason string) { d.Downweight = append(d.Downweight, reason) }
	why := func(format string, a ...any) { d.Why = append(d.Why, fmt.Sprintf(format, a...)) }

	// 资源：内存余量（有 EstMB 时按“能装几个”，否则按 GiB 规模）；
	// cgroup 余量有值时与宿主余量取小。CPU 只作小权重，负载是惩罚。
	memAvail := in.MemAvailMB
	if in.MemBudgetMB > 0 && (memAvail <= 0 || in.MemBudgetMB < memAvail) {
		memAvail = in.MemBudgetMB
	}
	switch {
	case memAvail > 0 && in.EstMB > 0:
		d.Resource += math.Min(4, float64(memAvail)/float64(in.EstMB))
		why("mem=%dMB/est=%dMB", memAvail, in.EstMB)
	case memAvail > 0:
		d.Resource += math.Min(4, float64(memAvail)/1024)
		why("mem_avail=%dMB", memAvail)
	default:
		unknown("mem_avail")
	}
	if in.CPUCores > 0 {
		d.Resource += math.Min(3, float64(in.CPUCores)) * 0.25
		why("cpu=%d", in.CPUCores)
	} else {
		unknown("cpu")
	}
	if in.CPUCores > 0 && in.Load1 >= 0 {
		d.Resource -= math.Min(2, in.Load1/float64(in.CPUCores))
		why("load1=%.2f", in.Load1)
	} else if in.Load1 > 0 {
		unknown("load1")
	}
	switch {
	case in.MaxSessions > 0:
		idle := 1 - float64(in.Sessions)/float64(in.MaxSessions)
		d.Resource += 2 * idle
		why("sessions=%d/%d", in.Sessions, in.MaxSessions)
	case in.FreeSessions > 0:
		d.Resource += math.Min(2, float64(in.FreeSessions)/4)
		why("free_sessions=%d", in.FreeSessions)
	default:
		// 0=不限：没有上限字段不代表满载，标 UNKNOWN，不设固定帽。
		unknown("slots")
	}

	// 稳定性：常驻机器天然更稳；租约看剩余寿命与排空；失败/冷却来自实测。
	switch {
	case in.Local:
		d.Stability += 1.0
		why("local")
	case in.Source == DynamicSourceResident:
		d.Stability += 2.5
		why("resident")
	case IsLeasedDynamicSource(in.Source):
		if in.Draining {
			d.Stability -= 6
			down("lease_draining")
		}
		switch {
		case in.LeaseRemainingS < 0:
			unknown("lease_remaining")
		case in.LeaseRemainingS < 900:
			d.Stability -= 4
			down("lease_near_expiry")
			why("lease_remaining=%ds", in.LeaseRemainingS)
		case in.LeaseRemainingS < 3600:
			d.Stability -= 1
			down("lease_short")
			why("lease_remaining=%ds", in.LeaseRemainingS)
		default:
			d.Stability += 0.5
			why("lease_remaining=%ds", in.LeaseRemainingS)
		}
	default:
		unknown("source")
	}
	if in.UptimeS > 0 {
		d.Stability += math.Min(1.5, float64(in.UptimeS)/7200)
		why("uptime=%ds", in.UptimeS)
	} else {
		unknown("uptime")
	}
	if in.Failures > 0 {
		d.Stability -= math.Min(3, float64(in.Failures))
		down("recent_failures")
		why("failures=%d", in.Failures)
	}
	if in.CooldownUntil > now {
		d.Stability -= 3
		down("cooldown")
		why("cooldown_until=%d", in.CooldownUntil)
	}
	if in.SpawnSuccess >= 0 {
		d.Stability += (in.SpawnSuccess - 0.5) * 2
		why("spawn_success=%.2f", in.SpawnSuccess)
	} else {
		unknown("spawn_success")
	}

	// 能力：路径/OS 硬门在调用方做；这里只给未知字段一个小降权。
	switch {
	case strings.TrimSpace(in.OS) != "":
		d.Capability += 0.1
		why("os=%s", in.OS)
	default:
		unknown("os")
	}
	if !in.AdapterFits {
		d.Capability -= 0.2
		down("adapter_path_unverified")
	}

	// 配置只作权重：priority 千分位、order 每档 -0.05、显式 want +0.35。
	d.PriorityW = float64(in.Priority) / 1000
	if in.OrderIndex >= 0 {
		d.OrderW = -0.05 * float64(in.OrderIndex)
		why("order_index=%d", in.OrderIndex)
	}
	if in.Wanted {
		d.WantW = 0.35
		why("wanted")
	}

	n := len(d.Unknown)
	if n > dynamicUnknownMaxPenal {
		n = dynamicUnknownMaxPenal
	}
	d.UnknownPen = -dynamicUnknownPenalty * float64(n)
	d.Score = d.Resource + d.Stability + d.Capability + d.PriorityW + d.OrderW + d.WantW + d.UnknownPen
	return d
}

// Line 输出可解释决策行。UNKNOWN 字段与降权原因都显式列出，禁止把未知当 0。
func (d DynamicDecision) Line() string {
	in := d.Input
	src := in.Source
	if src == "" {
		src = DynamicSourceUnknown
	}
	lease := DynamicUnknownValueS
	if in.LeaseRemainingS >= 0 {
		lease = fmt.Sprintf("%ds", in.LeaseRemainingS)
	}
	spawn := DynamicUnknownValueS
	if in.SpawnSuccess >= 0 {
		spawn = fmt.Sprintf("%.2f", in.SpawnSuccess)
	}
	slots := fmt.Sprintf("%d/%d", in.Sessions, in.MaxSessions)
	if in.MaxSessions <= 0 {
		// 0=不限，不能把 0 显示成“0 个上限”。
		slots = fmt.Sprintf("%d/∞", in.Sessions)
	}
	unknown := "-"
	if len(d.Unknown) > 0 {
		unknown = strings.Join(d.Unknown, ",")
	}
	down := "-"
	if len(d.Downweight) > 0 {
		down = strings.Join(d.Downweight, ",")
	}
	return fmt.Sprintf("DYN-ROUTE candidate=%s source=%s score=%.3f resource=%.3f stability=%.3f capability=%.3f priority=%.3f order=%.3f want=%.3f unknown_penalty=%.3f inputs=[cpu=%d mem_total=%dMB mem_avail=%dMB mem_budget=%dMB load1=%.2f sessions=%s free_sessions=%d uptime=%ds lease_remaining=%s failures=%d cooldown_until=%d spawn_success=%s os=%q] unknown=[%s] downweight=[%s]",
		in.Name, src, d.Score, d.Resource, d.Stability, d.Capability, d.PriorityW, d.OrderW, d.WantW, d.UnknownPen,
		in.CPUCores, in.MemTotalMB, in.MemAvailMB, in.MemBudgetMB, in.Load1, slots,
		in.FreeSessions, in.UptimeS, lease, in.Failures, in.CooldownUntil, spawn,
		in.OS, unknown, down)
}

// DynamicNames 返回决策顺序里的候选名（测试/日志用）。
func DynamicNames(ds []DynamicDecision) []string {
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Input.Name)
	}
	return out
}
