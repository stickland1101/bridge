package dispatch

import (
	"errors"
	"sync"
	"time"
)

type Candidate struct {
	ID      string
	Score   int
	Healthy bool
	Lock    string
}

func Pick(c []Candidate, held map[string]bool, vac int) (Candidate, bool) {
	if vac <= 0 {
		return Candidate{}, false
	}
	var best Candidate
	found := false
	for _, x := range c {
		if !x.Healthy || (x.Lock != "" && held[x.Lock]) {
			continue
		}
		if !found || x.Score > best.Score {
			best, found = x, true
		}
	}
	return best, found
}

type lease struct {
	owner string
	fence int64
	exp   time.Time
}
type Store struct {
	mu  sync.Mutex
	m   map[string]*lease
	seq int64
}

func NewStore() *Store { return &Store{m: map[string]*lease{}} }
func (s *Store) Acquire(r, o string, ttl time.Duration, now time.Time) (int64, error) {
	if r == "" || o == "" || ttl <= 0 {
		return 0, errors.New("resource/owner/ttl required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.m[r]; ok && now.Before(l.exp) {
		if l.owner == o {
			l.exp = now.Add(ttl)
			return l.fence, nil
		}
		return 0, errors.New("held by " + l.owner)
	}
	s.seq++
	s.m[r] = &lease{o, s.seq, now.Add(ttl)}
	return s.seq, nil
}
func (s *Store) Release(r, o string, f int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.m[r]
	if !ok || l.owner != o || l.fence != f {
		return errors.New("not holder/fence")
	}
	delete(s.m, r)
	return nil
}
func (s *Store) Check(r, o string, f int64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.m[r]
	return ok && l.owner == o && l.fence == f && now.Before(l.exp)
}
