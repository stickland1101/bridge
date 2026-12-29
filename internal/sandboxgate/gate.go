package sandboxgate

// Check 同源校验+capability扩权再问
func Check(harnessSrc string, declared, requested []string, approved bool) string {
	if harnessSrc != "same-source" {
		return "DENY_SOURCE"
	}
	decl := map[string]bool{}
	for _, c := range declared { decl[c] = true }
	for _, c := range requested {
		if !decl[c] && !approved {
			return "REASK_ESCALATION:" + c
		}
	}
	return "ALLOW"
}
