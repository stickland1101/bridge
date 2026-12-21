package dash

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

// ThreePoolState is the read-only supply view used by the dash. It deliberately
// contains lease health metadata only; credentials and session identifiers are
// never copied from the source files.
type ThreePoolState struct {
	Sources []SupplySource `json:"sources"`
	// Residents 是 discovery 到的 resident provider 供给（Kind=resident）；
	// 无 resident 接入时为空切片，前端渲染通用空态文案。
	Residents    []SupplySource  `json:"residents"`
	Metrics      []RuntimeMetric `json:"metrics"`
	Leases       []LeaseDetail   `json:"leases"`
	Gate         FloorGate       `json:"gate"`
	Sentinel     SentinelMarker  `json:"sentinel"`
	KaggleBudget KaggleBudget    `json:"kaggle_budget"`
	// LeaseReconcile is the read-side legacy-vs-unified-DB per-pool
	// reconciliation; nil when the unified DB lease read is not enabled.
	LeaseReconcile *LeaseReconcile `json:"lease_reconcile,omitempty"`
	Error          string          `json:"error,omitempty"`
	Stale          bool            `json:"stale,omitempty"`
}

const threePoolCacheTTL = 60 * time.Second

// cachedThreePool returns an isolated three-pool snapshot. A successful
// collection is reused for 60 seconds; a failed refresh serves the last good
// snapshot and marks it stale so the page can explain that it is old.
func (c *Collector) cachedThreePool() *ThreePoolState {
	c.threePoolMu.Lock()
	defer c.threePoolMu.Unlock()

	now := time.Now()
	if c.threePoolNow != nil {
		now = c.threePoolNow()
	}
	if c.threePoolCached != nil && !now.Before(c.threePoolCachedAt) && now.Sub(c.threePoolCachedAt) < threePoolCacheTTL {
		return cloneThreePoolState(c.threePoolCached)
	}

	state, err := c.collectThreePool()
	if err == nil && state != nil {
		state = cloneThreePoolState(state)
		state.Stale = false
		c.threePoolCached = state
		c.threePoolCachedAt = now
		return cloneThreePoolState(state)
	}

	message := "三池数据采集失败"
	if err != nil {
		message += ": " + err.Error()
	}
	if c.threePoolCached != nil {
		state = cloneThreePoolState(c.threePoolCached)
		state.Stale = true
		state.Error = message
		return state
	}
	return &ThreePoolState{
		Sources: []SupplySource{}, Metrics: []RuntimeMetric{}, Leases: []LeaseDetail{},
		Stale: true, Error: message,
	}
}

func (c *Collector) collectThreePool() (state *ThreePoolState, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			state = nil
			err = fmt.Errorf("三池数据采集 panic: %v", recovered)
		}
	}()
	if c.threePoolCollect == nil {
		return collectThreePool(c.cfg, c.cfg.SchedPolicyPath, nil), nil
	}
	return c.threePoolCollect()
}

