package flakyledger

import (
	"testing"
	"time"
)

func TestVerdict(t *testing.T) {
	now := time.Unix(1000, 0)
	l := Ledger{Entries: map[string]Entry{
		"q":   {Name: "q", ExpiresAt: now.Add(time.Hour)},
		"old": {Name: "old", ExpiresAt: now.Add(-time.Hour)},
	}}
	cases := []struct {
		name              string
		first, retry, want bool
	}{
		{"q", true, false, true},
		{"q", false, true, true},
		{"old", false, true, false},
		{"unregistered", false, true, false},
		{"q", false, false, false},
	}
	for _, c := range cases {
		if got := l.Verdict(c.name, c.first, c.retry, now); got != c.want {
			t.Errorf("%s first=%v retry=%v got %v want %v", c.name, c.first, c.retry, got, c.want)
		}
	}
}
