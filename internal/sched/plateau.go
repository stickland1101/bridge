// 准入记账平台期化（HIB-SCHED-ACCT，休眠-唤醒调度 Phase 2 的 bridge 部分）。
//
// 背景：acp-remote adapter 启动后 1-3 分钟会有一段约 100MB 的内存平台期，
// 之后回落到 9-16MB 稳态。旧准入按稳态估算，一次派发突发里多个平台期重叠
// 就会把 184MB 的 headroom 门打穿。
//
// 本文件只做“账本 + 准入判定”，不改现有队列降级路径与池准入打分：
//   - 适配器年龄 < plateau_window_s 记 plateau_cost_mb，否则记 steady_cost_mb；
//   - 投影可用 = MemAvailable − local.mem_reserve_mb − Σ在途成本；
//   - 准入要求「投影可用 − 本次成本 ≥ headroom_gate_mb」（默认 184MB，
//     与现行 adapter 门限同口径，不随成本模型改动）；
//   - 每 calibrate_interval_s 用实测 RSS 校准一次，采样失败回退记账值并记日志；
//   - 派发与唤醒共用本账本；唤醒额外受持久化令牌桶约束。
//
// 账本的在途项来自 /proc 实时扫描（LocalUsage.Adapters），不依赖调用方
// 显式登记/释放，因此不会因为一次性进程崩溃而泄漏预留。
package sched

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/logx"
)

// 平台期账本的默认参数（均可由 sched.json 的 plateau 段覆盖）。
const (
	DefaultPlateauCostMB      int64 = 0
	DefaultPlateauWindowS           = 180 // 实测相位分类窗口，不用于预设成本
	DefaultSteadyCostMB       int64 = 0
	DefaultHeadroomGateMB     int64 = 0
	DefaultCalibrateIntervalS       = 15
	DefaultWakeRateS                = 0
	DefaultWakeBurst                = 0
)

// 准入拒绝原因码（也用作 waitReason，供日志检索与面板过滤）。
const (
	AdmitReasonPlateauBudget = "plateau_budget"
	AdmitReasonTokenBucket   = "token_bucket"
	AdmitReasonHeadroomGate  = "headroom_gate"
	AdmitReasonCPUBudget     = "cpu_budget"
)

// 准入类别：派发不受令牌桶限制，唤醒受限；两者共用同一账本。
const (
	AdmissionKindDispatch = "dispatch"
	AdmissionKindWake     = "wake"
)

// PlateauPolicy 是 sched.json 的 plateau 段。
type PlateauPolicy struct {
	// Enabled 默认 true；置 false 退回旧口径（只按 adapter_cost_mb 估算）。
	Enabled *bool `json:"enabled"`
	// P：平台期成本（MB）。
	PlateauCostMB int64 `json:"plateau_cost_mb"`
	// W：平台期窗口（秒），年龄 < W 才按 P 计。
	PlateauWindowS int `json:"plateau_window_s"`
	// S：稳态成本（MB）。
	SteadyCostMB int64 `json:"steady_cost_mb"`
	// Headroom 门（MB），默认 184，保持现行口径。
	HeadroomGateMB int64 `json:"headroom_gate_mb"`
	// 以实测 RSS 校准的间隔（秒），默认 15。
	CalibrateIntervalS int `json:"calibrate_interval_s"`
	// 唤醒令牌桶：每 WakeRateS 秒补充 1 个，桶深 WakeBurst。
	WakeRateS int `json:"wake_rate_s"`
	WakeBurst int `json:"wake_burst"`
}

// IsEnabled 默认开启。
func (p PlateauPolicy) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

func (p PlateauPolicy) plateauMB() int64 {
	if p.PlateauCostMB > 0 {
		return p.PlateauCostMB
	}
	return 0
}

func (p PlateauPolicy) steadyMB() int64 {
	if p.SteadyCostMB > 0 {
		return p.SteadyCostMB
	}
	return 0
}

