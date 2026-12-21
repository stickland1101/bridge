package dash

// 探活分级（阶段 4：按后端重要性分档 + 到期才采）。
//
// 背景：dash 每 5s 对所有后端做一整套采样——健康检查（Router.All）、
// sysinfo、进程表，三个请求/后端/轮。性能实测说探活不是当前瓶颈，但
// 请求量随后端数线性增长；OSS 的成熟做法（etcd 的 list+watch、Prometheus
// 的分级抓取）都是“重要对象密集看、冷对象稀疏看、一旦变化立刻加密”。
//
// 本文件是这条策略的唯一实现点，处方的“秒数”只写在这里：
//
//   - 档位与默认间隔：ProbeTierCritical 5s / ProbeTierNormal 15s /
//     ProbeTierLow 30s（DefaultProbeTierPolicy）；配置覆盖见
//     LoadProbeTierPolicy，命令行见 cmd/bridge 的 -probe-tiers。
//   - 分档规则：同样只在 DefaultProbeTierPolicy 的 Rules 表里，按
//     kind / priority / 名称通配顺序匹配，先命中先用。
//   - 到期判断与计数：probeGate。每轮 StartRound → Due 决定“这一轮
//     探不探”→ 真探后 Observe 记账并排下一次到期时间。
//
// 计数口径（探活请求量下降的复测依据）：
//
//	baseline = Σ_轮 ( 本轮登记的后端数 × 该后端的采样权重 )
//	probes   = Σ_轮 ( 本轮真正到点采样的后端数 × 权重 )
//	降幅     = 1 - probes / baseline
//
// 权重定义（与改动前的行为对齐，不虚报）：
//   - backends.json 的传统后端 = 3（health + sysinfo + procs 三个请求/轮），
//     与改动前每轮无条件打三个请求一致；
//   - 动态卡片（colab 租约卡 / server 卡）= 1（只做 health）。
//
// 运行时口径从 /api/dash/probe-stats 读（字段名同 ProbeStats），
// 单测口径见 probe_tier_test.go 的 TestProbeVolumeReduction。
//
// 显示延迟（要件 3）：
//   - critical 档仍 5s 一轮，端到端（变更→显示）与改动前一致；
//   - normal/low 档的检测窗口就是档位间隔，但状态变更的确认被“提升”
//     回 5s 档（PromoteRounds 轮），且 relay 状态文件/租约文件/健康账本
//     仍是每轮 5s 读取，所以异常事件到显示不劣于 5s 档；
//   - 复测方法写在 BACKTEST-phase4.md。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
)

// ProbeTier 是探活档位。
type ProbeTier string

const (
	ProbeTierCritical ProbeTier = "critical" // 关键后端：5s
	ProbeTierNormal   ProbeTier = "normal"   // 普通后端：15s
	ProbeTierLow      ProbeTier = "low"      // 低优先级：30s
)

// 默认档位间隔（秒）。改档位请走配置，不要在别处再写一遍这些数字。
const (
	DefaultProbeCriticalS = 5
	DefaultProbeNormalS   = 15
	DefaultProbeLowS      = 30
)

// probeDueSlack 是“到点判定”的容差。
//
// 采集 ticker 和档位间隔同量级（默认 tick 5s、critical 档 5s）时，调度抖动
// 会让“刚好到点”被判成没到点，关键后端就漏一轮（10s 才刷一次），显示延迟
// 当场劣化。给 1s 容差后：关键档仍每轮都探（等价于改动前的行为），
// 慢档也不会因为抖动多探一轮。
const probeDueSlack = time.Second

// 采样权重：传统后端每轮三个请求（health/sysinfo/procs），动态卡片一个。
// 本机后端（local）用 probeWeightNone：它一个请求都不发，算进基线只会虚报
// 降幅，所以既不进基线也不进分子。
const (
	probeWeightBackend = 3
	probeWeightCard    = 1
	probeWeightNone    = -1
)

// ProbeKind 是被计数的探活请求种类。
type ProbeKind string

const (
	ProbeKindHealth ProbeKind = "health"
	ProbeKindSys    ProbeKind = "sysinfo"
	ProbeKindProcs  ProbeKind = "procs"
)

