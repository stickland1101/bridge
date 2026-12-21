// MEM-2 RSS 校准数据面（2026-12-06，分支-only 准备）。
//
// MEM-1 的画像表（memprofile.go）用「静态 EstMB × lane 保守系数」播种，
// 系数 1.5 是估值。MEM-2 要用真机峰值 RSS p90 回填 mem_profile.lanes，
// 但在回填之前必须先解决“数据从哪来、长什么样、怎么判可信”这三件事。
// 本文件只做数据面（采样记录 + 汇总判定 + JSONL 搬运），不接线到准入、
// 不改任何现有路径的行为：
//
//   - 采样记录 RSSSample 是唯一口径：一次扫描/一次远端正向采样落一行；
//     字段刻意复用现有采集面（/proc 的 age/rss、procsample 的 TreeRSS、
//     sysprobe 的 cgroup 读数），避免每个采集端各写一套字段。
//   - 汇总 Summary 按 (agent 类, lane 类) 分组，用 nearest-rank 取 p50/p90，
//     并以 MEM-1 的播种值做下限（画像不低于 agent 静态 EstMB，防低估），
//     样本不足只报告不采纳。
//   - 输出用 JSONL（v=1），一行一条，可被离线脚本/面板直接消费；读取端
//     对未知字段宽容、对版本严格，保证跨版本追加不会静默错读。
//
// 校准对象有两个层面，分别对应现有两处常量：
//   - 准入 est_mb → 全时段 p90（含平台期），回填 mem_profile.lanes；
//   - 平台期/稳态成本 → 分相位 p90，对应 plateau_cost_mb / steady_cost_mb。
//
// 两者都要求每相位独立达到最小样本数，避免“平台期 3 个点就当真”。
package sched

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// RSSSampleVersion 是采样记录/汇总文件的版本；读取端只认这一版。
	RSSSampleVersion = 1
	// RSSMinSamplesDefault 是每个 (agent, lane) 校准键的最小样本数。
	// 取 20：按 15s 一个采样点，5 分钟的 lane 能拿到 20 点；小于 20 的
	// p90 实际等于次大值，容易被一次抖动的峰值带偏。
	RSSMinSamplesDefault = 20

	// 归因阶梯：会话自带信封 > /proc environ 读声明 > 无法归因。
	RSSAttrEnvelope     = "envelope"
	RSSAttrEnv          = "env"
	RSSAttrUnattributed = "unattributed"

	// 采样相位，与 PlateauPolicy.window() 同一口径。
	RSSPhasePlateau = "plateau"
	RSSPhaseSteady  = "steady"

	// 汇总采纳结论。
	RSSReasonAdopted = "adopted"
	RSSReasonTooFew  = "insufficient_samples"
	RSSReasonClamped = "clamped_seed"
	RSSDefaultSeedMB = 300
)

// RSSSample 是一次 RSS 观测。
//
// Class/Lane/Phase 是派生字段，由 NormalizeRSSSample 统一填写，采集端
// 只需填 Agent/Lane/AgeS/RSSMB 等原始值——派生口径只允许有一份实现。
type RSSSample struct {
	Version int   `json:"v"`
	AtMS    int64 `json:"at_ms"` // 采样时刻（Unix 毫秒），离线排序/去重用
	// Session 是 trace/sid 等匿名标识；不写命令、路径、token。
	Session string `json:"session,omitempty"`
	// Agent 是采集端的原始 agent 名（claude/pi/qoder/...）。
	Agent string `json:"agent"`
	// Class 是 sched.Class(Agent) 的归一化结果。
	Class string `json:"class"`
	// Lane 是 normalizeLane 后的 lane 类；空表示未声明。
	Lane string `json:"lane,omitempty"`
	// RawLane 保留未声明的原始值（排障用；准入语义上按未声明处理）。
	RawLane string `json:"raw_lane,omitempty"`
	// Attribution 记录 lane 的来源：envelope/env/unattributed。
	Attribution string `json:"attribution,omitempty"`
	PID         int    `json:"pid,omitempty"`
	StartTicks  uint64 `json:"start_ticks,omitempty"`
	// AgeS 是进程年龄（秒）；< 0 表示未知（相位留空，不进分相位 p90）。
	AgeS  float64 `json:"age_s"`
	Phase string  `json:"phase,omitempty"`
	RSSMB int64   `json:"rss_mb"`
	Procs int     `json:"procs,omitempty"`
	// Source 是采集面：proc/proc_group/remote_procs/cgroup。
	Source string `json:"source,omitempty"`
	// OK=false 表示这次观测失败（进程已退出、远端不可达等），
	// 失败样本不参与统计，也不当作 0MB。
	OK  bool   `json:"ok"`
	Err string `json:"err,omitempty"`
}

