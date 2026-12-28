// Package routinggate judges plan-81f1a1a0 routing applied evidence.
// Criteria mirror blue package 00fd6c7f gate subcommand; missing/invalid
// evidence is UNVERIFIED (rc2), never green. Production truth stays with
// the red test (then_hash 650581ec) fed by new-server evidence.
package routinggate

import "strings"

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
	if ev.SourceHost != "8.221.108.244" || ev.ExportedAtMs <= 0 ||
		nowMs-ev.ExportedAtMs < 0 || nowMs-ev.ExportedAtMs > 48*3600*1000 {
		return 2, "UNVERIFIED source_host/exported_at_ms"
	}
	if ev.RoutingMode == "shadow" {
		if ev.RoutingDecisionRows >= 20 && ev.ShadowFalseTransfers != nil && *ev.ShadowFalseTransfers == 0 {
			return 3, "SHADOW_GATE_PASS 可翻applied(未翻)"
		}
		return 1, "SHADOW_GATE_FAIL 样本<20或假转移>0/UNKNOWN"
	}
	var fails []string
	if !ev.RoutingAppliedReadback || ev.RoutingMode != "applied" ||
		ev.RoutingDecisionRows < 1 || !ev.DecisionHasScoreComponents {
		fails = append(fails, "routing")
	}
	if !ev.DynamicConcurrencyApplied || !ev.ConcurrencyDerivedFromMeasuredSignals ||
		!ev.DefaultUnlimitedCircuitBreak {
		fails = append(fails, "dynconc")
	}
	if ev.RoutedSessionTrueRows < 1 || ev.RoutedFramesOrTurns < 1 {
		fails = append(fails, "true_rows")
	}
	if len(fails) > 0 {
		return 1, "FAIL " + strings.Join(fails, ",")
	}
	return 0, "PASS applied+决策行+真行"
}
