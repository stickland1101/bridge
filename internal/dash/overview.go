package dash

import (
	"strconv"
	"strings"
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
const overviewSessionScope = "live session registry（sessions.jsonl 按 SID/连接态归并，排除 DISCONNECT/RETRY/MIGRATE 淘汰的旧 SID；不可读时回退 health sessions/max-free_sessions）；exec active/max_jobs 单列，不与会话混算"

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
	Incomplete         bool   `json:"incomplete"`
	IncompleteNote     string `json:"incomplete_note,omitempty"`
	Failed             int    `json:"failed,omitempty"`
	Deduplicated       int    `json:"deduplicated,omitempty"`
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
	Pools                  []OverviewPool `json:"pools"`
	Incomplete             bool           `json:"incomplete"`
	IncompletePools        []string       `json:"incomplete_pools,omitempty"`
	DataSourceMissingPools []string       `json:"data_source_missing_pools,omitempty"`
	SessionScope           string         `json:"session_scope"`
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
}

func aggregateOverviewWith(backends []Backend, src overviewSources) *OverviewSummary {
	ov := &OverviewSummary{
		Pools:        make([]OverviewPool, 0, len(overviewPoolOrder)),
		SessionScope: overviewSessionScope,
	}
	poolIdx := make(map[string]int, len(overviewPoolOrder))
	for _, key := range overviewPoolOrder {
		poolIdx[key] = len(ov.Pools)
		ov.Pools = append(ov.Pools, OverviewPool{
			Pool:  key,
			Label: overviewPoolLabels[key],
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
		idx, found := -1, false
		if urlKey != "" {
			idx, found = byURL[urlKey]
		}
		if !found && nameKey != "" {
			idx, found = byName[nameKey]
		}
		if !found {
			idx = len(reps)
			reps = append(reps, &overviewRep{card: b})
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
			if oldURL != "" && oldURL != urlKey && byURL[oldURL] == idx {
				delete(byURL, oldURL)
			}
			if oldName != "" && oldName != nameKey && byName[oldName] == idx {
				delete(byName, oldName)
			}
			rep.card = b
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
			p.Sessions = src.Registry.LiveByPool[p.Pool]
		}
	}

	// provider-status 的 colab.json 是本面板 Colab 会话/容量的数据源。
	// 文件缺失时不能静默显示 0，必须在池上显式标“数据源缺失”。
	if src.CheckColabProviderSource && !hasColabProviderStatus(src.Providers) {
		p := &ov.Pools[poolIdx[OverviewPoolColab]]
		if p.Sessions == 0 {
			p.DataSourceMissing = true
			p.Incomplete = true
		}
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
				notes = append(notes, "数据源缺失（data source missing）：provider-status/colab.json 不存在，Colab 会话数未知，不按 0 显示")
			}
			if len(notes) > 0 {
				p.IncompleteNote = strings.Join(notes, "；")
			} else {
				p.IncompleteNote = "数据不完整"
			}
		}
	}
	return ov
}

// hasColabProviderStatus 判断 discovery 到的 provider-status 事实源里是否
// 真有 Colab 文件/条目（不能只看目录存在：目录在但 colab.json 缺失仍是缺源）。
func hasColabProviderStatus(statuses []ProviderStatus) bool {
	for i := range statuses {
		st := &statuses[i]
		if isKindOrProvider(st.Provider, "colab") {
			return true
		}
		base := strings.ToLower(strings.TrimSpace(st.Path))
		if idx := strings.LastIndexAny(base, "/\\"); idx >= 0 {
			base = base[idx+1:]
		}
		if base == "colab.json" {
			return true
		}
		for j := range st.Backends {
			if overviewPoolOf(&Backend{Name: st.Backends[j].Name, Provider: st.Provider}) == OverviewPoolColab {
				return true
			}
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
