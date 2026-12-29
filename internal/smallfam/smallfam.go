package smallfam

import "strings"

// Family classifies small internal packages for merge planning.
func Family(pkg string) string {
	switch {
	case strings.HasPrefix(pkg, "branch"):
		return "branch"
	case strings.HasPrefix(pkg, "exec"):
		return "exec"
	case strings.HasPrefix(pkg, "session"):
		return "session"
	case strings.HasPrefix(pkg, "relay"):
		return "relay"
	default:
		return "other"
	}
}

// Families returns the merge-candidate families in stable order.
func Families() []string { return []string{"branch", "exec", "session", "relay"} }
