// Package routinggate judges plan-81f1a1a0 routing applied evidence.
// Missing/invalid evidence is UNVERIFIED (rc2), never green. Production
// truth stays with the red test fed by new-server evidence.
package routinggate

import "strings"

const (
	sourceHost       = "8.221.108.244" // 新分发端, 证据唯一合法来源
	maxEvidenceAgeMs = 48 * 3600 * 1000
	shadowMinRows    = 20 // shadow 翻 applied 前最低决策样本
)

type Evidence struct {
	SourceHost                            string `json:"source_host"`
	ExportedAtMs                          int64  `json:"exported_at_ms"`
	RoutingAppliedReadback                bool   `json:"routing_applied_readback"`
	RoutingMode                           string `json:"routing_mode"`
	RoutingDecisionRows                   int    `json:"routing_decision_rows"`
	DecisionHasScoreComponents            bool   `json:"decision_has_score_components"`
	DynamicConcurrencyApplied             bool   `json:"dynamic_concurrency_applied"`
	ConcurrencyDerivedFromMeasuredSignals bool   `json:"concurrency_derived_from_measured_signals"`
	DefaultUnlimitedCircuitBreak          bool   `json:"default_unlimited_circuit_break"`
	RoutedSessionTrueRows                 int    `json:"routed_session_true_rows"`
	RoutedFramesOrTurns                   int    `json:"routed_frames_or_turns"`
	ShadowFalseTransfers                  *int   `json:"shadow_false_transfers"`
}

// Judge returns rc: 0 PASS applied, 1 FAIL, 2 UNVERIFIED, 3 shadow gate pass.
func Judge(ev Evidence, nowMs int64) (int, string) {
	if age := nowMs - ev.ExportedAtMs; ev.SourceHost != sourceHost ||
		ev.ExportedAtMs <= 0 || age < 0 || age > maxEvidenceAgeMs {
		return 2, "UNVERIFIED source_host/exported_at_ms"
	}
	if ev.RoutingMode == "shadow" {
		if ev.RoutingDecisionRows >= shadowMinRows &&
			ev.ShadowFalseTransfers != nil && *ev.ShadowFalseTransfers == 0 {
			return 3, "SHADOW_GATE_PASS 可翻applied(未翻)"
		}
		return 1, "SHADOW_GATE_FAIL 样本<20或假转移>0/UNKNOWN"
	}
	// applied 三组宣称, 正向 ok 表述, 失败组名按序拼接
	checks := []struct {
		name string
		ok   bool
	}{
		{"routing", ev.RoutingAppliedReadback && ev.RoutingMode == "applied" &&
			ev.RoutingDecisionRows >= 1 && ev.DecisionHasScoreComponents},
		{"dynconc", ev.DynamicConcurrencyApplied &&
			ev.ConcurrencyDerivedFromMeasuredSignals && ev.DefaultUnlimitedCircuitBreak},
		{"true_rows", ev.RoutedSessionTrueRows >= 1 && ev.RoutedFramesOrTurns >= 1},
	}
	var fails []string
	for _, c := range checks {
		if !c.ok {
			fails = append(fails, c.name)
		}
	}
	if len(fails) > 0 {
		return 1, "FAIL " + strings.Join(fails, ",")
	}
	return 0, "PASS applied+决策行+真行"
}
