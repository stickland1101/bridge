package dash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 哨兵标记来源状态：missing 文件不存在 / legacy 旧 lease_id 单值格式 /
// current SNT-3 leases 字典格式 / invalid 文件损坏。缺失或损坏时静默降级，
// 页面不显示徽标，API 只暴露来源状态，不报错。
const (
	SentinelMissing = "missing"
	SentinelLegacy  = "legacy"
	SentinelCurrent = "current"
	SentinelInvalid = "invalid"
)

// SentinelLease 是标记中单个租约的记录（SNT-3 leases 字典的一行）。
type SentinelLease struct {
	Provider string `json:"provider,omitempty"`
	Slot     int    `json:"slot,omitempty"`
	Mode     string `json:"mode,omitempty"` // busy / idle / record
	Since    int64  `json:"since,omitempty"`
}

// SentinelMarker 是哨兵标记文件的双格式统一视图。
type SentinelMarker struct {
	Source string                   `json:"source"`
	Leases map[string]SentinelLease `json:"leases,omitempty"`
}

// loadSentinelMarker 双格式解析哨兵标记：当前格式 {"leases": {...}} 字典，
// 旧格式 {"lease_id": "..."} 单租约（provider/slot/mode/since 可选）。
func loadSentinelMarker(path string) SentinelMarker {
	if path == "" {
		return SentinelMarker{Source: SentinelMissing}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return SentinelMarker{Source: SentinelMissing}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return SentinelMarker{Source: SentinelInvalid}
	}
	if lz, ok := doc["leases"]; ok {
		var rows map[string]SentinelLease
		if err := json.Unmarshal(lz, &rows); err != nil || rows == nil {
			return SentinelMarker{Source: SentinelInvalid}
		}
		return SentinelMarker{Source: SentinelCurrent, Leases: rows}
	}
	var legacy struct {
		LeaseID  string `json:"lease_id"`
		Provider string `json:"provider"`
		Slot     int    `json:"slot"`
		Mode     string `json:"mode"`
		Since    int64  `json:"since"`
		Started  int64  `json:"started"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return SentinelMarker{Source: SentinelInvalid}
	}
	if legacy.LeaseID == "" {
		return SentinelMarker{Source: SentinelInvalid}
	}
	since := legacy.Since
	if since == 0 {
		since = legacy.Started
	}
	mode := legacy.Mode
	if mode == "" {
		mode = "busy"
	}
	return SentinelMarker{Source: SentinelLegacy, Leases: map[string]SentinelLease{
		legacy.LeaseID: {Provider: legacy.Provider, Slot: legacy.Slot, Mode: mode, Since: since},
	}}
}

// sentinelMarkerPath 默认 ~/.local/state/colab-lab/kaggle-sentinel.json，
// 可被 COLAB_LAB_SENTINEL_STATE 覆盖（与 colab-lab harness/sentinel.py 对齐）。
func sentinelMarkerPath() string {
	if v := os.Getenv("COLAB_LAB_SENTINEL_STATE"); v != "" {
		return v
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".local", "state", "colab-lab", "kaggle-sentinel.json")
}

// kaggleBudgetPath 默认 ~/.local/state/colab-lab/kaggle-lease-budget.json，
// 可被 BRIDGE_KAGGLE_BUDGET 覆盖；只读加载，不存在时返回空预算。
func kaggleBudgetPath() string {
	if v := os.Getenv("BRIDGE_KAGGLE_BUDGET"); v != "" {
		return v
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".local", "state", "colab-lab", "kaggle-lease-budget.json")
}

// humanDuration 把秒数格式化为人话时长，用于 queue_latency 等展示。
func humanDuration(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return fmt.Sprintf("%d秒", seconds)
	}
	m := seconds / 60
	if m < 60 {
		s := seconds % 60
		if s == 0 {
			return fmt.Sprintf("%d分钟", m)
		}
		return fmt.Sprintf("%d分%d秒", m, s)
	}
	h := m / 60
	m %= 60
	if h < 24 {
		if m == 0 {
			return fmt.Sprintf("%d小时", h)
		}
		return fmt.Sprintf("%d小时%d分", h, m)
	}
	d := h / 24
	h %= 24
	if h == 0 {
		return fmt.Sprintf("%d天", d)
	}
	return fmt.Sprintf("%d天%d小时", d, h)
}

// Kaggle 预算文件（colab-lab kaggle-lease-budget.json）只记录当日已用 starts：
// {"version":1,"day":"YYYY-MM-DD","accounts":{"<slug>":used}}。
// 文件本身不含配额；bridge 只读展示 used，不臆造固定 cap/remaining。
const defaultKaggleBudgetCap = 0

// KaggleBudgetAccount 是单个账号（slug）的当日预算使用情况。
type KaggleBudgetAccount struct {
	Slug      string `json:"slug"`
	Used      int    `json:"used"`
	Cap       int    `json:"cap"`
	Remaining int    `json:"remaining"`
}

// KaggleBudget 是预算文件的只读视图；文件缺失/损坏时 Day 为空、无账号，不报错。
type KaggleBudget struct {
	Day      string                `json:"day,omitempty"`
	Accounts []KaggleBudgetAccount `json:"accounts,omitempty"`
	State    string                `json:"state"` // observed / missing / invalid
}

// loadKaggleBudget 只读加载 Kaggle 预算文件，cap 取默认每日上限。
func loadKaggleBudget(path string) KaggleBudget {
	if path == "" {
		return KaggleBudget{State: SentinelMissing}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return KaggleBudget{State: SentinelMissing}
	}
	var doc struct {
		Day      string         `json:"day"`
		Accounts map[string]int `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Accounts == nil {
		return KaggleBudget{State: SentinelInvalid}
	}
	out := KaggleBudget{Day: doc.Day, State: "observed", Accounts: []KaggleBudgetAccount{}}
	for slug, used := range doc.Accounts {
		if used < 0 {
			used = 0
		}
		acct := KaggleBudgetAccount{Slug: slug, Used: used}
		if defaultKaggleBudgetCap > 0 {
			acct.Cap = defaultKaggleBudgetCap
			acct.Remaining = defaultKaggleBudgetCap - used
			if acct.Remaining < 0 {
				acct.Remaining = 0
			}
		}
		out.Accounts = append(out.Accounts, acct)
	}
	sort.Slice(out.Accounts, func(i, j int) bool { return out.Accounts[i].Slug < out.Accounts[j].Slug })
	return out
}

// sentinelFor 返回标记中某租约的哨兵记录；不在标记中返回 nil。
func (m SentinelMarker) sentinelFor(leaseID string) *SentinelLease {
	if m.Leases == nil || leaseID == "" {
		return nil
	}
	if l, ok := m.Leases[leaseID]; ok {
		return &l
	}
	return nil
}

// sentinelModeText 把标记模式转成人话：busy 占用中 / idle 空闲 / record 记录。
func sentinelModeText(mode string) string {
	switch mode {
	case "busy":
		return "busy 占用中"
	case "idle":
		return "idle 空闲"
	case "record":
		return "record 仅记录"
	default:
		return mode
	}
}

// leaseExtra 是租约发布文件中哨兵/细节相关的扩展字段（kaggle/modelscope
// 发布的 public row 比 sched.ColabLease 多出这些只读字段）。
type leaseExtra struct {
	Site          string `json:"site,omitempty"`
	ProbeFailures int    `json:"probe_failures,omitempty"`
	LastProbeAt   int64  `json:"last_probe_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	QueueLatencyS int64  `json:"queue_latency_s,omitempty"`
	// 注意：generation 不在这里。租约代次由内嵌的 sched.ColabLease.Generation
	// （json:"generation,omitempty"）唯一携带；leaseExtra 再声明一次会让 go vet
	// structtag 报重复标签，且按 encoding/json 同深度同名冲突规则把 generation
	// 在 marshal/unmarshal 时双双丢弃（dash 读租约文件时代次静默丢失）。
}

// RegisterTriple 是 REGISTER 三件套，全部由租约文件字段推导（dash 不新增探测）：
// Active 租约是否 active；Healthy 本地预留口健康（probe_failures==0 且无 last_error
// 且未 degraded，口径见报告）；ClaimConsumed 是否已走过 REGISTER（status 已进入
// active/running，即 claim 已消费）。
type RegisterTriple struct {
	Active        bool `json:"active"`
	Healthy       bool `json:"healthy"`
	ClaimConsumed bool `json:"claim_consumed"`
}

// registerTripleFrom 由租约行字段推导 REGISTER 三件套。
func registerTripleFrom(status string, degraded bool, extra leaseExtra) RegisterTriple {
	s := strings.ToLower(strings.TrimSpace(status))
	live := s == "active" || s == "running"
	healthy := live && !degraded && extra.ProbeFailures == 0 && strings.TrimSpace(extra.LastError) == ""
	return RegisterTriple{Active: live, Healthy: healthy, ClaimConsumed: live}
}
