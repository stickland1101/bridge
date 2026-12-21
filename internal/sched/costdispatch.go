// P3-H2 广义成本派发（shadow-only，2026-12-03）。
//
// 现行池打分是 free_sessions/(1+load_per_cpu)：只按「空闲槽位 / 负载」排序，
// 完全看不见租约的存活危害（空闲 Colab 很快被平台回收、忙碌长活反而稳）、
// 迁移/冷启动代价、以及档位/供给权重。目标指标不是「租约存活」本身，而是
// 「会话有效运行」（有效分钟吞吐、完成率、有效启动延迟、中断损失），所以
// 打分要换成以「期望有效分钟」为口径的广义成本。
//
// 广义成本（越低越优，式中的“分”是用于排序的数值，不是货币）：
//
//	期望有效分钟 ≈ 剩余期望存活（危害率倒数封顶）× 可用会话槽位
//	成本 = τ + 排队 + 危害惩罚 + 冷启动惩罚 - 打包奖励 - 存活增益
//	score = max(0, 存活增益 - (τ + 排队 + 危害惩罚 + 冷启动惩罚 - 打包奖励))
//	        × tier_weight × provider_weight
//
// 其中：
//   - 存活增益 = 期望有效分钟（上面那条）；
//   - τ 是租约启动/往返的基准成本（按 provider 取常数）；
//   - 排队 = 负载项 load_per_cpu（沿用现行打分的分母语义）；
//   - 危害惩罚 = 未检查点中断损失中位（1.2 分钟），按一次期望中断计价；
//   - 冷启动惩罚 = 会话冷（Sessions==0）时的启动代价；
//   - 打包奖励 = 已承载会话越多、越省一次冷启动的折扣；
//   - RUL 护栏（H1 复验 V5 硬约束#1）：busy 且已活过 45 分钟的租约受护栏
//     保护，不因空闲危害被降权；空闲租约按空闲危害降权。
//
// 影子纪律：本文件只在 floor.include_leased_pools=true 时被 poolDecide
// 调用（见 poolScoreFor）；默认关时不进入这段逻辑，poolScore 的输出与现行
// 逐字一致。本包不改变准入门控、拒绝字符串、启用门开关语义。
//
// 参数出处：镜像 colab-lab H1 租约存活复验（lease_params）常数，bridge 侧
// 以命名常数 + 注释实现，不跨仓 import（两仓独立演进，常数漂移由报告对账，
// 不在运行时耦合）。
package sched

import (
	"strings"
	"time"
)

// —— H1 lease_params 常数（出处：colab-lab H1 租约存活复验参数表）——
//
// H1 用 KM 存活曲线估计 Colab 租约的失效危害率 λ(t)（每分钟失效率）：
//   - 空闲租约存活中位约 6.1 分钟 → λ_idle ≈ 1/6.1 /min；
//   - 忙碌租约存活中位约 226.7 分钟 → λ_busy ≈ 1/226.7 /min；
//   - 活过 15 分钟后的“长寿”段，危害率约 0.0015 /min（平台开始把租约
//     当作长期会话对待，回收显著变缓）。
//
// 这些是复验得到的中位数/点估计，不是逐台实测；用作打分先验，影子对照日志
// 会同时打新旧两套分数，便于用真实派发结果回标。
const (
	// hazardIdleMedianMin 是空闲租约存活中位（分钟），λ_idle = 1/该值。
	hazardIdleMedianMin = 6.1
	// hazardBusyMedianMin 是忙碌租约存活中位（分钟），λ_busy = 1/该值。
	hazardBusyMedianMin = 226.7
	// hazardSurvivorPerMin 是活过 survivorAgeMin 后的长寿段危害率（/min）。
	hazardSurvivorPerMin = 0.0015
	// survivorAgeMin 是长寿段的年龄阈值（分钟）。
	survivorAgeMin = 15.0
	// uncheckpointedLossMin 是未检查点中断损失的损失中位（分钟）。
	uncheckpointedLossMin = 1.2
	// busyGuardrailMin 是 H1 复验 V5 硬约束#1 的忙碌护栏（分钟）：busy 且
	// 已活过 45 分钟的租约不因空闲危害被降权。
	busyGuardrailMin = 45.0
)