// ProbeTierRule 是一条分档规则；字段之间是“与”，规则之间是“或”（先命中先用）。
// 全空的规则等价于“匹配一切”，可以用来写兜底档。
type ProbeTierRule struct {
	// Kind 命中后端 kind（如 "colab"）；空表示不限。
	Kind string `json:"kind,omitempty"`
	// MinPriority 命中 priority >= 该值的后端；0 表示不限。
	MinPriority int `json:"min_priority,omitempty"`
	// NameGlobs 命中后端名（path.Match 语法）；空表示不限。
	NameGlobs []string `json:"name_globs,omitempty"`
	// Tier 是命中后使用的档位。
	Tier ProbeTier `json:"tier"`
}

// ProbeTierPolicy 是探活分级策略。
type ProbeTierPolicy struct {
	// Intervals 是档位 → 采活间隔。缺项按默认间隔补齐。
	Intervals map[ProbeTier]time.Duration `json:"-"`
	// Rules 是分档规则，顺序匹配，先命中先用。
	Rules []ProbeTierRule `json:"rules,omitempty"`
	// Default 是没有任何规则命中时的档位。
	Default ProbeTier `json:"default,omitempty"`
	// PromoteOnChange 表示观察到状态变化后，把该后端提升回 critical
	// 档确认若干轮（默认 2 轮），保证“变更 → 显示”不劣于 5s 档。
	PromoteOnChange bool `json:"promote_on_change"`
	// PromoteRounds 是提升后按 critical 档调度的轮数（默认 2）。
	PromoteRounds int `json:"promote_rounds,omitempty"`
}

// DefaultProbeTierPolicy 是出厂分档：priority 是 backends.json 里本来就有的
// “重要性”旋钮（router 对未设置的条目填 10），所以默认直接按 priority 分：
//
//	priority >= 20   → critical（关键后端，5s，与改动前完全一致）
//	priority 10..19  → normal（普通后端，15s）
//	priority < 10    → low（低优先级，30s）
//
// kind=colab 的临时 runtime 先命中第一条 low：它们本来就有租约/relay 事件，
// 掉线由事件路径比 5s 轮询更早发现，不值得每 5s 打满。
//
// 要保某个后端一定 5s，把它 priority 提到 20，或加一条 name_globs 规则。
func DefaultProbeTierPolicy() ProbeTierPolicy {
	return ProbeTierPolicy{
		Intervals: map[ProbeTier]time.Duration{
			ProbeTierCritical: DefaultProbeCriticalS * time.Second,
			ProbeTierNormal:   DefaultProbeNormalS * time.Second,
			ProbeTierLow:      DefaultProbeLowS * time.Second,
		},
		Rules: []ProbeTierRule{
			{Kind: "colab", Tier: ProbeTierLow},
			{MinPriority: 20, Tier: ProbeTierCritical},
			{MinPriority: 10, Tier: ProbeTierNormal},
		},
		Default:         ProbeTierLow,
		PromoteOnChange: true,
		PromoteRounds:   2,
	}
}

// probeTiersFile 是 -probe-tiers JSON 的落盘结构（秒为单位，便于手写）。
type probeTiersFile struct {
	CriticalS       *int            `json:"critical_s,omitempty"`
	NormalS         *int            `json:"normal_s,omitempty"`
	LowS            *int            `json:"low_s,omitempty"`
	Rules           []ProbeTierRule `json:"rules,omitempty"`
	Default         string          `json:"default,omitempty"`
	PromoteOnChange *bool           `json:"promote_on_change,omitempty"`
	PromoteRounds   int             `json:"promote_rounds,omitempty"`
}

