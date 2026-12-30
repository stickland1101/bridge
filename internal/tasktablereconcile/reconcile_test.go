package tasktablereconcile

import "testing"

func TestReconcileViewsAgainstTaskTable(t *testing.T) {
	truth := []Row{{ID: "a", State: "running", Owner: "x"}, {ID: "b", State: "done", Owner: "y"}}
	views := map[string][]Row{
		"push-queue":    {{ID: "a", State: "queued", Owner: "x"}, {ID: "c", State: "ready"}},
		"sidechat":      {{ID: "a", State: "running", Owner: "x"}, {ID: "b", State: "done", Owner: "y"}},
		"uncovered":     {},
		"supervision":   {{ID: "b", State: "blocked", Owner: "z"}},
		"plan-view":     {{ID: "a", State: "running", Owner: "x"}},
	}
	d := Reconcile(truth, views)
	// push-queue: a state drift + c orphan + b missing = 3; supervision: b state+owner drift = 2 (one row, two fields counted once? see impl: per-field)
	if d.Total == 0 || d.ByView["sidechat"] != 0 {
		t.Fatalf("bad diff: %+v", d)
	}
	if !d.HasDrift() {
		t.Fatal("expected drift")
	}
	clean := Reconcile(truth, map[string][]Row{"v": truth})
	if clean.HasDrift() || clean.Total != 0 {
		t.Fatalf("clean must be zero: %+v", clean)
	}
	// C2 前置: claim samples <20 时不得绞杀
	if MayStrangle(19) || !MayStrangle(20) {
		t.Fatal("sample gate wrong")
	}
}