// τ（租约启动/往返基准成本，分钟）。按 provider 取常数：
//   - colab 是分钟级（冷启动 + 隧道建立）；
//   - modelscope 约 168 秒（H1 参数表的 τ 字段）；
//   - kaggle 走长会话上限字段，τ 暂取与 colab 同量级（占位，影子不生效）。
const (
	tauColabMin      = 1.0
	tauModelScopeMin = 168.0 / 60.0
	tauKaggleMin     = tauColabMin
)

// 冷启动 / 打包分项常数（分钟口径的等价代价）。
const (
	// coldStartPenaltyMin 是会话冷（Sessions==0，需从零起 ACP）时的启动代价。
	coldStartPenaltyMin = 0.5
	// packRewardPerUsedSessionMin 是每个已承载会话的打包折扣（省一次冷启动）。
	packRewardPerUsedSessionMin = 0.2
)

// —— 档位 / 供给权重 ——
//
// tier 权重按执行端档位（T1..T4）折损；provider 权重以 colab=1.0 为基线。
// kaggle/modelscope 的常数已按设计预留，但影子模式不生效（仍取 1.0）：
// 见 providerWeightShadow。
const (
	tierWeightT1 = 1.0
	tierWeightT2 = 0.85
	tierWeightT3 = 0.6
	tierWeightT4 = 0.3

	providerWeightColab      = 1.0
	providerWeightKaggle     = 0.9 // 预留：影子模式不生效
	providerWeightModelScope = 0.8 // 预留：影子模式不生效
)

// tierWeight 把执行端档位映射成权重。缺失/未知档位一律 1.0（不报错），
// 保持与现行打分同口径，避免旧 executors/*.json 因缺字段被误降权。
func tierWeight(tier string) float64 {
	switch strings.ToUpper(strings.TrimSpace(tier)) {
	case "T1":
		return tierWeightT1
	case "T2":
		return tierWeightT2
	case "T3":
		return tierWeightT3
	case "T4":
		return tierWeightT4
	}
	return 1.0
}

// providerWeightTable 返回 provider 的预留权重常数（供对照/回标，不直接生效）。
func providerWeightTable(kind string) float64 {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case LeaseKindKaggle:
		return providerWeightKaggle
	case LeaseKindModelScope:
		return providerWeightModelScope
	default:
		return providerWeightColab
	}
}

// providerWeightShadow 是影子模式下实际参与打分的 provider 权重：colab 基线
// 1.0；kaggle/modelscope 的常数预留但不生效，统一取 1.0（同时避免把
// kaggle/modelscope 的权重带进 Colab floor 口径）。
func providerWeightShadow(kind string) float64 {
	return providerWeightColab
}

// tauMin 返回某 provider 的 τ 基准成本（分钟）。
func tauMin(kind string) float64 {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case LeaseKindModelScope:
		return tauModelScopeMin
	case LeaseKindKaggle:
		return tauKaggleMin
	default:
		return tauColabMin
	}
}

