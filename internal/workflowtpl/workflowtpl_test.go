package workflowtpl

import "testing"

const validYAML = `
format: 1
name: red-green-blue
max_rounds: 3
steps:
  - id: red
    color: red
    gate: assertion_red
    next: [green]
  - id: green
    color: green
    gate: actions_green
    next: [blue]
  - id: blue
    color: blue
    gate: actions_blue_tests_unchanged
    next: []
outcomes: [deliverable, blocked, unverified]
`

func mustParse(t *testing.T, s string) Definition {
	t.Helper()
	d, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return d
}

func TestParseAndValidateValid(t *testing.T) {
	d := mustParse(t, validYAML)
	if err := ValidateGraph(d); err != nil {
		t.Fatalf("ValidateGraph: %v", err)
	}
	if got := Pick(d, "blue"); len(got) != 1 || got[0].ID != "blue" {
		t.Fatalf("Pick blue = %+v", got)
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	if _, err := Parse([]byte(validYAML + "\nclaimed_done: true\n")); err == nil {
		t.Fatal("unknown field must be rejected")
	}
}

func TestValidateRejectsBadGraphs(t *testing.T) {
	cases := map[string]string{
		"dup id": `
format: 1
name: x
max_rounds: 3
steps:
  - {id: red, color: red, gate: g, next: [green]}
  - {id: red, color: green, gate: g, next: [blue]}
  - {id: blue, color: blue, gate: g, next: []}
outcomes: [deliverable, blocked, unverified]
`,
		"unknown next": `
format: 1
name: x
max_rounds: 3
steps:
  - {id: red, color: red, gate: g, next: [nope]}
  - {id: green, color: green, gate: g, next: [blue]}
  - {id: blue, color: blue, gate: g, next: []}
outcomes: [deliverable, blocked, unverified]
`,
		"missing blue": `
format: 1
name: x
max_rounds: 3
steps:
  - {id: red, color: red, gate: g, next: [green]}
  - {id: green, color: green, gate: g, next: []}
outcomes: [deliverable, blocked, unverified]
`,
		"fourth outcome": `
format: 1
name: x
max_rounds: 3
steps:
  - {id: red, color: red, gate: g, next: [green]}
  - {id: green, color: green, gate: g, next: [blue]}
  - {id: blue, color: blue, gate: g, next: []}
outcomes: [deliverable, blocked, unverified, done]
`,
		"max rounds": `
format: 1
name: x
max_rounds: 4
steps:
  - {id: red, color: red, gate: g, next: [green]}
  - {id: green, color: green, gate: g, next: [blue]}
  - {id: blue, color: blue, gate: g, next: []}
outcomes: [deliverable, blocked, unverified]
`,
	}
	for name, y := range cases {
		if err := ValidateGraph(mustParse(t, y)); err == nil {
			t.Fatalf("%s: must be rejected", name)
		}
	}
}

func TestAdvanceRedGreenBlueDeliverable(t *testing.T) {
	d := mustParse(t, validYAML)
	r := Run{Step: "red", Round: 1}
	var err error
	for _, want := range []string{"green", "blue"} {
		r, err = Advance(d, r, "pass")
		if err != nil || r.Step != want || r.Outcome != "" {
			t.Fatalf("Advance pass = %+v err=%v want step %s", r, err, want)
		}
	}
	r, err = Advance(d, r, "pass")
	if err != nil || r.Outcome != "deliverable" {
		t.Fatalf("terminal = %+v err=%v", r, err)
	}
}

func TestAdvanceFailBreakerBlocked(t *testing.T) {
	d := mustParse(t, validYAML)
	r := Run{Step: "green", Round: 3}
	r, err := Advance(d, r, "fail")
	if err != nil || r.Outcome != "blocked" {
		t.Fatalf("breaker = %+v err=%v", r, err)
	}
	if !CheckBreaker(d, 3) || CheckBreaker(d, 2) {
		t.Fatal("CheckBreaker boundary wrong")
	}
}

func TestSignColorIgnoresClaim(t *testing.T) {
	d := mustParse(t, validYAML)
	c, err := SignColor(d, "red", "done")
	if err != nil || c != "red" {
		t.Fatalf("SignColor = %q err=%v", c, err)
	}
	if _, err := SignColor(d, "nope", "red"); err == nil {
		t.Fatal("unknown step must error")
	}
}

func TestBlockedReasonClosedSet(t *testing.T) {
	for _, ok := range []string{"no_handle", "credential", "dependency_wait", "human_gate", "expired"} {
		if !ValidBlockedReason(ok) {
			t.Fatalf("%s must be valid", ok)
		}
	}
	if ValidBlockedReason("whatever happened") {
		t.Fatal("free text must be rejected")
	}
}

func TestEmbeddedTemplateValid(t *testing.T) {
	d, err := Parse(TemplateYAML)
	if err != nil {
		t.Fatalf("Parse template: %v", err)
	}
	if err := ValidateGraph(d); err != nil {
		t.Fatalf("ValidateGraph template: %v", err)
	}
}
