package credbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestKeepAliveRevokesWhenRenewalStops proves the watcher does not simply exit
// when the coin flips: a refused renewal ends the lease immediately, on a
// detached context, instead of leaving the token alive until max_expires_at.
func TestKeepAliveRevokesWhenRenewalStops(t *testing.T) {
	var ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "renew-cap-reached"})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 0})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_test", TTL: time.Second,
		Cap: &Capability{ID: "cap-1", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	err := sess.KeepAlive(context.Background(), 10*time.Millisecond, nil)
	if err == nil {
		t.Fatal("a refused renewal must return an error")
	}
	if got := ends.Load(); got != 1 {
		t.Fatalf("lease end calls = %d, want 1", got)
	}
}

// logCollector is a goroutine-safe KeepAlive logf sink.
type logCollector struct {
	mu   sync.Mutex
	logs []string
}

func (l *logCollector) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.logs = append(l.logs, fmt.Sprintf(format, args...))
}

func (l *logCollector) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.logs {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// TestKeepAliveRenewTooSoonBacksOffWithoutRevoking is the regression test for
// the 2026-12-15 incident: a watcher tick landing inside the broker's renew
// interval (restarted/duplicated watcher, a racing one-shot host renew, or
// a few seconds of clock skew at the interval boundary) drew a transient
// 429 renew-too-soon, and the watcher treated it as fatal — revoking a
// perfectly valid lease and opening a credential gap until a new lease was
// bootstrapped. The watcher must instead back off for retry_after, retry,
// and succeed, revoking only on the clean lease end.
func TestKeepAliveRenewTooSoonBacksOffWithoutRevoking(t *testing.T) {
	var renews, succeeded atomic.Int64
	var mu sync.Mutex
	var endReasons []string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		if renews.Add(1) == 1 {
			// First attempt: inside the broker interval. Advertise a short
			// retry_after so the test stays fast; the real broker sends the
			// remaining interval (covered by the leasebootstrap tests).
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "renew-too-soon", "hint": "renewal arrived before the lease renew interval elapsed",
				"retry_after_s": 0.05,
			})
			return
		}
		succeeded.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"renew_count":    1, "max_renews": 4,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		var req leaseEndRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		endReasons = append(endReasons, req.Reason)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_test", TTL: time.Minute,
		Cap: &Capability{ID: "cap-1", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute), RenewIntervalS: 600},
	}
	logs := &logCollector{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.KeepAlive(ctx, 10*time.Millisecond, logs.logf) }()

	deadline := time.Now().Add(5 * time.Second)
	for succeeded.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("renewal never succeeded after backoff (attempts=%d)", renews.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Renewed well before the (fake) expiry, with the too-soon refusal
	// absorbed: exactly one retry, and no lease-renew-failed end.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clean lease end after too-soon backoff: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("KeepAlive did not stop after context cancel")
	}
	if got := renews.Load(); got < 2 {
		t.Fatalf("renew attempts = %d, want at least 2 (too-soon + one retry)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(endReasons) != 1 || endReasons[0] != "lease-end" {
		t.Fatalf("lease end reasons = %v, want exactly [lease-end] (too-soon must not revoke)", endReasons)
	}
	if !logs.contains("renewal too soon") {
		t.Fatalf("expected a too-soon backoff log line, got %v", logs.logs)
	}
	if logs.contains("revoked after renewal failure") {
		t.Fatalf("too-soon renewal must never log a revocation, got %v", logs.logs)
	}
}

