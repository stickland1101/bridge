package sandboxgate

import "slices"

// Check 同源校验+capability扩权再问(蓝:slices替代手写map)
func Check(harnessSrc string, declared, requested []string, approved bool) string {
	if harnessSrc != "same-source" {
		return "DENY_SOURCE"
	}
	for _, c := range requested {
		if !slices.Contains(declared, c) && !approved {
			return "REASK_ESCALATION:" + c
		}
	}
	return "ALLOW"
}
