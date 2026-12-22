package branchdelete

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func r2Fixture() (R2Input, R2Options) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	in := R2Input{
		TargetRef: "refs/heads/main", TargetHead: "target1",
		Protected: []string{"fix/never-delete"},
		Candidates: []R2Candidate{
			{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"},
			{Branch: "fix/unmerged", ExpectedHead: "unmerged1", LiveHead: "unmerged1"},
			{Branch: "live/prod", ExpectedHead: "prod1", LiveHead: "prod1"},
			{Branch: "fix/never-delete", ExpectedHead: "keep1", LiveHead: "keep1"},
			{Branch: "main", ExpectedHead: "target1", LiveHead: "target1"},
		},
		Now: now,
	}
	compare := func(_, candidate string) (int, int, error) {
		switch candidate {
		case "merged1":
			return 0, 3, nil
		case "unmerged1":
			return 2, 0, nil
		case "prod1":
			return 0, 1, nil
		case "keep1":
			return 0, 1, nil
		case "target1":
			return 0, 0, nil
		default:
			return 0, 0, fmt.Errorf("unknown head %s", candidate)
		}
	}
	return in, R2Options{Compare: compare, Now: now}
}

func r2Item(t *testing.T, d R2Decision, branch string) R2Item {
	t.Helper()
	for _, it := range d.Items {
		if it.Branch == branch {
			return it
		}
	}
	t.Fatalf("branch %s missing from r2 plan: %+v", branch, d.Items)
	return R2Item{}
}

func TestShadowR2MergedListAncestryAndProtected(t *testing.T) {
	in, opts := r2Fixture()
	d := EvaluateMergedListShadow(in, opts)
	if !d.Shadow || d.Execute || d.TrueSwitch {
		t.Fatalf("r2 must be shadow and never execute: %+v", d)
	}
	if d.Eligible || d.WouldDelete != 1 || d.Held != 4 {
		t.Fatalf("r2 mixed list counts wrong: %+v", d)
	}
	if got := r2Item(t, d, "fix/merged"); got.Action != R2ActionWouldDelete || !got.Merged || got.Behind != 3 {
		t.Fatalf("merged candidate wrong: %+v", got)
	}
	if got := r2Item(t, d, "fix/unmerged"); got.Action != R2ActionHold || got.BlockedBy != GateAncestry || got.Ahead != 2 {
		t.Fatalf("unmerged candidate wrong: %+v", got)
	}
	if got := r2Item(t, d, "live/prod"); got.Action != R2ActionHold || got.BlockedBy != GateProtected || !got.Protected {
		t.Fatalf("built-in protected candidate wrong: %+v", got)
	}
	if got := r2Item(t, d, "fix/never-delete"); got.Action != R2ActionHold || got.ProtectedBy != "policy-list" {
		t.Fatalf("policy protected candidate wrong: %+v", got)
	}
	if got := r2Item(t, d, "main"); got.Action != R2ActionHold || got.ProtectedBy != "target-ref" && got.ProtectedBy != "built-in-pattern" {
		t.Fatalf("target candidate wrong: %+v", got)
	}
	if strings.Join(d.Protected, ",") != "fix/never-delete,live/prod,main" {
		t.Fatalf("effective protected list=%v", d.Protected)
	}
}

func TestShadowR2TrueSwitchNeverExecutes(t *testing.T) {
	in, opts := r2Fixture()
	in.Candidates = []R2Candidate{{Branch: "fix/merged", ExpectedHead: "merged1", LiveHead: "merged1"}}
	in.Protected = nil
	in.TrueSwitch = true
	d := EvaluateMergedListShadow(in, opts)
	if !d.Eligible || d.WouldDelete != 1 || d.Held != 0 {
		t.Fatalf("single merged candidate should be eligible in shadow: %+v", d)
	}
	if !d.TrueSwitch || d.Execute {
		t.Fatalf("true switch recorded but execute must stay false: %+v", d)
	}
	if d.Items[0].Action != R2ActionWouldDelete {
		t.Fatalf("action=%s want %s", d.Items[0].Action, R2ActionWouldDelete)
	}
}

func TestShadowR2FailsClosedPerCandidate(t *testing.T) {
	in, opts := r2Fixture()
	in.Candidates = []R2Candidate{
		{Branch: "fix/head-moved", ExpectedHead: "a", LiveHead: "b"},
		{Branch: "fix/no-head"},
		{Branch: "fix/compare-error", ExpectedHead: "boom", LiveHead: "boom"},
		{Branch: " "},
	}
	d := EvaluateMergedListShadow(in, opts)
	if d.Eligible || d.WouldDelete != 0 || d.Held != 4 {
		t.Fatalf("invalid candidates must all hold: %+v", d)
	}
	for branch, code := range map[string]string{
		"fix/head-moved": "head-lock", "fix/no-head": "head-missing",
		"fix/compare-error": GateAncestry, "": "invalid-branch",
	} {
		if got := r2Item(t, d, branch); got.BlockedBy != code {
			t.Fatalf("%s blocked_by=%s want %s: %+v", branch, got.BlockedBy, code, got)
		}
	}
}

func TestShadowR2TargetUnavailableAndNilCompare(t *testing.T) {
	in, opts := r2Fixture()
	in.TargetHead = ""
	d := EvaluateMergedListShadow(in, opts)
	if got := r2Item(t, d, "fix/merged"); got.BlockedBy != "target-unavailable" {
		t.Fatalf("missing target must hold: %+v", got)
	}
	in.TargetHead = "target1"
	d = EvaluateMergedListShadow(in, R2Options{Now: in.Now})
	if got := r2Item(t, d, "fix/merged"); got.BlockedBy != GateAncestry {
		t.Fatalf("nil compare must hold: %+v", got)
	}
}

func TestShadowR2EmptyListNeverEligible(t *testing.T) {
	d := EvaluateMergedListShadow(R2Input{TargetHead: "t"}, R2Options{})
	if d.Eligible || d.Execute || d.WouldDelete != 0 || d.Held != 0 {
		t.Fatalf("empty list must be a non-eligible no-op: %+v", d)
	}
}

func TestShadowR2JSONCarriesPlanVerdict(t *testing.T) {
	in, opts := r2Fixture()
	raw, err := json.Marshal(EvaluateMergedListShadow(in, opts))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"shadow", "execute", "true_switch", "eligible", "protected", "items", "would_delete", "held"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("r2 JSON lacks %q: %s", key, raw)
		}
	}
	if got["shadow"] != true || got["execute"] != false {
		t.Fatalf("r2 shadow/execute verdict wrong: %s", raw)
	}
}
