// Package kit is the single home for small shared helpers that were
// previously copy-pasted across packages (decouple-1-kit).
package kit

import "slices"

// ClampInt bounds v to [lo, hi]; swapped bounds are normalised.
func ClampInt(v, lo, hi int) int {
	return min(max(v, min(lo, hi)), max(lo, hi))
}

// FirstNonEmpty returns the first non-empty string, or "".
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// UniqueSorted returns a sorted copy of vals with duplicates removed.
func UniqueSorted(vals []string) []string {
	out := slices.Clone(vals)
	slices.Sort(out)
	return slices.Compact(out)
}

// ContainsString reports whether vals contains target.
func ContainsString(vals []string, target string) bool {
	return slices.Contains(vals, target)
}
