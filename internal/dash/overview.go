package dash

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/supplyread"
)

// OverviewSummary 是概览瓦片的服务端口径汇总。
//
// 为什么在服务端算而不是让前端从 backends 随手相加：
//   - 在线/离线、隐藏排除、同 URL 别名去重必须和卡片列表同源；
//   - 概览必须覆盖全部池（local + Colab 租约 + Kaggle + 设备），
//     不能只看到 backends.json 里的设备卡；
//   - 任一池有探活失败的卡片时显式标 Incomplete，不能把未知容量静默当 0。
//
// 会话权威口径：优先从 session registry/连接态（sessions.jsonl 按 SID/trace
// 归并）取 live 会话，被 DISCONNECT/RETRY/MIGRATE 淘汰且无后续重连的旧 SID
// 不计入；事件源不可读时才回退卡片上报的 registry 占用槽数（执行端
// /v1/health sessions，上限 max_sessions，卡片 sessions 为 0 但带有
// free_sessions 时按 max-free 兜底，见 registryCardSessions）。exec 任务槽
// health.active 是另一条口径（只数 exec 子进程，不计 ACP pi-remote 会话槽），
// 二者分开累计、绝不混算。local 卡片/本地无 backend 的 live 会话归入 local；
// max_sessions 来自调度策略 max_local_cli 或租约/providers 上报。
// /v1/health.resumable_sessions 含冻结/排队但仍保留的会话，不占当前槽位，
// 不用作概览的“会话占用”分母/分子。
const overviewSessionScope = "live session 口径：sessions.jsonl 按 SID/连接态归并 + 磁盘转录增长（mtime 新鲜且尾部非 turn_end/仅 usage_update，按 UUID 去重）并集，排除 DISCONNECT/RETRY/MIGRATE 淘汰的旧 SID；按池 Colab/Kaggle/本地拆分；exec active/max_jobs 单列，不与会话混算"

const (
	OverviewPoolColab  = "colab"
	OverviewPoolKaggle = "kaggle"
	OverviewPoolLocal  = "local"
	OverviewPoolDevice = "device"
)

var overviewPoolOrder = []string{
	OverviewPoolColab,
	OverviewPoolKaggle,
	OverviewPoolLocal,
	OverviewPoolDevice,
}

var overviewPoolLabels = map[string]string{
	OverviewPoolColab:  "Colab 租约",
	OverviewPoolKaggle: "Kaggle",
	OverviewPoolLocal:  "本地",
	OverviewPoolDevice: "设备",
}

// OverviewPool 是单个供给池的概览拆分。所有数值只统计该池内在线、
// 可见、经 URL 去重后的卡片；Offline 只用于解释缺口的来源。
type OverviewPool struct {
	Pool               string `json:"pool"`
	Label              string `json:"label"`
	Online             int    `json:"online"`
	Offline            int    `json:"offline"`
	Total              int    `json:"total"`
	Active             int64  `json:"active"`
	MaxJobs            int    `json:"max_jobs"`
	Sessions           int64  `json:"sessions"`
	MaxSessions        int    `json:"max_sessions"`
	MaxSessionsUnknown bool   `json:"max_sessions_unknown,omitempty"`
	DataSourceMissing  bool   `json:"data_source_missing,omitempty"`
	// DataSourceStale 表示该池 provider-status 已观测到但 updated_at 超过
	// providerStatusStaleAfter：Sessions 仍是最后已知值，必须显式标过期，
	// 不得当作当前可信数与实活对账。
	DataSourceStale bool `json:"data_source_stale,omitempty"`
	// LiveSessions 是 live session registry 口径的本池实活数（仅 registry
	// Known 时非空）：与 Sessions 对照即可对账——两者相等说明概览会话数
	// 来自实活归并，不等则概览数来自卡片/provider-status 上报口径。
	LiveSessions *int64 `json:"live_sessions,omitempty"`
	// SessionsStatus/AgeS/Error 是该池会话数据源的聚合信封字段：
	// ok / no_data / error / stale；缺失、过期或探活全失败时前端显示 No Data/Stale/Error 而非可信的 0。
	SessionsStatus string `json:"sessions_status,omitempty"`
	SessionsAgeS   *int64 `json:"sessions_age_s,omitempty"`
	SessionsError  string `json:"sessions_error,omitempty"`
	Incomplete     bool   `json:"incomplete"`
	IncompleteNote string `json:"incomplete_note,omitempty"`
	Failed         int    `json:"failed,omitempty"`
	Deduplicated   int    `json:"deduplicated,omitempty"`

	// SupplyStatus/RelayAgents/SupplyAgeS 是供给水位（schema v9
	// pool_watermark）对同一池的供给口径。RelayAgents 只统计 relay
	// 已接受注册的执行端（groups[].agents），与 provider_status active
	// 诊断值分列；缺失/未观测时 RelayAgents 必须为 nil，绝不合成 0。
	SupplyStatus      string `json:"supply_status,omitempty"`
	RelayAgents       *int64 `json:"relay_agents,omitempty"`
	RelayObserved     bool   `json:"relay_observed,omitempty"`
	SupplyAgeS        *int64 `json:"supply_age_s,omitempty"`
	SupplyObservedAt  *int64 `json:"supply_observed_at_ms,omitempty"`
	ProviderActive    *int64 `json:"provider_active,omitempty"`
	ProviderObserved  bool   `json:"provider_observed,omitempty"`
	ActiveMinusAgents *int64 `json:"active_minus_agents,omitempty"`
	CooldownUntilMax  *int64 `json:"cooldown_until_max,omitempty"`
	SuccessorState    string `json:"successor_state,omitempty"`
	SupplyError       string `json:"supply_error,omitempty"`
}

