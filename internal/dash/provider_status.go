package dash

// Provider status discovery（plug-ui lane，冻结契约）：
// 每 provider 一份 status JSON，由该 provider 的 onboard/bootstrap 侧写入；
// dash 只读地扫描目录并聚合，不新开端点、不依赖任何编译期 provider 名单。
// 目录里出现新文件 → 新卡片/新池区自动出现；文件删除（offboard）→ 自动消失。
//
// 目录约定：<dir>/<provider>.json，内容即冻结契约：
// {provider, kind: resident|leased, updated_at,
//  backends:[{name, state, health_ok, load, mem_pct, sessions:{active,max},
//             lease:{role,remaining_s,expires_at}|null,
//             balance:{amount,currency,runway_h}|null, region, size, instance_id}],
//  events:[{ts,event,backend,detail}]}

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ProviderSessions 是契约里的 sessions:{active,max}。
//
// 冻结契约明确：max 在容量未知时可以为 null（不得以 0 冒充容量）。
// 为兼容旧发布方（max 缺失或写 0），Max 保持 int 不变保证 typed decode
// 不因字段类型变化整份文件失败；额外用 maxKnown 记录“显式正整数上限”，
// 消费侧用 MaxKnown() 判断未知，避免把 null/0 静默当容量 0。
type ProviderSessions struct {
	Active int64 `json:"active"`
	Max    int   `json:"max"`

	maxKnown bool
}

// MaxKnown 表示 sessions.max 是否为已知正整数容量。
// 手工构造 ProviderSessions{Max: n}（n>0）也视为已知。
func (s ProviderSessions) MaxKnown() bool {
	return s.maxKnown || s.Max > 0
}

func decodeProviderInt(raw json.RawMessage) (int64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f), true
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		if v, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// UnmarshalJSON 容忍 max:null、缺失以及字符串数字，避免一个字段类型异常
// 导致 loadProviderStatuses 丢掉整份 provider 文件。
func (s *ProviderSessions) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = ProviderSessions{}
		return nil
	}
	var raw struct {
		Active json.RawMessage `json:"active"`
		Max    json.RawMessage `json:"max"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	active, _ := decodeProviderInt(raw.Active)
	maxVal, maxOK := decodeProviderInt(raw.Max)
	maxInt := int(maxVal)
	s.Active = active
	s.Max = maxInt
	s.maxKnown = maxOK && maxInt > 0
	return nil
}

// MarshalJSON 保留 null 语义：未知上限输出 null 而不是 0。
func (s ProviderSessions) MarshalJSON() ([]byte, error) {
	maxAny := any(nil)
	if s.MaxKnown() {
		maxAny = s.Max
	}
	return json.Marshal(struct {
		Active int64 `json:"active"`
		Max    any   `json:"max"`
	}{Active: s.Active, Max: maxAny})
}

// ProviderLease 是契约里 leased backend 的 lease 对象（resident 为 null）。
type ProviderLease struct {
	Role       string `json:"role,omitempty"`
	RemainingS int64  `json:"remaining_s,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
}

// ProviderBalance 是契约里 resident backend 的 balance 对象（leased 为 null）。
type ProviderBalance struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency,omitempty"`
	RunwayH  float64 `json:"runway_h,omitempty"`
}

// ProviderBackendStatus 是契约里 backends[] 的一项。
// Priority 是契约外可选扩展：文件写了才参与卡片排序，未写时回退到
// backends.json 里同名后端的 priority，再回退 0。
type ProviderBackendStatus struct {
	Name       string           `json:"name"`
	State      string           `json:"state,omitempty"` // healthy|draining|degraded|offline
	HealthOK   bool             `json:"health_ok"`
	Load       float64          `json:"load,omitempty"`
	MemPct     float64          `json:"mem_pct,omitempty"`
	Sessions   ProviderSessions `json:"sessions,omitempty"`
	Lease      *ProviderLease   `json:"lease,omitempty"`
	Balance    *ProviderBalance `json:"balance,omitempty"`
	Region     string           `json:"region,omitempty"`
	Size       string           `json:"size,omitempty"`
	InstanceID string           `json:"instance_id,omitempty"`
	Priority   int              `json:"priority,omitempty"`
}