func (p PlateauPolicy) window() time.Duration {
	if p.PlateauWindowS > 0 {
		return time.Duration(p.PlateauWindowS) * time.Second
	}
	return time.Duration(DefaultPlateauWindowS) * time.Second
}

func (p PlateauPolicy) gateMB() int64 {
	if p.HeadroomGateMB > 0 {
		return p.HeadroomGateMB
	}
	return 0
}

func (p PlateauPolicy) calibrateEvery() time.Duration {
	if p.CalibrateIntervalS > 0 {
		return time.Duration(p.CalibrateIntervalS) * time.Second
	}
	return time.Duration(DefaultCalibrateIntervalS) * time.Second
}

func (p PlateauPolicy) wakeRate() time.Duration {
	if p.WakeRateS > 0 {
		return time.Duration(p.WakeRateS) * time.Second
	}
	return 0
}

func (p PlateauPolicy) wakeBurst() int {
	if p.WakeBurst > 0 {
		return p.WakeBurst
	}
	return 0
}

// normalize 把零值补成默认值（LoadPolicy 对缺失字段保留默认值）。
func (p *PlateauPolicy) normalize() {
	if p.Enabled == nil {
		p.Enabled = boolPtr(true)
	}
	if p.PlateauCostMB < 0 {
		p.PlateauCostMB = 0
	}
	if p.PlateauWindowS <= 0 {
		p.PlateauWindowS = DefaultPlateauWindowS
	}
	if p.SteadyCostMB < 0 {
		p.SteadyCostMB = 0
	}
	if p.HeadroomGateMB < 0 {
		p.HeadroomGateMB = 0
	}
	if p.CalibrateIntervalS <= 0 {
		p.CalibrateIntervalS = DefaultCalibrateIntervalS
	}
	if p.WakeRateS < 0 {
		p.WakeRateS = 0
	}
	if p.WakeBurst < 0 {
		p.WakeBurst = 0
	}
}

// CostForAge 是年龄→成本映射：年龄 < W 按 P，其余按 S。
// 边界取「< W 才算平台期」：179s=P，180s=S，181s=S。
func (p PlateauPolicy) CostForAge(age time.Duration) int64 {
	if age < p.window() {
		return p.plateauMB()
	}
	return p.steadyMB()
}

// AdapterProc 是 scanProcs 采到的一个 adapter 进程。
// AgeS < 0 表示启动时间未知（调用方回退到 FirstSeen）。
type AdapterProc struct {
	PID        int
	StartTicks uint64
	AgeS       float64
	RSSMB      int64
	// Shim 表示这是 bridge shim（远端会话在控制面的常驻部分），不是
	// 启动期的 adapter。它按实测 RSS 记账，不套平台期突发成本。
	Shim bool
}

// ledgerPoint 是账本里的一条在途 adapter。
type ledgerPoint struct {
	PID        int
	StartTicks uint64
	StartedAt  time.Time
	Age        time.Duration
	RSSMB      int64
	CostMB     int64
	Plateau    bool
	Measured   bool
	Shim       bool
}

// LedgerSnapshot 是某一时刻的账本视图。
type LedgerSnapshot struct {
	Adapters   int
	Shims      int
	PlateauN   int
	TotalMB    int64
	ShimMB     int64
	SnapshotAt time.Time
	Calibrated bool
	SampleErr  string
	Fallback   int
}

// AdmitRequest 是一次派发/唤醒准入请求。
type AdmitRequest struct {
	Kind string // dispatch | wake
	ID   string // trace/sid，仅用于日志
	// CostMB 为 0 时按「新 adapter」取平台期成本；恢复会话可显式传 S。
	CostMB int64
	// Agent/Lane 非空时按画像计算加权 MB/CPU 成本。
	Agent     string
	Lane      string
	CPUCost   float64
	ReserveMB int64
	QueueWait time.Duration
	Now       time.Time
}