// Valid 判断一条样本能否进入统计。失败的观测必须显式 OK=false，
// 不能靠 rss_mb=0 表达——0MB 在真实数据里也可能是读到了空进程树。
func (s RSSSample) Valid() bool {
	return s.OK && s.RSSMB > 0
}

// PhaseForAge 把进程年龄映射到采样相位，口径与 PlateauPolicy.CostForAge
// 完全一致（年龄 < window 为平台期）。age < 0 返回空（相位未知），
// 未知相位的样本只进总 p90，不进分相位 p90。
func PhaseForAge(ageS float64, p PlateauPolicy) string {
	if ageS < 0 {
		return ""
	}
	p.normalize()
	if time.Duration(ageS*float64(time.Second)) < p.window() {
		return RSSPhasePlateau
	}
	return RSSPhaseSteady
}

// NormalizeRSSSample 补齐版本/派生字段，并规范 lane/attribution。
// 幂等：对已归一化的样本再调用一次结果不变。
func NormalizeRSSSample(s RSSSample) RSSSample {
	s.Version = RSSSampleVersion
	s.Agent = strings.TrimSpace(s.Agent)
	s.Class = Class(s.Agent)
	raw := strings.TrimSpace(s.Lane)
	if raw == "" && s.RawLane != "" && normalizeLane(s.RawLane) == "" {
		// 回放已归一化样本时保留原 lane（否则 raw_lane 在第二次归一化时丢失）。
		raw = strings.TrimSpace(s.RawLane)
	}
	s.Lane = normalizeLane(raw)
	switch {
	case raw == "", s.Lane != "":
		s.RawLane = ""
	default:
		s.RawLane = raw
	}
	s.Source = strings.TrimSpace(s.Source)
	s.Err = strings.TrimSpace(s.Err)
	switch s.Attribution {
	case RSSAttrEnvelope, RSSAttrEnv, RSSAttrUnattributed:
	default:
		s.Attribution = RSSAttrUnattributed
	}
	// 相位由采集端按生效的 PlateauPolicy 计算；缺省时按默认窗口补算，
	// 已有值不覆盖（否则 sched.json 改了平台期窗口也会被这里改回去）。
	switch s.Phase {
	case RSSPhasePlateau, RSSPhaseSteady:
	default:
		s.Phase = PhaseForAge(s.AgeS, PlateauPolicy{})
	}
	return s
}

// SampleFromAdapter 把一次 /proc 扫描到的 adapter 明细转成采样记录。
// 采集循环本身（谁多久扫一次、写到哪里）由 MEM-2 实施文档描述，
// 这里只固定“一条扫描 → 一条记录”的字段映射，便于定向用例锁定口径。
func SampleFromAdapter(at time.Time, session, agent, lane, attribution, source string,
	a AdapterProc, p PlateauPolicy) RSSSample {
	lane = strings.TrimSpace(lane)
	if attribution == "" {
		if lane != "" {
			attribution = RSSAttrEnvelope
		} else {
			attribution = RSSAttrUnattributed
		}
	}
	return NormalizeRSSSample(RSSSample{
		AtMS:        at.UnixMilli(),
		Session:     session,
		Agent:       agent,
		Lane:        lane,
		Attribution: attribution,
		PID:         a.PID,
		StartTicks:  a.StartTicks,
		AgeS:        a.AgeS,
		Phase:       PhaseForAge(a.AgeS, p),
		RSSMB:       a.RSSMB,
		Source:      source,
		OK:          a.RSSMB > 0,
	})
}

// ParseLaneEnv 是归因阶梯的第二级：从 /proc/<pid>/environ 的原始字节里
// 读 BRIDGE_LANE / BRIDGE_EST_MB（MEM-1 声明通道）。同键后出现者覆盖前值；
// est 非法或 <= 0 时返回 0。environ 读不到时调用方应落到 unattributed，
// 不能把未经声明的进程按默认 lane 记账。
func ParseLaneEnv(environ []byte) (lane string, estMB int64) {
	for _, kv := range strings.Split(string(environ), "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "BRIDGE_LANE":
			lane = strings.TrimSpace(v)
		case "BRIDGE_EST_MB":
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
				estMB = n
			}
		}
	}
	return lane, estMB
}