// ProviderEvent 是契约里 events[] 的一项（生命周期事件）。
type ProviderEvent struct {
	TS      int64  `json:"ts"`
	Event   string `json:"event"`
	Backend string `json:"backend,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// ProviderStatus 是契约里的整份 status JSON（每 provider 一份）。
type ProviderStatus struct {
	Provider  string                  `json:"provider"`
	Kind      string                  `json:"kind,omitempty"` // resident|leased
	UpdatedAt int64                   `json:"updated_at,omitempty"`
	Backends  []ProviderBackendStatus `json:"backends"`
	Events    []ProviderEvent         `json:"events,omitempty"`

	// Path 是源文件路径，仅供池区展示与排查，不属于契约字段。
	Path string `json:"path,omitempty"`
}

// defaultProviderStatusDirs 返回 discovery 目录列表（靠前优先）。
//
// 同时兼容两条发布链路：
//   - bridge/plug-ui 约定：BRIDGE_PROVIDER_STATUS_DIR 或
//     ~/.config/bridge/provider-status.d；
//   - 租约池发布器：COLAB_LAB_PROVIDER_STATUS_DIR、租约/状态文件同级
//     provider-status/（~/.config/bridge/provider-status）以及状态目录下
//     provider-status/。
//
// 显式环境变量只返回该目录，便于部署收口/测试隔离。
func defaultProviderStatusDirs() []string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_PROVIDER_STATUS_DIR")); v != "" {
		return []string{v}
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_LAB_PROVIDER_STATUS_DIR")); v != "" {
		return []string{v}
	}
	var dirs []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		// 公开租约文件默认在 ~/.config/bridge/*-lease.json，发布器把
		// provider-status/ 写在同级目录。
		add(filepath.Join(home, ".config", "bridge", "provider-status"))
	}
	if stateDir := strings.TrimSpace(os.Getenv("COLAB_LAB_STATE")); stateDir != "" {
		add(filepath.Join(stateDir, "provider-status"))
	} else if home != "" {
		add(filepath.Join(home, ".local", "state", "co"+"lab-lab", "provider-status"))
	}
	if home != "" {
		// 旧 default 继续扫描，保证已有部署不需要改配置。
		add(filepath.Join(home, ".config", "bridge", "provider-status.d"))
	}
	return dirs
}

// defaultProviderStatusDir 返回单个 discovery 目录：优先已存在的候选，
// 都不存在时保留旧的默认路径（保证探测/展示行为向后兼容）。
func defaultProviderStatusDir() string {
	dirs := defaultProviderStatusDirs()
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}
	if len(dirs) > 0 {
		// 旧默认路径放在最后；全部缺失时仍返回它，保持原契约。
		return dirs[len(dirs)-1]
	}
	return ""
}

// providerStatusDirOf 解析 Config 里的目录；未配置时走默认目录。
func (c *Collector) providerStatusDirOf() string {
	if c != nil && strings.TrimSpace(c.cfg.ProviderStatusDir) != "" {
		return c.cfg.ProviderStatusDir
	}
	return defaultProviderStatusDir()
}

// providerStatusDirsForConfig 解析全部 discovery 目录：显式目录 >
// 配置状态文件同级的 provider-status/（发布器按 state_file 父目录落盘）
// > 默认目录列表。
func providerStatusDirsForConfig(cfg Config) []string {
	if d := strings.TrimSpace(cfg.ProviderStatusDir); d != "" {
		return []string{d}
	}
	dirs := []string{}
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	for _, p := range []string{cfg.ColabLeasePath, cfg.KaggleLeasePath, cfg.ModelScopeCNLeasePath, cfg.ModelScopeAILeasePath, cfg.LeasesPath} {
		if strings.TrimSpace(p) != "" {
			add(filepath.Join(filepath.Dir(p), "provider-status"))
		}
	}
	for _, d := range defaultProviderStatusDirs() {
		add(d)
	}
	return dirs
}

// providerStatusDirsOf 解析全部 discovery 目录。
func (c *Collector) providerStatusDirsOf() []string {
	if c == nil {
		return defaultProviderStatusDirs()
	}
	return providerStatusDirsForConfig(c.cfg)
}

// providerStatusesOf 读取当前 Collector 对应的所有 provider status 文档。
func (c *Collector) providerStatusesOf() []ProviderStatus {
	return loadProviderStatusesDirs(c.providerStatusDirsOf())
}

// providerStatusesForConfig 读取 Config 对应的所有 provider status 文档。
func providerStatusesForConfig(cfg Config) []ProviderStatus {
	return loadProviderStatusesDirs(providerStatusDirsForConfig(cfg))
}

// loadProviderStatuses 扫描 dir 下的 *.json 并解析。目录缺失/文件损坏都只是
// “少发现一个 provider”，绝不报错阻塞面板；返回顺序按文件名稳定排序。
func loadProviderStatuses(dir string) []ProviderStatus {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	return loadProviderStatusesDirs([]string{dir})
}

func loadProviderStatusesDirs(dirs []string) []ProviderStatus {
	byProvider := map[string]ProviderStatus{}
	order := []string{}
	for _, rawDir := range dirs {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(ents))
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			if strings.EqualFold(filepath.Ext(e.Name()), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			path := filepath.Join(dir, name)
			raw, err := os.ReadFile(path)
			if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
				continue
			}
			var st ProviderStatus
			if err := json.Unmarshal(raw, &st); err != nil {
				continue
			}
			st.Provider = strings.TrimSpace(st.Provider)
			if st.Provider == "" {
				st.Provider = strings.TrimSuffix(name, filepath.Ext(name))
			}
			st.Kind = normalizeProviderKind(st.Kind, st.Backends)
			st.Path = path
			for i := range st.Backends {
				st.Backends[i].Name = strings.TrimSpace(st.Backends[i].Name)
				st.Backends[i].State = strings.ToLower(strings.TrimSpace(st.Backends[i].State))
			}
			st.Backends = dedupeProviderBackends(st.Backends)
			key := strings.ToLower(st.Provider)
			if prev, ok := byProvider[key]; ok {
				// 同名 provider 多目录并存：updated_at 更新者胜；同时间靠前目录优先。
				if st.UpdatedAt > prev.UpdatedAt {
					byProvider[key] = st
				}
				continue
			}
			byProvider[key] = st
			order = append(order, key)
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]ProviderStatus, 0, len(order))
	for _, key := range order {
		out = append(out, byProvider[key])
	}
	return out
}

// dedupeProviderBackends 在单份 provider 文件里去重：当前态与历史条目
// 可能混在同一个 backends 数组里（旧离线记录在前、真实在线条目在后）。
// 身份键优先 instance_id（实例 UUID），只有旧数据缺少 instance_id 时才
// 回退到小写 name；保留顺序稳定，冲突时留质量分高者（同分后出现者胜）。
// 同一实例改名不会重复成两张卡；不同实例即使暂时重名也各自保留。
func dedupeProviderBackends(backends []ProviderBackendStatus) []ProviderBackendStatus {
	if len(backends) < 2 {
		return backends
	}
	out := make([]ProviderBackendStatus, 0, len(backends))
	idx := make(map[string]int, len(backends))
	for _, b := range backends {
		key := providerBackendDedupeKey(b)
		if key == "" {
			out = append(out, b)
			continue
		}
		if pos, ok := idx[key]; ok {
			if providerBackendScore(b) >= providerBackendScore(out[pos]) {
				out[pos] = b
			}
			continue
		}
		idx[key] = len(out)
		out = append(out, b)
	}
	return out
}

// providerBackendDedupeKey 是实例身份键：有 instance_id 用 UUID，绝不先按
// name 合并；缺 UUID 的历史行才回退 name。
func providerBackendDedupeKey(b ProviderBackendStatus) string {
	if id := strings.ToLower(strings.TrimSpace(b.InstanceID)); id != "" {
		return "instance:" + id
	}
	if name := strings.ToLower(strings.TrimSpace(b.Name)); name != "" {
		return "name:" + name
	}
	return ""
}

// CurrentBackends 返回该 provider 的当前态后端视图（已按 instance_id 去重）。
// events 是历史流，不参与当前态；调用方需要历史时显式用 HistoryEvents。
func (st ProviderStatus) CurrentBackends() []ProviderBackendStatus {
	return append([]ProviderBackendStatus(nil), st.Backends...)
}

// HistoryEvents 返回生命周期历史事件副本（按原顺序，不改写当前态）。
func (st ProviderStatus) HistoryEvents() []ProviderEvent {
	return append([]ProviderEvent(nil), st.Events...)
}

// providerBackendScore 给同名 provider 条目打分：健康在线 > 离线，带
// registry 会话信号与已知上限者优先。sessions.active 是占用槽数口径。
func providerBackendScore(b ProviderBackendStatus) int {
	score := 0
	state := strings.ToLower(strings.TrimSpace(b.State))
	if b.HealthOK {
		score += 8
	}
	if state != "offline" && state != "" {
		score += 4
	}
	if b.Sessions.Active > 0 {
		score += 2
	}
	if b.Sessions.MaxKnown() {
		score += 1
	}
	return score
}

// normalizeProviderKind 把 kind 归一到 resident|leased；契约字段缺失时按
// backend 是否带 lease 对象推断（带 lease = leased，否则 resident）。
func normalizeProviderKind(kind string, backends []ProviderBackendStatus) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "resident":
		return "resident"
	case "leased":
		return "leased"
	}
	for _, b := range backends {
		if b.Lease != nil {
			return "leased"
		}
	}
	return "resident"
}

// cloneProviderStatuses 深拷贝（含 lease/balance 指针），避免调用方改写缓存。
func cloneProviderStatuses(in []ProviderStatus) []ProviderStatus {
	if in == nil {
		return nil
	}
	out := make([]ProviderStatus, len(in))
	for i, st := range in {
		cp := st
		cp.Backends = make([]ProviderBackendStatus, len(st.Backends))
		for j, b := range st.Backends {
			nb := b
			if b.Lease != nil {
				l := *b.Lease
				nb.Lease = &l
			}
			if b.Balance != nil {
				bl := *b.Balance
				nb.Balance = &bl
			}
			cp.Backends[j] = nb
		}
		cp.Events = append([]ProviderEvent(nil), st.Events...)
		out[i] = cp
	}
	return out
}

// providerPriorityOf 给一张 discovery 卡片定 priority：status 文件自带优先，
// 其次 backends.json 同名后端，最后 0。
func providerPriorityOf(b ProviderBackendStatus, byName map[string]int) int {
	if b.Priority != 0 {
		return b.Priority
	}
	return byName[b.Name]
}

// providerCards 把 discovery 状态展开成通用动态卡片（Kind="provider"）。
// 排序：priority 降序、健康优先、名字升序（稳定）。
func providerCards(statuses []ProviderStatus, priorityByName map[string]int, now time.Time) []Backend {
	var cards []Backend
	nowUnix := now.Unix()
	for _, st := range statuses {
		for _, b := range st.Backends {
			if b.Name == "" {
				continue
			}
			card := Backend{
				Name:               b.Name,
				Kind:               "provider",
				Provider:           st.Provider,
				ProviderKind:       st.Kind,
				Priority:           providerPriorityOf(b, priorityByName),
				OK:                 b.HealthOK,
				Load1:              b.Load,
				MemPct:             b.MemPct,
				Sessions:           b.Sessions.Active,
				MaxSessions:        b.Sessions.Max,
				MaxSessionsUnknown: !b.Sessions.MaxKnown(),
				Status:             b.State,
				Region:             b.Region,
				Size:               b.Size,
				InstanceID:         b.InstanceID,
				Telemetry:          providerTelemetryView(b.Name, st.UpdatedAt, b.Load, b.MemPct, now),
			}
			switch b.State {
			case "healthy":
				card.State = "online"
			case "draining":
				card.State = "draining"
				card.StateText = "执行端排空中（不再接新会话）"
				card.Draining = true
			case "degraded":
				card.State = "degraded"
				card.StateText = "执行端降级"
				card.Degraded = true
			case "offline":
				card.State = "offline"
				card.StateText = "离线（provider 状态上报）"
			default:
				if b.HealthOK {
					card.State = "online"
				} else {
					card.State = "offline"
					card.StateText = "离线（provider 状态上报）"
				}
			}
			if !b.HealthOK && card.StateText == "" {
				card.StateText = "健康检查未通过（provider 状态上报）"
			}
			if b.Lease != nil {
				card.Role = b.Lease.Role
				card.RoleBadge = providerRoleBadge(b.Lease.Role, card.Draining, b.State)
				card.ExpiresAt = b.Lease.ExpiresAt
				if b.Lease.ExpiresAt > 0 {
					card.RemainingS = b.Lease.ExpiresAt - nowUnix
				} else {
					card.RemainingS = b.Lease.RemainingS
				}
				card.Expired = b.Lease.ExpiresAt > 0 && b.Lease.ExpiresAt <= nowUnix
			}
			if b.Balance != nil {
				bal := *b.Balance
				card.Balance = &bal
			}
			cards = append(cards, card)
		}
	}
	sort.SliceStable(cards, func(i, j int) bool {
		if cards[i].Priority != cards[j].Priority {
			return cards[i].Priority > cards[j].Priority
		}
		if cards[i].OK != cards[j].OK {
			return cards[i].OK
		}
		return cards[i].Name < cards[j].Name
	})
	return cards
}

func providerRoleBadge(role string, draining bool, state string) string {
	if draining || state == "draining" {
		return "draining"
	}
	if r := strings.ToLower(strings.TrimSpace(role)); r != "" {
		return r
	}
	if state != "" {
		return state
	}
	return "unknown"
}

// providerNameSet 返回 discovery 覆盖到的 backend 名集合（供旧卡片让位）。
func providerNameSet(statuses []ProviderStatus) map[string]bool {
	out := map[string]bool{}
	for _, st := range statuses {
		for _, b := range st.Backends {
			if b.Name != "" {
				out[b.Name] = true
			}
		}
	}
	return out
}

// providerSupplySources 把 discovery 状态转成池区/居民区供给视图：
// leased → 池区源，resident → 居民区源。计数口径与文件租约源一致：
// serviceable = 非 offline 且 health_ok 的 backend 数。
func providerSupplySources(statuses []ProviderStatus) (leased, residents []SupplySource) {
	for _, st := range statuses {
		ss := SupplySource{
			Key:      st.Provider,
			Name:     st.Provider,
			Provider: st.Provider,
			Kind:     st.Kind,
			Path:     st.Path,
			State:    "observed",
			Updated:  st.UpdatedAt,
			Total:    len(st.Backends),
		}
		for _, b := range st.Backends {
			if b.State == "draining" {
				ss.Draining++
			}
			if b.HealthOK && b.State != "offline" {
				ss.Serviceable++
			}
		}
		if st.Kind == "resident" {
			residents = append(residents, ss)
		} else {
			leased = append(leased, ss)
		}
	}
	return leased, residents
}

// providerLeaseDetails 为 leased discovery backend 生成租约明细行（与
// 租约文件明细行同形，前端同一表格渲染，无需新列）。
func providerLeaseDetails(statuses []ProviderStatus) []LeaseDetail {
	var out []LeaseDetail
	for _, st := range statuses {
		if st.Kind == "resident" {
			continue
		}
		for _, b := range st.Backends {
			d := LeaseDetail{
				Source:   st.Provider,
				Backend:  b.Name,
				Status:   b.State,
				Draining: b.State == "draining",
				Degraded: b.State == "degraded",
				Updated:  st.UpdatedAt,
			}
			if b.Lease != nil {
				d.Role = b.Lease.Role
				d.ExpiresAt = b.Lease.ExpiresAt
			}
			out = append(out, d)
		}
	}
	return out
}

// knownProviderMaps 汇总日志解析需要的映射：backend→provider、
// provider→kind、provider 名单（按名字前缀推断用）。全部来自数据（discovery
// 状态 + 当前快照卡片），不含任何编译期 provider 名单。
func knownProviderMaps(statuses []ProviderStatus, cards []Backend) (byBackend, kindByProvider map[string]string, providers []string) {
	byBackend = map[string]string{}
	kindByProvider = map[string]string{}
	seen := map[string]bool{}
	add := func(p, kind string) {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		providers = append(providers, p)
		if kind != "" {
			kindByProvider[p] = kind
		}
	}
	for _, st := range statuses {
		add(st.Provider, st.Kind)
		for _, b := range st.Backends {
			if b.Name != "" {
				byBackend[strings.ToLower(b.Name)] = strings.ToLower(st.Provider)
			}
		}
	}
	for _, c := range cards {
		if c.Provider != "" {
			add(c.Provider, c.ProviderKind)
			if c.Name != "" {
				byBackend[strings.ToLower(c.Name)] = strings.ToLower(c.Provider)
			}
		}
	}
	sort.Strings(providers)
	return byBackend, kindByProvider, providers
}
