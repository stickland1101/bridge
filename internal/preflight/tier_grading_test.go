package preflight

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

// tierFixture builds a config with one candidate of every execution tier plus a
// local control-plane row. Priorities deliberately put colab first so the old
// "everything lands on colab" shape is reproduced even when all candidates are
// healthy.
func tierFixture(t *testing.T) (*Plan, error) {
	t.Helper()
	resident := healthServer(t, client.Health{OK: true, Name: "resident", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4})
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "colab", RuntimeID: "lease-colab", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	kaggle := healthServer(t, client.Health{OK: true, Name: "kaggle", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "kaggle", RuntimeID: "lease-kaggle", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "local", "local": true, "priority": 1000},
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 100,
			"session": true, "exec": true, "max_concurrent": 4},
		{"name": "kaggle", "url": kaggle.URL, "kind": "kaggle", "priority": 90,
			"session": true, "exec": true, "max_concurrent": 4},
		{"name": "resident", "url": resident.URL, "kind": "resident", "provider": "prized",
			"priority": 10, "session": true, "exec": true, "max_concurrent": 4},
	}))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{
		Want: "auto", NeedSession: true, Agent: "pi", EstMB: 80,
		ExecutorsDir: t.TempDir(),
	})
	return &plan, err
}

// FAIL_TO_PASS: -backend auto must merge all candidate sources and pick in
// strict tier order resident > colab > kaggle (control plane hard-excluded),
// regardless of configured priority or routing score inside a tier.
func TestAutoMergesCandidatesAndOrdersResidentColabKaggle(t *testing.T) {
	plan, err := tierFixture(t)
	if err != nil {
		t.Fatalf("auto candidate merge failed: %v", err)
	}
	if !plan.OK() {
		t.Fatalf("auto should select resident, rejected=%s", plan.RejectedText())
	}
	if plan.Target.Backend.Name != "resident" {
		t.Fatalf("top tier must be resident, got %q (ordered=%v, rejected=%s)",
			plan.Target.Backend.Name, orderedNames(*plan), plan.RejectedText())
	}
	got := orderedNames(*plan)
	if got != "resident,colab,kaggle" {
		t.Fatalf("auto ordered candidates = %q, want resident,colab,kaggle", got)
	}
	for _, target := range plan.Ordered {
		if target.Backend.Local {
			t.Fatalf("control plane must be hard-excluded, got target %+v", target.Backend)
		}
	}
}

// FAIL_TO_PASS: Candidate carries an execution-tier field (orthogonal to the
// existing cost tier T1..T4) and the selected Target exposes it.
func TestCandidateAndTargetExposeRuntimeTier(t *testing.T) {
	typ := reflect.TypeOf(sched.Candidate{})
	if _, ok := typ.FieldByName("RuntimeTier"); !ok {
		t.Fatal("sched.Candidate missing RuntimeTier grading field")
	}
	plan, err := tierFixture(t)
	if err != nil {
		t.Fatalf("auto candidate merge failed: %v", err)
	}
	tt := reflect.TypeOf(plan.Target)
	f, ok := tt.FieldByName("RuntimeTier")
	if !ok {
		t.Fatal("preflight.Target missing RuntimeTier grading field")
	}
	v := reflect.ValueOf(plan.Target).FieldByIndex(f.Index)
	if v.String() != "resident" {
		t.Fatalf("target RuntimeTier = %q, want resident", v.String())
	}
}

// FAIL_TO_PASS: when auto has no admissible candidate, the plan keeps a
// structured per-backend reason/code and exposes a deterministic decision log
// line with decision=no_candidate.
func TestAutoNoCandidateEmitsStructuredDecision(t *testing.T) {
	resident := healthServerStatus(t, 503)
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "resident", "url": resident.URL, "kind": "resident", "priority": 10,
			"session": true, "exec": true, "max_concurrent": 2},
	}))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{
		Want: "auto", NeedSession: true, Agent: "pi", EstMB: 80,
		ExecutorsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("auto must not fail on unknown backend name: %v", err)
	}
	if plan.OK() {
		t.Fatalf("unhealthy resident must not be selected: %+v", plan.Target)
	}
	if !strings.Contains(plan.RejectedTextWithCodes(), "backend_unhealthy") {
		t.Fatalf("missing structured rejection code: %q", plan.RejectedTextWithCodes())
	}
	type decisionLogger interface{ DecisionLine(string) string }
	dl, ok := any(plan).(decisionLogger)
	if !ok {
		t.Fatal("preflight.Plan missing DecisionLine method")
	}
	line := dl.DecisionLine("trace-auto-1")
	for _, want := range []string{
		"trace-auto-1", "decision=no_candidate", "backend=-", "tier=-",
		"reason=", "rejected=", "resident:",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("decision line %q missing %q", line, want)
		}
	}
}