// OverviewSummary 是概览所有瓦片与按池拆分的数据源；Total/各计数恒等于
// Pools 对应字段之和（别名去重和隐藏排除都发生在分配池之前）。
type OverviewSummary struct {
	Online                 int            `json:"online"`
	Offline                int            `json:"offline"`
	Hidden                 int            `json:"hidden"`
	Total                  int            `json:"total"`
	Deduplicated           int            `json:"deduplicated,omitempty"`
	Active                 int64          `json:"active"`
	MaxJobs                int            `json:"max_jobs"`
	Sessions               int64          `json:"sessions"`
	MaxSessions            int            `json:"max_sessions"`
	MaxSessionsUnknown     bool           `json:"max_sessions_unknown,omitempty"`
	DataSourceMissing      bool           `json:"data_source_missing,omitempty"`
	DataSourceStale        bool           `json:"data_source_stale,omitempty"`
	Pools                  []OverviewPool `json:"pools"`
	Incomplete             bool           `json:"incomplete"`
	IncompletePools        []string       `json:"incomplete_pools,omitempty"`
	DataSourceMissingPools []string       `json:"data_source_missing_pools,omitempty"`
	DataSourceStalePools   []string       `json:"data_source_stale_pools,omitempty"`
	SessionScope           string         `json:"session_scope"`
	// SessionsStatus/AgeS/Error 是总览会话聚合信封；DataSources 是每个
	// 采集数据源的完整信封（status/age/error/口径），期望清单固定输出。
	SessionsStatus   string                 `json:"sessions_status,omitempty"`
	SessionsAgeS     *int64                 `json:"sessions_age_s,omitempty"`
	SessionsError    string                 `json:"sessions_error,omitempty"`
	DataSources      []DataSourceEnvelope   `json:"data_sources,omitempty"`
	SessionReconcile *SessionReconciliation `json:"session_reconcile,omitempty"`

	// SupplyStatus/SupplyAgeS/SupplyError 汇总各池供给水位信封；
	// SupplyAlerts 是当前未关闭的水位告警（来自 supply_alerts 表）。
	SupplyStatus     string             `json:"supply_status,omitempty"`
	SupplyAgeS       *int64             `json:"supply_age_s,omitempty"`
	SupplyObservedAt *int64             `json:"supply_observed_at_ms,omitempty"`
	SupplyError      string             `json:"supply_error,omitempty"`
	SupplyAlerts     []supplyread.Alert `json:"supply_alerts,omitempty"`
}

// aggregateOverview 从 Snapshot 的最终卡片列表计算概览。
//
// 入参必须已经叠加了隐藏标记与删除任务（Snapshot() 在读取时叠加）：
//   - Hidden 卡不进入任何计数（与卡片列表默认视图一致）；
//   - DeviceOp.state=="deleted" 的卡也不再进入（卡片列表 6 秒后移除它）；
//   - 同 URL（忽略大小写与末尾斜杠）或同名只算一次：按质量分选代表卡
//     （在线/provider_status/新鲜探活 > 离线历史），其余计 Deduplicated；
//   - 每张卡只归属一个池，保证总计恒等于四池拆分之和。
//
// 探活失败（OK=false，包括 503/超时/连接拒绝/画像不可用）的卡不计入
// 容量与会话，但会让所属池 Incomplete=true，并在总览上标出，避免把
// “没探到”显示成一个可信的 0。
func aggregateOverview(backends []Backend) *OverviewSummary {
	return aggregateOverviewWith(backends, overviewSources{})
}

