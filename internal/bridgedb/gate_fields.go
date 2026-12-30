package bridgedb

import "strings"

// GateExecutorCapabilities is the declared-capability vocabulary a gate
// may require reachable. Empty means not declared (UNKNOWN, never
// treated as a capability); validation only rejects declared-but-invalid
// values and self-parenting, so existing rows keep their verdict.
var GateExecutorCapabilities = map[string]bool{
	"actions": true, "colab": true, "resident": true, "instabox": true,
}

func gateFieldViolations(capability, parentID, taskID string) []string {
	var v []string
	if c := strings.TrimSpace(capability); c != "" && !GateExecutorCapabilities[c] {
		v = append(v, "invalid_gate_executor_capability")
	}
	if p := strings.TrimSpace(parentID); p != "" && p == strings.TrimSpace(taskID) {
		v = append(v, "self_parent_task")
	}
	return v
}

func ValidateGateReachabilityFields(t Task) []string {
	return gateFieldViolations(t.GateExecutorCapability, t.ParentTaskID, t.TaskID)
}
