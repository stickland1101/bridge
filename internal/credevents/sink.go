package credevents

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Sink is the broker-side write path into cred_events/cred_capabilities with a
// local spool fallback. When bridge.db is unreachable (standalone broker with
// no DB peer, transient busy/locked, read-only volume, ...) rows are appended
// to a 0600 JSONL spool with fsync; the next successful write or Flush replays
// them idempotently, so an audit row is never silently dropped.
type Sink struct {
	mu      sync.Mutex
	opts    Options
	store   *Store
	spool   string
	lastErr string
	spooled int64
	now     func() time.Time
	closed  bool
}

type spoolEntry struct {
	Version    int               `json:"v"`
	Type       string            `json:"type"` // "event" | "capability"
	SpooledMS  int64             `json:"spooled_ms"`
	Event      *Event            `json:"event,omitempty"`
	Capability *CapabilityRecord `json:"capability,omitempty"`
}

// OpenSink opens the DB if possible and always returns a usable sink. A DB
// open failure degrades to the local spool instead of failing broker startup.
func OpenSink(opts Options) *Sink {
	opts = normalizeOptions(opts)
	if strings.TrimSpace(opts.Spool) == "" {
		if v := strings.TrimSpace(os.Getenv("BRIDGE_CRED_EVENTS_SPOOL")); v != "" {
			opts.Spool = v
		} else {
			opts.Spool = filepath.Join(filepath.Dir(opts.Path), "cred-events-spool.jsonl")
		}
	}
	s := &Sink{opts: opts, spool: opts.Spool, now: opts.Now}
	st, err := Open(context.Background(), opts)
	if err != nil {
		s.lastErr = err.Error()
	} else {
		s.store = st
	}
	return s
}

func (s *Sink) ensureStoreLocked() error {
	if s.store != nil {
		return nil
	}
	st, err := Open(context.Background(), s.opts)
	if err != nil {
		s.lastErr = err.Error()
		return err
	}
	s.store = st
	s.lastErr = ""
	return nil
}

func (s *Sink) ensureSpoolDirLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.spool), 0o700); err != nil {
		return fmt.Errorf("credevents: spool dir: %w", err)
	}
	return nil
}

func (s *Sink) appendSpoolLocked(e spoolEntry) error {
	if err := s.ensureSpoolDirLocked(); err != nil {
		return err
	}
	e.Version = 1
	e.SpooledMS = s.now().UTC().UnixMilli()
	raw, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("credevents: marshal spool: %w", err)
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(s.spool, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("credevents: open spool: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("credevents: write spool: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("credevents: sync spool: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("credevents: close spool: %w", err)
	}
	_ = os.Chmod(s.spool, 0o600)
	s.spooled++
	s.lastErr = "spooled"
	return nil
}

func copyEvent(e Event) Event {
	return e
}

// WriteEvent appends one audit event. It tries the DB first (flushing any
// pending spool), and falls back to the local spool on any DB failure.
func (s *Sink) WriteEvent(ctx context.Context, e Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.TS == 0 {
		e.TS = s.now().UTC().UnixMilli()
	}
	if e.EventID == "" {
		e.EventID = newID()
	}
	if e.MetadataJSON == "" {
		e.MetadataJSON = "{}"
	}
	if err := cleanEvent(&e); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("credevents: sink closed")
	}
	if err := s.ensureStoreLocked(); err == nil {
		if _, ferr := s.flushLocked(ctx); ferr == nil {
			if _, werr := s.store.AppendEvent(ctx, e); werr == nil {
				return nil
			} else {
				s.lastErr = werr.Error()
				s.dropStoreLocked()
			}
		}
	}
	ev := copyEvent(e)
	if err := s.appendSpoolLocked(spoolEntry{Type: "event", Event: &ev}); err != nil {
		s.lastErr = err.Error()
		return fmt.Errorf("credevents: db and spool both unavailable: %w", err)
	}
	return nil
}

// WriteCapability upserts current capability metadata, spooling on DB failure.
func (s *Sink) WriteCapability(ctx context.Context, c CapabilityRecord) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("%w: capability_id required", ErrInvalid)
	}
	if c.UpdatedAtMS == 0 {
		c.UpdatedAtMS = s.now().UTC().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("credevents: sink closed")
	}
	if err := s.ensureStoreLocked(); err == nil {
		if _, ferr := s.flushLocked(ctx); ferr == nil {
			if err := s.store.UpsertCapability(ctx, c); err == nil {
				return nil
			} else {
				s.lastErr = err.Error()
				s.dropStoreLocked()
			}
		}
	}
	cp := c
	if err := s.appendSpoolLocked(spoolEntry{Type: "capability", Capability: &cp}); err != nil {
		s.lastErr = err.Error()
		return fmt.Errorf("credevents: capability db and spool both unavailable: %w", err)
	}
	return nil
}

func (s *Sink) dropStoreLocked() {
	if s.store != nil {
		_ = s.store.Close()
		s.store = nil
	}
}

// Flush replays pending spool rows into the DB. It keeps any rows that cannot
// be applied yet so a later retry can finish; already-applied rows are removed
// atomically (rewrite temp + rename, 0600).
func (s *Sink) Flush(ctx context.Context) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, fmt.Errorf("credevents: sink closed")
	}
	if err := s.ensureStoreLocked(); err != nil {
		return 0, err
	}
	return s.flushLocked(ctx)
}