// overviewSources 是概览聚合的实时数据源补充：live session registry 与
// provider-status 事实源。aggregateOverview 保持纯卡片聚合（单测兼容），
// Snapshot 传入这两项以得到 live 会话数与“数据源缺失”显式标记。
type overviewSources struct {
	Registry                 *SessionRegistry
	Providers                []ProviderStatus
	CheckColabProviderSource bool
	// CheckKaggleProviderSource 与 colab 对称：kaggle.json 缺失/过期时
	// 概览必须显式标 missing/stale，而不是静默记 0。
	CheckKaggleProviderSource bool
	DataSources               []DataSourceEnvelope
	Reconcile                 *SessionReconciliation
	Now                       int64
	// Supply 是 schema v9 pool_watermark 的只读快照；SupplyErr 非空表示
	// 读取失败（该池 supply_status=error，不阻塞概览其余部分）。
	Supply    supplyread.Summary
	SupplyErr error
}

// providerStatusStaleAfter 是 provider-status 事实源的新鲜窗口：发布器
// cadence 通常 30-60s（见 docs/bridge-unified-db-design.md），5 分钟即
// 5-10 个发布周期未更新才判过期，避免单次发布抖动把池误标 stale。
// updated_at 缺失（0）时年龄未知，不判 stale（无法证明已过期）。
const providerStatusStaleAfter = 5 * time.Minute

// providerSourceChecked 判断该池是否要做 provider-status 缺失/过期检查。
func (s overviewSources) providerSourceChecked(pool string) bool {
	switch pool {
	case OverviewPoolColab:
		return s.CheckColabProviderSource
	case OverviewPoolKaggle:
		return s.CheckKaggleProviderSource
	}
	return false
}

// providerPoolDisplayName 给缺失/过期文案用的池显示名（与既有 colab 文案一致）。
func providerPoolDisplayName(pool string) string {
	switch pool {
	case OverviewPoolColab:
		return "Colab"
	case OverviewPoolKaggle:
		return "Kaggle"
	}
	return pool
}