// AdmitResult 是准入结论。Reason 只在拒绝时非空，取值见 AdmitReason*。
type AdmitResult struct {
	Admitted    bool
	Reason      string
	Message     string
	Kind        string
	ID          string
	CostMB      int64
	LedgerMB    int64
	PlateauN    int
	Adapters    int
	MemAvailMB  int64
	ReserveMB   int64
	ProjectedMB int64
	GateMB      int64
	Tokens      float64
	Queue       bool
	Wait        time.Duration
	WaitReason  string
	// ReservationID 是本次准入写入的在途预留；调用方最终没有派发时应
	// 调 ReleaseReservation，避免幽灵预留占账本。
	ReservationID string
	// WeightedMB 是本次采用的加权 MB 成本；FailOpen 记录未知输入放行。
	WeightedMB  int64
	CPUCost     float64
	FailOpen    bool
	FailOpenWhy string
}

// AdmissionLedger 是平台期账本。一个进程通常只用一个实例；跨进程共享的
// 令牌桶和在途预留落在 sched-admission.json，由 flock 串行化。
type AdmissionLedger struct {
	Path   string // 令牌桶状态路径；空表示不持久化
	Policy PlateauPolicy
	// Budget 是加权 MB/CPU 核预算策略（SetBudgetPolicy 更新）。
	budgetMu sync.RWMutex
	Budget   Policy
	// Now/Logger 可注入（测试用）；nil 时分别用 time.Now/logx.Default()。
	Now    func() time.Time
	Logger *slog.Logger

	mu          sync.Mutex
	points      map[string]ledgerPoint
	lastRefresh time.Time
	sampleErr   string
	fallback    int

	// 校准日志抑制（mu 保护）：同一稳定状态只打首条 + 一条计数汇总，
	// 状态变化时恢复完整日志并带出被抑制的次数。
	lastCalKey    string
	lastCalAt     time.Time
	calSuppressed int
	calSummary    bool

	// Path 为空时的进程内令牌/预留状态（测试/单进程调用）。
	stateMu   sync.Mutex
	memState  ledgerFile
	memLoaded bool
}

// NewAdmissionLedger 构造账本。
func NewAdmissionLedger(path string, p PlateauPolicy) *AdmissionLedger {
	p.normalize()
	return &AdmissionLedger{Path: path, Policy: p, points: map[string]ledgerPoint{}}
}

func (l *AdmissionLedger) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *AdmissionLedger) logger() *slog.Logger {
	if l.Logger != nil {
		return l.Logger
	}
	return logx.Default()
}

func (l *AdmissionLedger) SetBudgetPolicy(p Policy) {
	l.budgetMu.Lock()
	l.Budget = p
	l.budgetMu.Unlock()
}

func (l *AdmissionLedger) budgetPolicy() Policy {
	l.budgetMu.RLock()
	p := l.Budget
	l.budgetMu.RUnlock()
	return p
}

func (l *AdmissionLedger) currentPolicy() PlateauPolicy {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Policy
}

// SetPolicy 允许 Manager 在策略热更新后替换账本参数。
func (l *AdmissionLedger) SetPolicy(p PlateauPolicy) {
	p.normalize()
	l.mu.Lock()
	l.Policy = p
	l.mu.Unlock()
}

