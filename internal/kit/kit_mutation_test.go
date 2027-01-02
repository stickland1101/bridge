package kit

import (
	"reflect"
	"testing"
)

// Mutation hardening for kit helpers wired into a2aacp/channelhealth/sched.
func TestKitHelpersMutationEdges(t *testing.T) {
	// Whitespace is non-empty: no trimming (callers relied on exact copy).
	if got := FirstNonEmpty("", " ", "x"); got != " " {
		t.Errorf("whitespace first-non-empty=%q want %q", got, " ")
	}
	if got := FirstNonEmpty("", "", "last"); got != "last" {
		t.Errorf("last=%q", got)
	}
	// ContainsString is exact, case-sensitive, position-independent.
	for _, tc := range []struct {
		vals   []string
		target string
		want   bool
	}{
		{[]string{"a", "b", "c"}, "a", true},
		{[]string{"a", "b", "c"}, "c", true},
		{[]string{"a", "b", "c"}, "b", true},
		{[]string{"a", "b", "c"}, "A", false},
		{[]string{"abc"}, "ab", false},
		{[]string{"ab"}, "abc", false},
		{[]string{}, "", false},
		{[]string{"", "x"}, "", true},
		{nil, "", false},
	} {
		if got := ContainsString(tc.vals, tc.target); got != tc.want {
			t.Errorf("ContainsString(%v,%q)=%v want %v", tc.vals, tc.target, got, tc.want)
		}
	}
	// UniqueSorted keeps empty string, collapses all-dup, sorts descending input.
	if got := UniqueSorted([]string{"b", "", "a", ""}); !reflect.DeepEqual(got, []string{"", "a", "b"}) {
		t.Errorf("empty kept=%v", got)
	}
	if got := UniqueSorted([]string{"z", "z", "z"}); !reflect.DeepEqual(got, []string{"z"}) {
		t.Errorf("all dup=%v", got)
	}
	if got := UniqueSorted([]string{"c", "b", "a"}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("desc=%v", got)
	}
	// ClampInt just inside/outside both bounds, swapped bounds.
	for _, tc := range []struct{ v, lo, hi, want int }{
		{2, 1, 10, 2}, {9, 1, 10, 9}, {0, 1, 10, 1}, {11, 1, 10, 10},
		{2, 10, 1, 2}, {9, 10, 1, 9}, {-1, 0, 0, 0}, {1, 0, 0, 0},
	} {
		if got := ClampInt(tc.v, tc.lo, tc.hi); got != tc.want {
			t.Errorf("ClampInt(%d,%d,%d)=%d want %d", tc.v, tc.lo, tc.hi, got, tc.want)
		}
	}
}