// LoadProbeTierPolicy 读一份 JSON 覆盖默认策略；文件里缺的项沿用默认值。
func LoadProbeTierPolicy(p string) (ProbeTierPolicy, error) {
	pol := DefaultProbeTierPolicy()
	if p == "" {
		return pol, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return pol, fmt.Errorf("读探活分档配置 %s: %w", p, err)
	}
	var f probeTiersFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return pol, fmt.Errorf("解析探活分档配置 %s: %w", p, err)
	}
	if f.CriticalS != nil && *f.CriticalS > 0 {
		pol.Intervals[ProbeTierCritical] = time.Duration(*f.CriticalS) * time.Second
	}
	if f.NormalS != nil && *f.NormalS > 0 {
		pol.Intervals[ProbeTierNormal] = time.Duration(*f.NormalS) * time.Second
	}
	if f.LowS != nil && *f.LowS > 0 {
		pol.Intervals[ProbeTierLow] = time.Duration(*f.LowS) * time.Second
	}
	if len(f.Rules) > 0 {
		pol.Rules = f.Rules
	}
	if f.Default != "" {
		pol.Default = ProbeTier(strings.ToLower(strings.TrimSpace(f.Default)))
	}
	if f.PromoteOnChange != nil {
		pol.PromoteOnChange = *f.PromoteOnChange
	}
	if f.PromoteRounds > 0 {
		pol.PromoteRounds = f.PromoteRounds
	}
	return pol.normalized(), nil
}

// normalized 补齐缺项，保证 Interval/TierFor 不会拿到空值。
func (p ProbeTierPolicy) normalized() ProbeTierPolicy {
	def := DefaultProbeTierPolicy()
	if p.Intervals == nil {
		p.Intervals = map[ProbeTier]time.Duration{}
	}
	for tier, d := range def.Intervals {
		if p.Intervals[tier] <= 0 {
			p.Intervals[tier] = d
		}
	}
	if p.Default == "" {
		p.Default = def.Default
	}
	if p.PromoteRounds <= 0 {
		p.PromoteRounds = def.PromoteRounds
	}
	return p
}

// Interval 返回档位间隔；未知档位按 critical（宁可多探，不静默变慢）。
func (p ProbeTierPolicy) Interval(t ProbeTier) time.Duration {
	p = p.normalized()
	if d, ok := p.Intervals[t]; ok && d > 0 {
		return d
	}
	return p.Intervals[ProbeTierCritical]
}

// probeSubject 是被分档的一个观测对象（传统后端或动态卡片）。
type probeSubject struct {
	Name     string
	Kind     string
	Priority int
	// Weight 是该对象每轮的采样请求数（传统后端 3，动态卡片 1）。
	Weight int
}

// key 是分级门内部映射的键：同样名字的传统后端与动态卡片是两路探活，
// 不能互相覆盖到期时间/上轮状态。
func (s probeSubject) key() string { return s.Kind + "/" + s.Name }

func (s probeSubject) weight() int {
	if s.Weight == probeWeightNone {
		return 0
	}
	if s.Weight > 0 {
		return s.Weight
	}
	return probeWeightCard
}

// TierFor 按规则表给一个后端分档。
func (p ProbeTierPolicy) TierFor(s probeSubject) ProbeTier {
	for _, r := range p.Rules {
		if probeRuleMatches(r, s) {
			return r.Tier
		}
	}
	if p.Default != "" {
		return p.Default
	}
	return ProbeTierLow
}

