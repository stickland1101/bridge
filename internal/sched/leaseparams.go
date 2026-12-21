package sched

// lease-params.json 生产者（dash 指标数据补齐，2026-12-06）。
//
// 背景：dash 三池视图的租约表读 ~/.config/bridge/lease-params.json
// （internal/dash loadLeaseParams），但此前没有任何生产者写这个文件，
// S(H)/RUL/busy 三列恒空。本文件是该文件的唯一生产者：纯只读地把当前
// 活租约 + 危害模型算出的存活指标写成与 dash leaseParamsFile 逐字段对齐
// 的 JSON。不改 sched 打分/准入：这里只调用与 leaseHazard 相同的常数做
// 分段积分，不回写任何 sched 状态。
//
// 危害积分口径（与 leaseHazard 分段一致）：
//   - 年龄 < survivorAgeMin（15min）：busy 时 λ=1/hazardBusyMedianMin，
//     idle 时 λ=1/hazardIdleMedianMin；
//   - 年龄 ≥ 15min：λ=hazardSurvivorPerMin（busy 护栏段同值）。
//   S(H) = exp(-Λ(H))，Λ 为分段危害积分 exp(-sum h_i·dt_i) 的负对数，
//   不是单一 hazard×H（跨过 15 分钟年龄边界时必须分段）。
//   积分时假设快照时刻的 busy 状态在整个 H 内冻结（Sessions>0 与否在
//   快照瞬间读取，未来不建模状态切换），报告与代码同口径。
//
// 剩余时间截断：租约有到期时刻时，有效视界取 min(H, 剩余秒数)，
// S 报的是"活到 min(H,剩余)"的概率，绝不声称超过租约剩余寿命的存活；
// RUL 中位按 ln2/危害积分求解后同样封顶剩余时间。
//
// samples 口径（诚实口径，model-based）：逐租约真实生命周期历史在
// bridge 侧不可得（colab-lab H1 种子参数来自 2026-12-03 日志 KM 提取），
// 因此 samples 写 H1 校准样本数并在文件 samples_basis 与本注释中明示
// model-based：colab 空闲 n=114、忙碌 n=66（出处 colab-lab
// harness/lease_params.py COLAB_IDLE_N/COLAB_BUSY_N，2026-12-03 日志
// 提取）。kaggle/modelscope 的 H1 参数为占位（measured=false），故其
// samples 写 0，dash 按 samples<5 显示「样本不足」而非假值。
// busy/idle  regimes 由快照 Sessions>0 判定；Sessions 未知时不写 busy、
// 危害按空闲段算、samples 写 0（不冒充校准样本）。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LeaseParamsSamplesBasis 是写入文件顶层的 samples 口径说明（dash 忽略
// 未知字段；此字段仅供人读/排障，证明样本数非逐租约编造）。
const LeaseParamsSamplesBasis = "model-based: colab H1 KM calibration idle n=114 / busy n=66 (2026-12-03 log extract, colab-lab harness/lease_params.py); kaggle/modelscope samples=0 (H1 params unmeasured placeholders)"

// H1 校准样本数（model-based samples 的来源，见包注释）。
const (
	leaseParamsModelSamplesIdle = 114
	leaseParamsModelSamplesBusy = 66
)

// LeaseParamsPathEnv 是 lease-params.json 路径的环境变量，与 dash 的
// defaultLeaseParamsPath 共用同一变量名，避免两处不一致。
const LeaseParamsPathEnv = "BRIDGE_LEASE_PARAMS"

// LeaseParamsPath 返回 lease-params.json 默认路径：$BRIDGE_LEASE_PARAMS，
// 否则 ~/.config/bridge/lease-params.json。逻辑与 dash
// defaultLeaseParamsPath 保持一致（dash 侧未抽取共用以免改动其行为）。
func LeaseParamsPath() string {
	if v := strings.TrimSpace(os.Getenv(LeaseParamsPathEnv)); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "bridge", "lease-params.json")
}

// LeaseParamInput 是生产者对一条活租约的只读快照输入。SessionsKnown 为
// false 时 busy 不写出、危害按空闲段、samples=0。
type LeaseParamInput struct {
	Provider string // dash provider 键：colab / kaggle / modelscope
	Account  string
	Backend  string
	ID       string
	Status   string
	Draining bool
	// StartedAt/ExpiresAt 是 Unix 秒；0 表示未知（年龄按 0、剩余不截断）。
	StartedAt     int64
	ExpiresAt     int64
	SessionsKnown bool
	Sessions      int64
}