// RSSSummary 是一个 (agent 类, lane 类) 校准键的结论。
type RSSSummary struct {
	Class         string `json:"class"`
	Lane          string `json:"lane,omitempty"`
	N             int    `json:"n"`
	PlateauN      int    `json:"plateau_n,omitempty"`
	SteadyN       int    `json:"steady_n,omitempty"`
	UnknownPhaseN int    `json:"unknown_phase_n,omitempty"`

	MinMB  int64 `json:"min_mb"`
	P50MB  int64 `json:"p50_mb"`
	P90MB  int64 `json:"p90_mb"`
	MaxMB  int64 `json:"max_mb"`
	MeanMB int64 `json:"mean_mb"`

	// P90PlateauMB / P90SteadyMB 只在对应相位的样本数达到门槛时给出，
	// 否则为 0（调用方不得把 0 当作“实测 0MB”）。
	P90PlateauMB int64 `json:"p90_plateau_mb,omitempty"`
	P90SteadyMB  int64 `json:"p90_steady_mb,omitempty"`

	SeedMB     int64  `json:"seed_mb"`
	AdoptedMB  int64  `json:"adopted_mb"`
	Calibrated bool   `json:"calibrated"`
	UnderSeed  bool   `json:"under_seed,omitempty"`
	Reason     string `json:"reason"`
}

// RSSReport 是一次汇总的完整输出：统计口径 + 被丢弃的样本数 +
// 按 (class, lane) 排序的结论列表。Keys 排序固定，便于 diff 与回放。
type RSSReport struct {
	Version     int          `json:"v"`
	GeneratedMS int64        `json:"generated_ms,omitempty"`
	MinSamples  int          `json:"min_samples"`
	Accepted    int          `json:"accepted"`
	Rejected    int          `json:"rejected"`
	Duplicates  int          `json:"duplicates"`
	UnknownLane int          `json:"unknown_lane"`
	Keys        []RSSSummary `json:"keys"`
}

// SummarizeRSS 用默认时钟汇总（GeneratedMS=0），便于纯函数测试。
func SummarizeRSS(p Policy, samples []RSSSample, minN int) RSSReport {
	return SummarizeRSSAt(p, samples, minN, time.Time{})
}