// Refresh 刷新账本。成员来自每次传入的实时画像（新增 adapter 立即计入），
// 但“实测 RSS 校准”按 calibrate_interval_s 节流：节流窗口内按年龄→成本
// 记账，窗口到点才采信实测 RSS。整机扫描失败或单个 RSS 采样失败时回退
// 记账值并记一行结构化日志。
func (l *AdmissionLedger) Refresh(usage LocalUsage, now time.Time) LedgerSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.IsZero() {
		// 零时间戳会让 lastRefresh 永远保持零值，15s 节流形同虚设。
		now = l.now()
	}
	p := l.Policy
	calibrate := l.lastRefresh.IsZero() || now.Sub(l.lastRefresh) >= p.calibrateEvery()
	if calibrate {
		l.lastRefresh = now
	}
	sourceStatus, sourceErr := adapterSourceStatus(usage)
	if sourceStatus == "error" || sourceStatus == "no_data" {
		// 扫描失败或数据源根本没接通：保留上一次账本，但年龄前进、成本回到
		// 记账值。缺失不是 0，不能因为本次没扫到就清空在途 adapter。
		l.sampleErr = sourceErr
		for k, pt := range l.points {
			pt.Age = now.Sub(pt.StartedAt)
			book := p.CostForAge(pt.Age)
			if book > 0 || !pt.Measured {
				pt.CostMB = book
			}
			pt.Plateau = pt.Age < p.window()
			l.points[k] = pt
		}
		l.fallback = len(l.points)
		if calibrate {
			l.logCalibrate(now, usage)
		}
		return l.snapshotLocked(now, calibrate)
	}
	l.sampleErr = usage.ScanErr
	l.fallback = 0
	next := make(map[string]ledgerPoint, len(usage.Adapters))
	for _, a := range usage.Adapters {
		age := time.Duration(a.AgeS * float64(time.Second))
		if age < 0 {
			age = 0
		}
		kind := "a"
		if a.Shim {
			kind = "s"
		}
		key := fmt.Sprintf("%s:%d:%d", kind, a.PID, a.StartTicks)
		if a.PID <= 0 && a.StartTicks == 0 {
			key = fmt.Sprintf("%s:anon:%d", kind, len(next))
		}
		if a.Shim {
			// shim 是稳定的常驻代理，不是启动期 adapter：直接按本轮
			// 实测 RSS 记账，不参与平台期突发成本。
			cost := a.RSSMB
			if cost <= 0 {
				cost = p.steadyMB()
				l.fallback++
			}
			next[key] = ledgerPoint{
				PID: a.PID, StartTicks: a.StartTicks, StartedAt: now.Add(-age),
				Age: age, RSSMB: a.RSSMB, CostMB: cost,
				Measured: a.RSSMB > 0, Shim: true,
			}
			continue
		}
		cost := a.RSSMB
		measured := cost > 0
		if !measured {
			// 本轮没有实测 RSS 时才使用显式配置的记账值；默认值为 0（不估计）。
			cost = p.CostForAge(age)
			l.fallback++
		}
		next[key] = ledgerPoint{
			PID: a.PID, StartTicks: a.StartTicks, StartedAt: now.Add(-age),
			Age: age, RSSMB: a.RSSMB, CostMB: cost,
			Plateau: age < p.window(), Measured: measured,
		}
	}
	l.points = next
	if calibrate {
		l.logCalibrate(now, usage)
	}
	return l.snapshotLocked(now, calibrate)
}

func (l *AdmissionLedger) snapshotLocked(now time.Time, calibrated bool) LedgerSnapshot {
	s := LedgerSnapshot{SnapshotAt: now,
		Calibrated: calibrated, SampleErr: l.sampleErr, Fallback: l.fallback}
	for _, pt := range l.points {
		s.TotalMB += pt.CostMB
		if pt.Shim {
			s.Shims++
			s.ShimMB += pt.CostMB
			continue
		}
		s.Adapters++
		if pt.Plateau {
			s.PlateauN++
		}
	}
	return s
}

// adapterSourceStatus 把进程扫描口径归一成显式三态（外加降级态），
// 避免把“数据源没有接上”或“扫描失败”伪装成真实的 adapters=0。
func adapterSourceStatus(usage LocalUsage) (status, errText string) {
	if usage.ScanFailed {
		if strings.TrimSpace(usage.ScanErr) == "" {
			return "error", "process scan failed"
		}
		return "error", usage.ScanErr
	}
	if strings.TrimSpace(usage.ScanErr) != "" {
		return "degraded", usage.ScanErr
	}
	// 只有聚合数量/内存、没有逐进程明细时无法算年龄/RSS，不能当成
	// ok/0。shim 也走同一份明细；只有 AdapterMB（例如仅 shim 的聚合
	// 内存）同样必须显式 no_data。
	adapterDetail := 0
	for _, a := range usage.Adapters {
		if !a.Shim {
			adapterDetail++
		}
	}
	if usage.AdapterCount > 0 && adapterDetail == 0 {
		return "no_data", "adapter process detail not attached"
	}
	if usage.AdapterMB > 0 && len(usage.Adapters) == 0 {
		return "no_data", "adapter/shim process detail not attached"
	}
	if strings.TrimSpace(usage.ScanFilter) == "" {
		if len(usage.Adapters) > 0 || usage.AdapterCount > 0 || usage.AdapterMB > 0 {
			return "ok", ""
		}
		return "no_data", "adapter process scan source not attached"
	}
	return "ok", ""
}

