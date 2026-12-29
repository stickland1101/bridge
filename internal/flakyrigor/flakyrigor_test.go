package flakyrigor

import (
	"testing"
	"time"
)

func TestVerdict(t *testing.T) {
	cases := []struct {
		in   []bool
		want string
	}{{[]bool{true, true}, "unknown"}, {[]bool{true, false, true}, "flaky"}, {[]bool{true, true, true}, "stable-pass"}, {[]bool{false, false, false}, "stable-fail"}}
	for _, c := range cases {
		if got := Verdict(c.in); got != c.want {
			t.Fatalf("%v=%s want %s", c.in, got, c.want)
		}
	}
}
func TestShuffle(t *testing.T) {
	a, b := ShuffleOrder(10, 42), ShuffleOrder(10, 42)
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("seed not reproducible")
		}
	}
	seen := map[int]bool{}
	for _, v := range a {
		seen[v] = true
	}
	if len(seen) != 10 {
		t.Fatal("not permutation")
	}
}
func TestSleepLint(t *testing.T) {
	if !SleepLint("time.Sleep(time.Second)") || SleepLint("time.After(time.Second)") {
		t.Fatal("lint wrong")
	}
}
func TestQuarantine(t *testing.T) {
	now := time.Unix(2000000, 0)
	if QuarantineExpired(now.Add(-13*24*time.Hour), now) || !QuarantineExpired(now.Add(-15*24*time.Hour), now) {
		t.Fatal("bound wrong")
	}
}
