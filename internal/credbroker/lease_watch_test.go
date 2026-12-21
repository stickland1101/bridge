package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func postLeaseWatch(t *testing.T, base string, payload map[string]any) (int, http.Header, []byte) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(base+"/v1/lease/watch", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST /v1/lease/watch: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

type leaseWatchResponseBody struct {
	Epoch      int64     `json:"epoch"`
	ExpiresAt  time.Time `json:"expires_at"`
	RetryAfter float64   `json:"retry_after_s"`
	Code       string    `json:"code"`
	Hint       string    `json:"hint"`
}

// TestLeaseWatchSlotSingleOwnerAndRenewEpoch is the acceptance test for the
// cross-process/cross-host duplicate-watcher gap: the broker must own one
// lease+lane watcher slot, refuse a rival claim with duplicate-watcher and a
// retry hint, require the claimed epoch on watcher renewals, and let a
// released or expired slot be taken over. On current main the route does not
// exist (404), so a second watcher remains invisible to the broker and can
// keep burning the same MaxRenews budget.
func TestLeaseWatchSlotSingleOwnerAndRenewEpoch(t *testing.T) {
	f := newLeaseFixture(t, true)
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	now := start
	f.store.SetClock(func() time.Time { return now })

	spec := leaseTestSpec()
	spec.Lease = "lease-watch"
	spec.Lane = "lane-watch"
	spec.TTL = 10 * time.Minute
	spec.MaxTTL = 30 * time.Minute
	spec.RenewInterval = time.Minute
	spec.MaxRenews = 6
	owner, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	rival, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}

	// First watcher claims the lease+lane slot.
	status, _, body := postLeaseWatch(t, f.admin.URL, map[string]any{
		"token": owner.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "watcher-a", "action": "claim", "ttl_s": 30,
	})
	if status != http.StatusOK {
		t.Fatalf("owner claim status = %d body=%s, want 200", status, body)
	}
	var claimed leaseWatchResponseBody
	if err := json.Unmarshal(body, &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.Epoch == 0 {
		t.Fatalf("owner claim returned epoch=0 body=%s", body)
	}
	if !claimed.ExpiresAt.After(now) {
		t.Fatalf("owner claim expires_at=%s, want after %s", claimed.ExpiresAt, now)
	}

	// A rival capability for the same lease/lane is refused while the slot is
	// live, with the advertised wait so it can back off instead of burning
	// MaxRenews.
	status, hdr, body := postLeaseWatch(t, f.admin.URL, map[string]any{
		"token": rival.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "watcher-b", "action": "claim", "ttl_s": 30,
	})
	if status != http.StatusTooManyRequests {
		t.Fatalf("rival claim status = %d body=%s, want 429", status, body)
	}
	var refused leaseWatchResponseBody
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatal(err)
	}
	if refused.Code != "duplicate-watcher" {
		t.Fatalf("rival claim code = %q body=%s, want duplicate-watcher", refused.Code, body)
	}
	if refused.RetryAfter <= 0 || hdr.Get("Retry-After") == "" {
		t.Fatalf("rival claim must carry retry_after_s and Retry-After header, body=%s headers=%v", body, hdr)
	}

	// Refresh by the owner keeps the same epoch and extends the slot.
	now = now.Add(20 * time.Second)
	status, _, body = postLeaseWatch(t, f.admin.URL, map[string]any{
		"token": owner.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "watcher-a", "action": "refresh", "epoch": claimed.Epoch, "ttl_s": 30,
	})
	if status != http.StatusOK {
		t.Fatalf("owner refresh status = %d body=%s, want 200", status, body)
	}
	var refreshed leaseWatchResponseBody
	if err := json.Unmarshal(body, &refreshed); err != nil {
		t.Fatal(err)
	}
	if refreshed.Epoch != claimed.Epoch {
		t.Fatalf("refresh epoch = %d, want %d", refreshed.Epoch, claimed.Epoch)
	}
	if !refreshed.ExpiresAt.After(claimed.ExpiresAt) {
		t.Fatalf("refresh expires_at = %s, want after %s", refreshed.ExpiresAt, claimed.ExpiresAt)
	}

	// Release frees the slot; a rival can then claim a newer epoch.
	status, _, body = postLeaseWatch(t, f.admin.URL, map[string]any{
		"token": owner.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "watcher-a", "action": "release", "epoch": claimed.Epoch,
	})
	if status != http.StatusOK {
		t.Fatalf("owner release status = %d body=%s, want 200", status, body)
	}
	status, _, body = postLeaseWatch(t, f.admin.URL, map[string]any{
		"token": rival.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "watcher-b", "action": "claim", "ttl_s": 60,
	})
	if status != http.StatusOK {
		t.Fatalf("claim after release status = %d body=%s, want 200", status, body)
	}
	var takeover leaseWatchResponseBody
	if err := json.Unmarshal(body, &takeover); err != nil {
		t.Fatal(err)
	}
	if takeover.Epoch <= claimed.Epoch {
		t.Fatalf("takeover epoch = %d, want > %d", takeover.Epoch, claimed.Epoch)
	}

	// The superseded owner's renewal carrying its old epoch must be refused
	// as watcher-superseded, without consuming a renewal.
	now = start.Add(2 * time.Minute)
	renewBody := map[string]any{
		"token": owner.Token, "lease": spec.Lease, "lane": spec.Lane,
		"ttl_s": 600, "watch_epoch": claimed.Epoch,
	}
	raw, _ := json.Marshal(renewBody)
	resp, err := http.Post(f.admin.URL+"/v1/lease/renew", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	rawResp, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stale-epoch renew status = %d body=%s, want 429", resp.StatusCode, rawResp)
	}
	var staleDenial struct {
		Code        string  `json:"code"`
		RetryAfterS float64 `json:"retry_after_s"`
	}
	if err := json.Unmarshal(rawResp, &staleDenial); err != nil {
		t.Fatal(err)
	}
	if staleDenial.Code != "watcher-superseded" || staleDenial.RetryAfterS <= 0 {
		t.Fatalf("stale-epoch renew body = %s, want code=watcher-superseded with retry_after_s", rawResp)
	}
	if rec, err := f.store.Lookup(owner.Token); err != nil || rec.RenewCount != 0 {
		t.Fatalf("stale owner renew_count=%v err=%v, want 0", rec, err)
	}

	// The current owner's renew with its epoch succeeds.
	renewBody = map[string]any{
		"token": rival.Token, "lease": spec.Lease, "lane": spec.Lane,
		"ttl_s": 600, "watch_epoch": takeover.Epoch,
	}
	raw, _ = json.Marshal(renewBody)
	resp, err = http.Post(f.admin.URL+"/v1/lease/renew", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	rawResp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("current-owner renew status = %d body=%s, want 200", resp.StatusCode, rawResp)
	}
	if rec, err := f.store.Lookup(rival.Token); err != nil || rec.RenewCount != 1 {
		t.Fatalf("current owner renew_count=%v err=%v, want 1", rec, err)
	}
}