// LeaseParamsLease 与 dash 的 leaseParamsLease 字段逐一对齐（JSON tag
// 必须一致：S_30m/S_2h/rul_median_s 等）。24h 指标由 dash 从
// sessions.jsonl 自行计算，不在本生产者职责内，故不写。
type LeaseParamsLease struct {
	Provider         string   `json:"provider"`
	Account          string   `json:"account,omitempty"`
	Backend          string   `json:"backend"`
	ID               string   `json:"id,omitempty"`
	Busy             *bool    `json:"busy,omitempty"`
	S30m             *float64 `json:"S_30m,omitempty"`
	S2h              *float64 `json:"S_2h,omitempty"`
	RULMedianS       *float64 `json:"rul_median_s,omitempty"`
	S30mSamples      int      `json:"s_h_30m_samples"`
	S2hSamples       int      `json:"s_h_2h_samples"`
	RULSamples       int      `json:"rul_samples"`
	EffectiveMinutes *float64 `json:"effective_minutes_24h,omitempty"`
	CompletionRate   *float64 `json:"completion_rate_24h,omitempty"`
	StartP95         *float64 `json:"effective_start_p95_s_24h,omitempty"`
	InterruptionLoss *float64 `json:"interruption_loss_min_24h,omitempty"`
}

// LeaseParamsFile 是 lease-params.json 的顶层形状，与 dash
// leaseParamsFile 对齐（generated_at/now/leases），另加 samples_basis
// 人读字段（dash 未知字段忽略）。
type LeaseParamsFile struct {
	GeneratedAt  int64              `json:"generated_at"`
	Now          int64              `json:"now"`
	SamplesBasis string             `json:"samples_basis,omitempty"`
	Leases       []LeaseParamsLease `json:"leases"`
}

// leaseParamsLive 报告一条租约是否写进 params：状态 active/starting 且
// 未过期（与 leaseLive 同口径）；draining 的租约状态仍是 active/starting，
// 一并写出（dash 行内另有 draining 标记）。
func leaseParamsLive(in LeaseParamInput, now time.Time) bool {
	switch strings.ToLower(strings.TrimSpace(in.Status)) {
	case "active", "starting":
	default:
		return false
	}
	if in.ExpiresAt > 0 && in.ExpiresAt <= now.Unix() {
		return false
	}
	return true
}

// leaseHazardAtAge 返回 ageMin 时刻、busy 状态冻结下的危害率（与
// leaseHazard 的分段一致；护栏段与长寿段同值，故不单列 guardrailed）。
func leaseHazardAtAge(ageMin float64, busy bool) float64 {
	if ageMin >= survivorAgeMin {
		return hazardSurvivorPerMin
	}
	if busy {
		return 1.0 / hazardBusyMedianMin
	}
	return 1.0 / hazardIdleMedianMin
}

// leaseCumulativeHazard 计算从当前年龄 ageMin 起、未来 horizonMin 分钟的
// 累计危害 Λ = ∫h dt（分段积分）。busy 状态在整个视界内冻结。
func leaseCumulativeHazard(ageMin, horizonMin float64, busy bool) float64 {
	if horizonMin <= 0 {
		return 0
	}
	if ageMin >= survivorAgeMin {
		return hazardSurvivorPerMin * horizonMin
	}
	hNow := leaseHazardAtAge(ageMin, busy)
	seg := survivorAgeMin - ageMin
	if horizonMin <= seg {
		return hNow * horizonMin
	}
	return hNow*seg + hazardSurvivorPerMin*(horizonMin-seg)
}

// leaseRULMedianMin 解 Λ(T)=ln2 的分段方程得中位剩余寿命（分钟）。
// busy 冻结假设同上。
func leaseRULMedianMin(ageMin float64, busy bool) float64 {
	ln2 := math.Log(2)
	if ageMin >= survivorAgeMin {
		return ln2 / hazardSurvivorPerMin
	}
	hNow := leaseHazardAtAge(ageMin, busy)
	seg := survivorAgeMin - ageMin
	if hNow*seg >= ln2 {
		return ln2 / hNow
	}
	return seg + (ln2-hNow*seg)/hazardSurvivorPerMin
}

func leaseParamsModelSamples(provider string, sessionsKnown, busy bool) int {
	if !sessionsKnown {
		return 0
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", LeaseKindColab:
		if busy {
			return leaseParamsModelSamplesBusy
		}
		return leaseParamsModelSamplesIdle
	default:
		// kaggle/modelscope 的 H1 危害参数是未实测占位，不冒充校准样本。
		return 0
	}
}

