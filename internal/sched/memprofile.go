// MEM-1 内存画像表（2026-12-04）：agent 类 × lane 类的峰值 RSS p90 播种值。
//
// 画像用于投影准入门的 est_mb（见 colab.go 内存投影门）：准入不再只用单一
// 静态 EstMB，而是按「agent 类 × lane 类」取画像 p90；未声明 lane 时走
// agent 类默认画像（即现有 Remote.EstMB 静态值）。
//
// 播种依据：初始值全部来自现有静态 EstMB（policy.go DefaultPolicy 的
// Remote.EstMB：pi 200 / claude 300 / qoder 410 / codex 120 / default 300）；build/test
// 类 lane 在静态值上乘保守系数 1.5，其余 lane 系数 1.0。系数与播种值均为
// MEM-1 估值，待 MEM-2 用真机 RSS p90 校准。
//
// 可配覆盖：sched.json 可选段 mem_profile.lanes[lane][agent_class]=MB，
// 缺省条目回落到代码常量播种值（见 Policy.ProfileMB）。
package sched

import "strings"

// lane 类名（派发侧 BRIDGE_LANE 声明通道的取值）。
const (
	LaneAudit     = "audit"
	LaneBuildGo   = "build-go"
	LaneTestGo    = "test-go"
	LaneBuildNode = "build-node"
	LanePytest    = "pytest"
	LaneCrawl     = "crawl"
	LaneMerge     = "merge"
)

// LaneBuildTestFactor 是 build/test 类 lane 在静态 EstMB 上的保守系数，
// MEM-1 保守取 1.5，待 MEM-2 RSS 校准后替换。
const LaneBuildTestFactor = 1.5

// normalizeLane 归一化 lane 名；未知/空返回 ""（调用方按未声明处理）。
func normalizeLane(lane string) string {
	switch strings.ToLower(strings.TrimSpace(lane)) {
	case LaneAudit:
		return LaneAudit
	case LaneBuildGo:
		return LaneBuildGo
	case LaneTestGo:
		return LaneTestGo
	case LaneBuildNode:
		return LaneBuildNode
	case LanePytest:
		return LanePytest
	case LaneCrawl:
		return LaneCrawl
	case LaneMerge:
		return LaneMerge
	}
	return ""
}

// seedLaneFactor 返回 lane 类的播种系数：build/test 类加保守系数，其余 1.0。
func seedLaneFactor(lane string) float64 {
	switch lane {
	case LaneBuildGo, LaneTestGo, LaneBuildNode, LanePytest:
		return LaneBuildTestFactor
	default:
		return 1.0
	}
}

// MemProfilePolicy 是 sched.json 的可选 mem_profile 段（MEM-1）。
// 指针 + omitempty：未配置时不改变既有 sched.json 生成输出。
type MemProfilePolicy struct {
	// Lanes 覆盖 lane → agent 类 → 峰值 RSS p90（MB）；缺失条目回落播种值。
	Lanes map[string]map[string]int64 `json:"lanes,omitempty"`
	// CPU 覆盖 lane → agent 类 → 加权 CPU 核需求；缺失条目回落播种值。
	CPU map[string]map[string]float64 `json:"cpu,omitempty"`
}

var seedAgentCPUCores = map[string]float64{
	"pi": 0.5, "claude": 1.0, "qoder": 1.0, "codex": 0.5, "default": 0.5,
}

func seedCPUCores(cls, lane string) float64 {
	v, ok := seedAgentCPUCores[cls]
	if !ok {
		v = seedAgentCPUCores["default"]
	}
	return v * seedLaneFactor(lane)
}

// CPUCores 返回 (agent 类, lane 类) 的加权 CPU 核需求；配置覆盖优先，
// 缺失条目回落播种值，build/test lane 乘保守系数。
func (p Policy) CPUCores(agent, lane string) float64 {
	cls := Class(agent)
	l := normalizeLane(lane)
	if p.MemProfile != nil && l != "" {
		if perAgent, ok := p.MemProfile.CPU[l]; ok && perAgent != nil {
			if v, ok := perAgent[cls]; ok && v > 0 {
				return v
			}
			if v, ok := perAgent["default"]; ok && v > 0 {
				return v
			}
		}
	}
	return seedCPUCores(cls, l)
}

// laneProfile 取画像 (agent 类, lane 类) 的 p90：
//  1. mem_profile.lanes 命中该 lane 且含该 agent 类（或该 lane 的 default）→ 配置值；
//  2. 否则播种值 = 静态 EstMB(base) × lane 系数，且不低于 base（防低估）。
func laneProfile(p Policy, cls, lane string) int64 {
	base := mapCost(p.Remote.EstMB, cls)
	if p.MemProfile != nil {
		if perAgent, ok := p.MemProfile.Lanes[lane]; ok && perAgent != nil {
			if v, ok := perAgent[cls]; ok && v > 0 {
				return v
			}
			if v, ok := perAgent["default"]; ok && v > 0 {
				return v
			}
		}
	}
	seed := int64(float64(base) * seedLaneFactor(lane))
	if seed < base {
		return base
	}
	return seed
}

// ProfileMB 返回画像 p90（MB）：lane 未声明时返回 agent 类默认画像（静态 EstMB）。
func (p Policy) ProfileMB(agent, lane string) int64 {
	cls := Class(agent)
	if l := normalizeLane(lane); l != "" {
		return laneProfile(p, cls, l)
	}
	return mapCost(p.Remote.EstMB, cls)
}

// ProfileEstMB 是准入实际采用的 est_mb：画像 p90 与派发侧声明值取大，
// 防止声明低估（声明只选 lane 类，不压低画像）。
func (p Policy) ProfileEstMB(agent, lane string, declared int64) int64 {
	est := p.ProfileMB(agent, lane)
	if declared > est {
		return declared
	}
	return est
}
