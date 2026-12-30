package workflowtpl

// Mutation-killing branch/boundary tests (green-gate mutation gate >=90%
// on changed packages). The frozen scenario tests in workflowtpl_test.go
// are unchanged; this file only adds coverage of every error branch and
// boundary so surviving mutants cannot hide in untested paths.

import (
	"strings"
	"testing"
)

func validDef() Definition {
	return Definition{
		Format: 1, Name: "x", MaxRounds: 3,
		Steps: []Step{
			{ID: "red", Color: "red", Gate: "g", Next: []string{"green"}},
			{ID: "green", Color: "green", Gate: "g", Next: []string{"blue"}},
			{ID: "blue", Color: "blue", Gate: "g", Next: nil},
		},
		Outcomes: []string{"deliverable", "blocked", "unverified"},
	}
}

func TestParseExactFieldsAndBadYAML(t *testing.T) {
	d := mustParse(t, validYAML)
	if d.Format != 1 || d.Name != "red-green-blue" || d.MaxRounds != 3 {
		t.Fatalf("header = %+v", d)
	}
	if len(d.Steps) != 3 || d.Steps[0].ID != "red" || d.Steps[1].Color != "green" ||
		d.Steps[2].Gate != "actions_blue_tests_unchanged" || len(d.Steps[2].Next) != 0 {
		t.Fatalf("steps = %+v", d.Steps)
	}
	if len(d.Outcomes) != 3 || d.Outcomes[0] != "deliverable" || d.Outcomes[2] != "unverified" {
		t.Fatalf("outcomes = %v", d.Outcomes)
	}
	if _, err := Parse([]byte("format: [unclosed")); err == nil {
		t.Fatal("malformed yaml must error")
	} else if !strings.Contains(err.Error(), "workflowtpl parse") {
		t.Fatalf("parse error must be wrapped: %v", err)
	}
	if _, err := Parse([]byte("steps:\n  - {id: red, bogus: 1}\n")); err == nil {
		t.Fatal("unknown step field must be rejected")
	}
}

func TestValidateGraphEveryBranch(t *testing.T) {
	if err := ValidateGraph(validDef()); err != nil {
		t.Fatalf("valid def rejected: %v", err)
	}
	// Boundary max_rounds values are accepted.
	for _, mr := range []int{1, 2, 3} {
		d := validDef()
		d.MaxRounds = mr
		if err := ValidateGraph(d); err != nil {
			t.Fatalf("max_rounds=%d must pass: %v", mr, err)
		}
	}
	cases := map[string]func(*Definition){
		"format 0":        func(d *Definition) { d.Format = 0 },
		"format 2":        func(d *Definition) { d.Format = 2 },
		"max_rounds 0":    func(d *Definition) { d.MaxRounds = 0 },
		"max_rounds -1":   func(d *Definition) { d.MaxRounds = -1 },
		"max_rounds 4":    func(d *Definition) { d.MaxRounds = 4 },
		"no steps":        func(d *Definition) { d.Steps = nil },
		"empty id":        func(d *Definition) { d.Steps[0].ID = "" },
		"dup id":          func(d *Definition) { d.Steps[1].ID = "red" },
		"bad color":       func(d *Definition) { d.Steps[0].Color = "purple" },
		"empty color":     func(d *Definition) { d.Steps[0].Color = "" },
		"done color":      func(d *Definition) { d.Steps[2].Color = "done" },
		"empty gate":      func(d *Definition) { d.Steps[1].Gate = "" },
		"missing red":     func(d *Definition) { d.Steps[0].Color = "green" },
		"missing green":   func(d *Definition) { d.Steps[1].Color = "red" },
		"missing blue":    func(d *Definition) { d.Steps[2].Color = "green" },
		"unknown next":    func(d *Definition) { d.Steps[0].Next = []string{"nope"} },
		"empty next id":   func(d *Definition) { d.Steps[0].Next = []string{""} },
		"no outcomes":     func(d *Definition) { d.Outcomes = nil },
		"bad outcome":     func(d *Definition) { d.Outcomes = []string{"done"} },
		"empty outcome":   func(d *Definition) { d.Outcomes = []string{""} },
		"fourth outcome":  func(d *Definition) { d.Outcomes = append(d.Outcomes, "done") },
		"self next ok id": func(d *Definition) { d.Steps[0].Next = []string{"red", "nope"} },
	}
	for name, mut := range cases {
		d := validDef()
		mut(&d)
		if err := ValidateGraph(d); err == nil {
			t.Fatalf("%s: must be rejected", name)
		}
	}
	// Single outcome from the closed set is accepted.
	d := validDef()
	d.Outcomes = []string{"blocked"}
	if err := ValidateGraph(d); err != nil {
		t.Fatalf("single closed outcome must pass: %v", err)
	}
	// Extra step of an existing color with valid next is accepted.
	d = validDef()
	d.Steps = append(d.Steps, Step{ID: "red2", Color: "red", Gate: "g", Next: []string{"green"}})
	if err := ValidateGraph(d); err != nil {
		t.Fatalf("extra red step must pass: %v", err)
	}
}

func TestPickOrderAndEmpty(t *testing.T) {
	d := validDef()
	d.Steps = append(d.Steps, Step{ID: "red2", Color: "red", Gate: "g"})
	got := Pick(d, "red")
	if len(got) != 2 || got[0].ID != "red" || got[1].ID != "red2" {
		t.Fatalf("Pick red = %+v", got)
	}
	if got := Pick(d, "purple"); len(got) != 0 {
		t.Fatalf("Pick unknown color = %+v, want empty", got)
	}
	if got := Pick(Definition{}, "red"); len(got) != 0 {
		t.Fatalf("Pick empty def = %+v, want empty", got)
	}
}