// ComputeLeaseParams 把活租约快照算成 lease-params 文件内容。只写当前活
// 租约（active/starting 含 draining、未过期）；历史/终态租约不写。
// 纯函数：不读盘、不写盘、不改任何 sched 状态。
func ComputeLeaseParams(inputs []LeaseParamInput, now time.Time) LeaseParamsFile {
	out := LeaseParamsFile{
		GeneratedAt:  now.Unix(),
		Now:          now.Unix(),
		SamplesBasis: LeaseParamsSamplesBasis,
		Leases:       []LeaseParamsLease{},
	}
	for _, in := range inputs {
		if !leaseParamsLive(in, now) {
			continue
		}
		busy := in.SessionsKnown && in.Sessions > 0
		ageMin := 0.0
		if in.StartedAt > 0 {
			ageMin = float64(now.Unix()-in.StartedAt) / 60.0
			if ageMin < 0 {
				ageMin = 0
			}
		}
		// 剩余时间（有到期时刻时封顶视界与 RUL）。
		remainingMin := math.Inf(1)
		if in.ExpiresAt > 0 {
			remainingMin = float64(in.ExpiresAt-now.Unix()) / 60.0
			if remainingMin < 0 {
				remainingMin = 0
			}
		}
		survival := func(horizonMin float64) float64 {
			h := horizonMin
			if remainingMin < h {
				h = remainingMin
			}
			return math.Exp(-leaseCumulativeHazard(ageMin, h, busy))
		}
		s30 := survival(30)
		s2h := survival(120)
		rulMin := leaseRULMedianMin(ageMin, busy)
		if rulMin > remainingMin {
			rulMin = remainingMin
		}
		samples := leaseParamsModelSamples(in.Provider, in.SessionsKnown, busy)
		row := LeaseParamsLease{
			Provider:    in.Provider,
			Account:     in.Account,
			Backend:     in.Backend,
			ID:          in.ID,
			S30m:        &s30,
			S2h:         &s2h,
			RULMedianS:  float64Ptr(rulMin * 60),
			S30mSamples: samples,
			S2hSamples:  samples,
			RULSamples:  samples,
		}
		if in.SessionsKnown {
			b := busy
			row.Busy = &b
		}
		out.Leases = append(out.Leases, row)
	}
	return out
}

func float64Ptr(v float64) *float64 { return &v }

// WriteLeaseParamsAtomic 原子写 lease-params.json：同目录临时文件 +
// rename，失败不破坏旧文件；目录不存在时 MkdirAll。权限 0600（与状态
// 文件惯例一致；dash 与 bridge 同用户读取）。
func WriteLeaseParamsAtomic(path string, f LeaseParamsFile) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("lease-params: empty path")
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".lease-params-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // rename 成功后该路径已不存在，无副作用
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// LeaseParamsWriter 是独立周期生产者（不挂 sched tick，避免碰调度状态）：
// 每 Interval（≤60s）调用 Snapshot 只读地取活租约快照，算完原子写出。
// Snapshot/Now 可注入便于单测。
type LeaseParamsWriter struct {
	Path     string // 空则 LeaseParamsPath()
	Interval time.Duration
	Now      func() time.Time
	// Snapshot 只读：返回当前活租约输入（可含历史行，Compute 会过滤）。
	Snapshot func(now time.Time) []LeaseParamInput
	Logf     func(format string, args ...any)
}

func (w *LeaseParamsWriter) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
		return
	}
	log.Printf("lease-params: "+format, args...)
}

// WriteOnce 立即算一轮并写出，返回写错误（快照为空也写出空 leases 文件，
// dash 读到空表而非旧表）。
func (w *LeaseParamsWriter) WriteOnce() error {
	if w == nil || w.Snapshot == nil {
		return fmt.Errorf("lease-params: writer snapshot is nil")
	}
	path := w.Path
	if path == "" {
		path = LeaseParamsPath()
	}
	nowFn := w.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	return WriteLeaseParamsAtomic(path, ComputeLeaseParams(w.Snapshot(now), now))
}

// Run 先写一轮再周期写，直到 ctx 结束。写失败只记日志、保留旧文件，
// 下一个周期重试；从不返回错误（不拖累宿主进程退出路径）。
func (w *LeaseParamsWriter) Run(ctx context.Context) {
	if w == nil || w.Snapshot == nil {
		return
	}
	interval := w.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if err := w.WriteOnce(); err != nil {
		w.logf("首轮写出失败: %v", err)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := w.WriteOnce(); err != nil {
				w.logf("写出失败（保留旧文件）: %v", err)
			}
		}
	}
}
