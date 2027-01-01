package lanelledger

import (
	"fmt"
	"strings"
	"testing"
)

func TestProbeLine(t *testing.T) {
	lanes := []Lane{
		{LaneID: "1", State: "running", DispatchID: "d1"},
		{LaneID: "2", State: "queued", TicketID: "t2"},
		{LaneID: "3", State: "running"},
		{LaneID: "4", State: "settled"},
		{LaneID: "5", State: "blocked", DispatchID: " "},
	}
	out := ProbeLine(lanes)
	for _, want := range []string{"lanelledger-probe", "lanes=5", "mapped=2", "unmapped_active=2", "unmapped_ids=3,5", "drift_ok=false", "derived_views=plan_reconcile,tasks_projection"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
	empty := ProbeLine(nil)
	if !strings.Contains(empty, "lanes=0") || !strings.Contains(empty, "drift_ok=true") || !strings.Contains(empty, "unmapped_ids=-") {
		t.Fatalf("empty: %q", empty)
	}
}

func TestProbeLineCapBoundary(t *testing.T) {
	mk := func(n int) []Lane {
		lanes := make([]Lane, n)
		for i := range lanes {
			lanes[i] = Lane{LaneID: fmt.Sprintf("u%d", i), State: "running"}
		}
		return lanes
	}
	ten := ProbeLine(mk(10))
	if strings.Contains(ten, ",+") || !strings.Contains(ten, "unmapped_active=10") {
		t.Fatalf("ten: %q", ten)
	}
	eleven := ProbeLine(mk(11))
	if !strings.Contains(eleven, ",+1") || strings.Contains(eleven, "u10") {
		t.Fatalf("eleven: %q", eleven)
	}
}
