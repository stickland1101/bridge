package sched

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
)

// unicom 常驻执行端单 lane canary 接线。
//
// 这是一个默认关闭的窄门：只在 unicom 进入派发候选时生效，其它后端完全
// 不受影响。打开后也只允许一个 lane（UnicomCanaryPolicy.LaneID）使用
// unicom；shadow 模式只记录“本来会拒绝”，不改变选路，并且 shadow 窗口
// 有硬上限 24h，到点自动转 enforce，不能无限影子。
//
// 开关优先级：BRIDGE_UNICOM_CANARY=1/0 显式覆盖配置（逃生/灰度），
// 与 BRIDGE_ROUTING_DYNAMIC 的既有语义一致；未设置时看配置 enabled。

const (
	// UnicomCanaryBackend 是 canary 门唯一作用的后端（canonical 拼写）。
	UnicomCanaryBackend = "unicom"
	// UnicomCanaryMaxShadow 是 shadow 模式的硬上限：超过就必须 enforce。
	UnicomCanaryMaxShadow = 24 * time.Hour
	// UnicomCanaryEnv 是显式覆盖开关（0/off 立即逃生，1/on 灰度打开）。
	UnicomCanaryEnv = "BRIDGE_UNICOM_CANARY"
)

// UnicomCanaryPolicy 是 routing.unicom_canary 配置。
//
// 默认关闭（Enabled=nil/false）。LaneID 必须是唯一的 lane 身份；为空时
// enforce 一律拒绝 unicom（fail closed），不会退化成“谁都能用”。
type UnicomCanaryPolicy struct {
	Enabled     *bool  `json:"enabled,omitempty"`
	Mode        string `json:"mode,omitempty"`          // shadow | enforce（默认 enforce）
	CutoverAtMS int64  `json:"cutover_at_ms,omitempty"` // shadow 出口；<=0 或超过 24h 都钳到 24h
	LaneID      string `json:"lane_id,omitempty"`       // 唯一允许的 lane；不支持通配
	Backend     string `json:"backend,omitempty"`       // 默认 unicom
}

func (p *UnicomCanaryPolicy) configured() bool {
	return p != nil && p.Enabled != nil && *p.Enabled
}

// EnabledNow 返回本次是否启用 canary 门。环境变量可显式覆盖配置。
func (p *UnicomCanaryPolicy) EnabledNow() bool {
	if v, ok := os.LookupEnv(UnicomCanaryEnv); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "0", "false", "off", "no":
			return false
		case "1", "true", "on", "yes":
			return true
		}
	}
	return p.configured()
}

// ShadowMode 报告是否仍在影子阶段（默认 enforce，只有显式 shadow 才是）。
func (p *UnicomCanaryPolicy) ShadowMode() bool {
	return p != nil && strings.EqualFold(strings.TrimSpace(p.Mode), "shadow")
}

// EffectiveCutoverMS 返回 shadow 的 enforce 截止时间。非 shadow 返回 0；
// shadow 缺省或超过 24h 时一律钳到 now+24h，保证影子有出口。
func (p *UnicomCanaryPolicy) EffectiveCutoverMS(now time.Time) int64 {
	if !p.ShadowMode() {
		return 0
	}
	ceiling := now.Add(UnicomCanaryMaxShadow).UnixMilli()
	if p.CutoverAtMS <= 0 || p.CutoverAtMS > ceiling {
		return ceiling
	}
	return p.CutoverAtMS
}

func (p *UnicomCanaryPolicy) backendName() string {
	if p != nil {
		if b := strings.TrimSpace(p.Backend); b != "" {
			return b
		}
	}
	return UnicomCanaryBackend
}

func (p *UnicomCanaryPolicy) canaryLane() string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.LaneID)
}

// LaneIDFromEnv 读取本进程所属 lane 身份。顺序与 lane inbox 的既有约定
// 一致；都没有时返回空（UNKNOWN），绝不猜一个身份。
func LaneIDFromEnv(lookup func(string) (string, bool)) string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	for _, k := range []string{"BRIDGE_LANE_ID", "BRIDGE_LANE", "CODEG_LANE_ID"} {
		if v, ok := lookup(k); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return ""
}

