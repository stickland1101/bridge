package featureflags

import (
	"context"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// FlagSource is the runtime read surface (direct DB read + event watermark).
type FlagSource interface {
	GetFlag(context.Context, string) (bridgedb.Flag, error)
	FlagEventVersion(context.Context) (int64, error)
}

type runtimeEntry struct {
	flag      bridgedb.Flag
	expiresAt time.Time
}

// Runtime caches resolved flags in process. Invalidate is called by writers in
// the same process; Refresh compares the durable flag_events watermark so a
// write from another process also invalidates. TTL is the bounded fallback.
type Runtime struct {
	src FlagSource
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	entries map[string]runtimeEntry
	version int64
	seen    bool
}

// NewRuntime builds a cache. ttl<=0 uses 30s.
func NewRuntime(src FlagSource, ttl time.Duration) *Runtime {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Runtime{src: src, ttl: ttl, now: time.Now, entries: map[string]runtimeEntry{}}
}

// Get returns a cached flag or reads it directly from the registry.
func (r *Runtime) Get(ctx context.Context, key string) (bridgedb.Flag, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries[key]; ok && r.now().Before(e.expiresAt) {
		return e.flag, nil
	}
	// Read the watermark before the row: a concurrent write after this point
	// leaves the cache stale only until Refresh sees the newer watermark, while
	// the opposite order could pin a stale row under a new watermark.
	if v, err := r.src.FlagEventVersion(ctx); err == nil {
		r.version, r.seen = v, true
	}
	f, err := r.src.GetFlag(ctx, key)
	if err != nil {
		return bridgedb.Flag{}, err
	}
	r.entries[key] = runtimeEntry{flag: f, expiresAt: r.now().Add(r.ttl)}
	return f, nil
}

// Invalidate drops one key (call after a local write).
func (r *Runtime) Invalidate(key string) {
	r.mu.Lock()
	delete(r.entries, key)
	r.mu.Unlock()
}

// InvalidateAll drops every cached flag.
func (r *Runtime) InvalidateAll() {
	r.mu.Lock()
	r.entries = map[string]runtimeEntry{}
	r.mu.Unlock()
}

// Refresh checks the durable event watermark and invalidates all entries when
// it moved. ok reports whether an invalidation happened.
func (r *Runtime) Refresh(ctx context.Context) (bool, error) {
	v, err := r.src.FlagEventVersion(ctx)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := r.seen && v != r.version
	r.version, r.seen = v, true
	if changed {
		r.entries = map[string]runtimeEntry{}
	}
	return changed, nil
}