// SummarizeRSSAt 按 (agent 类, lane 类) 汇总样本并给出采纳结论。
//
// 判定顺序（与 MEM-1 的防低估原则一致）：
//  1. 有效样本数 < minN：不采纳，AdoptedMB=播种值，reason=insufficient_samples；
//  2. p90 < 播种值：不采纳，AdoptedMB=播种值，reason=clamped_seed（under_seed）；
//  3. 否则采纳 p90，reason=adopted。
//
// 播种值取 Policy.ProfileMB(agent, "")（agent 静态 EstMB），不是 lane 系数
// 放大后的值——校准的目的就是用实测替换系数，而不是再叠一层保守值。
func SummarizeRSSAt(p Policy, samples []RSSSample, minN int, now time.Time) RSSReport {
	if minN <= 0 {
		minN = RSSMinSamplesDefault
	}
	rep := RSSReport{Version: RSSSampleVersion, MinSamples: minN}
	if !now.IsZero() {
		rep.GeneratedMS = now.UnixMilli()
	}

	type bucket struct {
		class, lane string
		all         []int64
		plateau     []int64
		steady      []int64
	}
	buckets := map[string]*bucket{}
	var order []string
	seen := map[string]bool{}

	for _, raw := range samples {
		s := NormalizeRSSSample(raw)
		if !s.Valid() {
			rep.Rejected++
			continue
		}
		if s.RawLane != "" {
			rep.UnknownLane++
		}
		// 同一会话同一进程同一毫秒的重复投递只算一次；conflict 也按重复
		// 处理（保留先到者），避免重试把 p90 拉偏。
		dupKey := fmt.Sprintf("%s\x00%d\x00%d\x00%d", s.Session, s.PID, s.StartTicks, s.AtMS)
		if seen[dupKey] {
			rep.Duplicates++
			continue
		}
		seen[dupKey] = true

		k := s.Class + "\x00" + s.Lane
		b := buckets[k]
		if b == nil {
			b = &bucket{class: s.Class, lane: s.Lane}
			buckets[k] = b
			order = append(order, k)
		}
		b.all = append(b.all, s.RSSMB)
		switch s.Phase {
		case RSSPhasePlateau:
			b.plateau = append(b.plateau, s.RSSMB)
		case RSSPhaseSteady:
			b.steady = append(b.steady, s.RSSMB)
		}
		rep.Accepted++
	}

	sort.Slice(order, func(i, j int) bool {
		if buckets[order[i]].class != buckets[order[j]].class {
			return buckets[order[i]].class < buckets[order[j]].class
		}
		return buckets[order[i]].lane < buckets[order[j]].lane
	})

	for _, k := range order {
		b := buckets[k]
		sum := RSSSummary{
			Class: b.class, Lane: b.lane, N: len(b.all),
			PlateauN: len(b.plateau), SteadyN: len(b.steady),
			UnknownPhaseN: len(b.all) - len(b.plateau) - len(b.steady),
			MinMB:         b.all[0], MaxMB: b.all[0],
			P50MB:  nearestRank(b.all, 0.50),
			P90MB:  nearestRank(b.all, 0.90),
			MeanMB: meanRound(b.all),
		}
		for _, v := range b.all {
			if v < sum.MinMB {
				sum.MinMB = v
			}
			if v > sum.MaxMB {
				sum.MaxMB = v
			}
		}
		if len(b.plateau) >= minN {
			sum.P90PlateauMB = nearestRank(b.plateau, 0.90)
		}
		if len(b.steady) >= minN {
			sum.P90SteadyMB = nearestRank(b.steady, 0.90)
		}

		sum.SeedMB = p.ProfileMB(sum.Class, "")
		if sum.SeedMB <= 0 {
			sum.SeedMB = RSSDefaultSeedMB
		}
		switch {
		case sum.N < minN:
			sum.AdoptedMB, sum.Reason = sum.SeedMB, RSSReasonTooFew
		case sum.P90MB < sum.SeedMB:
			sum.AdoptedMB, sum.Reason = sum.SeedMB, RSSReasonClamped
			sum.UnderSeed = true
		default:
			sum.AdoptedMB, sum.Reason = sum.P90MB, RSSReasonAdopted
			sum.Calibrated = true
		}
		rep.Keys = append(rep.Keys, sum)
	}
	return rep
}

// nearestRank 取分位数（nearest-rank 法，index = ceil(q×n)-1）。
// 不做线性插值：MB 是整数，插值会造出没有出现过的“样本值”，
// 离线复核时对不上原始行。
func nearestRank(vals []int64, q float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]int64(nil), vals...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := int(math.Ceil(q*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return s[idx]
}

func meanRound(vals []int64) int64 {
	var sum int64
	for _, v := range vals {
		sum += v
	}
	return int64(math.Round(float64(sum) / float64(len(vals))))
}

// WriteRSSSamples 按 JSONL 追加写采样记录（一行一条，稳定字段顺序）。
// 不做压缩/去重：去重是汇总阶段的职责，原始数据必须保持“采集到什么写什么”。
func WriteRSSSamples(w io.Writer, samples []RSSSample) error {
	if w == nil {
		return fmt.Errorf("rsscal: nil writer")
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for i, s := range samples {
		s = NormalizeRSSSample(s)
		if err := enc.Encode(s); err != nil {
			return fmt.Errorf("rsscal: encode sample %d: %w", i, err)
		}
	}
	return nil
}

// ReadRSSSamples 读 JSONL 采样记录。空行跳过；版本缺失或不为 1 直接报错
// （带上行号），未知字段忽略——新增字段不需要升级读取端。
func ReadRSSSamples(r io.Reader) ([]RSSSample, error) {
	if r == nil {
		return nil, fmt.Errorf("rsscal: nil reader")
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var out []RSSSample
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var s RSSSample
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			return nil, fmt.Errorf("rsscal: line %d: %w", line, err)
		}
		if s.Version != RSSSampleVersion {
			return nil, fmt.Errorf("rsscal: line %d: unsupported version %d (want %d)",
				line, s.Version, RSSSampleVersion)
		}
		out = append(out, NormalizeRSSSample(s))
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("rsscal: read: %w", err)
	}
	return out, nil
}