// CostBreakdown 是一次广义成本打分的全部分项，供影子对照日志与
// `bridge sched why` 输出（新旧两套分数并存）。
type CostBreakdown struct {
	// Slots 是可用会话槽位（已扣在途）；<0 表示无容量信号。
	Slots int64
	// AgeMin 是租约已存活分钟数（无 started 时为 0）。
	AgeMin float64
	// Busy 表示该租约当前是否有会话（Sessions>0）。
	Busy bool
	// Guardrailed 表示命中了 H1 硬约束#1 忙碌护栏（busy 且已活过 45 分钟）。
	Guardrailed bool
	// HazardPerMin 是本次打价采用的危害率（/min）。
	HazardPerMin float64
	// ExpectedSurvivalMin 是剩余期望存活（危害率倒数，按租约剩余时间封顶）。
	ExpectedSurvivalMin float64
	// ExpectedEffectiveMin 是期望有效分钟（存活 × 槽位）。
	ExpectedEffectiveMin float64

	// 成本分项（分钟等价）。
	TauCost          float64
	QueueCost        float64
	HazardPenalty    float64
	ColdStartPenalty float64
	PackReward       float64
	// PinAffinityBonus 是 PIN-1 prefer 模式的亲和奖励成本项（分钟等价，>=0，
	// 越大越倾向选中 pin 目标租约）。这是新增成本项，不改动 H2 既有公式
	// 的其它项；候选未带亲和（Candidate.PinAffinity==0）时该项为 0，分数与
	// 改动前逐字一致。pin 本身是候选过滤，不从这里走。
	PinAffinityBonus float64

	// SurvivalGain 是存活增益 = ExpectedEffectiveMin。
	SurvivalGain float64

	// 权重。
	TierWeight     float64
	ProviderWeight float64
	// ProviderWeightReserved 是 provider 权重常数表值（对照用，不生效）。
	ProviderWeightReserved float64

	// OldScore 是现行 poolScore（free/(1+load_per_cpu) × P0-5 租约偏好，对照）。
	OldScore float64
	// Score 是广义成本打分（越高越优）。
	Score float64
}

// leaseHazard 返回某候选租约当前采用的危害率与忙碌/护栏判定。
//
// 判定顺序（与 H1 复验 V5 硬约束#1 对齐）：
//  1. busy 且已活过 busyGuardrailMin（45 分钟）→ 受护栏保护，取长寿段
//     危害率，绝不按空闲危害降权；
//  2. 已活过 survivorAgeMin（15 分钟）→ 长寿段危害率；
//  3. busy（未过 15 分钟）→ 忙碌中位危害率；
//  4. 其余（空闲短命）→ 空闲中位危害率（最重降权）。
func leaseHazard(c Candidate, now time.Time) (hazard float64, busy, guardrailed bool, ageMin float64) {
	if c.LeaseStartedAt > 0 {
		ageMin = float64(now.Unix()-c.LeaseStartedAt) / 60.0
		if ageMin < 0 {
			ageMin = 0
		}
	}
	busy = c.Sessions > 0
	if busy && ageMin >= busyGuardrailMin {
		// 硬约束#1：忙碌且已活过护栏 → 受保护，取长寿段危害率。
		return hazardSurvivorPerMin, true, true, ageMin
	}
	if ageMin >= survivorAgeMin {
		return hazardSurvivorPerMin, busy, false, ageMin
	}
	if busy {
		return 1.0 / hazardBusyMedianMin, true, false, ageMin
	}
	return 1.0 / hazardIdleMedianMin, false, false, ageMin
}

// costSlots 复用现行打分的 free 口径（MaxSessions-Sessions-inflight 优先，
// 否则 FreeSessions-inflight），返回可用槽位。返回 <0 表示无容量信号。
func costSlots(c Candidate, inflight int) int64 {
	var free int64 = -1
	if c.MaxSessions > 0 {
		free = int64(c.MaxSessions) - c.Sessions - int64(inflight)
	} else if c.FreeSessions > 0 {
		free = int64(c.FreeSessions) - int64(inflight)
	}
	return free
}

