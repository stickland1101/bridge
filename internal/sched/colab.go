package sched

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/logx"
)

// 本文件是"Colab 调度模块"的状态面：
//
//	colab-lease.json    admin 发布的租约权威视图（status / expires_at / runtime id）
//	colab-control.json  运维排空开关（不改变正在跑的会话，只停止接新活）
//	colab-health.json   执行端连续连不上时的冷却（由 shim 记录）
//
// 三个文件都不含 token。执行端自己也会在 /v1/health 里自报 runtime 身份，
// 没有 admin 文件时仍能工作；文件存在时以 admin 的状态/到期时间为准。

// 租约类别：colab / kaggle / modelscope 同属 leased-runtime（带 TTL 的临时
// 运行时），共享租约准入与池化调度。空字符串表示旧文件/单源加载，按 colab 处理。
const (
	LeaseKindColab      = "colab"
	LeaseKindKaggle     = "kaggle"
	LeaseKindModelScope = "modelscope"
	// LeaseKindLeased 是 generic leased（kind=leased，池由 provider 指明）。
	LeaseKindLeased = "leased"
	// LeaseKindResident 是常驻型标记（kind=resident 或 legacy 空 kind）。
	LeaseKindResident = "resident"
)

// ColabLease 是一条执行端租约的公开元数据。
type ColabLease struct {
	Backend string `json:"backend"`
	Account string `json:"account,omitempty"`
	// Kind 是租约来源的 leased-runtime 类别（colab/kaggle/modelscope），
	// 由多源加载按来源文件打标；文件自带时不覆盖。空 = 旧文件，按 colab 处理。
	Kind   string `json:"kind,omitempty"`
	ID     string `json:"id"`
	Status string `json:"status"`
	// Degraded 是探活失败的中间态：bridge 停接新会话，但已有会话的接续
	// 不受影响（见 colabAdmission：degraded 用普通 reject，不用 fatal）。
	Degraded bool `json:"degraded,omitempty"`
	// Role 是热轮转角色：active / warm；空表示轮转前（单租约时代）的文件。
	// Draining 表示该租约正在排空：控制器已把新流量切走，只等在跑的收尾。
	// Relay 是 relay 后端名（colab-a/b/c/d），只用于排障。
	// 三个字段由 colab-lab 的 LeaseManager._publish 逐租约发布
	// （docs/LEASE-ROTATION.md §7.1）；旧文件没有时按零值处理。
	Role          string `json:"role,omitempty"`
	Draining      bool   `json:"draining,omitempty"`
	DrainingSince int64  `json:"draining_since,omitempty"`
	Relay         string `json:"relay,omitempty"`
	Accelerator   string `json:"accelerator,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	ExpiresAt     int64  `json:"expires_at,omitempty"`
	Started       int64  `json:"started,omitempty"`
	Updated       int64  `json:"updated,omitempty"`
	// Generation 是租约代次（PIN-1 pin 校验用）：每次租约轮转/重新发布都应
	// 递增。旧文件没有该字段时按 0 处理，由 EffectiveGeneration 回退到
	// updated 时间戳当代次（见 pin.go）。
	Generation int64 `json:"generation,omitempty"`
}

type colabLeaseFile struct {
	Version int          `json:"version"`
	Updated int64        `json:"updated,omitempty"`
	Leases  []ColabLease `json:"leases"`
}

// ColabControl 是运维排空开关。DrainUntil 之前不再接新会话。
type ColabControl struct {
	DrainUntil int64  `json:"drain_until"`
	Reason     string `json:"reason,omitempty"`
	Updated    int64  `json:"updated,omitempty"`
}

type colabControlFile struct {
	Version  int                     `json:"version"`
	Backends map[string]ColabControl `json:"backends"`
}

// ColabHealth 是执行端的连续失败/冷却状态。
type ColabHealth struct {
	ConsecutiveFailures int    `json:"consecutive_failures"`
	CooldownUntil       int64  `json:"cooldown_until"`
	LastError           string `json:"last_error,omitempty"`
	UpdatedAt           int64  `json:"updated_at"`
	// 放置前 checkout 就绪门的隔离标记。与冷却不同，它没有到期时间：
	// 只能由一次就绪探测后的 ClearCheckoutQuarantine 清除。
	CheckoutQuarantined bool   `json:"checkout_quarantined,omitempty"`
	CheckoutPath        string `json:"checkout_path,omitempty"`
	CheckoutReason      string `json:"checkout_reason,omitempty"`
	CheckoutSince       int64  `json:"checkout_since,omitempty"`
}

type colabHealthFile struct {
	Version  int                    `json:"version"`
	Backends map[string]ColabHealth `json:"backends"`
}

// DefaultColabLeasePath 返回 admin 发布的租约文件路径。
// BRIDGE_COLAB_LEASE 可覆盖；空字符串表示不读文件（只信执行端自报）。
func DefaultColabLeasePath() string {
	if v := os.Getenv("BRIDGE_COLAB_LEASE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/colab-lease.json"
	}
	return filepath.Join(home, ".config", "bridge", "colab-lease.json")
}

// DefaultKaggleLeasePath 返回 kaggle 控制器发布的租约文件路径（同格式）。
func DefaultKaggleLeasePath() string {
	if v := os.Getenv("BRIDGE_KAGGLE_LEASE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/kaggle-lease.json"
	}
	return filepath.Join(home, ".config", "bridge", "kaggle-lease.json")
}

// DefaultModelScopeLeasePath 返回 modelscope 控制器发布的租约文件路径（同格式）。
func DefaultModelScopeLeasePath() string {
	if v := os.Getenv("BRIDGE_MODELSCOPE_LEASE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/modelscope-lease.json"
	}
	return filepath.Join(home, ".config", "bridge", "modelscope-lease.json")
}

// LeaseSource 是一份租约文件的来源：Kind 标在该文件里没写 kind 的租约上，
// 多源合并时用来区分 colab/kaggle/modelscope 的租约池。
type LeaseSource struct {
	Kind string
	Path string
}

// DefaultLeaseSources 是默认的多源租约视图：colab（Kind 留空以保持旧文件
// 语义不变）+ kaggle + modelscope。后两者文件不存在时按空处理。
func DefaultLeaseSources() []LeaseSource {
	return []LeaseSource{
		{Kind: "", Path: DefaultColabLeasePath()},
		{Kind: LeaseKindKaggle, Path: DefaultKaggleLeasePath()},
		{Kind: LeaseKindModelScope, Path: DefaultModelScopeLeasePath()},
	}
}

// DefaultColabControlPath 返回排空开关路径（默认与 leases.json 同目录）。
func DefaultColabControlPath() string {
	if v := os.Getenv("BRIDGE_COLAB_CONTROL"); v != "" {
		return v
	}
	return filepath.Join(filepath.Dir(DefaultLeasesPath()), "colab-control.json")
}

// DefaultColabHealthPath 返回失败冷却状态路径。
func DefaultColabHealthPath() string {
	if v := os.Getenv("BRIDGE_COLAB_HEALTH"); v != "" {
		return v
	}
	return filepath.Join(filepath.Dir(DefaultLeasesPath()), "colab-health.json")
}

// ColabRuntimeState 是三个状态文件的只读快照 + 写入口。
type ColabRuntimeState struct {
	LeasePath   string
	ControlPath string
	HealthPath  string
	// Sources 是多源租约视图（colab/kaggle/modelscope 各自的 lease 文件）。
	// 为空时退回 LeasePath 的单源加载（旧行为）。
	Sources []LeaseSource
	// DeadPath 是 relay 死亡标记文件（ROOTFIX-L2）。空表示默认路径：
	// $BRIDGE_EXECUTOR_DEAD 或 $HOME/.local/state/bridge/executor-dead.json。
	DeadPath string

	Leases  map[string]ColabLease
	Control map[string]ColabControl
	Health  map[string]ColabHealth
}

// LoadColabRuntimeState 读取默认路径下的全部状态。缺失/损坏都按空处理：
// 调度器不能因为一个只读状态文件坏掉就让所有会话起不来。
func LoadColabRuntimeState() *ColabRuntimeState {
	return LoadColabRuntimeStateFromSources(DefaultLeaseSources(),
		DefaultColabControlPath(), DefaultColabHealthPath())
}

// LoadColabRuntimeStateFrom 用显式路径读取（测试/多实例）。单源，租约
// Kind 保持文件原值（旧行为：空即 colab）。
func LoadColabRuntimeStateFrom(leasePath, controlPath, healthPath string) *ColabRuntimeState {
	return LoadColabRuntimeStateFromSources([]LeaseSource{{Path: leasePath}}, controlPath, healthPath)
}

// LoadColabRuntimeStateFromSources 用显式多源路径读取。每份文件同格式
// （colabLeaseFile），没写 kind 的租约按来源的 Kind 打标。
func LoadColabRuntimeStateFromSources(sources []LeaseSource, controlPath, healthPath string) *ColabRuntimeState {
	s := &ColabRuntimeState{
		ControlPath: controlPath,
		HealthPath:  healthPath,
		Sources:     sources,
		Leases:      map[string]ColabLease{},
		Control:     map[string]ColabControl{},
		Health:      map[string]ColabHealth{},
	}
	for _, src := range sources {
		if src.Path != "" {
			// LeasePath 沿用第一个来源：在途预留文件与它同目录。
			s.LeasePath = src.Path
			break
		}
	}
	s.reload()
	return s
}

// Reload 从状态文件刷新租约/控制/健康快照（HealthPath 为空时保持内存
// 健康账本不变，供测试注入）。迁移选路需要看到其他进程刚写入的冷却。
func (s *ColabRuntimeState) Reload() { s.reload() }

func (s *ColabRuntimeState) reload() {
	if s == nil {
		return
	}
	sources := s.Sources
	if len(sources) == 0 && s.LeasePath != "" {
		sources = []LeaseSource{{Path: s.LeasePath}}
	}
	now := time.Now()
	for _, src := range sources {
		if src.Path == "" {
			continue
		}
		var f colabLeaseFile
		if readJSON(src.Path, &f) != nil {
			continue
		}
		// 同一后端可能保留多条历史租约：可用的记录优先，其次才比新旧。
		// stale lost/stopped/过期记录即使 Updated 更新，也不能盖掉有效租约。
		for _, l := range f.Leases {
			if l.Backend == "" {
				continue
			}
			if l.Kind == "" {
				l.Kind = src.Kind
			}
			if old, ok := s.Leases[l.Backend]; ok {
				newOK, oldOK := rotationUsable(l, now), rotationUsable(old, now)
				if newOK != oldOK {
					if !newOK {
						continue
					}
				} else if leaseVersion(l) <= leaseVersion(old) {
					continue
				}
			}
			s.Leases[l.Backend] = l
		}
	}
	if s.ControlPath != "" {
		var f colabControlFile
		if readJSON(s.ControlPath, &f) == nil {
			s.Control = f.Backends
		}
	}
	if s.HealthPath != "" {
		var f colabHealthFile
		if readJSON(s.HealthPath, &f) == nil {
			s.Health = f.Backends
		}
	}
	if s.Control == nil {
		s.Control = map[string]ColabControl{}
	}
	if s.Health == nil {
		s.Health = map[string]ColabHealth{}
	}
}

func leaseVersion(l ColabLease) int64 {
	if l.Updated > 0 {
		return l.Updated
	}
	if l.Started > 0 {
		return l.Started
	}
	return 0
}

// rotationUsable 判断一条租约能否作为 rotation active/warm 候选：
// status=active、未 degraded、未排空、未过期。stale 的 lost/stopped/过期
// 记录即使 Updated 更新，也不能顶掉健康的 rotation active。
func rotationUsable(l ColabLease, now time.Time) bool {
	if !strings.EqualFold(strings.TrimSpace(l.Status), "active") || l.Degraded || l.Draining {
		return false
	}
	return l.ExpiresAt <= 0 || l.ExpiresAt > now.Unix()
}

// leaseLive 报告一条租约是否仍在服务：状态为 active/starting 且未过期。
// 终态（stopped/lost/failed）与过期租约都不算活，哪怕它的 role 仍是 active。
func leaseLive(l ColabLease, now int64) bool {
	switch strings.ToLower(strings.TrimSpace(l.Status)) {
	case "active", "starting":
	default:
		return false
	}
	if l.ExpiresAt > 0 && l.ExpiresAt <= now {
		return false
	}
	return true
}

// LeaseFor 返回某个 colab 后端的租约（旧入口，等价于 LeaseForKind(colab,...)）。
func (s *ColabRuntimeState) LeaseFor(backend, runtimeID string) (ColabLease, bool) {
	return s.LeaseForKind(LeaseKindColab, backend, runtimeID)
}

// LeaseForKind 返回某类别后端的租约。runtime id 明确指向某条记录时以它为准；
// 否则按后端名匹配，但 stale lost/过期记录不能顶掉 rotation active。
//
// 如果 admin 文件里的租约 id 与执行端自报的 id 不一致，说明文件还没追上
// 执行端（例如新建租约的发布延迟，或旧文件残留）：此时以**执行端自报**为准，
// 因为真正在服务请求的是它。否则一个 stale 的 lost 记录会把健康的运行时
// 永久挡在门外。
func (s *ColabRuntimeState) LeaseForKind(kind, backend, runtimeID string) (ColabLease, bool) {
	if s == nil {
		return ColabLease{}, false
	}
	kind = leaseKindDefault(kind)
	if kind != LeaseKindColab {
		// 只有 colab 有热轮转视图；其它类别按 id/后端名直接匹配，不兜底
		// 到 RotationView（那会把 colab 的 active 误当成 kaggle 租约）。
		return s.leaseByName(kind, backend, runtimeID)
	}
	now := time.Now()
	// runtime id 是租约身份：即使它指向 lost/stopped，也要如实返回，
	// 不能把真正失效的租约洗白成健康的 rotation active。
	if runtimeID != "" {
		for _, l := range s.Leases {
			if l.ID == runtimeID && l.LeaseKind() == kind {
				return l, true
			}
		}
	}
	byName := func() (ColabLease, bool) {
		l, ok := s.Leases[backend]
		return l, ok && l.LeaseKind() == kind && (runtimeID == "" || l.ID == "" || l.ID == runtimeID)
	}
	if l, ok := byName(); ok && rotationUsable(l, now) {
		return l, true
	}
	// sched why / sched colab 的统一口径：没有可靠 runtime id 时，
	// 以 rotation active 为准，不能让 backend="colab" 的 stale 记录报 lease lost。
	if rot := s.RotationView(now, 0); rot.Active != nil {
		return *rot.Active, true
	}
	// 没有任何可用的 active 时退回按后端名找到的记录：宁可如实报失效，
	// 也不要拿 self-report 的 active 蒙混过关。
	return byName()
}

// leaseByName 是 LeaseForKind 的非轮转类别分支：只按 id/后端名匹配。
func (s *ColabRuntimeState) leaseByName(kind, backend, runtimeID string) (ColabLease, bool) {
	if runtimeID != "" {
		for _, l := range s.Leases {
			if l.ID == runtimeID && l.LeaseKind() == kind {
				return l, true
			}
		}
	}
	l, ok := s.Leases[backend]
	if !ok || l.LeaseKind() != kind {
		return ColabLease{}, false
	}
	if runtimeID != "" && l.ID != "" && l.ID != runtimeID {
		return ColabLease{}, false
	}
	return l, true
}

// IsGenericLeaseName 报告 name 是否是某类 leased-runtime 在 backends.json
// 里的通用入口名（colab/kaggle/modelscope）。热轮转把真实租约发布成具名
// 槽位（colab-i / kaggle-xxx），但通用行与 routing.order 通常仍写类别名。
func IsGenericLeaseName(name, kind string) bool {
	return name != "" && kind != "" &&
		strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(kind))
}

// reboundLease 报告一条通用后端行是否已把活租约接棒到别的具名槽位。
// 只有类别入口行会被重绑定；具名后端自己的租约死亡不能被洗白。
func reboundLease(candidateName string, lease ColabLease, kind string, now time.Time) bool {
	if !IsGenericLeaseName(candidateName, kind) || lease.Backend == "" ||
		strings.EqualFold(strings.TrimSpace(lease.Backend), strings.TrimSpace(candidateName)) {
		return false
	}
	if !rotationUsable(lease, now) {
		return false
	}
	// warm 是接班候选，不是当前接棒者；不能因为它健康就改通用行的落点。
	return !strings.EqualFold(strings.TrimSpace(lease.Role), "warm")
}

// LiveRebindLease 返回通用后端名当前接棒的具名租约。
// 只有 name 是类别通用名、且权威租约已是另一个名字时才返回 true。
func (s *ColabRuntimeState) LiveRebindLease(kind, name, runtimeID string, now time.Time) (ColabLease, bool) {
	if s == nil || !IsGenericLeaseName(name, kind) {
		return ColabLease{}, false
	}
	// 探活缓存里可能还带着上一任的 runtime id（1623）。那种 id 指向的
	// 终态租约不能代表当前落点，所以再按 rotation active / 活池租约找一次。
	candidates := make([]ColabLease, 0, 4)
	if l, ok := s.LeaseForKind(kind, name, runtimeID); ok && l.Backend != "" {
		candidates = append(candidates, l)
	}
	if l, ok := s.LeaseForKind(kind, name, ""); ok && l.Backend != "" {
		candidates = append(candidates, l)
	}
	candidates = append(candidates, s.LiveLeasesForPoolKind(kind, now)...)
	// 通用名自己还有健康租约时就没有发生接棒：不能把它的死亡标记洗白，
	// 也不能让 affinity 继续撞一个仍然在服务的旧执行端。
	for _, l := range candidates {
		if strings.EqualFold(strings.TrimSpace(l.Backend), strings.TrimSpace(name)) && rotationUsable(l, now) {
			return ColabLease{}, false
		}
	}
	for _, l := range candidates {
		if reboundLease(name, l, kind, now) {
			return l, true
		}
	}
	return ColabLease{}, false
}

// LiveRebindLease 是 Manager 上的候选版入口。
func (m *Manager) LiveRebindLease(c Candidate, now time.Time) (ColabLease, bool) {
	if m == nil || m.Colab == nil || !c.IsLeasedRuntime() {
		return ColabLease{}, false
	}
	return m.Colab.LiveRebindLease(c.LeaseKind(), c.Name, c.RuntimeID, now)
}

// ColabAdmission 是 Colab 候选的准入结论。Reason 同时用于日志/面板。
type ColabAdmission struct {
	Admitted bool
	Reason   string
	// Code 是 Reason 对应的 waitReason 码（B §3.1）；准入通过时为 "ok"。
	// 详情串保持原样，只追加码，不改名。
	Code       string
	RemainingS int64 // <0 表示租约没有到期时间
	// Fatal 表示租约已经不可能再接活（过期/stopped/lost/unknown）。
	// 临期排空、保留槽位、冷却只阻止**新会话**，不应把已有 affinity 的接续
	// 赶走；Fatal 才表示连接续也没意义。
	Fatal bool
	// ViaWarm 表示本次准入按 warm 租约算：active 正在排空、warm 已就绪，
	// 新会话经 colab_proxy 会落到 warm 上。Lease 此时就是 warm 租约。
	ViaWarm bool
	// ViaPool 表示本次准入用的是 role=pool 的扩容租约：pool 不参与
	// active/warm 轮转，但和 active 一样接新会话；本后端租约已死时
	// 兜底到健康的池租约，Lease 此时就是池租约。
	ViaPool bool
	Lease   ColabLease
	Drain   ColabControl
	Health  ColabHealth
	// CooldownUntil is the exact thaw time (Unix seconds) when cooldown
	// is the only gate blocking this candidate.
	CooldownUntil int64
	// PoolCooldowns holds those thaw times by concrete lease when no lease
	// in the pool can be admitted.
	PoolCooldowns map[string]int64
	// —— MEM-1 投影准入的结构化字段（判定日志与验收对账用） ——
	MemEstMB       int64 // 本次会话采用的 est（画像 p90 与声明值取大）
	MemReservedMB  int64 // 该后端在途预留的 est_mb 合计
	MemProjectedMB int64 // 已用 + 预留合计 + 本次 est 的投影值
	MemLimitMB     int64 // MaxMemUsedPct × MemTotal 的上限
}

// normalizeLeaseKind 把租约类别归一化；空/未知返回 ""。
func normalizeLeaseKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case LeaseKindColab:
		return LeaseKindColab
	case LeaseKindKaggle:
		return LeaseKindKaggle
	case LeaseKindModelScope:
		return LeaseKindModelScope
	case LeaseKindLeased:
		return LeaseKindLeased
	}
	return ""
}

// leaseKindDefault 把空 kind 归到 colab：旧租约文件/单源加载没有 kind 标签。
func leaseKindDefault(kind string) string {
	if k := normalizeLeaseKind(kind); k != "" {
		return k
	}
	return LeaseKindColab
}

// LeaseKind 返回租约的 leased-runtime 类别；空标签按 colab 处理。
func (l ColabLease) LeaseKind() string { return leaseKindDefault(l.Kind) }

// LeaseKind 返回候选的 leased-runtime 类别（colab/kaggle/modelscope）；
// 常驻执行端返回 ""。kind 来自 backends.json，runtime_kind 来自执行端自报，
// 二者任一命中都算；Kind 优先（配置是权威）。
func (c Candidate) LeaseKind() string {
	for _, s := range []string{c.Kind, c.RuntimeKind} {
		if k := normalizeLeaseKind(s); k != "" && k != LeaseKindLeased {
			return k
		}
	}
	for _, s := range []string{c.Kind, c.RuntimeKind} {
		if normalizeLeaseKind(s) == LeaseKindLeased {
			if pk := normalizeLeaseKind(c.Provider); pk != "" && pk != LeaseKindLeased {
				return pk
			}
			return LeaseKindLeased
		}
	}
	return ""
}

// IsLeasedRuntime 报告候选是否是带租约 TTL 的临时运行时（colab/kaggle/modelscope/leased）。
func (c Candidate) IsLeasedRuntime() bool { return c.LeaseKind() != "" }

// IsResidentRuntime 报告候选是否是常驻型（无租约）：kind=resident 或 legacy
// 空 kind，且没有 leased runtime_kind 自报。
func (c Candidate) IsResidentRuntime() bool { return !c.IsLeasedRuntime() }

// ResidentWhy 给 resident 候选一句可读结论（sched why 展示层用）：
// 只报健康/负载/内存/槽位/排空的归一化结论，不裸露任何原始探活错误。
// 注意它不替代 candidateAdmission 的逐字原因串（那些是日志契约），
// 只供 why 命令拼展示行。
func (m *Manager) ResidentWhy(c Candidate, estMB int64) string {
	if !c.IsResidentRuntime() {
		return ""
	}
	label := "resident"
	if p := strings.TrimSpace(c.Provider); p != "" {
		label = "resident(" + p + ")"
	}
	if m != nil && m.Colab != nil {
		if ctl, ok := m.Colab.Control[c.Name]; ok && ctl.DrainUntil > time.Now().Unix() {
			return label + " draining（offboard 排空中，不接新会话）"
		}
	}
	if !c.Healthy {
		return label + " unhealthy：relay 健康探活未通过"
	}
	if !c.CanAgent {
		return label + " agent unsupported：该执行端不具备此 agent"
	}
	if !c.CanSession {
		return label + " session unsupported：该执行端不支持长会话"
	}
	pol := DefaultPolicy()
	if m != nil {
		pol = m.Policy
	}
	if fit, code := remoteFits(c, estMB, pol); !fit {
		switch code {
		case "slots":
			return fmt.Sprintf("%s slots full：会话槽位 %d/%d 已满", label, c.Sessions, c.MaxSessions)
		case "mem_host", "mem_cgroup":
			return fmt.Sprintf("%s insufficient memory：可用内存 %dMB（单会话约 %dMB）", label, c.MemAvailMB, estMB)
		case "load":
			return fmt.Sprintf("%s load high：load1 %.2f / cpu %d", label, c.Load1, c.CPU)
		case "psi":
			return label + " pressure high：PSI full 超上限"
		default:
			return label + " resource insufficient：资源水位不足"
		}
	}
	if c.Saturated {
		return fmt.Sprintf("%s saturated：会话槽位 %d/%d 已满", label, c.Sessions, c.MaxSessions)
	}
	return fmt.Sprintf("%s ready：健康探活通过，槽位 %d/%d，load1 %.2f，可用内存 %dMB", label, c.Sessions, c.MaxSessions, c.Load1, c.MemAvailMB)
}

// IsColab 判断候选是否是 Colab（热轮转/colab_proxy 专属）。
// kind 来自 backends.json，runtime_kind 来自执行端自报，二者任一命中都算。
func (c Candidate) IsColab() bool {
	return strings.EqualFold(c.Kind, LeaseKindColab) || strings.EqualFold(c.RuntimeKind, LeaseKindColab)
}

// ColabAdmission 计算某个候选现在能不能接一个新会话。
//
// 设计原则：**只拒绝新会话，不驱逐正在跑的会话**。临期/排空时已有会话
// 继续跑完；shim 的 affinity 会把它留在原地，直到进程自然退出。
func (m *Manager) ColabAdmission(c Candidate, now time.Time) ColabAdmission {
	return m.colabAdmission(c, now, true)
}

// ColabExecAdmission 是一次性任务（bridge exec / acp-remote）的准入。
//
// 与会话准入共用租约/排空/冷却/内存/负载约束，但**不检查会话保留槽位**：
// reserve_slots 保护的是“断线后还能接续”的会话位，一次性任务只占用 exec
// 槽位，用会话余量去拒绝它会让两槽 runtime 在 0 会话时也接不了 exec。
func (m *Manager) ColabExecAdmission(c Candidate, now time.Time) ColabAdmission {
	return m.colabAdmission(c, now, false)
}

func (m *Manager) colabAdmission(c Candidate, now time.Time, sessionSlots bool) ColabAdmission {
	return m.colabAdmissionMem(c, now, sessionSlots, 0, 0)
}

// ColabAdmissionMem 是带 MEM-1 投影准入的会话准入：在既有内存门之外，
// 用 (MemTotal-MemAvail)+reservedMB+estMB ≤ MaxMemUsedPct×MemTotal 做投影判定。
func (m *Manager) ColabAdmissionMem(c Candidate, now time.Time, estMB, reservedMB int64) ColabAdmission {
	return m.colabAdmissionMem(c, now, true, estMB, reservedMB)
}

// ColabExecAdmissionMem 是一次性任务版本的投影准入（不查会话保留槽位）。
func (m *Manager) ColabExecAdmissionMem(c Candidate, now time.Time, estMB, reservedMB int64) ColabAdmission {
	return m.colabAdmissionMem(c, now, false, estMB, reservedMB)
}

func (m *Manager) colabAdmissionMem(c Candidate, now time.Time, sessionSlots bool, estMB, reservedMB int64) ColabAdmission {
	kind := c.LeaseKind()
	if kind == "" {
		return ColabAdmission{Admitted: true, RemainingS: -1, Code: WaitReasonOK}
	}
	pol := m.Policy.LeasedRuntime(kind)
	// label 只影响文案：colab 的准入串逐字保持原样，kaggle/modelscope 用
	// 各自的类别名，便于运维区分是哪一类租约被拒。
	label := kind
	if !pol.IsEnabled() {
		return ColabAdmission{Admitted: false, Reason: label + " disabled", RemainingS: -1, Code: WaitReasonRemoteDisabled}
	}
	lease := ColabLease{
		Backend:     c.Name,
		Kind:        kind,
		ID:          c.RuntimeID,
		Status:      c.LeaseStatus,
		Accelerator: c.Accelerator,
		ExpiresAt:   c.LeaseExpiresAt,
	}
	var ctl ColabControl
	var health ColabHealth
	if m.Colab != nil {
		if l, ok := m.Colab.LeaseForKind(kind, c.Name, c.RuntimeID); ok {
			lease = l
		}
		ctl = m.Colab.Control[c.Name]
		health = m.Colab.Health[c.Name]
		// 通用类别名（colab）上的候选可能实际落到具名租约（colab-a）：
		// 合并真实租约的隔离字段；冷却在最终确定落点后单独检查。
		mergeCheckoutQuarantine(&health, m.Colab.Health[lease.Backend], now)
	}
	adm := ColabAdmission{Lease: lease, Drain: ctl, Health: health, RemainingS: -1}
	var cooldownReason string
	reject := func(code, reason string) ColabAdmission {
		adm.Admitted = false
		// Keep cooldown's rejection precedence, but only publish a thaw time
		// if the other gates pass as well.
		if cooldownReason != "" {
			code, reason = WaitReasonCooldown, cooldownReason
		}
		adm.Code = code
		adm.Reason = reason
		return adm
	}
	fatal := func(code, reason string) ColabAdmission {
		adm = reject(code, reason)
		adm.Fatal = true
		return adm
	}

	status := strings.ToLower(strings.TrimSpace(lease.Status))
	// 租约已死（终态或过期）：先兜底到健康的池租约再判，找不到才报原原因。
	// 轮转 active 死掉后，文件里 backend="colab" 只剩终态记录，健康的池
	// 租约（colab-a/b/c）是另一后端名；不兜底就永远 admit=false。
	// 只有通用的类别名（colab/kaggle/modelscope）才兜底：具名后端自己的租约
	// 死掉，不该悄悄换到同类别的另一台（那会改变会话的落点）。
	deadReason := ""
	switch status {
	case "":
		if pol.RequiresLease() {
			return fatal(WaitReasonLeaseUnknown, label+" lease unknown")
		}
	case "active", "starting":
		if lease.ExpiresAt > 0 && lease.ExpiresAt <= now.Unix() {
			deadReason = label + " lease expired"
		}
	default:
		deadReason = label + " lease " + status
	}
	if deadReason != "" && lease.Backend == label && m.Colab != nil {
		if fb, ok := m.Colab.fallbackLeaseKind(kind, now, pol.RotationLeadS); ok {
			lease = fb
			adm.Lease = fb
			adm.ViaPool = true
			deadReason = ""
		}
	}
	if deadReason != "" {
		return fatal(WaitReasonLeaseExpired, deadReason)
	}

	// ROOTFIX-L2：relay 已判死且尚未重新注册的执行端，立刻停接新会话，
	// 不再等健康轮询把候选标成 unhealthy（实测那段延迟约 4 分钟，期间
	// 新派发会绑到尸体租约上 spawn-fail，codeg 约 50 秒后把会话打 cancelled）。
	// 查两个名字：c.Name（候选/采样到的后端名）与 lease.Backend（兜底后的
	// 真实租约名，通用 "colab" 可能落到 colab-a 上）。
	// 例外：通用行已经把租约交棒给具名槽位（colab-i）时，旧名字上的死亡
	// 标记属于已经停掉的上一任；只有接棒者自己的标记才算数。否则一条永远
	// 不会再重连的旧名字会把整个类别永久锁死。
	names := deadNames(c.Name, lease.Backend)
	if reboundLease(c.Name, lease, kind, now) {
		names = deadNames(lease.Backend)
	}
	for _, name := range names {
		if mark, dead := m.ExecutorDead(name, now); dead {
			return reject(WaitReasonBackendUnhealthy, DeadReason(mark))
		}
	}

	// degraded 是探活失败的中间态：停接新会话，但已有会话的接续不受影响
	//（fitForAffinity 只看 Fatal，degraded 用普通 reject 即可）。
	if lease.Degraded {
		return reject(WaitReasonLeaseDegraded, label+" lease degraded")
	}

	// pool 是轮转之外的扩容租约：和 active 一样接新会话，但不参与
	// active→warm 的切换。draining 的 pool 成员只停新会话，已有 affinity
	// 的接续不受影响（普通 reject，不 fatal），也不在这里改走 warm。
	isPool := isPoolRole(lease.Role)
	if isPool {
		adm.ViaPool = true
		// 已过期的 pool 成员留给下面的过期检查（fatal），这里只停还能续命的新会话。
		if lease.Draining && (lease.ExpiresAt <= 0 || lease.ExpiresAt > now.Unix()) {
			return reject(WaitReasonLeaseDraining, label+" draining: pool（pool 成员排空中）")
		}
	}

	// 热轮转排空：active 租约进 draining 后不再接新会话；但 warm 已就绪时，
	// 新连接经 colab_proxy（:19000）会落到 warm 上，所以改按 warm 租约
	// 继续准入（剩余时间、degraded 都按 warm 算），而不是直接拒绝。
	// warm 未就绪时拒绝新会话（非 fatal：已有 affinity 的接续不受影响，
	// fitForAffinity 只看 Fatal）。
	// pool 不参与 active→warm 的切换，draining 只按上面的 pool 分支处理。
	// 只有 colab 有热轮转；kaggle/modelscope 的排空直接停新会话。
	if lease.Draining && !isPool {
		if kind != LeaseKindColab {
			return reject(WaitReasonLeaseDraining, label+" draining: rotation")
		}
		if m.Colab == nil {
			return reject(WaitReasonLeaseDraining, "colab draining: rotation")
		}
		rot := m.Colab.RotationView(now, pol.RotationLeadS)
		if !rot.WarmReady(now) {
			return reject(WaitReasonLeaseDraining, "colab draining: rotation（warm 未就绪）")
		}
		lease = *rot.Warm
		adm.Lease = lease
		adm.ViaWarm = true
	}

	if lease.ExpiresAt > 0 {
		remain := lease.ExpiresAt - now.Unix()
		adm.RemainingS = remain
		if remain <= 0 {
			return fatal(WaitReasonLeaseExpired, label+" lease expired")
		}
		if remain < int64(pol.MinRemainingS) {
			return reject(WaitReasonLeaseExpiring, fmt.Sprintf("%s lease expiring: %s left < %s",
				label, shortDuration(remain), shortDuration(int64(pol.MinRemainingS))))
		}
		if remain < int64(pol.DrainBeforeS) {
			return reject(WaitReasonLeaseDraining, fmt.Sprintf("%s draining: %s left < %s",
				label, shortDuration(remain), shortDuration(int64(pol.DrainBeforeS))))
		}
	}

	if ctl.DrainUntil > now.Unix() {
		reason := strings.TrimSpace(ctl.Reason)
		if reason == "" {
			reason = "manual"
		}
		return reject(WaitReasonLeaseDraining, label+" drain: "+reason+"（"+
			shortDuration(ctl.DrainUntil-now.Unix())+" left）")
	}

	if CheckoutQuarantineActive(health, now) {
		reason := label + " checkout not ready"
		if health.CheckoutPath != "" {
			reason += ": " + health.CheckoutPath
		}
		if health.CheckoutReason != "" {
			reason += "（" + health.CheckoutReason + "）"
		}
		return reject(WaitReasonCheckoutNotReady, reason)
	}

	// A proxy row can serve a different, concrete lease. Also honor failures
	// recorded under that lease's name, not just those under the routing row.
	if m.Colab != nil && lease.Backend != c.Name {
		adm.Health.CooldownUntil = max(adm.Health.CooldownUntil, m.Colab.Health[lease.Backend].CooldownUntil)
	}
	if until := adm.Health.CooldownUntil; until > now.Unix() {
		cooldownReason = label + " cooldown: " + shortDuration(until-now.Unix()) + " left"
	}

	if sessionSlots && c.MaxSessions > 0 {
		reserved := pol.Reserved()
		free := int64(c.MaxSessions) - c.Sessions
		if free <= int64(reserved) {
			return reject(WaitReasonExecutionSlot, fmt.Sprintf("%s reserve: %d/%d sessions, %d reserved",
				label, c.Sessions, c.MaxSessions, reserved))
		}
	}

	if c.MemTotalMB > 0 && c.MemAvailMB > 0 {
		usedPct := float64(c.MemTotalMB-c.MemAvailMB) * 100 / float64(c.MemTotalMB)
		if usedPct > pol.MaxMemUsedPct {
			return reject(WaitReasonResourcePressureMem, fmt.Sprintf("%s memory %.0f%% > %.0f%%", label, usedPct, pol.MaxMemUsedPct))
		}
	}
	// MEM-1 投影准入门：已用 + 在途预留合计 + 本次 est 不超过 MaxMemUsedPct×总内存。
	// estMB/reservedMB 都为 0 时与旧行为逐字一致（不触发投影门）。
	if c.MemTotalMB > 0 && (estMB > 0 || reservedMB > 0) {
		used := c.MemTotalMB - c.MemAvailMB
		projected := used + reservedMB + estMB
		limit := int64(float64(c.MemTotalMB) * pol.MaxMemUsedPct / 100)
		adm.MemEstMB, adm.MemReservedMB = estMB, reservedMB
		adm.MemProjectedMB, adm.MemLimitMB = projected, limit
		if cooldownReason == "" {
			logMemAdmit(c.Name, label, projected <= limit, used, reservedMB, estMB, projected, limit, c.MemTotalMB, pol.MaxMemUsedPct)
		}
		if projected > limit {
			return reject(WaitReasonResourcePressureMem, fmt.Sprintf(
				"%s memory projected %dMB (used %d + reserved %d + est %d) > limit %dMB (%.0f%% of %dMB)",
				label, projected, used, reservedMB, estMB, limit, pol.MaxMemUsedPct, c.MemTotalMB))
		}
	}
	if c.CPU > 0 && c.Load1 > float64(c.CPU)*pol.MaxLoadPerCPU {
		return reject(WaitReasonResourcePressureCPU, fmt.Sprintf("%s load %.2f > %.2f", label, c.Load1,
			float64(c.CPU)*pol.MaxLoadPerCPU))
	}

	if cooldownReason != "" {
		adm.CooldownUntil = adm.Health.CooldownUntil
		return reject(WaitReasonCooldown, cooldownReason)
	}
	adm.Admitted = true
	adm.Code = WaitReasonOK
	switch {
	case adm.ViaPool && adm.RemainingS >= 0:
		adm.Reason = label + " ready via pool（" + shortDuration(adm.RemainingS) + " left）"
	case adm.ViaPool:
		adm.Reason = label + " ready via pool"
	case adm.ViaWarm && adm.RemainingS >= 0:
		adm.Reason = label + " ready via warm（" + shortDuration(adm.RemainingS) + " left）"
	case adm.ViaWarm:
		adm.Reason = label + " ready via warm"
	case adm.RemainingS >= 0:
		adm.Reason = label + " ready（" + shortDuration(adm.RemainingS) + " left）"
	default:
		adm.Reason = label + " ready"
	}
	return adm
}

// shortDuration 把秒变成 12m / 2h05m 这种便于排障的形式。
func shortDuration(sec int64) string {
	if sec < 0 {
		return "0s"
	}
	d := time.Duration(sec) * time.Second
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	if d < time.Hour {
		return d.Round(time.Minute).String()
	}
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	if m == 0 {
		return h.String()
	}
	return fmt.Sprintf("%dh%02dm", h, m)
}

// —— 写入口（shim / CLI）——

// NoteFailure 记录一次"连不上/无法启动"的失败。达到策略阈值后进入指数冷却。
func (s *ColabRuntimeState) NoteFailure(backend, reason string, now time.Time,
	threshold, baseCooldownS int) error {
	if s == nil || backend == "" || s.HealthPath == "" {
		return nil
	}
	if threshold <= 0 {
		threshold = 2
	}
	if baseCooldownS <= 0 {
		baseCooldownS = 300
	}
	return updateJSON(s.HealthPath, &colabHealthFile{Version: 1, Backends: map[string]ColabHealth{}},
		func(v any) error {
			f := v.(*colabHealthFile)
			if f.Backends == nil {
				f.Backends = map[string]ColabHealth{}
			}
			h := f.Backends[backend]
			h.ConsecutiveFailures++
			h.LastError = strings.TrimSpace(reason)
			if len(h.LastError) > 300 {
				h.LastError = h.LastError[:300]
			}
			h.UpdatedAt = now.Unix()
			if h.ConsecutiveFailures >= threshold {
				// 第 n 次失败冷却 base * 2^(n-threshold)，上限 1h。
				cooldown := int64(baseCooldownS) << uint(minInt(h.ConsecutiveFailures-threshold, 6))
				if cooldown > 3600 {
					cooldown = 3600
				}
				h.CooldownUntil = now.Unix() + cooldown
			}
			f.Backends[backend] = h
			return nil
		})
}

// NoteSuccess 清零连续失败。
func (s *ColabRuntimeState) NoteSuccess(backend string) error {
	if s == nil || backend == "" || s.HealthPath == "" {
		return nil
	}
	return updateJSON(s.HealthPath, &colabHealthFile{Version: 1, Backends: map[string]ColabHealth{}},
		func(v any) error {
			f := v.(*colabHealthFile)
			if f.Backends == nil {
				f.Backends = map[string]ColabHealth{}
			}
			if _, ok := f.Backends[backend]; !ok {
				return errNoWrite
			}
			h := f.Backends[backend]
			// 隔离不能因为一次成功就消失：它只由就绪探测清除。
			if h.CheckoutQuarantined {
				h.ConsecutiveFailures = 0
				h.CooldownUntil = 0
				h.LastError = ""
				f.Backends[backend] = h
				return nil
			}
			delete(f.Backends, backend)
			return nil
		})
}

// SetDrain 设置排空截止时间；until 为零/过去表示立即恢复。不动正在跑的会话。
func (s *ColabRuntimeState) SetDrain(backend string, until time.Time, reason string) error {
	if s == nil || backend == "" || s.ControlPath == "" {
		return nil
	}
	return updateJSON(s.ControlPath, &colabControlFile{Version: 1, Backends: map[string]ColabControl{}},
		func(v any) error {
			f := v.(*colabControlFile)
			if f.Backends == nil {
				f.Backends = map[string]ColabControl{}
			}
			f.Backends[backend] = ColabControl{
				DrainUntil: until.Unix(),
				Reason:     strings.TrimSpace(reason),
				Updated:    time.Now().Unix(),
			}
			return nil
		})
}

// ClearDrain 取消排空。
func (s *ColabRuntimeState) ClearDrain(backend string) error {
	if s == nil || backend == "" || s.ControlPath == "" {
		return nil
	}
	return updateJSON(s.ControlPath, &colabControlFile{Version: 1, Backends: map[string]ColabControl{}},
		func(v any) error {
			f := v.(*colabControlFile)
			if f.Backends == nil || f.Backends[backend].DrainUntil == 0 {
				return errNoWrite
			}
			delete(f.Backends, backend)
			return nil
		})
}

// ColabDrain 是 Manager 上的便捷方法。
func (m *Manager) ColabDrain(backend string, d time.Duration, reason string) error {
	if m == nil || m.Colab == nil {
		return fmt.Errorf("colab 状态未启用")
	}
	until := time.Now().Add(d)
	if d <= 0 {
		until = time.Now()
	}
	if err := m.Colab.SetDrain(backend, until, reason); err != nil {
		m.emitLifecycle("error", "error", backend, "drain set failed: "+err.Error())
		return err
	}
	m.Colab.reload()
	m.emitLifecycle("drain", "info", backend, "drain set: no new sessions (reason="+reason+")")
	return nil
}

// ColabResume 取消排空。
func (m *Manager) ColabResume(backend string) error {
	if m == nil || m.Colab == nil {
		return fmt.Errorf("colab 状态未启用")
	}
	if err := m.Colab.ClearDrain(backend); err != nil {
		m.emitLifecycle("error", "error", backend, "drain clear failed: "+err.Error())
		return err
	}
	m.Colab.reload()
	m.emitLifecycle("drain", "info", backend, "drain cleared: new sessions allowed")
	return nil
}

// NoteRemoteFailure / NoteRemoteSuccess 供 shim 在真实连接结果上调用。
func (m *Manager) NoteRemoteFailure(backend, reason string) {
	if m == nil || m.Colab == nil || backend == "" {
		return
	}
	kind := LeaseKindColab
	if l, ok := m.Colab.Leases[backend]; ok {
		kind = l.LeaseKind()
	}
	pol := m.Policy.LeasedRuntime(kind)
	_ = m.Colab.NoteFailure(backend, reason, time.Now(),
		pol.FailureThreshold, pol.FailureCooldownS)
	m.Colab.reload()
}

func (m *Manager) NoteRemoteSuccess(backend string) {
	if m == nil || m.Colab == nil || backend == "" {
		return
	}
	_ = m.Colab.NoteSuccess(backend)
	m.Colab.reload()
}

// ColabLeases 返回按后端名排序的租约快照（CLI 展示用）。
func (s *ColabRuntimeState) ColabLeases() []ColabLease {
	if s == nil {
		return nil
	}
	out := make([]ColabLease, 0, len(s.Leases))
	for _, l := range s.Leases {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Backend < out[j].Backend })
	return out
}

// leasesOfKind 返回某类别的租约快照（按后端名排序）。空 kind 按 colab 处理。
func (s *ColabRuntimeState) leasesOfKind(kind string) []ColabLease {
	if s == nil {
		return nil
	}
	kind = leaseKindDefault(kind)
	out := make([]ColabLease, 0, len(s.Leases))
	for _, l := range s.ColabLeases() {
		if l.LeaseKind() == kind {
			out = append(out, l)
		}
	}
	return out
}

// HealthyPoolLease 返回剩余时间最长的健康 colab 池租约。
func (s *ColabRuntimeState) HealthyPoolLease(now time.Time) (ColabLease, bool) {
	return s.HealthyPoolLeaseKind(LeaseKindColab, now)
}

// HealthyPoolLeaseKind 返回某类别里剩余时间最长的健康池租约：role=pool、
// status=active、未 degraded、未 draining、未过期。没有时返回 false。
func (s *ColabRuntimeState) HealthyPoolLeaseKind(kind string, now time.Time) (ColabLease, bool) {
	if s == nil {
		return ColabLease{}, false
	}
	kind = leaseKindDefault(kind)
	nowUnix := now.Unix()
	var best *ColabLease
	for _, l := range s.leasesOfKind(kind) {
		if !strings.EqualFold(strings.TrimSpace(l.Role), "pool") {
			continue
		}
		if !leaseLive(l, nowUnix) || l.Degraded || l.Draining {
			continue
		}
		if best == nil || l.ExpiresAt > best.ExpiresAt {
			c := l
			best = &c
		}
	}
	if best == nil {
		return ColabLease{}, false
	}
	return *best, true
}

// fallbackLease 在当前 colab 租约已死时找一个健康的接替租约。
func (s *ColabRuntimeState) fallbackLease(now time.Time, leadS int) (ColabLease, bool) {
	return s.fallbackLeaseKind(LeaseKindColab, now, leadS)
}

// fallbackLeaseKind 在同类别里找接替租约：先取该类别的 RotationView active
// （已按 live 过滤，可能是健康的池租约），再找剩余时间最长的健康池租约。
func (s *ColabRuntimeState) fallbackLeaseKind(kind string, now time.Time, leadS int) (ColabLease, bool) {
	if s == nil {
		return ColabLease{}, false
	}
	kind = leaseKindDefault(kind)
	if rot := s.rotationViewKind(kind, now, leadS); rot.Active != nil && leaseLive(*rot.Active, now.Unix()) {
		return *rot.Active, true
	}
	return s.HealthyPoolLeaseKind(kind, now)
}

// —— 热轮转多租约视图 ——
//
// 状态源只有一个：admin 发布的 colab-lease.json（LEASE-ROTATION.md §7.1），
// _publish 按租约逐行发布 backend/role/draining。rotation.json 是控制器
// 内部状态、admin /api/overview 的快照只给面板看，调度不另起状态源；
// 代理目标/代际（colab-proxy.json）由 colab_proxy 自己认，bridge 不需要
// 读它——新连接走代理，准入只关心“有没有就绪的 warm 可接”。
//
// 注意：LEASE-ROTATION.md §2.1 写“active 租约发布 backend=colab”，但
// _publish 的代码实际按租约自己的 name 发布（colab-a/colab-b/…）；
// 现网文件全是 backend="colab" 只是因为控制器还没跑过、租约没有 name。
// 以代码为准：这里按 role 找 active/warm，不按 backend 名找；
// role 为空的旧文件才退回 backend="colab"。
type ColabRotation struct {
	Active *ColabLease
	Warm   *ColabLease
	// WarmExpected 表示 active 剩余时间已进入轮转 lead 窗口、但文件里
	// 还没有 warm：warm 可能正在拉起，也可能拉起失败（查 rotation.json）。
	WarmExpected bool
}

// RotationView 从 colab 租约文件里挑出 active / warm。leadS 是轮转 lead
// 窗口（秒），<=0 时用 3600（与 colab-lab rotation.json 的 lead_s 一致）。
// 只有 Colab 有热轮转；kaggle/modelscope 不参与。
func (s *ColabRuntimeState) RotationView(now time.Time, leadS int) ColabRotation {
	return s.rotationViewKind(LeaseKindColab, now, leadS)
}

// rotationViewKind 是 RotationView 的按类别实现：只看该类别的租约。
func (s *ColabRuntimeState) rotationViewKind(kind string, now time.Time, leadS int) ColabRotation {
	var rot ColabRotation
	if s == nil {
		return rot
	}
	if leadS <= 0 {
		leadS = 3600
	}
	leases := s.leasesOfKind(kind)
	var activeCands, warmCands []ColabLease
	for _, l := range leases {
		// 只认轮转角色 active/warm；pool 是扩容角色，绝不能被当成 active/warm。
		// lost/stopped/过期/排空记录即使 Updated 更新也不参与选取。
		if !rotationUsable(l, now) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(l.Role)) {
		case "warm":
			// 只认仍在服务的 warm：终态 warm 不能接班。
			if leaseLive(l, now.Unix()) {
				warmCands = append(warmCands, l)
			}
		case "active":
			// 只认仍在服务的 active：终态租约的 role 常年残留 active，
			// 不过滤就会把已停用的租约当成当前 active。
			if leaseLive(l, now.Unix()) {
				activeCands = append(activeCands, l)
			}
		}
	}
	// role 为空的旧文件：backend="colab" 且 active 的那条就是 active。
	if len(activeCands) == 0 {
		for _, l := range leases {
			if l.Role == "" && l.Backend == "colab" && rotationUsable(l, now) {
				activeCands = append(activeCands, l)
			}
		}
	}
	// 兜底：只有一个 active 租约时（例如单租约、backend 已是 colab-a），
	// 它就是 active。这里只认 role 为空的旧记录：pool 等其它角色不参与
	// 轮转，绝不能被当成 active（warm 同理，warm 只能按 role 认）。
	if len(activeCands) == 0 {
		for _, l := range leases {
			if l.Role == "" && rotationUsable(l, now) {
				activeCands = append(activeCands, l)
			}
		}
	}
	pickNewest := func(cands []ColabLease) *ColabLease {
		if len(cands) == 0 {
			return nil
		}
		best := cands[0]
		for _, l := range cands[1:] {
			if leaseVersion(l) > leaseVersion(best) {
				best = l
			}
		}
		return &best
	}
	rot.Active = pickNewest(activeCands)
	rot.Warm = pickNewest(warmCands)
	if rot.Active != nil && rot.Warm == nil && rot.Active.ExpiresAt > 0 {
		if rot.Active.ExpiresAt-now.Unix() < int64(leadS) {
			rot.WarmExpected = true
		}
	}
	return rot
}

// WarmReady 报告 warm 是否已能接新会话：role=warm、status=active、
// 未排空、未 degraded、未过期。starting（bootstrap 中）不算就绪。
func (r ColabRotation) WarmReady(now time.Time) bool {
	w := r.Warm
	if w == nil || w.Draining || w.Degraded {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(w.Status), "active") {
		return false
	}
	if w.ExpiresAt > 0 && w.ExpiresAt <= now.Unix() {
		return false
	}
	return true
}

// —— pool 角色 ——
//
// pool 是轮转之外的扩容租约：由 colab-lab 的 LeaseManager 发布在
// colab-lease.json 的 role=pool。它不参与 active/warm 轮转（RotationView
// 不认 pool），但和 active 一样接新会话；draining 的 pool 成员只停新会话，
// 已有 affinity 的接续不受影响。

// isPoolRole 判断租约角色是否是 pool（大小写/空白不敏感）。
func isPoolRole(role string) bool {
	return strings.EqualFold(strings.TrimSpace(role), "pool")
}

// PoolLeases 从租约文件里挑出 role=pool 且 status=active 的 colab 租约，
// 按后端名排序。starting/stopped/lost 的 pool 成员不算数：它们既不能
// 接新会话，也不该出现在面板的“可扩容”列表里。
func (s *ColabRuntimeState) PoolLeases() []ColabLease {
	return s.PoolLeasesKind(LeaseKindColab)
}

// PoolLeasesKind 是 PoolLeases 的按类别实现。
func (s *ColabRuntimeState) PoolLeasesKind(kind string) []ColabLease {
	if s == nil {
		return nil
	}
	out := make([]ColabLease, 0)
	for _, l := range s.leasesOfKind(kind) {
		if !isPoolRole(l.Role) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(l.Status), "active") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// ColabPool 是 pool 角色租约的视图。pool 成员不是轮转角色：RotationView
// 永远不会把 role=pool 的租约当成 active/warm。
type ColabPool struct {
	Members []ColabLease
}

// PoolView 返回当前 pool 成员快照（role=pool 且 status=active）。
func (s *ColabRuntimeState) PoolView() ColabPool {
	return ColabPool{Members: s.PoolLeases()}
}

// Ready 报告是否至少有一个 pool 成员现在能接新会话：未排空、未 degraded、
// 未过期。口径与 WarmReady 一致，供面板/排障用；真正的准入仍走
// colabAdmission（还要看 load/mem/sessions 与排空/冷却文件）。
func (p ColabPool) Ready(now time.Time) bool {
	for _, l := range p.Members {
		if l.Draining || l.Degraded {
			continue
		}
		if l.ExpiresAt > 0 && l.ExpiresAt <= now.Unix() {
			continue
		}
		return true
	}
	return false
}

// —— 文件读写 ——

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// updateJSON 在 flock 下 read-modify-write 一个 0600 JSON 文件。
func updateJSON(path string, fresh any, fn func(any) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := path + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := flockTimeout(lock, true, 2*time.Second); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	if err := readJSON(path, fresh); err != nil && !os.IsNotExist(err) {
		// 损坏文件按空重建，和 leases.json 的处理一致。
	}
	if err := fn(fresh); err != nil {
		if err == errNoWrite {
			return nil
		}
		return err
	}
	raw, err := json.MarshalIndent(fresh, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".colab-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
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
	return os.Rename(name, path)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// memAdmitLogger 是判定日志的 logger 来源；测试可替换以捕获输出。
var memAdmitLogger = logx.Default

// logMemAdmit 输出 MEM-1 投影准入的结构化判定日志（放行/拒绝原因、投影值、
// 预留合计、画像 est、上限），供验收与影子对照直接 grep。
func logMemAdmit(backend, label string, admitted bool, used, reservedMB, estMB, projected, limit, totalMB int64, maxPct float64) {
	memAdmitLogger().Info("mem_admit",
		"backend", backend, "kind", label, "admitted", admitted,
		"used_mb", used, "reserved_mb", reservedMB, "est_mb", estMB,
		"projected_mb", projected, "limit_mb", limit,
		"mem_total_mb", totalMB, "max_mem_used_pct", maxPct)
}
