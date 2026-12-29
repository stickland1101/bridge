// Package cascred defines CAS credential-owner registry and batch-window lease semantics.
package cascred

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrInvalidOwner = errors.New("invalid owner")

var ownerPrefixes = []string{"session:", "person:"}
var placeholderMarks = []string{"placeholder", "main-session", "tbd", "unknown", "todo"}

// ValidOwner reports whether s is a named owner: session:<id> or person:<name>.
// Placeholders are rejected.
func ValidOwner(s string) bool {
	rest, ok := "", false
	for _, p := range ownerPrefixes {
		if strings.HasPrefix(s, p) {
			rest, ok = strings.TrimPrefix(s, p), true
		}
	}
	if !ok || strings.TrimSpace(rest) == "" {
		return false
	}
	low := strings.ToLower(rest)
	for _, bad := range placeholderMarks {
		if strings.Contains(low, bad) {
			return false
		}
	}
	return true
}

// Registry holds named credential owners with deadlines.
type Registry struct {
	mu     sync.Mutex
	owners map[string]time.Time
}

func NewRegistry() *Registry { return &Registry{owners: map[string]time.Time{}} }

func (r *Registry) Register(owner string, deadline time.Time) error {
	if !ValidOwner(owner) {
		return ErrInvalidOwner
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.owners[owner] = deadline
	return nil
}

func (r *Registry) Registered(owner string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.owners[owner]
	return ok && now.Before(d)
}

func (r *Registry) Owners() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.owners))
	for o := range r.owners {
		out = append(out, o)
	}
	sort.Strings(out)
	return out
}

// Window is a single-holder CAS batch window lease.
type Window struct {
	mu      sync.Mutex
	reg     *Registry
	holder  string
	expires time.Time
}

func NewWindow(reg *Registry) *Window { return &Window{reg: reg} }

// Acquire grants the window to a registered owner when free, expired, or already held by them.
func (w *Window) Acquire(owner string, now time.Time, ttl time.Duration) bool {
	if ttl <= 0 || !w.reg.Registered(owner, now) {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holder != "" && w.holder != owner && now.Before(w.expires) {
		return false
	}
	w.holder = owner
	w.expires = now.Add(ttl)
	return true
}

func (w *Window) Release(owner string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holder != owner || owner == "" {
		return false
	}
	w.holder = ""
	w.expires = time.Time{}
	return true
}

func (w *Window) Holder(now time.Time) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holder == "" || !now.Before(w.expires) {
		return "", false
	}
	return w.holder, true
}