func memSourceStatus(usage LocalUsage) (status, errText string) {
	if usage.MemAvailMB > 0 {
		return "ok", ""
	}
	return "no_data", "mem_available unavailable"
}

func (l *AdmissionLedger) calibrateFields(usage LocalUsage, s LedgerSnapshot, now time.Time) []any {
	sourceStatus, sourceErr := adapterSourceStatus(usage)
	memStatus, memErr := memSourceStatus(usage)
	if l.sampleErr != "" && sourceErr == "" {
		sourceErr = l.sampleErr
	}
	if memErr == "" && memStatus != "ok" {
		memErr = "mem_available unavailable"
	}
	return []any{
		"event", "sched_admission_calibrate",
		"source", "proc", "source_status", sourceStatus, "source_err", sourceErr,
		"scan_filter", usage.ScanFilter,
		"adapters", s.Adapters + s.Shims, "node_adapters", s.Adapters,
		"shims", s.Shims, "plateau_adapters", s.PlateauN,
		"ledger_mb", s.TotalMB, "shim_mb", s.ShimMB, "sample_failures", l.fallback,
		"sample_err", l.sampleErr,
		"mem_avail_mb", usage.MemAvailMB, "mem_status", memStatus, "mem_err", memErr,
		"interval_s", int(l.Policy.calibrateEvery().Seconds()), "at", now.Unix(),
	}
}

// calibrateLedgerBucketMB 把实测 RSS 的微小抖动归到同一档：校准日志只在
// 账本发生“可解释的变化”时打，而不是每轮 RSS 差几 MB 就打一条。64MB 既
// 能吸收常驻 adapter 的正常波动，又保留 90→140MB 这类真实阶跃。
const calibrateLedgerBucketMB int64 = 64

// calibrateLogKey 是“同一状态”的判定键：只取稳定语义字段，不含
// mem_available_mb/at 这类每轮都会变的数值，否则抑制永远不生效。
func (l *AdmissionLedger) calibrateLogKey(usage LocalUsage, s LedgerSnapshot) string {
	sourceStatus, sourceErr := adapterSourceStatus(usage)
	memStatus, memErr := memSourceStatus(usage)
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%d|%d|%d|%d|%d",
		sourceStatus, sourceErr, memStatus, memErr, l.sampleErr, usage.ScanFilter,
		s.Adapters, s.Shims, s.PlateauN, s.TotalMB/calibrateLedgerBucketMB, s.Fallback,
		int(l.Policy.calibrateEvery().Seconds()))
}

func (l *AdmissionLedger) logCalibrate(now time.Time, usage LocalUsage) {
	s := l.snapshotLocked(now, true)
	sourceStatus, _ := adapterSourceStatus(usage)
	key := l.calibrateLogKey(usage, s)
	if key == l.lastCalKey {
		l.calSuppressed++
		if !l.calSummary && now.Sub(l.lastCalAt) >= l.Policy.calibrateEvery() {
			l.calSummary = true
			l.logCalibrateSummary(now, usage, s, sourceStatus)
		}
		return
	}
	suppressed := l.calSuppressed
	l.lastCalKey = key
	l.lastCalAt = now
	l.calSuppressed = 0
	l.calSummary = false
	fields := l.calibrateFields(usage, s, now)
	if suppressed > 0 {
		fields = append(fields, "suppressed", suppressed)
	}
	l.logCalibrateFields("sched admission ledger calibrated", sourceStatus, fields)
}

