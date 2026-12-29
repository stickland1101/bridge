package kit

import (
	"reflect"
	"testing"
)

func TestClampInt(t *testing.T) {
	cases := []struct{ v, lo, hi, want int }{
		{5, 1, 10, 5}, {0, 1, 10, 1}, {11, 1, 10, 10},
		{1, 1, 10, 1}, {10, 1, 10, 10}, {5, 10, 1, 5},
		{0, 10, 1, 1}, {11, 10, 1, 10}, {-3, -5, -1, -3},
		{-9, -5, -1, -5}, {3, -5, -1, -1}, {7, 7, 7, 7},
	}
	for _, c := range cases {
		if got := ClampInt(c.v, c.lo, c.hi); got != c.want {
			t.Errorf("ClampInt(%d,%d,%d)=%d want %d", c.v, c.lo, c.hi, got, c.want)
		}
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty(); got != "" {
		t.Errorf("empty=%q", got)
	}
	if got := FirstNonEmpty("", ""); got != "" {
		t.Errorf("all empty=%q", got)
	}
	if got := FirstNonEmpty("a", "b"); got != "a" {
		t.Errorf("first=%q", got)
	}
	if got := FirstNonEmpty("", "b", "c"); got != "b" {
		t.Errorf("later=%q", got)
	}
}

func TestUniqueSorted(t *testing.T) {
	if got := UniqueSorted(nil); len(got) != 0 {
		t.Errorf("nil=%v", got)
	}
	if got := UniqueSorted([]string{"b", "a", "b", "c", "a"}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("dup=%v", got)
	}
	if got := UniqueSorted([]string{"x"}); !reflect.DeepEqual(got, []string{"x"}) {
		t.Errorf("single=%v", got)
	}
	in := []string{"b", "a"}
	_ = UniqueSorted(in)
	if !reflect.DeepEqual(in, []string{"b", "a"}) {
		t.Errorf("input mutated %v", in)
	}
}

func TestContainsString(t *testing.T) {
	if !ContainsString([]string{"a", "b"}, "b") {
		t.Error("present missed")
	}
	if ContainsString([]string{"a", "b"}, "c") {
		t.Error("absent hit")
	}
	if ContainsString(nil, "a") {
		t.Error("nil hit")
	}
	if !ContainsString([]string{""}, "") {
		t.Error("empty string missed")
	}
}
