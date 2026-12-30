package bridgedb

import "testing"

// S1 happy: declared capability + parent validates clean and JSON-visible fields exist.
// S2 boundary: empty capability/parent = not declared, no violation (back compat).
// S3 error: invalid capability and self-parent are itemised.
// S4 wiring: ValidateIntakeGate surfaces invalid declared capability.
// S5 regression: intake without the new fields keeps prior verdict (no new reasons).
func TestGateFieldsScenarios(t *testing.T) {
	task := Task{TaskID: "t1", GateExecutorCapability: "actions", ParentTaskID: "t0"}
	if v := ValidateGateReachabilityFields(task); len(v) != 0 { t.Fatalf("S1 %v", v) }
	if v := ValidateGateReachabilityFields(Task{TaskID: "t1"}); len(v) != 0 { t.Fatalf("S2 %v", v) }
	v := ValidateGateReachabilityFields(Task{TaskID: "t1", GateExecutorCapability: "bogus", ParentTaskID: "t1"})
	if len(v) != 2 { t.Fatalf("S3 %v", v) }
	found := false
	for _, r := range ValidateIntakeGate(IntakeGateInput{GateExecutorCapability: "bogus"}) {
		if r == "invalid_gate_executor_capability" { found = true }
	}
	if !found { t.Fatal("S4 intake wiring missing") }
	for _, r := range ValidateIntakeGate(IntakeGateInput{}) {
		if r == "invalid_gate_executor_capability" || r == "self_parent_task" { t.Fatalf("S5 %v", r) }
	}
}