func probeRuleMatches(r ProbeTierRule, s probeSubject) bool {
	if r.Kind != "" && !strings.EqualFold(strings.TrimSpace(r.Kind), strings.TrimSpace(s.Kind)) {
		return false
	}
	if r.MinPriority > 0 && s.Priority < r.MinPriority {
		return false
	}
	if len(r.NameGlobs) > 0 {
		hit := false
		for _, g := range r.NameGlobs {
			if ok, err := path.Match(g, s.Name); err == nil && ok {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// gateState 是上一轮观察到的状态，用于“变更即提升”。
type gateState struct {
	seen bool
	ok   bool
	note string
	at   time.Time
}

// ProbeStats 是探活计数的可复测口径（JSON 直接给 /api/dash/probe-stats）。
type ProbeStats struct {
	// Enabled 为 false 表示本轮部署没开分级（等价于改动前的全量 5s 采集）。
	Enabled bool `json:"enabled"`
	// Round 是已完成的采集轮数。
	Round int64 `json:"round"`
	// Probes / BaselineProbes 是上面的“降幅”口径。
	Probes         int64 `json:"probes"`
	BaselineProbes int64 `json:"baseline_probes"`
	// Reduction 是 1 - probes/baseline（0..1）；未开分级时为 0。
	Reduction float64 `json:"reduction"`
	// ByKind / ByTier 是分类明细。
	ByKind map[string]int64 `json:"by_kind"`
	ByTier map[string]int64 `json:"by_tier"`
	// StateChanges 是观察到的状态变更次数；PromotedProbes 是因变更被
	// 提升回 critical 档的次数（证明“变更 → 显示”仍走 5s 档）。
	StateChanges   int64 `json:"state_changes"`
	PromotedProbes int64 `json:"promoted_probes"`
	// Subjects 是本轮登记的后端数（含动态卡片）。
	Subjects int `json:"subjects"`
	// IntervalsS 是当前生效的档位间隔（秒），便于线上核对配置。
	IntervalsS map[string]int `json:"intervals_s"`
	// Since 是计数起点（进程启动）。
	Since time.Time `json:"since"`
	// Targets 是逐目标对账：requests 是真实发出的 TCP/HTTP 探活数，
	// suppressed 是按 relay 会话表抑制的次数。relay_backend 的 requests
	// 必须恒为 0；direct 只代表显式直连（非 relay）执行端。
	Targets map[string]probeTargetStat `json:"targets,omitempty"`
	// RelayBackendRequests / DirectRequests 是 Targets 的分类合计。
	RelayBackendRequests int64 `json:"relay_backend_requests"`
	DirectRequests       int64 `json:"direct_requests"`
}

// probeGate 是分级调度的全部状态。Refresh 是唯一使用者（单 goroutine），
// 但 /api/dash/probe-stats 会并发读，所以对外方法都持锁。
type probeGate struct {
	mu     sync.Mutex
	policy ProbeTierPolicy
	now    func() time.Time

	next    map[string]time.Time // 下一次到期时间
	last    map[string]gateState // 上一轮状态（变更提升用）
	promote map[string]int       // 剩余提升轮数
	ready   map[string]bool      // 本轮是否已判过到期（每轮重置）

	// 每轮的基线登记去重：同一轮里同一个名字只算一次基线。
	expected map[string]bool

	stats ProbeStats
}

func newProbeGate(p ProbeTierPolicy) *probeGate {
	g := &probeGate{
		policy:  p.normalized(),
		now:     time.Now,
		next:    map[string]time.Time{},
		last:    map[string]gateState{},
		promote: map[string]int{},
		ready:   map[string]bool{},
		stats: ProbeStats{
			Enabled: true,
			ByKind:  map[string]int64{},
			ByTier:  map[string]int64{},
			Since:   time.Now(),
		},
	}
	g.stats.IntervalsS = g.intervalSeconds()
	return g
}

func (g *probeGate) intervalSeconds() map[string]int {
	out := map[string]int{}
	for tier, d := range g.policy.Intervals {
		out[string(tier)] = int(d / time.Second)
	}
	return out
}

// setNow 只给测试用：注入可控时钟，免得单测 sleep 30 秒。
func (g *probeGate) setNow(f func() time.Time) {
	if f == nil {
		return
	}
	g.mu.Lock()
	g.now = f
	g.mu.Unlock()
}

// StartRound 开始一轮采集：清空“本轮已判”集合，后续 Expect/Due 都按这轮算。
func (g *probeGate) StartRound() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.stats.Round++
	g.ready = map[string]bool{}
	g.expected = map[string]bool{}
	return now
}

// Expect 登记“这一轮本来会采样的对象”，计入基线。
// 不论到不到点都要登记，否则降幅会被算小（自欺）。
func (g *probeGate) Expect(s probeSubject) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.expected[s.key()] {
		return
	}
	g.expected[s.key()] = true
	g.stats.BaselineProbes += int64(s.weight())
}

// Due 判断这一轮到不到点。首次出现（没有 next 记录）一律算到点，
// 保证新后端/新卡片第一轮就有真实数据，不会先空一拍。
func (g *probeGate) Due(s probeSubject, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := s.key()
	if g.ready[key] {
		// 同一轮里已经判过：按同一轮的结论走（避免轮内多次调用抖动）。
		n, ok := g.next[key]
		return !ok || !now.Add(probeDueSlack).Before(n)
	}
	g.ready[key] = true
	n, ok := g.next[key]
	return !ok || !now.Add(probeDueSlack).Before(n)
}

// Observe 记一次真实探活：计入探活数/分类/变更提升，并排下一次到期时间。
func (g *probeGate) Observe(s probeSubject, kind ProbeKind, ok bool, note string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w := s.weight()
	g.stats.Probes += int64(w)
	g.stats.ByKind[string(kind)] += int64(w)

	tier := g.policy.TierFor(s)
	g.stats.ByTier[string(tier)] += int64(w)

	key := s.key()
	prev := g.last[key]
	changed := prev.seen && (prev.ok != ok || prev.note != note)
	if changed {
		g.stats.StateChanges++
		if g.policy.PromoteOnChange {
			g.promote[key] = g.policy.PromoteRounds
		}
	}
	g.last[key] = gateState{seen: true, ok: ok, note: note, at: now}

	interval := g.policy.Interval(tier)
	if g.promote[key] > 0 {
		g.promote[key]--
		interval = g.policy.Interval(ProbeTierCritical)
		if changed {
			g.stats.PromotedProbes++
		}
	}
	g.next[key] = now.Add(interval)
}

// ProbeStats 返回当前计数（深拷贝，调用方可随便改）。
func (g *probeGate) ProbeStats() ProbeStats {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.stats
	out.ByKind = copyCounter(g.stats.ByKind)
	out.ByTier = copyCounter(g.stats.ByTier)
	out.IntervalsS = map[string]int{}
	for k, v := range g.stats.IntervalsS {
		out.IntervalsS[k] = v
	}
	out.Subjects = len(g.expected)
	if out.BaselineProbes > 0 {
		out.Reduction = 1 - float64(out.Probes)/float64(out.BaselineProbes)
	}
	return out
}

func copyCounter(in map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// —— Collector 侧的接线 ——

// probeGateOf 返回分级门；未启用时返回 nil（保持改动前的全量 5s 采集）。
func (c *Collector) probeGateOf() *probeGate {
	if c == nil {
		return nil
	}
	return c.gate
}

// ProbeStats 给 /api/dash/probe-stats 用；未启用分级时返回 Enabled=false。
func (c *Collector) ProbeStats() ProbeStats {
	var st ProbeStats
	if g := c.probeGateOf(); g != nil {
		st = g.ProbeStats()
		st.Enabled = true
	}
	st.Targets, st.RelayBackendRequests, st.DirectRequests = c.probeAudit.snapshot()
	return st
}

// backendSubjects 把 backends.json 的后端翻成观测对象。
func (c *Collector) backendSubjects() ([]client.Backend, []probeSubject) {
	bs := c.rt.Config().Backends
	subs := make([]probeSubject, 0, len(bs))
	for _, b := range bs {
		subs = append(subs, backendSubject(b))
	}
	return bs, subs
}

func backendSubject(b client.Backend) probeSubject {
	w := probeWeightBackend
	if b.Local {
		// 本机后端零请求：不参与降幅统计。
		w = probeWeightNone
	}
	return probeSubject{Name: b.Name, Kind: b.Kind, Priority: b.Priority, Weight: w}
}

// probeRows 取本轮的后端健康行。
//
// 启用分级时走 Router.AllDue：只对到点的后端真探活，其余直接用 Router
// 缓存合成（不发请求）；未启用时保持原来的全量 rt.All。
func (c *Collector) probeRows(ctx context.Context, relay *RelayState) ([]router.Row, time.Time, map[string]bool) {
	targets := newRelayTargetSet(relay)
	g := c.probeGateOf()
	if g == nil {
		// 未启用分级也要守住 relay 后端：不能因为没开分级就回到全量探活。
		rows := c.rt.AllDue(ctx, func(b client.Backend) bool {
			if targets.matches(b.URL) {
				c.probeAudit.note(b.Name, probeClassRelayBackend, 0, true)
				return false
			}
			return true
		})
		return rows, time.Now(), nil
	}
	now := g.StartRound()
	bs, subs := c.backendSubjects()
	for _, s := range subs {
		g.Expect(s)
	}
	due := make(map[string]bool, len(bs))
	rows := c.rt.AllDue(ctx, func(b client.Backend) bool {
		if targets.matches(b.URL) {
			c.probeAudit.note(b.Name, probeClassRelayBackend, 0, true)
			due[b.Name] = false
			return false
		}
		d := g.Due(backendSubject(b), now)
		due[b.Name] = d
		if d {
			c.probeAudit.note(b.Name, probeClassDirect, 1, false)
		}
		return d
	})
	for _, r := range rows {
		if !due[r.Backend.Name] {
			continue
		}
		g.Observe(backendSubject(r.Backend), ProbeKindHealth, r.OK, r.Health.ErrText, now)
	}
	return rows, now, due
}

// cardDue 判断一张动态卡片这一轮到不到点；同时登记基线。
// kind/priority 用于分档（colab 卡默认 low，server 卡按 priority）。
func (c *Collector) cardDue(name, kind string, priority int, now time.Time) bool {
	g := c.probeGateOf()
	if g == nil {
		return true
	}
	s := probeSubject{Name: name, Kind: kind, Priority: priority, Weight: probeWeightCard}
	g.Expect(s)
	return g.Due(s, now)
}

// cardObserved 记一次动态卡片的健康探活结果。未探（缓存回填）时不要调。
func (c *Collector) cardObserved(name, kind string, priority int, h client.Health, now time.Time) {
	g := c.probeGateOf()
	if g == nil {
		return
	}
	g.Observe(probeSubject{Name: name, Kind: kind, Priority: priority, Weight: probeWeightCard},
		ProbeKindHealth, h.OK, h.ErrText, now)
}

// sampleSys 取一张传统卡片的画像：到点则现拉并缓存，未到点用上次样本。
// 返回 (画像, 采样时刻 Unix 秒, 是否本轮现采)。
func (c *Collector) sampleSys(ctx context.Context, row router.Row, fresh, allowProbe bool) (proto.SysInfo, int64, bool) {
	if !fresh {
		if s, at, ok := c.cachedSys(row.Backend.Name); ok {
			return s, at.Unix(), false
		}
		// 没有历史样本（新后端/刚重启）：只有允许探活时才补采。
	}
	if !allowProbe {
		if s, at, ok := c.cachedSys(row.Backend.Name); ok {
			return s, at.Unix(), false
		}
		return proto.SysInfo{}, 0, false
	}
	si := c.sysFor(ctx, row)
	at := time.Now()
	c.storeSys(row.Backend.Name, si, at)
	c.probeAudit.note(row.Backend.Name, probeClassDirect, 1, false)
	return si, at.Unix(), true
}

// sampleProcs 同上，取进程表。allowProbe=false 时只用缓存。
func (c *Collector) sampleProcs(ctx context.Context, row router.Row, allowProbe bool) (proto.Procs, bool) {
	if !allowProbe {
		if pr, ok := c.cachedProcs(row.Backend.Name); ok {
			return pr, false
		}
		return proto.Procs{}, false
	}
	pr := c.procsFor(ctx, row)
	c.storeProcs(row.Backend.Name, pr)
	c.probeAudit.note(row.Backend.Name, probeClassDirect, 1, false)
	return pr, true
}

func (c *Collector) cachedSys(name string) (proto.SysInfo, time.Time, bool) {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	s, ok := c.sysSamples[name]
	if !ok {
		return proto.SysInfo{}, time.Time{}, false
	}
	return s.sys, s.at, true
}

func (c *Collector) storeSys(name string, si proto.SysInfo, at time.Time) {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	if c.sysSamples == nil {
		c.sysSamples = map[string]sysSample{}
	}
	c.sysSamples[name] = sysSample{sys: si, at: at}
}

func (c *Collector) cachedProcs(name string) (proto.Procs, bool) {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	p, ok := c.procsSamples[name]
	if !ok {
		return proto.Procs{}, false
	}
	return p.procs, true
}

func (c *Collector) storeProcs(name string, pr proto.Procs) {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	if c.procsSamples == nil {
		c.procsSamples = map[string]procsSample{}
	}
	c.procsSamples[name] = procsSample{procs: pr, at: time.Now()}
}

// —— 动态卡片的未到点回填 ——
//
// collectColabCards/collectServerCards 每轮都从状态文件重建卡片，探活字段
// 默认是零值。等级档位未到点时不发请求，必须把上一轮已经落地的探活字段
// 搬回来，否则卡片会“闪一下离线”。

// beginCardRound 在每轮采集开头把上一轮快照挪到“上一轮”位（Refresh 调）。
func (c *Collector) beginCardRound() {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	c.cardsPrev = c.cardsNow
	c.cardsNow = make(map[string]Backend, len(c.cardsPrev))
}

// storeCards 记下本轮动态卡片的完整探活结果（各 collector 的返回前调）。
func (c *Collector) storeCards(cards []Backend) {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	if c.cardsNow == nil {
		c.cardsNow = make(map[string]Backend, len(cards))
	}
	for _, card := range cards {
		c.cardsNow[card.Name] = card
	}
}

// carryPrevCard 把上一轮同一张卡的探活字段搬回新卡。只搬“探活产出的值”，
// 不搬这一轮刚从状态文件重算的元数据（URL/租约/relay/身份）。
func (c *Collector) carryPrevCard(card *Backend) {
	if card == nil {
		return
	}
	c.sampleMu.Lock()
	prev, ok := c.cardsPrev[card.Name]
	c.sampleMu.Unlock()
	if !ok {
		return
	}
	card.OK = prev.OK
	card.Online = prev.Online
	card.OnlineSource = prev.OnlineSource
	card.LastSeenAt = prev.LastSeenAt
	card.OfflineForS = prev.OfflineForS
	card.HealthPending = prev.HealthPending
	card.ProbeOK = prev.ProbeOK
	card.NeedsConfirm = prev.NeedsConfirm
	card.SnapshotBacked = prev.SnapshotBacked
	card.State = prev.State
	card.StateText = prev.StateText
	card.ProbeErr = prev.ProbeErr
	card.ProfileAgeS = prev.ProfileAgeS
	card.ProfileStale = prev.ProfileStale
	card.LatencyMS = prev.LatencyMS
	card.Active = prev.Active
	card.MaxJobs = prev.MaxJobs
	card.Sessions = prev.Sessions
	card.MaxSessions = prev.MaxSessions
	card.MaxSessionsUnknown = prev.MaxSessionsUnknown
	card.SessionIdleS = prev.SessionIdleS
	card.Load1 = prev.Load1
	card.CPU = prev.CPU
	card.MemTotalMB = prev.MemTotalMB
	card.MemAvailMB = prev.MemAvailMB
	card.Telemetry = prev.Telemetry
	card.FreeSessions = prev.FreeSessions
	card.Serviceable = prev.Serviceable
	card.Err = prev.Err
	card.Version = prev.Version
	card.HostHex = prev.HostHex
	card.Fresh = false
}

// maybeLogProbeStats 每 60 轮往 stderr 打一行计数，线上不抓包也能看降幅。
func (c *Collector) maybeLogProbeStats() {
	g := c.probeGateOf()
	if g == nil {
		return
	}
	st := g.ProbeStats()
	if st.Round == 0 || st.Round%60 != 0 {
		return
	}
	reduction := 0.0
	if st.BaselineProbes > 0 {
		reduction = 100 * (1 - float64(st.Probes)/float64(st.BaselineProbes))
	}
	fmt.Fprintf(os.Stderr,
		"dash: 探活分级 %d 轮 探活=%d 基线=%d 降幅=%.1f%% 变更=%d 间隔=%v\n",
		st.Round, st.Probes, st.BaselineProbes, reduction, st.StateChanges, st.IntervalsS)
}