// cloneThreePoolState is deliberately explicit: the pointer fields in lease
// and metric rows must be copied too, or a caller can mutate the cache through
// a returned snapshot.
func cloneThreePoolState(in *ThreePoolState) *ThreePoolState {
	if in == nil {
		return nil
	}
	out := *in
	out.Sources = append([]SupplySource(nil), in.Sources...)
	out.Residents = append([]SupplySource(nil), in.Residents...)
	out.Metrics = make([]RuntimeMetric, len(in.Metrics))
	for i, metric := range in.Metrics {
		out.Metrics[i] = metric
		out.Metrics[i].EffectiveMinutes = cloneFloat(metric.EffectiveMinutes)
		out.Metrics[i].CompletionRate = cloneFloat(metric.CompletionRate)
		out.Metrics[i].EffectiveStartP95 = cloneFloat(metric.EffectiveStartP95)
		out.Metrics[i].InterruptionLoss = cloneFloat(metric.InterruptionLoss)
		out.Metrics[i].MedianRULSeconds = cloneFloat(metric.MedianRULSeconds)
	}
	out.Leases = make([]LeaseDetail, len(in.Leases))
	for i, lease := range in.Leases {
		out.Leases[i] = lease
		out.Leases[i].SH30m = cloneFloat(lease.SH30m)
		out.Leases[i].SH2h = cloneFloat(lease.SH2h)
		out.Leases[i].RULSeconds = cloneFloat(lease.RULSeconds)
		out.Leases[i].Busy = cloneBool(lease.Busy)
		out.Leases[i].Register = cloneRegister(lease.Register)
	}
	out.Gate.Contribs = append([]FloorContrib(nil), in.Gate.Contribs...)
	out.Sentinel = SentinelMarker{Source: in.Sentinel.Source, Leases: map[string]SentinelLease{}}
	for k, v := range in.Sentinel.Leases {
		out.Sentinel.Leases[k] = v
	}
	out.KaggleBudget = KaggleBudget{Day: in.KaggleBudget.Day, State: in.KaggleBudget.State, Accounts: append([]KaggleBudgetAccount(nil), in.KaggleBudget.Accounts...)}
	if in.LeaseReconcile != nil {
		r := *in.LeaseReconcile
		r.Pools = append([]LeasePoolReconcile(nil), in.LeaseReconcile.Pools...)
		for i := range r.Pools {
			r.Pools[i].LegacyPools = append([]string(nil), r.Pools[i].LegacyPools...)
		}
		out.LeaseReconcile = &r
	}
	return &out
}