func TestAdvanceEveryVerdict(t *testing.T) {
	d := validDef()
	// Terminal run cannot advance, and is returned unchanged.
	r, err := Advance(d, Run{Step: "red", Round: 1, Outcome: "deliverable"}, "pass")
	if err == nil || r.Outcome != "deliverable" || r.Step != "red" || r.Round != 1 {
		t.Fatalf("terminal advance = %+v err=%v", r, err)
	}
	// Unknown step errors for every verdict.
	for _, v := range []string{"pass", "fail", "blocked", "unverified", "bogus"} {
		if _, err := Advance(d, Run{Step: "nope", Round: 1}, v); err == nil {
			t.Fatalf("unknown step verdict %q must error", v)
		}
	}
	// Pass follows the first next only.
	d2 := validDef()
	d2.Steps[0].Next = []string{"blue", "green"}
	r, err = Advance(d2, Run{Step: "red", Round: 2}, "pass")
	if err != nil || r.Step != "blue" || r.Round != 2 || r.Outcome != "" {
		t.Fatalf("pass first-next = %+v err=%v", r, err)
	}
	// Fail below the breaker: round+1, same step, no outcome.
	r, err = Advance(d, Run{Step: "green", Round: 1}, "fail")
	if err != nil || r.Step != "green" || r.Round != 2 || r.Outcome != "" {
		t.Fatalf("fail round1 = %+v err=%v", r, err)
	}
	// Fail reaching MaxRounds trips the breaker exactly at the boundary.
	r, err = Advance(d, Run{Step: "green", Round: 2}, "fail")
	if err != nil || r.Round != 3 || r.Outcome != "blocked" {
		t.Fatalf("fail to max = %+v err=%v", r, err)
	}
	// Explicit blocked / unverified verdicts are terminal, step/round kept.
	r, err = Advance(d, Run{Step: "red", Round: 1}, "blocked")
	if err != nil || r.Outcome != "blocked" || r.Step != "red" || r.Round != 1 {
		t.Fatalf("blocked verdict = %+v err=%v", r, err)
	}
	r, err = Advance(d, Run{Step: "blue", Round: 2}, "unverified")
	if err != nil || r.Outcome != "unverified" || r.Step != "blue" || r.Round != 2 {
		t.Fatalf("unverified verdict = %+v err=%v", r, err)
	}
	// Bad verdicts error and leave the run unchanged.
	for _, v := range []string{"", "done", "PASS", "green", "deliverable"} {
		r, err = Advance(d, Run{Step: "red", Round: 1}, v)
		if err == nil || r.Step != "red" || r.Round != 1 || r.Outcome != "" {
			t.Fatalf("bad verdict %q = %+v err=%v", v, r, err)
		}
	}
}

func TestCheckBreakerBoundaries(t *testing.T) {
	d := validDef() // MaxRounds 3
	for round, want := range map[int]bool{-1: false, 0: false, 1: false, 2: false, 3: true, 4: true, 99: true} {
		if got := CheckBreaker(d, round); got != want {
			t.Fatalf("CheckBreaker(max=3, round=%d) = %v, want %v", round, got, want)
		}
	}
	d.MaxRounds = 1
	if CheckBreaker(d, 0) || !CheckBreaker(d, 1) || !CheckBreaker(d, 2) {
		t.Fatal("CheckBreaker(max=1) boundary wrong")
	}
}

func TestSignColorEveryStepAndClaimIgnored(t *testing.T) {
	d := validDef()
	for id, want := range map[string]string{"red": "red", "green": "green", "blue": "blue"} {
		for _, claimed := range []string{"", "done", "deliverable", "blue"} {
			c, err := SignColor(d, id, claimed)
			if err != nil || c != want {
				t.Fatalf("SignColor(%s, claimed=%q) = %q err=%v, want %s", id, claimed, c, err, want)
			}
		}
	}
	c, err := SignColor(d, "", "red")
	if err == nil || c != "" {
		t.Fatalf("SignColor empty step = %q err=%v", c, err)
	}
}

func TestValidBlockedReasonNearMisses(t *testing.T) {
	for _, bad := range []string{"", "credential ", " credential", "CREDENTIAL",
		"human-gate", "no-handle", "dependency", "expired!", "done"} {
		if ValidBlockedReason(bad) {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

func TestEmbeddedTemplateExact(t *testing.T) {
	d, err := Parse(TemplateYAML)
	if err != nil {
		t.Fatalf("Parse template: %v", err)
	}
	if d.Format != 1 || d.Name != "red-green-blue" || d.MaxRounds != 3 || len(d.Steps) != 3 {
		t.Fatalf("template header = %+v", d)
	}
	wantNext := []string{"green", "blue", ""}
	for i, s := range d.Steps {
		next := ""
		if len(s.Next) == 1 {
			next = s.Next[0]
		} else if len(s.Next) != 0 {
			t.Fatalf("step %s next = %v", s.ID, s.Next)
		}
		if next != wantNext[i] || s.Gate == "" {
			t.Fatalf("step %d = %+v, want next %q", i, s, wantNext[i])
		}
	}
	if err := ValidateGraph(d); err != nil {
		t.Fatalf("template must validate: %v", err)
	}
}