// logCalibrateSummary 每个未变化状态最多打一条，保留错误原文与计数，
// 避免“抑制”变成彻底静音。
func (l *AdmissionLedger) logCalibrateSummary(now time.Time, usage LocalUsage, s LedgerSnapshot, sourceStatus string) {
	fields := l.calibrateFields(usage, s, now)
	fields = append(fields, "summary", true, "suppressed", l.calSuppressed, "since", l.lastCalAt.Unix())
	l.logCalibrateFields("sched admission ledger calibration unchanged", sourceStatus, fields)
}

func (l *AdmissionLedger) logCalibrateFields(msg, sourceStatus string, fields []any) {
	if sourceStatus == "no_data" {
		l.logger().Warn("sched admission ledger calibration source unavailable",
			append([]any{"fallback", "no_data"}, fields...)...)
		return
	}
	if sourceStatus == "error" || l.fallback > 0 {
		l.logger().Warn("sched admission ledger fallback to book value",
			append([]any{"fallback", "book"}, fields...)...)
		return
	}
	if sourceStatus == "degraded" {
		l.logger().Warn("sched admission ledger calibration degraded source",
			append([]any{"fallback", "all_procs"}, fields...)...)
		return
	}
	l.logger().Info(msg, fields...)
}

// Admit 执行一次派发/唤醒准入。
func (l *AdmissionLedger) Admit(req AdmitRequest, usage LocalUsage) AdmitResult {
	now := req.Now
	if now.IsZero() {
		now = l.now()
	}
	p := l.currentPolicy()
	snap := l.Refresh(usage, now)
	cost := req.CostMB
	if cost <= 0 {
		cost = p.plateauMB()
	}
	bpol := l.budgetPolicy()
	if req.Agent != "" {
		wd := bpol.WeightedDemand(req.Agent, req.Lane, req.CostMB)
		// 未显式给成本时用画像 p90；显式成本（平台期成本/声明值）保留，
		// 不与平台期窗口口径混算。
		if req.CostMB <= 0 {
			cost = wd.MemMB
		}
		if req.CPUCost <= 0 {
			req.CPUCost = wd.CPUCores
		}
	}
	res := AdmitResult{
		Kind: req.Kind, ID: req.ID, CostMB: cost, WeightedMB: cost, CPUCost: req.CPUCost,
		LedgerMB: snap.TotalMB,
		PlateauN: snap.PlateauN, Adapters: snap.Adapters + snap.Shims,
		MemAvailMB: usage.MemAvailMB, ReserveMB: req.ReserveMB,
		GateMB: p.gateMB(),
	}
	if !p.IsEnabled() {
		res.Admitted = true
		return res
	}
	if usage.MemAvailMB <= 0 {
		// 没有实时内存遥测时不凭预设成本自设准入上限，但必须记账。
		res.Admitted = true
		res.FailOpen = true
		res.FailOpenWhy = "mem_unknown"
		l.logger().Warn("sched admission fail-open",
			"event", "sched_admission_fail_open", "reason", "mem_unknown",
			"kind", req.Kind, "id", req.ID, "agent", req.Agent,
			"weighted_mb", cost, "cpu_cost", req.CPUCost, "at", now.Unix())
		return res
	}
	base := usage.MemAvailMB - req.ReserveMB
	res.ProjectedMB = base - snap.TotalMB
	// 先判 headroom（空账本也不够），再判在途预留/平台期（把余量吃穿）。
	if base-cost < res.GateMB {
		res.Reason = AdmitReasonHeadroomGate
		res.Message = fmt.Sprintf("headroom %dMB − 本次 %dMB < 门 %dMB", base, cost, res.GateMB)
		return l.reject(res, req, now)
	}
	reason, msg, ledgerMB, plateauN, adapterN, tok, resID, br := l.reserveAndConsumeUsage(
		req, usage, snap.TotalMB, snap.PlateauN, snap.Adapters, base, cost, now)
	if br.FailOpen {
		res.FailOpen = true
		res.FailOpenWhy = joinFailOpenReasons(br.FailOpenReasons)
		l.logger().Warn("sched admission fail-open",
			"event", "sched_admission_fail_open", "reason", res.FailOpenWhy,
			"kind", req.Kind, "id", req.ID, "agent", req.Agent,
			"weighted_mb", cost, "cpu_cost", req.CPUCost,
			"cpu_used", br.CPUUsed, "cpu_limit", br.CPULimit, "at", now.Unix())
	}
	res.LedgerMB, res.PlateauN, res.Adapters = ledgerMB, plateauN, adapterN+snap.Shims
	res.ProjectedMB = base - ledgerMB
	if reason != "" {
		res.Reason, res.Message = reason, msg
		if reason == AdmitReasonTokenBucket {
			res.Queue = true
			res.Wait = tok.wait
			res.WaitReason = WaitReasonTokenBucket
			res.Tokens = tok.tokens
			if res.Wait <= 0 {
				res.Wait = req.QueueWait
			}
		}
		return l.reject(res, req, now)
	}
	res.Admitted = true
	res.ReservationID = resID
	if req.Kind == AdmissionKindWake {
		res.Tokens = tok.tokens
	}
	return res
}

