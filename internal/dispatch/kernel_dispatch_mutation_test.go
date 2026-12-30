package dispatch

import (
	"strings"
	"testing"
	"time"
)

func TestPickMutationBoundaries(t *testing.T) {
	if _, ok := Pick(nil, nil, 1); ok {
		t.Fatal("empty candidates")
	}
	if _, ok := Pick([]Candidate{{ID: "a", Score: 1, Healthy: true}}, nil, -1); ok {
		t.Fatal("negative vacancy")
	}
	c := []Candidate{
		{ID: "low", Score: 1, Healthy: true},
		{ID: "high", Score: 9, Healthy: true},
		{ID: "mid", Score: 5, Healthy: true},
	}
	if got, ok := Pick(c, nil, 1); !ok || got.ID != "high" {
		t.Fatalf("highest wins: %+v %v", got, ok)
	}
	tie := []Candidate{{ID: "first", Score: 5, Healthy: true}, {ID: "second", Score: 5, Healthy: true}}
	if got, _ := Pick(tie, nil, 1); got.ID != "first" {
		t.Fatalf("tie keeps first: %+v", got)
	}
	locked := []Candidate{{ID: "locked", Score: 9, Healthy: true, Lock: "ssh"}, {ID: "free", Score: 1, Healthy: true}}
	if got, _ := Pick(locked, map[string]bool{"ssh": false}, 1); got.ID != "locked" {
		t.Fatalf("lock not held pickable: %+v", got)
	}
	if got, _ := Pick(locked, map[string]bool{"ssh": true}, 1); got.ID != "free" {
		t.Fatalf("lock held skipped: %+v", got)
	}
	noLock := []Candidate{{ID: "nolock", Score: 3, Healthy: true}}
	if got, ok := Pick(noLock, map[string]bool{"": true}, 1); !ok || got.ID != "nolock" {
		t.Fatalf("empty lock ignores held map: %+v %v", got, ok)
	}
	if _, ok := Pick([]Candidate{{ID: "x", Score: 9, Healthy: false}}, nil, 1); ok {
		t.Fatal("all unhealthy")
	}
}

func TestStoreMutationBoundaries(t *testing.T) {
	now := time.Unix(1000, 0)
	s := NewStore()
	for _, tc := range []struct {
		r, o string
		ttl  time.Duration
	}{{"", "o", time.Minute}, {"cas", "", time.Minute}, {"cas", "o", 0}, {"cas", "o", -time.Second}} {
		if _, err := s.Acquire(tc.r, tc.o, tc.ttl, now); err == nil {
			t.Fatalf("invalid acquire %+v", tc)
		}
	}
	f1, err := s.Acquire("cas", "o1", time.Minute, now)
	if err != nil || f1 != 1 {
		t.Fatalf("first fence exactly 1: %d %v", f1, err)
	}
	if !s.Check("cas", "o1", f1, now.Add(time.Minute-time.Nanosecond)) {
		t.Fatal("check just before expiry")
	}
	if s.Check("cas", "o1", f1, now.Add(time.Minute)) {
		t.Fatal("check at expiry must fail")
	}
	if s.Check("cas", "o2", f1, now) || s.Check("cas", "o1", f1+1, now) || s.Check("nope", "o1", f1, now) {
		t.Fatal("check wrong owner/fence/resource")
	}
	// Same-owner renew: same fence, extended expiry.
	f1b, err := s.Acquire("cas", "o1", time.Minute, now.Add(30*time.Second))
	if err != nil || f1b != f1 {
		t.Fatalf("renew same fence: %d %v", f1b, err)
	}
	if !s.Check("cas", "o1", f1, now.Add(80*time.Second)) {
		t.Fatal("renewed expiry must extend")
	}
	if _, err := s.Acquire("cas", "o2", time.Minute, now.Add(80*time.Second)); err == nil || !strings.Contains(err.Error(), "held by o1") {
		t.Fatalf("held error: %v", err)
	}
	if err := s.Release("cas", "o2", f1); err == nil {
		t.Fatal("release wrong owner")
	}
	if err := s.Release("cas", "o1", f1+1); err == nil {
		t.Fatal("release wrong fence")
	}
	if err := s.Release("nope", "o1", f1); err == nil {
		t.Fatal("release nonexistent")
	}
	if err := s.Release("cas", "o1", f1); err != nil {
		t.Fatalf("release holder: %v", err)
	}
	if s.Check("cas", "o1", f1, now) {
		t.Fatal("check after release")
	}
	f2, err := s.Acquire("cas", "o2", time.Minute, now)
	if err != nil || f2 != f1+1 {
		t.Fatalf("fence increments by 1: %d %v", f2, err)
	}
	// Expired lease takeover increments fence by exactly 1.
	f3, err := s.Acquire("cas", "o3", time.Minute, now.Add(2*time.Minute))
	if err != nil || f3 != f2+1 {
		t.Fatalf("takeover fence: %d %v", f3, err)
	}
}
