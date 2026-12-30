package bridgedb

import "testing"

// trunk-gate-9 caller wiring: OwnerTables (named owners) + per-table
// probes (deadline/handle/freshness) judged by ownerfive. Missing
// probe != zero row: it must surface as <table>:missing.
func goodProbes() map[string]OwnerFiveProbe {
	p := map[string]OwnerFiveProbe{}
	for _, e := range OwnerTables() {
		p[e.Table] = OwnerFiveProbe{DeadlineUnix: 2000, UpdatedUnix: 900, Handle: "h-" + e.Table}
	}
	return p
}

func TestJudgeOwnerTablesWiring(t *testing.T) {
	// S1 happy + S4 wiring: owners come from OwnerTables, probes carry none.
	if r := JudgeOwnerTables(1000, goodProbes()); !r.OK || len(r.Failures) != 0 {
		t.Fatalf("good %+v", r)
	}
	cases := []struct {
		name string
		mut  func(map[string]OwnerFiveProbe)
		now  int64
		want []string
	}{
		{"missingProbe", func(p map[string]OwnerFiveProbe) { delete(p, "gate_runs") }, 1000, []string{"gate_runs:missing"}},
		{"staleEdgeOK", func(p map[string]OwnerFiveProbe) { q := p["changes"]; q.UpdatedUnix = 640; p["changes"] = q }, 1000, nil},
		{"stale", func(p map[string]OwnerFiveProbe) { q := p["changes"]; q.UpdatedUnix = 639; p["changes"] = q }, 1000, []string{"changes:stale"}},
		{"future", func(p map[string]OwnerFiveProbe) { q := p["changes"]; q.UpdatedUnix = 1001; p["changes"] = q }, 1000, []string{"changes:stale"}},
		{"deadlineEq", func(p map[string]OwnerFiveProbe) { q := p["trains"]; q.DeadlineUnix = 1000; p["trains"] = q }, 1000, []string{"trains:deadline"}},
		{"handle", func(p map[string]OwnerFiveProbe) { q := p["pipeline_events"]; q.Handle = ""; p["pipeline_events"] = q }, 1000, []string{"pipeline_events:handle"}},
		{"extraIgnored", func(p map[string]OwnerFiveProbe) { p["bogus"] = OwnerFiveProbe{} }, 1000, nil},
		{"order", func(p map[string]OwnerFiveProbe) { delete(p, "changes"); q := p["trains"]; q.Handle = ""; p["trains"] = q }, 1000, []string{"changes:missing", "trains:handle"}},
		{"nowZero", func(p map[string]OwnerFiveProbe) {}, 0, []string{"now:missing"}},
		{"allMissing", func(p map[string]OwnerFiveProbe) { for k := range p { delete(p, k) } }, 1000, []string{"changes:missing", "trains:missing", "train_changes:missing", "gate_runs:missing", "pipeline_events:missing"}},
	}
	for _, c := range cases {
		p := goodProbes()
		c.mut(p)
		r := JudgeOwnerTables(c.now, p)
		if len(c.want) == 0 {
			if !r.OK || len(r.Failures) != 0 { t.Fatalf("%s %+v", c.name, r) }
			continue
		}
		if r.OK || len(r.Failures) != len(c.want) { t.Fatalf("%s %+v want %v", c.name, r, c.want) }
		for i := range c.want {
			if r.Failures[i] != c.want[i] { t.Fatalf("%s %+v want %v", c.name, r, c.want) }
		}
	}
}