func (l *AdmissionLedger) reject(res AdmitResult, req AdmitRequest, now time.Time) AdmitResult {
	res.Queue = true
	if res.WaitReason == "" {
		res.WaitReason = res.Reason
	}
	if res.Wait <= 0 {
		res.Wait = req.QueueWait
	}
	l.logger().Warn("sched admission rejected",
		"event", "sched_admission_reject", "reason", res.Reason,
		"kind", req.Kind, "id", req.ID,
		"mem_available_mb", res.MemAvailMB, "reserve_mb", res.ReserveMB,
		"ledger_mb", res.LedgerMB, "cost_mb", res.CostMB,
		"projected_mb", res.ProjectedMB, "gate_mb", res.GateMB,
		"plateau_adapters", res.PlateauN, "adapters", res.Adapters,
		"tokens", res.Tokens, "at", now.Unix())
	return res
}

// AdmissionStatus 是 sched status 的账本视图。
type AdmissionStatus struct {
	Enabled bool `json:"enabled"`
	// Adapters 是全部 adapter 类进程（含 shim）；NodeAdapters 只含非 shim
	// 的 node adapter，保留旧口径给名额/兼容消费方。
	Adapters        int     `json:"adapters"`
	NodeAdapters    int     `json:"node_adapters"`
	Shims           int     `json:"shims"`
	PlateauAdapters int     `json:"plateau_adapters"`
	LedgerMB        int64   `json:"ledger_mb"`
	ShimMB          int64   `json:"shim_mb"`
	MemAvailMB      int64   `json:"mem_avail_mb"`
	ReserveMB       int64   `json:"reserve_mb"`
	ProjectedMB     int64   `json:"projected_mb"`
	HeadroomMB      int64   `json:"headroom_mb"`
	GateMB          int64   `json:"gate_mb"`
	Tokens          float64 `json:"tokens"`
	WakeBurst       int     `json:"wake_burst"`
	WakeRateS       int     `json:"wake_rate_s"`
	LedgerPath      string  `json:"ledger_path,omitempty"`
	SampleErr       string  `json:"sample_err,omitempty"`
	Fallback        int     `json:"fallback"`
	// AdaptersStatus 显式区分真实 0、数据源未接通（no_data）、扫描失败
	// （error）和 cgroup 未知退回全机（degraded）；缺失/失败不当 0。
	AdaptersStatus string `json:"adapters_status"`
	AdaptersErr    string `json:"adapters_err,omitempty"`
	ScanFilter     string `json:"scan_filter,omitempty"`
	MemStatus      string `json:"mem_status"`
}