func aggregateOverviewWith(backends []Backend, src overviewSources) *OverviewSummary {
	ov := &OverviewSummary{
		Pools:            make([]OverviewPool, 0, len(overviewPoolOrder)),
		SessionScope:     overviewSessionScope,
		DataSources:      copyDataSources(src.DataSources),
		SessionReconcile: cloneSessionReconciliation(src.Reconcile),
	}
	poolIdx := make(map[string]int, len(overviewPoolOrder))
	for _, key := range overviewPoolOrder {
		poolIdx[key] = len(ov.Pools)
		ov.Pools = append(ov.Pools, OverviewPool{
			Pool:           key,
			Label:          overviewPoolLabels[key],
			SessionsStatus: DataSourceStatusOK,
		})
	}

	// 去重别名：同一后端的历史卡可能在列表里出现任意多次（同 URL 的旧
	// backends.json 卡、同名的 provider/discovery 卡、落盘历史展开的卡）。
	// 只按 URL 先到先得会让排在最前面的离线历史卡把真实在线卡（同 URL 或
	// 空 URL 的 no_port 卡）压掉，整池显示 0 在线、会话 0。故先按
	// URL+名字选代表卡：质量分高者胜（在线/provider_status 事实/新鲜探活
	// 优先于离线历史画像），同分后出现者胜（Refresh 把租约/provider 卡
	// 追加在传统卡之后）；其余同名/同 URL 卡只计 Deduplicated，不进计数。
	type overviewRep struct {
		card    *Backend
		deduped int
	}
	reps := make([]*overviewRep, 0, len(backends))
	byInstance := make(map[string]int)
	byURL := make(map[string]int)
	byName := make(map[string]int)
	for i := range backends {
		b := &backends[i]
		if b.Hidden {
			ov.Hidden++
			continue
		}
		if b.DeviceOp != nil && b.DeviceOp.State == "deleted" {
			continue
		}
		nameKey := strings.ToLower(strings.TrimSpace(b.Name))
		urlKey := overviewURLKey(b.URL)
		instanceKey := strings.ToLower(strings.TrimSpace(b.InstanceID))
		idx, found := -1, false
		if instanceKey != "" {
			idx, found = byInstance[instanceKey]
		}
		if !found && urlKey != "" {
			idx, found = byURL[urlKey]
		}
		if !found && nameKey != "" {
			idx, found = byName[nameKey]
		}
		if !found {
			idx = len(reps)
			reps = append(reps, &overviewRep{card: b})
			if instanceKey != "" {
				byInstance[instanceKey] = idx
			}
			if urlKey != "" {
				byURL[urlKey] = idx
			}
			if nameKey != "" {
				byName[nameKey] = idx
			}
			continue
		}
		rep := reps[idx]
		rep.deduped++
		if overviewCardScore(b) >= overviewCardScore(rep.card) {
			// 新代表替换旧卡：旧键若仍指向本代表且与新键不同，先注销，
			// 免得旧 URL/旧名字把无关卡误判成这张卡的别名。
			oldName := strings.ToLower(strings.TrimSpace(rep.card.Name))
			oldURL := overviewURLKey(rep.card.URL)
			oldInstance := strings.ToLower(strings.TrimSpace(rep.card.InstanceID))
			if oldInstance != "" && oldInstance != instanceKey && byInstance[oldInstance] == idx {
				delete(byInstance, oldInstance)
			}
			if oldURL != "" && oldURL != urlKey && byURL[oldURL] == idx {
				delete(byURL, oldURL)
			}
			if oldName != "" && oldName != nameKey && byName[oldName] == idx {
				delete(byName, oldName)
			}
			rep.card = b
			if instanceKey != "" {
				byInstance[instanceKey] = idx
			}
			if urlKey != "" {
				byURL[urlKey] = idx
			}
			if nameKey != "" {
				byName[nameKey] = idx
			}
		}
	}

	for _, rep := range reps {
		b := rep.card
		pool := overviewPoolOf(b)
		p := &ov.Pools[poolIdx[pool]]
		p.Deduplicated += rep.deduped
		ov.Deduplicated += rep.deduped

		p.Total++
		if !b.OK {
			p.Offline++
			p.Failed++
			p.Incomplete = true
			continue
		}
		p.Online++
		p.Active += b.Active
		p.MaxJobs += b.MaxJobs
		p.Sessions += registryCardSessions(b)
		p.MaxSessions += b.MaxSessions
		if b.MaxSessionsUnknown {
			p.MaxSessionsUnknown = true
		}
	}

	// live session registry 优先：事件文件可读时，每池会话数按 SID/trace
	// 归并后的 running 会话计，stale（DISCONNECT/RETRY/MIGRATE 淘汰）不计。
	if src.Registry != nil && src.Registry.Known {
		for i := range ov.Pools {
			p := &ov.Pools[i]
			live := src.Registry.LiveByPool[p.Pool]
			// 事件源权威时 registry 覆盖卡片；仅转录口径只能补高，
			// 不得把其它池的卡片会话数覆盖成 0。
			if !src.Registry.TranscriptOnly || live > p.Sessions {
				p.Sessions = live
			}
			p.LiveSessions = &live
		}
	}

	// 每池会话数据源的新鲜度与降级状态（colab 与 kaggle 对称，缺一不可）：
	//   - provider-status/<pool>.json 缺失且无任何会话信号时是 no_data，
	//     必须显式标 DataSourceMissing，不能静默显示可信的 0；
	//   - provider-status 已观测但 updated_at 超过新鲜窗口时是 stale，
	//     数值是最后已知值，显式标 DataSourceStale 并置 Incomplete；
	//   - 有 provider-status 时 age 取该文件 updated_at（colab/kaggle 同口径）；
	//   - 整池探活失败（online=0 且 failed>0）时是 error 而不是可信的 0。
	now := src.Now
	if now <= 0 {
		now = time.Now().Unix()
	}
	registryKnown := src.Registry != nil && src.Registry.Known
	for i := range ov.Pools {
		p := &ov.Pools[i]
		if p.SessionsStatus == "" {
			p.SessionsStatus = DataSourceStatusOK
		}
		if p.Failed > 0 && p.Online == 0 && p.SessionsStatus == DataSourceStatusOK {
			p.SessionsStatus = DataSourceStatusError
			if p.SessionsError == "" {
				p.SessionsError = "探活失败 " + strconv.Itoa(p.Failed) + " 张卡，会话数未知"
			}
		}
		if src.providerSourceChecked(p.Pool) {
			updated, hasProvider := poolProviderStatusUpdatedAt(p.Pool, src.Providers)
			var age *int64
			if hasProvider && updated > 0 {
				age = dataSourceAge(now, updated)
			}
			switch {
			case !hasProvider && p.Sessions == 0:
				p.DataSourceMissing = true
				p.Incomplete = true
				p.SessionsStatus = DataSourceStatusNoData
				p.SessionsError = fmt.Sprintf("provider-status/%s.json 不存在，%s 会话数未知", p.Pool, providerPoolDisplayName(p.Pool))
			case hasProvider && age != nil && *age > int64(providerStatusStaleAfter.Seconds()) && p.SessionsStatus == DataSourceStatusOK:
				p.DataSourceStale = true
				p.Incomplete = true
				p.SessionsStatus = DataSourceStatusStale
				p.SessionsError = fmt.Sprintf("provider-status/%s.json 已过期 %ds（新鲜窗口 %ds），会话数为最后已知值", p.Pool, *age, int64(providerStatusStaleAfter.Seconds()))
			}
			if age != nil && (p.SessionsStatus == DataSourceStatusOK || p.SessionsStatus == DataSourceStatusStale) {
				p.SessionsAgeS = age
			}
			// provider-status 新鲜不等于会话数可信：live registry 不可用且该池
			// 没有在线卡片可上报时，0 是未知而不是观测值。
			if !registryKnown && p.Sessions == 0 && p.Online == 0 && p.SessionsStatus == DataSourceStatusOK {
				p.Incomplete = true
				p.SessionsStatus = DataSourceStatusNoData
				p.SessionsAgeS = nil
				p.SessionsError = fmt.Sprintf("live session registry 不可用且 %s 无在线卡片，会话数未知", providerPoolDisplayName(p.Pool))
			}
		}
		if p.SessionsAgeS == nil && src.Registry != nil && src.Registry.Known && src.Registry.AgeS != nil {
			v := *src.Registry.AgeS
			p.SessionsAgeS = &v
		}
	}

	// 供给水位：per-pool 与 relay 执行端口径对账。missing/未观测（含
	// schema v9 表尚未建立/DB 缺失）显式 no_data 且不带 relay_agents 数值，
	// 绝不把缺失显示为 0；last-known 但 relay 未观测或超新鲜窗口标 stale。
	nowMS := now * 1000
	if now <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	var supplyViews []supplyread.PoolView
	if src.SupplyErr != nil {
		ov.SupplyStatus = supplyread.StatusError
		ov.SupplyError = src.SupplyErr.Error()
	} else {
		ov.SupplyAlerts = append([]supplyread.Alert{}, src.Supply.OpenAlerts...)
	}
	for i := range ov.Pools {
		p := &ov.Pools[i]
		ledgerPool := supplyPoolForOverview(p.Pool)
		if src.SupplyErr != nil {
			p.SupplyStatus = supplyread.StatusError
			p.SupplyError = src.SupplyErr.Error()
			continue
		}
		if ledgerPool == "" {
			// device 池没有供给水位映射：仍是 no_data，不合成 0。
			p.SupplyStatus = supplyread.StatusNoData
			continue
		}
		v := src.Supply.View(ledgerPool, nowMS, supplyread.DefaultRelayMaxAgeMS)
		p.SupplyStatus = v.Status
		p.RelayObserved = v.RelayObserved
		p.ProviderObserved = v.ProviderObserved
		p.SuccessorState = v.SuccessorState
		p.RelayAgents = cloneInt64Ptr(v.RelayAgents)
		p.SupplyAgeS = cloneInt64Ptr(v.AgeS)
		p.SupplyObservedAt = cloneInt64Ptr(v.ObservedAtMS)
		p.ProviderActive = cloneInt64Ptr(v.ProviderActive)
		p.ActiveMinusAgents = cloneInt64Ptr(v.ActiveMinusAgents)
		p.CooldownUntilMax = cloneInt64Ptr(v.CooldownUntilMax)
		supplyViews = append(supplyViews, v)
	}
	// 总计从拆分回加，结构上保证 Total = sum(Pools)。
	for i := range ov.Pools {
		p := &ov.Pools[i]
		ov.Online += p.Online
		ov.Offline += p.Offline
		ov.Total += p.Total
		ov.Active += p.Active
		ov.MaxJobs += p.MaxJobs
		ov.Sessions += p.Sessions
		ov.MaxSessions += p.MaxSessions
		if p.MaxSessionsUnknown {
			ov.MaxSessionsUnknown = true
			p.Incomplete = true
		}
		if p.DataSourceMissing {
			ov.DataSourceMissing = true
			ov.DataSourceMissingPools = append(ov.DataSourceMissingPools, p.Pool)
		}
		if p.DataSourceStale {
			ov.DataSourceStale = true
			ov.DataSourceStalePools = append(ov.DataSourceStalePools, p.Pool)
		}
		if p.Incomplete {
			ov.Incomplete = true
			ov.IncompletePools = append(ov.IncompletePools, p.Pool)
			notes := make([]string, 0, 3)
			if p.Failed > 0 {
				notes = append(notes, "探活失败 "+strconv.Itoa(p.Failed)+" 张卡（数值未计入，数据不完整）")
			}
			if p.MaxSessionsUnknown {
				notes = append(notes, "会话上限未知（provider sessions.max 为空，未按 0 计）")
			}
			if p.DataSourceMissing {
				notes = append(notes, "数据源缺失（data source missing）："+p.SessionsError+"，不按 0 显示")
			}
			if p.DataSourceStale {
				notes = append(notes, "数据源过期（data source stale）："+p.SessionsError)
			}
			if p.SessionsStatus == DataSourceStatusNoData && !p.DataSourceMissing {
				notes = append(notes, "会话数据源不可用（session data source unavailable）："+p.SessionsError)
			}
			if len(notes) > 0 {
				p.IncompleteNote = strings.Join(notes, "；")
			} else {
				p.IncompleteNote = "数据不完整"
			}
		}
	}
	// 总览会话状态按 error > no_data > stale > ok 取最严重的池状态，
	// 错误文案取第一个命中池的 SessionsError，保证双池缺失/过期时
	// 总览也能指出具体是哪一池的数据源问题。
	ov.SessionsStatus = DataSourceStatusOK
	for _, want := range []string{DataSourceStatusError, DataSourceStatusNoData, DataSourceStatusStale} {
		found := false
		for i := range ov.Pools {
			p := &ov.Pools[i]
			if p.SessionsStatus == want {
				ov.SessionsStatus = want
				ov.SessionsError = p.SessionsError
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	for i := range ov.Pools {
		if ov.Pools[i].SessionsAgeS != nil && ov.SessionsAgeS == nil {
			v := *ov.Pools[i].SessionsAgeS
			ov.SessionsAgeS = &v
		}
	}
	if ov.SessionsAgeS == nil && src.Registry != nil && src.Registry.Known && src.Registry.AgeS != nil {
		v := *src.Registry.AgeS
		ov.SessionsAgeS = &v
	}
	if src.SupplyErr == nil {
		ov.SupplyStatus = supplyread.AggregateStatus(supplyViews, nil)
		if src.Supply.Available {
			at := src.Supply.ObservedAtMS
			ov.SupplyObservedAt = &at
		}
		for i := range supplyViews {
			v := supplyViews[i]
			if v.AgeS == nil {
				continue
			}
			if ov.SupplyAgeS == nil || *v.AgeS > *ov.SupplyAgeS {
				age := *v.AgeS
				ov.SupplyAgeS = &age
			}
		}
	}
	return ov
}

// supplyPoolForOverview maps an overview pool to the schema v9 watermark
// pool name. "local" cards correspond to the resident (常驻) supply pool.
// Device cards have no supply watermark mapping.
func supplyPoolForOverview(pool string) string {
	switch pool {
	case OverviewPoolColab:
		return supplyread.PoolColab
	case OverviewPoolKaggle:
		return supplyread.PoolKaggle
	case OverviewPoolLocal:
		return supplyread.PoolResident
	default:
		return ""
	}
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	x := *v
	return &x
}

// hasColabProviderStatus 判断 discovery 到的 provider-status 事实源里是否
// 真有 Colab 文件/条目（不能只看目录存在：目录在但 colab.json 缺失仍是缺源）。
func hasColabProviderStatus(statuses []ProviderStatus) bool {
	_, ok := poolProviderStatusUpdatedAt(OverviewPoolColab, statuses)
	return ok
}

// poolProviderStatusUpdatedAt 返回 pool 对应的 provider-status 事实源最新
// updated_at（多文件命中取最新，与发现层同名去重口径一致）。found=false
// 表示该池文件/条目根本不存在（缺源），不以目录存在冒充。
func poolProviderStatusUpdatedAt(pool string, statuses []ProviderStatus) (int64, bool) {
	var updated int64
	found := false
	for i := range statuses {
		st := &statuses[i]
		if !providerStatusMatchesPool(pool, st) {
			continue
		}
		ts := st.UpdatedAt
		if ts <= 0 {
			ts = fileUpdatedAt(st.Path)
		}
		if !found || ts > updated {
			updated = ts
		}
		found = true
	}
	return updated, found
}

// providerStatusMatchesPool 判断一份 discovery 状态是否属于 pool：
// provider 名、源文件名（<pool>.json）或任一 backend 归池三者任一命中。
func providerStatusMatchesPool(pool string, st *ProviderStatus) bool {
	if st == nil {
		return false
	}
	if isKindOrProvider(st.Provider, pool) {
		return true
	}
	base := strings.ToLower(strings.TrimSpace(st.Path))
	if idx := strings.LastIndexAny(base, "/\\"); idx >= 0 {
		base = base[idx+1:]
	}
	if base == pool+".json" {
		return true
	}
	for j := range st.Backends {
		if overviewPoolOf(&Backend{Name: st.Backends[j].Name, Provider: st.Provider}) == pool {
			return true
		}
	}
	return false
}

// overviewCardScore 给去重代表卡打分：分高者留作计数口径。在线与否是
// 第一维度（离线历史卡不得代表在线事实），其次是事实来源质量与是否
// 带 registry 会话信号；ProfileStale 的旧画像垫底。
func overviewCardScore(b *Backend) int {
	score := 0
	if b == nil {
		return 0
	}
	if b.OK {
		score += 16
	}
	if b.OnlineSource == "provider_status" {
		score += 8
	}
	if b.ProbeOK {
		score += 4
	}
	if !b.ProfileStale {
		score += 2
	}
	if registryCardSessions(b) > 0 {
		score += 1
	}
	return score
}

// registryCardSessions 返回一张卡的会话占用（session registry 口径）。
// 首选执行端/provider 直接上报的占用槽数 sessions；为 0 但 registry 派生
// 的 free_sessions 与 max_sessions 同时在场且 free < max 时，按 max-free
// 兜底反推（free 由执行端按 registry 计数算出，见 server free_sessions）。
// health.active（exec 任务槽）在此永不参与：它不数 ACP 会话槽位。
func registryCardSessions(b *Backend) int64 {
	if b == nil {
		return 0
	}
	if b.Sessions > 0 {
		return b.Sessions
	}
	if b.MaxSessions > 0 && b.FreeSessions > 0 && b.FreeSessions < b.MaxSessions {
		return int64(b.MaxSessions - b.FreeSessions)
	}
	return 0
}

// overviewURLKey 归一化用于别名去重的 URL：同 URL 只算一次。
func overviewURLKey(raw string) string {
	u := strings.TrimSpace(strings.ToLower(raw))
	u = strings.TrimRight(u, "/")
	return u
}

// overviewPoolOf 把一张卡归入唯一供给池。
func overviewPoolOf(b *Backend) string {
	name := strings.ToLower(strings.TrimSpace(b.Name))
	if b.Local || name == "local" {
		return OverviewPoolLocal
	}
	if isKindOrProvider(b.Kind, "colab") ||
		isKindOrProvider(b.Provider, "colab") ||
		isKindOrProvider(b.ProviderKind, "colab") ||
		isKindOrProvider(b.RuntimeKind, "colab") ||
		strings.HasPrefix(name, "colab") {
		return OverviewPoolColab
	}
	if isKindOrProvider(b.Kind, "kaggle") ||
		isKindOrProvider(b.Provider, "kaggle") ||
		isKindOrProvider(b.ProviderKind, "kaggle") ||
		isKindOrProvider(b.RuntimeKind, "kaggle") ||
		strings.HasPrefix(name, "kaggle") {
		return OverviewPoolKaggle
	}
	return OverviewPoolDevice
}

func isKindOrProvider(value, want string) bool {
	return strings.EqualFold(strings.TrimSpace(value), want)
}
