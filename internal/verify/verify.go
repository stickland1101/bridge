package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

type State string

const (
	Deliverable State = "deliverable"
	Blocked     State = "blocked"
	Unverified  State = "unverified"
)

type Registry struct {
	mu   sync.Mutex
	seen map[string]string
}

func NewRegistry() *Registry { return &Registry{seen: map[string]string{}} }
func (r *Registry) Register(content string) (string, bool) {
	h := sha256.Sum256([]byte(content))
	id := hex.EncodeToString(h[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.seen[id]; ok {
		return id, true
	}
	r.seen[id] = content
	return id, false
}

type Evidence struct {
	RunSuccess, Manifest200, DigestMatch, ExplicitFail, Warn bool
	L2, L3                                                   string
}

func Judge(e Evidence) State {
	if e.ExplicitFail {
		return Blocked
	}
	if !(e.RunSuccess && e.Manifest200 && e.DigestMatch && e.L2 != "" && e.L3 != "") {
		return Unverified
	}
	if e.Warn {
		return Unverified
	}
	return Deliverable
}

type Shadow struct{ Samples, FalseBlock int }

func (s *Shadow) Record(fb bool) {
	s.Samples++
	if fb {
		s.FalseBlock++
	}
}
func (s Shadow) Ready() bool { return s.Samples >= 20 && s.FalseBlock == 0 }