// Status 返回账本状态（只读，不消费令牌）。
func (l *AdmissionLedger) Status(usage LocalUsage, reserveMB int64, now time.Time) AdmissionStatus {
	snap := l.Refresh(usage, now)
	p := l.currentPolicy()
	resMB, resPlateau, resN := l.reservationStatus(now, snap.Adapters)
	adaptersStatus, adaptersErr := adapterSourceStatus(usage)
	memStatus, _ := memSourceStatus(usage)
	st := AdmissionStatus{
		Enabled: p.IsEnabled(), Adapters: snap.Adapters + snap.Shims + resN,
		NodeAdapters: snap.Adapters + resN, Shims: snap.Shims,
		PlateauAdapters: snap.PlateauN + resPlateau,
		LedgerMB:        snap.TotalMB + resMB, ShimMB: snap.ShimMB, MemAvailMB: usage.MemAvailMB, ReserveMB: reserveMB,
		GateMB: p.gateMB(), Tokens: l.bucketStatus(now), WakeBurst: p.wakeBurst(),
		WakeRateS: int(p.wakeRate().Seconds()), LedgerPath: l.Path,
		SampleErr: snap.SampleErr, Fallback: snap.Fallback,
		AdaptersStatus: adaptersStatus, AdaptersErr: adaptersErr,
		ScanFilter: usage.ScanFilter, MemStatus: memStatus,
	}
	if usage.MemAvailMB > 0 {
		st.HeadroomMB = usage.MemAvailMB - reserveMB
		st.ProjectedMB = st.HeadroomMB - st.LedgerMB
	} else {
		st.HeadroomMB = -1
		st.ProjectedMB = -1
	}
	return st
}

// —— Manager 集成 ——

// AdmissionLedger 返回 Manager 的账本（懒初始化）。路径与租约文件同目录，
// BRIDGE_ADMISSION 可覆盖（测试/多实例隔离）。
func (m *Manager) AdmissionLedger() *AdmissionLedger {
	if m == nil {
		return NewAdmissionLedger("", PlateauPolicy{})
	}
	if m.Admission != nil {
		m.Admission.SetPolicy(m.Policy.plateau())
		m.Admission.SetBudgetPolicy(m.Policy)
		return m.Admission
	}
	m.admissionOnce.Do(func() {
		path := m.admissionPath()
		m.admission = NewAdmissionLedger(path, m.Policy.plateau())
	})
	m.admission.SetPolicy(m.Policy.plateau())
	m.admission.SetBudgetPolicy(m.Policy)
	return m.admission
}

func (m *Manager) admissionPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_ADMISSION")); p != "" {
		return p
	}
	if m.Store != nil && m.Store.Path() != "" {
		return filepath.Join(filepath.Dir(m.Store.Path()), "sched-admission.json")
	}
	return "sched-admission.json"
}

// AdmitDispatch 是派发准入：受账本约束，不受令牌桶限制。
func (m *Manager) AdmitDispatch(now time.Time) AdmitResult {
	if now.IsZero() {
		now = time.Now()
	}
	u := m.usage()
	return m.AdmissionLedger().Admit(AdmitRequest{
		Kind: AdmissionKindDispatch, ReserveMB: m.Policy.Local.MemReserveMB,
		QueueWait: m.QueueWait(), Now: now,
	}, u)
}

// AdmitWake 是唤醒准入：先过账本，再取令牌；无令牌返回 Queue=true，
// 调用方沿用现有排队机制（taskqueue / WaitFor）等待后重试。
func (m *Manager) AdmitWake(now time.Time) AdmitResult {
	if now.IsZero() {
		now = time.Now()
	}
	u := m.usage()
	return m.AdmissionLedger().Admit(AdmitRequest{
		Kind: AdmissionKindWake, ReserveMB: m.Policy.Local.MemReserveMB,
		QueueWait: m.QueueWait(), Now: now,
	}, u)
}

// AdmissionStatus 返回账本 + 令牌桶快照，供 sched status 使用。
func (m *Manager) AdmissionStatus(now time.Time) AdmissionStatus {
	if now.IsZero() {
		now = time.Now()
	}
	return m.admissionStatusFor(m.usage(), now)
}

func (m *Manager) admissionStatusFor(u LocalUsage, now time.Time) AdmissionStatus {
	return m.AdmissionLedger().Status(u, m.Policy.Local.MemReserveMB, now)
}