// UnicomCanaryGate 是一次选路内的只读快照。
type UnicomCanaryGate struct {
	enabled     bool
	shadow      bool
	cutoverAtMS int64
	backend     string
	laneID      string
	canaryLane  string
	now         time.Time
	checked     int
	wouldDeny   int
}

// NewUnicomCanaryGate 构造本次选路的门；未启用时返回 nil（调用方无需分支）。
func (p *UnicomCanaryPolicy) NewUnicomCanaryGate(laneID string, now time.Time) *UnicomCanaryGate {
	if !p.EnabledNow() {
		return nil
	}
	g := &UnicomCanaryGate{
		enabled:    true,
		backend:    p.backendName(),
		laneID:     strings.TrimSpace(laneID),
		canaryLane: p.canaryLane(),
		now:        now.UTC(),
	}
	if p.ShadowMode() {
		g.shadow = true
		g.cutoverAtMS = p.EffectiveCutoverMS(g.now)
	}
	return g
}

// ShadowActive 报告本次决策是否仍在有界 shadow 窗口内；到点即 enforce。
func (g *UnicomCanaryGate) ShadowActive() bool {
	return g != nil && g.shadow && g.now.UnixMilli() < g.cutoverAtMS
}

// Allow 判断后端能否进入本次派发候选。非目标后端永远放行；目标后端
// 只在 lane 身份精确等于配置的唯一 lane 时放行。shadow 窗口内拒绝只记账
// 并放行，到点后同一判断变成真拒绝。
func (g *UnicomCanaryGate) Allow(backend string) (bool, string) {
	if g == nil || !g.enabled {
		return true, ""
	}
	if !backendname.Equal(backend, g.backend) {
		return true, ""
	}
	g.checked++
	reason := ""
	switch {
	case g.canaryLane == "":
		reason = "canary-lane-unset"
	case g.laneID == "":
		reason = "lane-unknown"
	case g.laneID != g.canaryLane:
		reason = "not-canary-lane"
	}
	if reason == "" {
		return true, ""
	}
	if g.ShadowActive() {
		g.wouldDeny++
		return true, "shadow:" + reason
	}
	return false, reason
}

// FilterCandidates 把门应用到一批候选：返回保留的候选和被拒原因。
// 未启用时原样返回。shadow 窗口内拒绝只记录在原因表里，候选仍保留，
// 调用方可以把原因写进日志/决策说明。
func (g *UnicomCanaryGate) FilterCandidates(cs []Candidate) ([]Candidate, map[string]string) {
	if g == nil || !g.enabled {
		return cs, nil
	}
	kept := make([]Candidate, 0, len(cs))
	rejected := map[string]string{}
	for _, c := range cs {
		ok, why := g.Allow(c.Name)
		if ok && why == "" {
			kept = append(kept, c)
			continue
		}
		if why != "" {
			rejected[c.Name] = why
		}
		if ok {
			kept = append(kept, c)
		}
	}
	if len(rejected) == 0 {
		rejected = nil
	}
	return kept, rejected
}

// Checked 返回本门实际评估过的目标后端次数（0 表示 unicom 没进候选）。
func (g *UnicomCanaryGate) Checked() int {
	if g == nil {
		return 0
	}
	return g.checked
}

// Summary 返回一行可检索的影子/执行摘要；未启用时为空。
func (g *UnicomCanaryGate) Summary() string {
	if g == nil || !g.enabled {
		return ""
	}
	mode := "enforce"
	if g.shadow {
		mode = "shadow"
	}
	return "UNICOM-CANARY mode=" + mode +
		" lane=" + dashIfEmpty(g.laneID) +
		" canary_lane=" + dashIfEmpty(g.canaryLane) +
		" checked=" + strconv.Itoa(g.checked) +
		" would_deny=" + strconv.Itoa(g.wouldDeny) +
		" cutover_at_ms=" + strconv.FormatInt(g.cutoverAtMS, 10) +
		" enforced=" + boolText(!g.ShadowActive())
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
