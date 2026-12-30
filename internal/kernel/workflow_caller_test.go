package kernel

import "testing"

// S1 happy: red pass advances to green, no outcome yet.
func TestWorkflowCallerHappy(t *testing.T) {
	r, err := AdvanceWorkflow("red", 0, "pass")
	if err != nil || r.Step != "green" || r.Outcome != "" {
		t.Fatalf("red pass = %+v err=%v", r, err)
	}
	c, err := SignWorkflowColor("green", "red")
	if err != nil || c != "green" {
		t.Fatalf("sign green = %q err=%v", c, err)
	}
}

// S2 boundary: blue pass is deliverable; fail at round 2 trips breaker (max 3).
func TestWorkflowCallerBoundary(t *testing.T) {
	r, err := AdvanceWorkflow("blue", 0, "pass")
	if err != nil || r.Outcome != "deliverable" {
		t.Fatalf("blue pass = %+v err=%v", r, err)
	}
	r, err = AdvanceWorkflow("green", 2, "fail")
	if err != nil || r.Outcome != "blocked" || r.Round != 3 {
		t.Fatalf("breaker = %+v err=%v", r, err)
	}
	r, err = AdvanceWorkflow("green", 1, "fail")
	if err != nil || r.Outcome != "" || r.Round != 2 || r.Step != "green" {
		t.Fatalf("pre-breaker = %+v err=%v", r, err)
	}
}

// S3 error: unknown step / bad verdict rejected, no state minted.
func TestWorkflowCallerError(t *testing.T) {
	if _, err := AdvanceWorkflow("purple", 0, "pass"); err == nil {
		t.Fatal("unknown step must error")
	}
	if _, err := AdvanceWorkflow("red", 0, "done-ish"); err == nil {
		t.Fatal("bad verdict must error")
	}
	if _, err := SignWorkflowColor("purple", "blue"); err == nil {
		t.Fatal("unknown sign step must error")
	}
}

// S4 wiring + S5 regression: production caller signs from embedded
// template; executor claiming blue on the red step still signs red
// (fake-done color claim never signs).
func TestWorkflowCallerWiringClaimIgnored(t *testing.T) {
	c, err := SignWorkflowColor("red", "blue")
	if err != nil || c != "red" {
		t.Fatalf("claimed blue on red step = %q err=%v, want red", c, err)
	}
	r, err := AdvanceWorkflow("red", 0, "unverified")
	if err != nil || r.Outcome != "unverified" {
		t.Fatalf("unverified = %+v err=%v", r, err)
	}
}