// TestKeepAliveBrokerDuplicateWatcherRefused pins the client half of the
// broker watcher slot: when the broker says another host already owns the
// lease+lane slot, KeepAlive must stop as ErrDuplicateLeaseWatcher without
// renewing or revoking the owner's lease. On current main KeepAlive never
// calls /v1/lease/watch, so this scenario proceeds to renew and end.
func TestKeepAliveBrokerDuplicateWatcherRefused(t *testing.T) {
	var watches, renews, ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/watch", func(w http.ResponseWriter, r *http.Request) {
		watches.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "duplicate-watcher", "scope": "epoch=1", "hint": "another watcher already owns this lease lane",
			"retry_after_s": 1.25,
		})
	})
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

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_rival", TTL: time.Minute,
		Cap: &Capability{ID: "cap-rival", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	logs := &logCollector{}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := sess.KeepAlive(ctx, 10*time.Millisecond, logs.logf)
	if !errors.Is(err, ErrDuplicateLeaseWatcher) {
		t.Fatalf("broker duplicate watcher err = %v, want ErrDuplicateLeaseWatcher", err)
	}
	if !logs.contains("duplicate watcher") || !logs.contains("retry_after") {
		t.Fatalf("expected duplicate watcher log with retry_after, got %v", logs.logs)
	}
	if got := watches.Load(); got == 0 {
		t.Fatal("KeepAlive never claimed /v1/lease/watch")
	}
	if got := renews.Load(); got != 0 {
		t.Fatalf("duplicate watcher renewed %d times, want 0 (MaxRenews protected)", got)
	}
	if got := ends.Load(); got != 0 {
		t.Fatalf("duplicate watcher ended the owner lease %d times, want 0", got)
	}
	if !strings.Contains(err.Error(), "lease-1") {
		t.Fatalf("duplicate error should identify the lease, got %v", err)
	}
}