// TestKeepAliveRevokesOnFatalRenewalRefusal pins the other half of the fix:
// genuinely dead leases (here: expired) still revoke immediately and return
// the refusal — only renew-too-soon is transient.
func TestKeepAliveRevokesOnFatalRenewalRefusal(t *testing.T) {
	var mu sync.Mutex
	var endReasons []string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "token-expired"})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		var req leaseEndRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		endReasons = append(endReasons, req.Reason)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_test", TTL: time.Second,
		Cap: &Capability{ID: "cap-1", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	logs := &logCollector{}
	err := sess.KeepAlive(context.Background(), 10*time.Millisecond, logs.logf)
	if !isClientCode(err, CodeTokenExpired) {
		t.Fatalf("expired renewal must surface as token-expired, got %v", err)
	}
	var le *LeaseClientError
	if errors.As(err, &le) && le.RetryAfter != 0 {
		t.Fatalf("fatal refusal must not carry a retry_after, got %s", le.RetryAfter)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(endReasons) != 1 || endReasons[0] != "lease-renew-failed" {
		t.Fatalf("lease end reasons = %v, want exactly [lease-renew-failed]", endReasons)
	}
	if !logs.contains("revoked after renewal failure") {
		t.Fatalf("expected the revocation log line for a fatal refusal, got %v", logs.logs)
	}
}

// TestKeepAliveDuplicateWatcherRefused pins the double-watcher guard: a
// second KeepAlive for the same token/lease/lane in one process must refuse
// immediately — without renewing (each success burns MaxRenews) and without
// ending the lease the first watcher owns. The first watcher uses an hour
// interval so its claim is registered but no tick fires; the duplicate must
// lose deterministically, then the owner ends cleanly on cancel.
func TestKeepAliveDuplicateWatcherRefusedWithoutRenewingOrRevoking(t *testing.T) {
	var renews, ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		renews.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"renew_count":    1, "max_renews": 4,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	newSess := func() *LeaseSession {
		return &LeaseSession{
			Client: newLeaseClientForURL(srv.URL, nil),
			Token:  "cbt_test", TTL: time.Minute,
			Cap: &Capability{ID: "cap-1", Lease: "lease-1", Lane: "lane-1",
				ExpiresAt: time.Now().Add(time.Minute)},
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- newSess().KeepAlive(ctx, time.Hour, nil) }()
	time.Sleep(20 * time.Millisecond)

	logs := &logCollector{}
	err := newSess().KeepAlive(context.Background(), 10*time.Millisecond, logs.logf)
	if err == nil || !strings.Contains(err.Error(), "duplicate lease watcher") {
		t.Fatalf("duplicate watcher err = %v, want duplicate-lease-watcher refusal", err)
	}
	if !logs.contains("duplicate watcher") {
		t.Fatalf("expected duplicate-watcher log line, got %v", logs.logs)
	}
	if got := renews.Load(); got != 0 {
		t.Fatalf("duplicate watcher renewed %d times, want 0 (MaxRenews protected)", got)
	}
	if got := ends.Load(); got != 0 {
		t.Fatalf("duplicate watcher ended the lease %d times, want 0 (owner still running)", got)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("owner clean end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner KeepAlive did not stop after cancel")
	}
	if got := ends.Load(); got != 1 {
		t.Fatalf("owner end calls = %d, want exactly 1 (lease-end by owner)", got)
	}
}

// TestLeaseWatcherKeyIsPerLeaseLane pins the single-flight granularity: the
// renewal budget belongs to the lease/lane resource, so rival handles for the
// same lease/lane share a key even with different tokens/ids, while another
// lane (its own capability and budget) stays independent. An unknown lease
// falls back to the handle identity.
func TestLeaseWatcherKeyIsPerLeaseLane(t *testing.T) {
	sess := func(token, id, lease, lane string) *LeaseSession {
		return &LeaseSession{Token: token, Cap: &Capability{ID: id, Lease: lease, Lane: lane}}
	}
	a := sess("cbt_a", "cap-a", "lease-1", "lane-1")
	b := sess("cbt_b", "cap-b", "lease-1", "lane-1")
	if leaseWatcherKey(a) != leaseWatcherKey(b) {
		t.Fatalf("rival handles on one lease/lane must share a watcher key: %q vs %q",
			leaseWatcherKey(a), leaseWatcherKey(b))
	}
	c := sess("cbt_c", "cap-c", "lease-1", "lane-2")
	if leaseWatcherKey(a) == leaseWatcherKey(c) {
		t.Fatalf("different lanes must not share a watcher key: %q", leaseWatcherKey(a))
	}
	d := sess("cbt_d", "cap-d", "", "")
	e := sess("cbt_e", "cap-e", "", "")
	if leaseWatcherKey(d) == leaseWatcherKey(e) {
		t.Fatalf("unknown lease must fall back to handle identity: %q", leaseWatcherKey(d))
	}
}

// TestKeepAliveRivalWatcherOnSameLeaseRefused covers the case the handle-level
// key missed: two watchers independently bootstrapped for the same lease/lane
// carry different tokens and ids, but they renew the same lease record and
// spend the same MaxRenews budget. The second must be refused with
// ErrDuplicateLeaseWatcher, must never reach the broker, and must not end the
// lease the first watcher owns.
func TestKeepAliveRivalWatcherOnSameLeaseRefused(t *testing.T) {
	var mu sync.Mutex
	renews := map[string]int{}
	var ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		var req leaseRenewRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		renews[req.Token]++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-owner", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"renew_count":    1, "max_renews": 4,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	newSess := func(token, id string) *LeaseSession {
		return &LeaseSession{
			Client: newLeaseClientForURL(srv.URL, nil),
			Token:  token, TTL: time.Minute,
			Cap: &Capability{ID: id, Lease: "lease-1", Lane: "lane-1",
				ExpiresAt: time.Now().Add(time.Minute)},
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- newSess("cbt_owner", "cap-owner").KeepAlive(ctx, 10*time.Millisecond, nil) }()

	// Wait until the owner proved it is the renewing watcher.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := renews["cbt_owner"]
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owner watcher never renewed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Bounded context so a missing guard fails the test instead of hanging.
	rivalCtx, rivalCancel := context.WithTimeout(context.Background(), time.Second)
	defer rivalCancel()
	err := newSess("cbt_rival", "cap-rival").KeepAlive(rivalCtx, time.Hour, nil)
	if !errors.Is(err, ErrDuplicateLeaseWatcher) {
		t.Fatalf("rival watcher err = %v, want ErrDuplicateLeaseWatcher", err)
	}
	mu.Lock()
	rivalRenews := renews["cbt_rival"]
	mu.Unlock()
	if rivalRenews != 0 {
		t.Fatalf("rival watcher renewed %d times, want 0 (MaxRenews protected)", rivalRenews)
	}
	if got := ends.Load(); got != 0 {
		t.Fatalf("rival watcher ended the lease %d times, want 0", got)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("owner clean end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner KeepAlive did not stop after cancel")
	}
}

// TestKeepAliveRenewWritebackRetriesWithBackoff pins the env-file writeback
// contract on renewal: a persistence failure is logged explicitly and retried
// with backoff without revoking the lease or stopping the renewal loop.
func TestKeepAliveRenewWritebackRetriesWithBackoff(t *testing.T) {
	var renews, ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, _ *http.Request) {
		n := renews.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"renew_count":    n, "max_renews": 8,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, _ *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_test", TTL: time.Minute,
		Cap: &Capability{ID: "cap-1", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	var calls atomic.Int64
	logs := &logCollector{}
	onRenew := func() error {
		if calls.Add(1) <= 2 {
			return errors.New("disk full")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.KeepAliveWithRenew(ctx, 10*time.Millisecond, logs.logf, onRenew) }()

	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 3 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("writeback retries = %d, want at least 3 (logs=%v)", calls.Load(), logs.logs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clean lease end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("KeepAlive did not stop after cancel")
	}
	if got := ends.Load(); got != 1 {
		t.Fatalf("end calls = %d, want 1", got)
	}
	if got := renews.Load(); got < 2 {
		t.Fatalf("renews = %d, want renewal loop to continue during writeback retries", got)
	}
	if !logs.contains("env writeback failed: disk full (retrying in") {
		t.Fatalf("expected explicit writeback failure+backoff log, got %v", logs.logs)
	}
	if !logs.contains("env writeback recovered") {
		t.Fatalf("expected writeback recovery log, got %v", logs.logs)
	}
	if logs.contains("revoked after renewal failure") {
		t.Fatalf("writeback failure must not revoke the lease, got %v", logs.logs)
	}
}