func (s *Sink) flushLocked(ctx context.Context) (int, error) {
	if s.store == nil {
		return 0, fmt.Errorf("credevents: store unavailable")
	}
	f, err := os.Open(s.spool)
	if os.IsNotExist(err) {
		s.spooled = 0
		return 0, nil
	}
	if err != nil {
		s.lastErr = err.Error()
		return 0, fmt.Errorf("credevents: open spool: %w", err)
	}
	lines := make([]string, 0, 64)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	serr := sc.Err()
	_ = f.Close()
	if serr != nil {
		s.lastErr = serr.Error()
		return 0, fmt.Errorf("credevents: scan spool: %w", serr)
	}
	applied := 0
	consumed := 0
	var applyErr error
	for i, line := range lines {
		var row spoolEntry
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			applyErr = fmt.Errorf("credevents: parse spool row %d: %w", i, err)
			break
		}
		switch row.Type {
		case "event":
			if row.Event == nil {
				continue
			}
			if _, err := s.store.AppendEvent(ctx, *row.Event); err != nil {
				applyErr = err
			}
		case "capability":
			if row.Capability == nil {
				continue
			}
			if err := s.store.UpsertCapability(ctx, *row.Capability); err != nil {
				applyErr = err
			}
		default:
			applyErr = fmt.Errorf("credevents: unknown spool row type %q", row.Type)
		}
		if applyErr != nil {
			s.lastErr = applyErr.Error()
			break
		}
		applied++
		consumed++
	}
	if applyErr != nil {
		// Keep unconsumed rows (including the failed one) for the next retry.
		remaining := lines[consumed:]
		if err := s.rewriteSpoolLocked(remaining); err != nil {
			return applied, fmt.Errorf("%v (and spool rewrite failed: %w)", applyErr, err)
		}
		s.spooled = int64(len(remaining))
		return applied, applyErr
	}
	if err := os.Remove(s.spool); err != nil && !os.IsNotExist(err) {
		return applied, fmt.Errorf("credevents: remove spool: %w", err)
	}
	s.spooled = 0
	s.lastErr = ""
	return applied, nil
}

func (s *Sink) rewriteSpoolLocked(lines []string) error {
	if len(lines) == 0 {
		if err := os.Remove(s.spool); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := s.ensureSpoolDirLocked(); err != nil {
		return err
	}
	tmp := s.spool + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, line := range lines {
		if _, err := w.WriteString(line + "\n"); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.spool); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// StartReplay runs a background spool replay loop until ctx is cancelled.
// Callers (cmd/cred-broker) use it so buffered rows reach the DB even if no
// new audit event arrives after the DB peer recovers.
func (s *Sink) StartReplay(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_, _ = s.Flush(ctx)
			}
		}
	}()
}

// Store returns the underlying store (nil while degraded to spool).
func (s *Sink) Store() *Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

// SpoolPath returns the local audit spool path.
func (s *Sink) SpoolPath() string { return s.spool }

// Health reports DB/spool state for logs and dash.
func (s *Sink) Health() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{
		"db_path":      s.opts.Path,
		"spool_path":   s.spool,
		"db_available": s.store != nil && s.store.degraded == "",
		"spooled":      s.spooled,
	}
	if s.lastErr != "" {
		out["last_error"] = s.lastErr
	}
	if _, err := os.Stat(s.spool); err == nil {
		out["spool_present"] = true
	}
	if s.store != nil {
		if d := s.store.DegradedReason(); d != "" {
			out["degraded_reason"] = d
		}
	}
	return out
}

// Close closes the underlying store.
func (s *Sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.store != nil {
		err := s.store.Close()
		s.store = nil
		return err
	}
	return nil
}

// withSecretStore serializes secret mutations with the sink's DB handle. Unlike
// audit events, encrypted secrets are never spooled: a failed DB transaction
// returns an error instead of pretending the mutation happened.
func (s *Sink) withSecretStore(fn func(*Store) error) error {
	if s == nil {
		return fmt.Errorf("credevents: nil sink")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("credevents: sink closed")
	}
	if err := s.ensureStoreLocked(); err != nil {
		return err
	}
	if err := fn(s.store); err != nil {
		s.lastErr = err.Error()
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalid) {
			s.dropStoreLocked()
		}
		return err
	}
	s.lastErr = ""
	return nil
}

// LoadSecrets reads the encrypted keystore rows from bridge.db.
func (s *Sink) LoadSecrets(ctx context.Context) ([]SecretRow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var out []SecretRow
	err := s.withSecretStore(func(st *Store) error {
		var err error
		out, err = st.LoadSecrets(ctx)
		return err
	})
	return out, err
}

// UpsertSecretWithEvent stores one encrypted entry + audit atomically.
func (s *Sink) UpsertSecretWithEvent(ctx context.Context, rec SecretRow, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.withSecretStore(func(st *Store) error {
		return st.UpsertSecretWithEvent(ctx, rec, ev)
	})
}

// ImportSecretsWithEvent stores imported encrypted entries + audit atomically.
func (s *Sink) ImportSecretsWithEvent(ctx context.Context, recs []SecretRow, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.withSecretStore(func(st *Store) error {
		return st.ImportSecretsWithEvent(ctx, recs, ev)
	})
}

// DeleteSecretWithEvent deletes one encrypted entry + audit atomically.
func (s *Sink) DeleteSecretWithEvent(ctx context.Context, name string, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.withSecretStore(func(st *Store) error {
		return st.DeleteSecretWithEvent(ctx, name, ev)
	})
}
