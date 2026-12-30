package flakyrigor

import "strings"

// ParseVerdict parses "pass,fail,pass" count3 results.
// rc: 0 stable-pass, 1 flaky/stable-fail, 2 unknown (count<3 or bad token).
func ParseVerdict(s string) (string, int) {
	if strings.TrimSpace(s) == "" {
		return "unknown", 2
	}
	var results []bool
	for _, tok := range strings.Split(s, ",") {
		switch strings.TrimSpace(tok) {
		case "pass":
			results = append(results, true)
		case "fail":
			results = append(results, false)
		default:
			return "unknown", 2
		}
	}
	v := Verdict(results)
	switch v {
	case "stable-pass":
		return v, 0
	case "flaky", "stable-fail":
		return v, 1
	default:
		return v, 2
	}
}
