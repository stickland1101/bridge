package smallfam

import "strings"

var families = []string{"branch", "exec", "session", "relay"}

// Family classifies small internal packages for merge planning.
func Family(pkg string) string {
	for _, f := range families {
		if strings.HasPrefix(pkg, f) {
			return f
		}
	}
	return "other"
}

// Families returns the merge-candidate families in stable order.
func Families() []string { return append([]string(nil), families...) }
