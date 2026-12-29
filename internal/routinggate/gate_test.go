package routinggate

import "testing"

const now = int64(1000 + 48*3600*1000) // exported=1000 时恰 48h 边界

func good() Evidence {
	return Evidence{SourceHost: "8.221.108.244", ExportedAtMs: 1000, RoutingAppliedReadback: true, RoutingMode: "applied", RoutingDecisionRows: 1, DecisionHasScoreComponents: true, DynamicConcurrencyApplied: true, ConcurrencyDerivedFromMeasuredSignals: true, DefaultUnlimitedCircuitBreak: true, RoutedSessionTrueRows: 1, RoutedFramesOrTurns: 1}
}

func TestJudge(t *testing.T) {
	zero, one := 0, 1
	cases := []struct {
		name string
		mut  func(*Evidence)
		now  int64
		rc   int
		msg  string
	}{
		{"good-48h-boundary", func(e *Evidence) {}, now, 0, "PASS applied+决策行+真行"},
		{"good-exported-eq-now", func(e *Evidence) {}, 1000, 0, "PASS applied+决策行+真行"},
		{"wrong-host", func(e *Evidence) { e.SourceHost = "1.2.3.4" }, 2000, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"empty-host", func(e *Evidence) { e.SourceHost = "" }, 2000, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"exported-zero", func(e *Evidence) { e.ExportedAtMs = 0 }, 2000, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"exported-negative", func(e *Evidence) { e.ExportedAtMs = -1 }, 2000, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"exported-future-1ms", func(e *Evidence) {}, 999, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"stale-48h-plus-1ms", func(e *Evidence) {}, now + 1, 2, "UNVERIFIED source_host/exported_at_ms"},
		{"shadow-pass-20", func(e *Evidence) { e.RoutingMode = "shadow"; e.RoutingDecisionRows = 20; e.ShadowFalseTransfers = &zero }, 2000, 3, "SHADOW_GATE_PASS 可翻applied(未翻)"},
		{"shadow-pass-21", func(e *Evidence) { e.RoutingMode = "shadow"; e.RoutingDecisionRows = 21; e.ShadowFalseTransfers = &zero }, 2000, 3, "SHADOW_GATE_PASS 可翻applied(未翻)"},
		{"shadow-rows-19", func(e *Evidence) { e.RoutingMode = "shadow"; e.RoutingDecisionRows = 19; e.ShadowFalseTransfers = &zero }, 2000, 1, "SHADOW_GATE_FAIL 样本<20或假转移>0/UNKNOWN"},
		{"shadow-nil-transfers", func(e *Evidence) { e.RoutingMode = "shadow"; e.RoutingDecisionRows = 20 }, 2000, 1, "SHADOW_GATE_FAIL 样本<20或假转移>0/UNKNOWN"},
		{"shadow-false-transfer-1", func(e *Evidence) { e.RoutingMode = "shadow"; e.RoutingDecisionRows = 20; e.ShadowFalseTransfers = &one }, 2000, 1, "SHADOW_GATE_FAIL 样本<20或假转移>0/UNKNOWN"},
		{"not-applied-readback", func(e *Evidence) { e.RoutingAppliedReadback = false }, 2000, 1, "FAIL routing"},
		{"mode-not-applied", func(e *Evidence) { e.RoutingMode = "off" }, 2000, 1, "FAIL routing"},
		{"decision-rows-0", func(e *Evidence) { e.RoutingDecisionRows = 0 }, 2000, 1, "FAIL routing"},
		{"no-score-components", func(e *Evidence) { e.DecisionHasScoreComponents = false }, 2000, 1, "FAIL routing"},
		{"no-dynamic-concurrency", func(e *Evidence) { e.DynamicConcurrencyApplied = false }, 2000, 1, "FAIL dynconc"},
		{"concurrency-not-measured", func(e *Evidence) { e.ConcurrencyDerivedFromMeasuredSignals = false }, 2000, 1, "FAIL dynconc"},
		{"no-default-unlimited", func(e *Evidence) { e.DefaultUnlimitedCircuitBreak = false }, 2000, 1, "FAIL dynconc"},
		{"no-routed-true-rows", func(e *Evidence) { e.RoutedSessionTrueRows = 0 }, 2000, 1, "FAIL true_rows"},
		{"no-routed-frames", func(e *Evidence) { e.RoutedFramesOrTurns = 0 }, 2000, 1, "FAIL true_rows"},
		{"all-fail", func(e *Evidence) {
			e.RoutingAppliedReadback = false
			e.DynamicConcurrencyApplied = false
			e.RoutedSessionTrueRows = 0
		}, 2000, 1, "FAIL routing,dynconc,true_rows"},
	}
	for _, c := range cases {
		e := good()
		c.mut(&e)
		rc, msg := Judge(e, c.now)
		if rc != c.rc || msg != c.msg {
			t.Errorf("%s: rc=%d msg=%q, want rc=%d msg=%q", c.name, rc, msg, c.rc, c.msg)
		}
	}
}
