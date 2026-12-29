package dispatch

import (
	"testing"
	"time"
)

func TestPickAndClaim(t *testing.T) {
	c := []Candidate{{ID: "a", Score: 9, Healthy: true, Lock: "ssh"}, {ID: "b", Score: 5, Healthy: true}, {ID: "c", Score: 99, Healthy: false}}
	got, ok := Pick(c, map[string]bool{"ssh": true}, 1)
	if !ok || got.ID != "b" {
		t.Fatalf("%+v %v", got, ok)
	}
	if _, ok := Pick(c, nil, 0); ok {
		t.Fatal("no vacancy must not pick")
	}
	s := NewStore()
	now := time.Unix(100, 0)
	f1, err := s.Acquire("cas", "o1", time.Minute, now)
	if err != nil || f1 < 1 {
		t.Fatal(err)
	}
	if _, err := s.Acquire("cas", "o2", time.Minute, now); err == nil {
		t.Fatal("held")
	}
	f2, err := s.Acquire("cas", "o2", time.Minute, now.Add(2*time.Minute))
	if err != nil || f2 <= f1 {
		t.Fatalf("fence %d %d %v", f1, f2, err)
	}
	if s.Check("cas", "o1", f1, now.Add(2*time.Minute)) {
		t.Fatal("stale writer")
	}
	if err := s.Release("cas", "o2", f1); err == nil {
		t.Fatal("wrong fence release")
	}
}