// TestKeepAliveAfterClaimHookNotRunOnBrokerDuplicate pins the ordering that
// lets cmd/cred-lease avoid touching the owner's env/token files: the
// onClaimed hook must not run when the broker refuses the watcher slot as a
// duplicate, and the broker duplicate must still not End the owner's lease.
func TestKeepAliveAfterClaimHookNotRunOnBrokerDuplicate(t *testing.T) {
	var ends atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/watch", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "duplicate-watcher", "scope": "epoch=1",
			"hint": "another watcher already owns this lease lane", "retry_after_s": 1.25,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_rival", TTL: time.Minute,
		Cap: &Capability{ID: "cap-rival", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	claimed := false
	err := sess.KeepAliveWithRenewAfterClaim(context.Background(), time.Minute, nil, nil, func() error {
		claimed = true
		return nil
	})
	if !errors.Is(err, ErrDuplicateLeaseWatcher) {
		t.Fatalf("err = %v, want ErrDuplicateLeaseWatcher", err)
	}
	if claimed {
		t.Fatal("onClaimed ran for a broker duplicate; owner env/token files would be clobbered")
	}
	if got := ends.Load(); got != 0 {
		t.Fatalf("duplicate watcher ended owner lease %d times, want 0", got)
	}
}

// TestKeepAliveWatcherSupersededStopsWithoutRevoking covers the epoch takeover
// path: when a broker slot expired and another host claimed it, the old
// watcher's renew returns watcher-superseded. It must stop (as duplicate) and
// must not End/revoke the lease the new owner is keeping alive, and it may
// release only its own stale slot (which broker refuses because epoch changed).
func TestKeepAliveWatcherSupersededStopsWithoutRevoking(t *testing.T) {
	var claims, renews, ends, releases atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/watch", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string `json:"action"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Action {
		case "release":
			releases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"released": true})
		default:
			claims.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"epoch": 1, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		}
	})
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		renews.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "watcher-superseded", "scope": "1", "hint": "watcher epoch is no longer current",
			"retry_after_s": 0.25,
		})
	})
	mux.HandleFunc("/v1/lease/end", func(w http.ResponseWriter, r *http.Request) {
		ends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sess := &LeaseSession{
		Client: newLeaseClientForURL(srv.URL, nil),
		Token:  "cbt_old", TTL: time.Minute,
		Cap: &Capability{ID: "cap-old", Lease: "lease-1", Lane: "lane-1",
			ExpiresAt: time.Now().Add(time.Minute)},
	}
	logs := &logCollector{}
	err := sess.KeepAlive(context.Background(), 10*time.Millisecond, logs.logf)
	if !errors.Is(err, ErrDuplicateLeaseWatcher) {
		t.Fatalf("superseded watcher err = %v, want ErrDuplicateLeaseWatcher", err)
	}
	if logs.contains("revoked after renewal failure") {
		t.Fatalf("superseded watcher must not revoke, got %v", logs.logs)
	}
	if got := claims.Load(); got != 1 {
		t.Fatalf("claim calls = %d, want 1", got)
	}
	if got := renews.Load(); got != 1 {
		t.Fatalf("renew calls = %d, want 1 (stop immediately after superseded)", got)
	}
	if got := ends.Load(); got != 0 {
		t.Fatalf("superseded watcher ended the lease %d times, want 0 (new owner active)", got)
	}
	if got := releases.Load(); got != 1 {
		t.Fatalf("superseded watcher release calls = %d, want 1 cleanup of its own stale slot", got)
	}
}