func cloneFloat(in *float64) *float64 {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func cloneRegister(in *RegisterTriple) *RegisterTriple {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func cloneBool(in *bool) *bool {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

type SupplySource struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// Kind 是供给类别：leased（租约池）|resident（常驻供给）。
	Kind string `json:"kind,omitempty"`
	// Provider 是该供给源的 provider 名（discovery 源为 status 文件的
	// provider 字段，legacy 租约文件源为其来源键）。
	Provider       string `json:"provider,omitempty"`
	Path           string `json:"path,omitempty"`
	State          string `json:"state"` // observed, missing, invalid, empty
	Total          int    `json:"total"`
	Serviceable    int    `json:"serviceable"`
	ActiveStarting int    `json:"active_starting"`
	Active         string `json:"active,omitempty"`
	Warm           string `json:"warm,omitempty"`
	Draining       int    `json:"draining"`
	Updated        int64  `json:"updated,omitempty"`
	Error          string `json:"error,omitempty"`
}

type RuntimeMetric struct {
	Source            string   `json:"source"`
	Window            string   `json:"window"`
	EffectiveMinutes  *float64 `json:"effective_minutes,omitempty"`
	CompletionRate    *float64 `json:"completion_rate,omitempty"`
	EffectiveStartP95 *float64 `json:"effective_start_p95_s,omitempty"`
	InterruptionLoss  *float64 `json:"interruption_loss_min,omitempty"`
	MedianRULSeconds  *float64 `json:"median_rul_s,omitempty"`
	Samples           int      `json:"samples"`
	GeneratedAt       int64    `json:"generated_at,omitempty"`
	State             string   `json:"state"`
}

type LeaseDetail struct {
	Source       string          `json:"source"`
	Account      string          `json:"account,omitempty"`
	Backend      string          `json:"backend,omitempty"`
	Status       string          `json:"status,omitempty"`
	Role         string          `json:"role,omitempty"`
	ExpiresAt    int64           `json:"expires_at,omitempty"`
	SH30m        *float64        `json:"s_h_30m,omitempty"`
	SH30mSamples int             `json:"s_h_30m_samples,omitempty"`
	SH2h         *float64        `json:"s_h_2h,omitempty"`
	SH2hSamples  int             `json:"s_h_2h_samples,omitempty"`
	RULSeconds   *float64        `json:"rul_s,omitempty"`
	RULSamples   int             `json:"rul_samples,omitempty"`
	Busy         *bool           `json:"busy,omitempty"`
	Draining     bool            `json:"draining,omitempty"`
	Degraded     bool            `json:"degraded,omitempty"`
	Updated      int64           `json:"updated,omitempty"`
	Sentinel     bool            `json:"sentinel,omitempty"`
	SentinelMode string          `json:"sentinel_mode,omitempty"`
	Site         string          `json:"site,omitempty"`
	QueueLatency string          `json:"queue_latency,omitempty"`
	Register     *RegisterTriple `json:"register,omitempty"`

	// 稳定身份卡（P0）：主键不含 host；host 只做小字副标。
	IdentityKey  string `json:"identity_key,omitempty"`
	AccountAlias string `json:"account_alias,omitempty"`
	LeaseIDShort string `json:"lease_id_short,omitempty"`
	HostHex      string `json:"host_hex,omitempty"`
	Region       string `json:"region,omitempty"`
	IsOnline     bool   `json:"is_online,omitempty"` // 派生值，不落快照
	OnlineSource string `json:"online_source,omitempty"`
	LastSeenAt   int64  `json:"last_seen_at,omitempty"`
	OfflineForS  int64  `json:"offline_for_s,omitempty"`
	NeedsConfirm bool   `json:"needs_confirm,omitempty"`
}

type FloorContrib struct {
	Source        string `json:"source"`
	Serviceable   int    `json:"serviceable"`
	SentinelCount int    `json:"sentinel_count"`
	Counted       int    `json:"counted"` // floor 口径内计数（哨兵不计）
}

type FloorGate struct {
	Known                bool   `json:"known"`
	Configured           bool   `json:"configured"`      // include_leased_pools 键是否显式配置
	State                string `json:"state,omitempty"` // open/closed/unknown
	Basis                string `json:"basis,omitempty"`
	IncludeLeasedPools   bool   `json:"include_leased_pools"`
	CurrentFloorCount    int    `json:"current_floor_count"`
	ColabOnlyServiceable int    `json:"colab_only_serviceable"`
	// FloorPool 是 gate 关闭时 floor 实际计数的池键（数据驱动：第一个供给源），
	// 前端据此显示“仅计<floor_pool>”，不写死任何 provider 名。
	FloorPool           string         `json:"floor_pool,omitempty"`
	AllPoolsServiceable int            `json:"all_pools_serviceable"`
	Contribs            []FloorContrib `json:"contribs,omitempty"`
	Text                string         `json:"text"`
}

type leaseParamsFile struct {
	GeneratedAt int64 `json:"generated_at"`
	Now         int64 `json:"now"`
	Leases      []struct {
		Provider         string   `json:"provider"`
		Account          string   `json:"account"`
		Backend          string   `json:"backend"`
		ID               string   `json:"id"`
		Busy             *bool    `json:"busy"`
		S30m             *float64 `json:"S_30m"`
		S2h              *float64 `json:"S_2h"`
		RUL              *float64 `json:"rul_median_s"`
		S30mSamples      int      `json:"s_h_30m_samples"`
		S2hSamples       int      `json:"s_h_2h_samples"`
		RULSamples       int      `json:"rul_samples"`
		EffectiveMinutes *float64 `json:"effective_minutes_24h"`
		CompletionRate   *float64 `json:"completion_rate_24h"`
		StartP95         *float64 `json:"effective_start_p95_s_24h"`
		InterruptionLoss *float64 `json:"interruption_loss_min_24h"`
	} `json:"leases"`
}

type poolSource struct{ key, name, path, kind string }

func (c *Collector) threePoolSources() []poolSource {
	return []poolSource{
		{"colab", "Colab", c.cfg.ColabLeasePath, sched.LeaseKindColab},
		{"kaggle", "Kaggle", c.cfg.KaggleLeasePath, sched.LeaseKindKaggle},
		{"modelscope-cn", "ModelScope 国内", c.cfg.ModelScopeCNLeasePath, sched.LeaseKindModelScope},
		{"modelscope-ai", "ModelScope 国际", c.cfg.ModelScopeAILeasePath, sched.LeaseKindModelScope},
	}
}

func collectThreePool(cfg Config, policyPath string, schedState *SchedState) *ThreePoolState {
	out := &ThreePoolState{Sources: []SupplySource{}, Metrics: []RuntimeMetric{}, Leases: []LeaseDetail{}}
	pol, policyKnown, polErr := sched.LoadPolicyWithStatus(policyPath)
	out.Sentinel = loadSentinelMarker(sentinelMarkerPath())
	out.KaggleBudget = loadKaggleBudget(kaggleBudgetPath())
	out.Residents = []SupplySource{}
	// floor 池键数据驱动：沿用既有口径（第一个 legacy 供给源计数），但键名
	// 由供给源列表给出，前端与文案都不写死具体 provider。
	srcs := cSources(cfg)
	floorPool := ""
	if len(srcs) > 0 {
		floorPool = srcs[0].key
	}
	out.Gate.FloorPool = floorPool
	if polErr != nil {
		out.Gate.State = "unknown"
		out.Gate.Text = "启用门状态未知：策略文件不可读或未明确配置"
	} else if policyKnown {
		out.Gate.Known = true
		out.Gate.Configured = policyKnown
		out.Gate.IncludeLeasedPools = pol.Floor.IncludesLeasedPools()
		if out.Gate.IncludeLeasedPools {
			out.Gate.State, out.Gate.Basis = "open", "策略文件明确配置 true"
			out.Gate.Text = "启用门已翻牌：当前 floor 按跨池口径计数"
		} else {
			out.Gate.State, out.Gate.Basis = "closed", "策略文件明确配置 false"
			out.Gate.Text = "启用门未翻牌：当前 floor 只计默认池（" + floorPool + "），其余 leased 池仅影子展示"
		}
	} else if policyFileObserved(policyPath) {
		out.Gate.State, out.Gate.Basis = "closed", "策略文件缺少 floor.include_leased_pools，按默认值 false"
		out.Gate.Text = "启用门关闭：缺少 floor.include_leased_pools，依据默认值 false；当前 floor 只计默认池（" + floorPool + "）"
	} else {
		out.Gate.State = "unknown"
		out.Gate.Text = "启用门状态未知：策略文件缺失或未提供可读配置"
	}
	var allLive, floorLive int
	paramsPath := cfg.LeaseParamsPath
	if paramsPath == "" {
		paramsPath = defaultLeaseParamsPath()
	}
	params := loadLeaseParams(paramsPath)
	statuses := providerStatusesForConfig(cfg)
	knownKeys := make([]string, 0, len(srcs)+len(statuses))
	for _, src := range srcs {
		knownKeys = append(knownKeys, src.key)
	}
	for _, st := range statuses {
		knownKeys = append(knownKeys, st.Provider)
	}
	eventMetrics := loadSessionMetricsKnown(cfg.SessionEventsPath, time.Now(), knownKeys)
	for _, src := range srcs {
		ss := SupplySource{Key: src.key, Name: src.name, Kind: "leased", Provider: src.key, Path: src.path, State: "missing"}
		sentinelLive := 0
		if src.path == "" {
			ss.State = "empty"
		} else {
			var f struct {
				Updated int64      `json:"updated"`
				Leases  []leaseRow `json:"leases"`
			}
			raw, err := os.ReadFile(src.path)
			if err != nil {
				ss.Error = err.Error()
			} else if err := json.Unmarshal(raw, &f); err != nil {
				ss.State = "invalid"
				ss.Error = "租约文件格式无效"
			} else {
				ss.State = "observed"
				ss.Updated = f.Updated
				ss.Total = len(f.Leases)
				state := sched.LoadColabRuntimeStateFromSources([]sched.LeaseSource{{Kind: src.kind, Path: src.path}}, cfg.ColabControlPath, cfg.ColabHealthPath)
				live := state.LiveLeasesForPoolKind(src.kind, time.Now())
				ss.Serviceable = len(live)
				allLive += ss.Serviceable
				if src.key == floorPool {
					floorLive += ss.Serviceable
				}
				for _, l := range f.Leases {
					if l.Status == "active" || l.Status == "starting" {
						ss.ActiveStarting++
						if out.Sentinel.sentinelFor(l.ID) != nil {
							sentinelLive++
						}
					}
					if l.Role == "active" {
						ss.Active = l.Backend
					}
					if l.Role == "warm" {
						ss.Warm = l.Backend
					}
					if l.Draining {
						ss.Draining++
					}
					out.Leases = append(out.Leases, detailFor(src.key, l, params, out.Sentinel))
				}
			}
		}
		out.Sources = append(out.Sources, ss)
		metric := metricFor(src.key, params, eventMetrics[src.key])
		if ss.State == "observed" && metric.Samples == 0 {
			// source 已观测但近24h无会话：与数据缺失（missing/invalid/empty）
			// 区分，前端据此显示「近24h无会话」而非堆叠「暂无数据」。
			metric.State = "近24h无会话"
		}
		out.Metrics = append(out.Metrics, metric)
		counted := ss.Serviceable - sentinelLive
		if counted < 0 {
			counted = 0
		}
		out.Gate.Contribs = append(out.Gate.Contribs, FloorContrib{Source: src.key, Serviceable: ss.Serviceable, SentinelCount: sentinelLive, Counted: counted})
	}
	// discovery leased 源：与 legacy 源同表追加（键冲突时 legacy 租约文件
	// 优先，discovery 源跳过）；resident 源进 Residents 区，不进 floor。
	legacyKeys := map[string]bool{}
	for _, src := range srcs {
		legacyKeys[src.key] = true
	}
	discLeased, discResidents := providerSupplySources(statuses)
	for _, ss := range discLeased {
		if legacyKeys[ss.Key] {
			continue
		}
		out.Sources = append(out.Sources, ss)
		out.Metrics = append(out.Metrics, metricFor(ss.Key, params, eventMetrics[ss.Key]))
		out.Gate.Contribs = append(out.Gate.Contribs, FloorContrib{Source: ss.Key, Serviceable: ss.Serviceable, Counted: ss.Serviceable})
		allLive += ss.Serviceable
	}
	for _, ss := range discResidents {
		if legacyKeys[ss.Key] {
			continue
		}
		out.Residents = append(out.Residents, ss)
	}
	for _, d := range providerLeaseDetails(statuses) {
		if legacyKeys[d.Source] {
			continue
		}
		out.Leases = append(out.Leases, d)
	}
	out.Gate.ColabOnlyServiceable = floorLive
	out.Gate.AllPoolsServiceable = allLive
	out.Gate.CurrentFloorCount = floorLive
	if out.Gate.IncludeLeasedPools {
		out.Gate.CurrentFloorCount = allLive
	}
	sortLeasesLiveFirst(out.Leases, time.Now().Unix())
	return out
}

// leaseSortTier 是租约默认排序的分级：活租约优先（active/starting）→
// draining → 其余 → 历史 lost/expired（状态即 lost/expired，或到期时间
// 已过）沉底。分组内按到期时间倒序（见 sortLeasesLiveFirst）。
func leaseSortTier(status string, draining bool, expiresAt, now int64) int {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "lost" || s == "expired" {
		return 3
	}
	if expiresAt > 0 && expiresAt <= now {
		return 3
	}
	if s == "active" || s == "starting" {
		if draining {
			return 1
		}
		return 0
	}
	if draining {
		return 1
	}
	return 2
}

// sortLeasesLiveFirst 稳定排序租约明细：tier 升序、到期时间倒序、
// source/backend/account 升序为确定性tie-break。分页在前端按此序切片，
// 逻辑不变。
func sortLeasesLiveFirst(leases []LeaseDetail, now int64) {
	sort.SliceStable(leases, func(i, j int) bool {
		ti, tj := leaseSortTier(leases[i].Status, leases[i].Draining, leases[i].ExpiresAt, now), leaseSortTier(leases[j].Status, leases[j].Draining, leases[j].ExpiresAt, now)
		if ti != tj {
			return ti < tj
		}
		if leases[i].ExpiresAt != leases[j].ExpiresAt {
			return leases[i].ExpiresAt > leases[j].ExpiresAt
		}
		if leases[i].Source != leases[j].Source {
			return leases[i].Source < leases[j].Source
		}
		if leases[i].Backend != leases[j].Backend {
			return leases[i].Backend < leases[j].Backend
		}
		return leases[i].Account < leases[j].Account
	})
}

func policyFileObserved(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	return err == nil && len(strings.TrimSpace(string(raw))) > 0
}

func cSources(cfg Config) []poolSource {
	return []poolSource{{"colab", "Colab", cfg.ColabLeasePath, sched.LeaseKindColab}, {"kaggle", "Kaggle", cfg.KaggleLeasePath, sched.LeaseKindKaggle}, {"modelscope-cn", "ModelScope 国内", cfg.ModelScopeCNLeasePath, sched.LeaseKindModelScope}, {"modelscope-ai", "ModelScope 国际", cfg.ModelScopeAILeasePath, sched.LeaseKindModelScope}}
}
func loadLeaseParams(path string) leaseParamsFile {
	var p leaseParamsFile
	if path != "" {
		b, _ := os.ReadFile(path)
		_ = json.Unmarshal(b, &p)
	}
	return p
}

// leaseRow 是租约发布文件的一行：sched.ColabLease 字段加上 kaggle/modelscope
// 发布的扩展只读字段（site/探活/queue_latency 等）。
type leaseRow struct {
	sched.ColabLease
	leaseExtra
}

func detailFor(source string, l leaseRow, p leaseParamsFile, marker SentinelMarker) LeaseDetail {
	d := LeaseDetail{Source: source, Account: l.Account, Backend: l.Backend, Status: l.Status, Role: l.Role, ExpiresAt: l.ExpiresAt, Draining: l.Draining, Degraded: l.Degraded, Updated: l.Updated, Site: l.Site}
	id := MakeLeaseIdentity(l.Kind, l.Site, l.Account, l.Backend, l.ID, "")
	if id.Provider == "" {
		id.Provider = source
	}
	d.IdentityKey, d.AccountAlias, d.LeaseIDShort, d.Region = id.Key(), id.AccountAlias, id.LeaseIDShort, id.Region
	d.Account = id.AccountAlias
	if sl := marker.sentinelFor(l.ID); sl != nil {
		d.Sentinel = true
		d.SentinelMode = sentinelModeText(sl.Mode)
	}
	if l.QueueLatencyS > 0 {
		d.QueueLatency = humanDuration(l.QueueLatencyS)
	}
	d.Register = func() *RegisterTriple { t := registerTripleFrom(l.Status, l.Degraded, l.leaseExtra); return &t }()
	for _, x := range p.Leases {
		if x.Backend == l.Backend && (x.Account == "" || x.Account == l.Account) {
			d.Busy = x.Busy
			d.SH30m, d.SH30mSamples = sampleValue(x.S30m, x.S30mSamples)
			d.SH2h, d.SH2hSamples = sampleValue(x.S2h, x.S2hSamples)
			d.RULSeconds, d.RULSamples = sampleValue(x.RUL, x.RULSamples)
			break
		}
	}
	return d
}

const minimumSurvivalSamples = 5

func sampleValue(v *float64, n int) (*float64, int) {
	if v == nil {
		return nil, n
	}
	if n == 0 {
		n = 1
	}
	if n < minimumSurvivalSamples {
		return nil, n
	}
	return v, n
}

func metricFor(source string, p leaseParamsFile, events sessionMetric) RuntimeMetric {
	m := RuntimeMetric{Source: source, Window: "24h", State: "暂无 24h 有效运行数据"}
	if events.Samples > 0 {
		m.Samples = events.Samples
		m.State = "已由 sessions.jsonl 观测"
		m.EffectiveMinutes = floatPtr(events.Minutes)
		if events.Ended > 0 {
			v := float64(events.Completed) / float64(events.Ended)
			m.CompletionRate = &v
		}
		if len(events.Starts) > 0 {
			v := percentile95(events.Starts)
			m.EffectiveStartP95 = &v
		}
		m.InterruptionLoss = floatPtr(events.LossMin)
		// events 路径与 params 路径合并：前四项取 events，MedianRULSeconds
		// 取 params 中该 provider 样本达标（>=5）租约 RUL 的中位数；无达标
		// 样本时保持 nil（前端显暂无数据）。
		m.MedianRULSeconds = medianRULFromParams(source, p)
		return m
	}
	var n, minutesN, completionN, p95N, lossN int
	var minutes, completion, p95, loss float64
	for _, x := range p.Leases {
		if !providerMatches(source, x.Provider) {
			continue
		}
		n++
		if x.EffectiveMinutes != nil {
			minutes += *x.EffectiveMinutes
			minutesN++
		}
		if x.CompletionRate != nil {
			completion += *x.CompletionRate
			completionN++
		}
		if x.StartP95 != nil {
			p95 += *x.StartP95
			p95N++
		}
		if x.InterruptionLoss != nil {
			loss += *x.InterruptionLoss
			lossN++
		}
	}
	if n == 0 {
		return m
	}
	m.Samples = n
	m.State = "已观测"
	if minutesN > 0 {
		m.EffectiveMinutes = &minutes
	}
	if completionN > 0 {
		v := completion / float64(completionN)
		m.CompletionRate = &v
	}
	if p95N > 0 {
		v := p95 / float64(p95N)
		m.EffectiveStartP95 = &v
	}
	if lossN > 0 {
		m.InterruptionLoss = &loss
	}
	m.MedianRULSeconds = medianRULFromParams(source, p)
	return m
}

// medianRULFromParams 取该 provider 在 lease-params 中 RUL 样本达标
// （rul_samples>=minimumSurvivalSamples）租约的 RUL 中位数；无达标样本
// 返回 nil。偶数个样本取中间两值均值。
func medianRULFromParams(source string, p leaseParamsFile) *float64 {
	var vals []float64
	for _, x := range p.Leases {
		if !providerMatches(source, x.Provider) || x.RUL == nil || x.RULSamples < minimumSurvivalSamples {
			continue
		}
		vals = append(vals, *x.RUL)
	}
	if len(vals) == 0 {
		return nil
	}
	sort.Float64s(vals)
	mid := len(vals) / 2
	if len(vals)%2 == 1 {
		v := vals[mid]
		return &v
	}
	v := (vals[mid-1] + vals[mid]) / 2
	return &v
}

func floatPtr(v float64) *float64 { return &v }

func percentile95(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	i := int(math.Ceil(float64(len(v))*0.95)) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(v) {
		i = len(v) - 1
	}
	return v[i]
}

func providerMatches(source, provider string) bool {
	provider = strings.ToLower(strings.TrimSpace(provider))
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "modelscope-cn" || source == "modelscope-ai" {
		return provider == "modelscope" || provider == source
	}
	return provider == source
}

func defaultLeaseParamsPath() string {
	if v := os.Getenv("BRIDGE_LEASE_PARAMS"); v != "" {
		return v
	}
	h, e := os.UserHomeDir()
	if e != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".config", "bridge", "lease-params.json")
}
