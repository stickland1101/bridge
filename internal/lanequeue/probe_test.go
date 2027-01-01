package lanequeue

import (
	"fmt"
	"strings"
	"testing"
)

// 场景表 (change_kind=infra, 必需 integration/acceptance/regression):
// S1 happy: legacy 与 unified 票集一致 -> drift_ok=true read_primary=unified_preferred
// S2 boundary: 双空 drift_ok=true 但 read_primary=legacy(无覆盖水位); drift ids cap10 边界
// S3 error: missing/extra/state 不一致计 drift, drift_ok=false
// S4 wiring: bridge flag-audit lanequeue-probe 生产入口 (cmd 测)
// S5 regression: 空 shadow 不升读主 (ReadPreferredView 语义不回退)
func TestProbeLineConsistent(t *testing.T) {
	legacy := []Ticket{{TicketID: "t1", State: "queued"}, {TicketID: "t2", State: "dispatched"}}
	out := ProbeLine(legacy, append([]Ticket(nil), legacy...))
	for _, want := range []string{"lanequeue-probe tickets=2", "unified_mirror=2",
		"missing_in_unified=0", "extra_in_unified=0", "state_drift=0",
		"read_primary=unified_preferred", "drift_ok=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestProbeLineEmptyStaysLegacy(t *testing.T) {
	out := ProbeLine(nil, nil)
	if !strings.Contains(out, "tickets=0") || !strings.Contains(out, "read_primary=legacy") ||
		!strings.Contains(out, "drift_ok=true") || !strings.Contains(out, "drift_ids=-") {
		t.Fatalf("empty: %s", out)
	}
}

func TestProbeLineDrift(t *testing.T) {
	legacy := []Ticket{{TicketID: "t1", State: "queued"}, {TicketID: "t2", State: "queued"}}
	unified := []Ticket{{TicketID: "t1", State: "dispatched"}, {TicketID: "t3", State: "queued"}}
	out := ProbeLine(legacy, unified)
	for _, want := range []string{"missing_in_unified=1", "extra_in_unified=1",
		"state_drift=1", "read_primary=legacy", "drift_ok=false"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestProbeLineCapBoundary(t *testing.T) {
	mk := func(n int) []Ticket {
		var ts []Ticket
		for i := 0; i < n; i++ {
			ts = append(ts, Ticket{TicketID: fmt.Sprintf("t%02d", i), State: "queued"})
		}
		return ts
	}
	out10 := ProbeLine(mk(10), nil)
	if strings.Contains(out10, "+") || !strings.Contains(out10, "missing_in_unified=10") {
		t.Fatalf("cap10: %s", out10)
	}
	out11 := ProbeLine(mk(11), nil)
	if !strings.Contains(out11, ",+1") || strings.Contains(out11, "t10") {
		t.Fatalf("cap11: %s", out11)
	}
}

func TestProbeLineExact(t *testing.T) {
	legacy := []Ticket{{TicketID: "t2", State: "queued"}, {TicketID: "t1", State: "queued"}}
	unified := []Ticket{{TicketID: "t1", State: "dispatched"}, {TicketID: "t3", State: "queued"}}
	want := "lanequeue-probe tickets=2 unified_mirror=2 missing_in_unified=1 extra_in_unified=1 state_drift=1 drift_ids=t1,t2,t3 read_primary=legacy drift_ok=false"
	if got := ProbeLine(legacy, unified); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	wantOK := "lanequeue-probe tickets=1 unified_mirror=1 missing_in_unified=0 extra_in_unified=0 state_drift=0 drift_ids=- read_primary=unified_preferred drift_ok=true"
	if got := ProbeLine(legacy[:1], legacy[:1]); got != wantOK {
		t.Fatalf("got %q want %q", got, wantOK)
	}
	wantEmpty := "lanequeue-probe tickets=0 unified_mirror=0 missing_in_unified=0 extra_in_unified=0 state_drift=0 drift_ids=- read_primary=legacy drift_ok=true"
	if got := ProbeLine(nil, nil); got != wantEmpty {
		t.Fatalf("got %q want %q", got, wantEmpty)
	}
}