// costScore 计算一次广义成本打分。纯函数：不发网络请求、不写文件。
//
// 作为影子对照的一部分，OldScore 始终填现行 poolScore 的值；调用方据此
// 打新旧两套分数。返回值在所有分项上都是可解释的。
func costScore(c Candidate, inflight int, now time.Time) CostBreakdown {
	b := CostBreakdown{}
	b.OldScore = poolScore(c, inflight)

	slots := costSlots(c, inflight)
	b.Slots = slots

	loadPerCPU := 0.0
	if c.CPU > 0 {
		loadPerCPU = c.Load1 / float64(c.CPU)
	}
	b.QueueCost = loadPerCPU

	hazard, busy, guardrailed, ageMin := leaseHazard(c, now)
	b.HazardPerMin = hazard
	b.Busy = busy
	b.Guardrailed = guardrailed
	b.AgeMin = ageMin

	// 剩余期望存活 = min(危害率倒数, 租约剩余时间)。无到期时间时只按危害率。
	invHazard := 0.0
	if hazard > 0 {
		invHazard = 1.0 / hazard
	}
	b.ExpectedSurvivalMin = invHazard
	if c.LeaseExpiresAt > 0 {
		remainingMin := float64(c.LeaseExpiresAt-now.Unix()) / 60.0
		if remainingMin < 0 {
			remainingMin = 0
		}
		if remainingMin < b.ExpectedSurvivalMin {
			b.ExpectedSurvivalMin = remainingMin
		}
	}

	// 可用槽位：无容量信号（slots<0）时退回 1，保持与现行打分“无信号仍可排”
	// 的语义一致，但不凭空放大。
	effSlots := slots
	if effSlots < 0 {
		effSlots = 1
	}
	b.ExpectedEffectiveMin = b.ExpectedSurvivalMin * float64(effSlots)
	b.SurvivalGain = b.ExpectedEffectiveMin

	// τ 成本。
	b.TauCost = tauMin(c.LeaseKind())
	// 危害惩罚：一次期望中断的未检查点损失。
	b.HazardPenalty = uncheckpointedLossMin
	// 冷启动惩罚：会话冷（无在跑会话）才付。
	if c.Sessions <= 0 {
		b.ColdStartPenalty = coldStartPenaltyMin
	}
	// 打包奖励：已承载会话越多越省冷启动。
	if c.Sessions > 0 {
		b.PackReward = packRewardPerUsedSessionMin * float64(c.Sessions)
	}
	// PIN-1 亲和奖励新成本项（prefer 模式）：由候选上的 PinAffinity 带入。
	b.PinAffinityBonus = c.PinAffinity
	if b.PinAffinityBonus < 0 {
		b.PinAffinityBonus = 0
	}

	// 权重。
	b.TierWeight = tierWeight(c.Tier)
	b.ProviderWeight = providerWeightShadow(c.LeaseKind())
	b.ProviderWeightReserved = providerWeightTable(c.LeaseKind())

	// score = max(0, 存活增益 - 成本 + 亲和奖励) × 权重
	// （亲和奖励是新增正项，H2 既有成本项与公式结构不动）
	net := b.SurvivalGain - (b.TauCost + b.QueueCost + b.HazardPenalty + b.ColdStartPenalty) + b.PackReward + b.PinAffinityBonus
	if net < 0 {
		net = 0
	}
	b.Score = net * b.TierWeight * b.ProviderWeight
	return b
}

// costDispatchEnabled 报告本 Manager 是否启用广义成本派发（影子开关）。
// 只有 floor.include_leased_pools=true 时才启用；默认关时不改变任何现行
// 排序（见 poolScoreFor）。
func (m *Manager) costDispatchEnabled() bool {
	return m != nil && m.Policy.Floor.IncludesLeasedPools()
}

// CostBreakdownFor 计算某候选的广义成本分项，供 `bridge sched why` 等运维
// 视图输出新旧两套分数与成本明细。返回 enabled=false 表示影子开关未开，
// 分项仍是现行口径（Score==OldScore，便于逐字对照）。
func (m *Manager) CostBreakdownFor(c Candidate, now time.Time) (CostBreakdown, bool) {
	inflight := 0
	if m != nil && m.Colab != nil {
		if counts := m.Colab.InflightCounts(now); counts != nil {
			inflight = counts[c.Name]
		}
	}
	b := costScore(c, inflight, now)
	if !m.costDispatchEnabled() {
		// 开关关：打分口径与现行逐字一致，Score 直接等于 OldScore。
		b.Score = b.OldScore
		return b, false
	}
	return b, true
}
