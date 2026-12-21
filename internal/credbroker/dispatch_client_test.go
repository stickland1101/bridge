package credbroker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestAdminClientRenewLeaseTooSoonBacksOffAndRetries covers the dispatch
// plane half of the 2026-12-15 renew-too-soon incident: AdminClient.renewLease
// used to flatten the broker's 429 into an opaque "admin status" string,
// dropping Retry-After / retry_after_s, so no caller could back off. It must
// now parse the hint, wait it out, retry, and succeed — revoking nothing.
func TestAdminClientRenewLeaseTooSoonBacksOffAndRetries(t *testing.T) {
	var attempts, revokes atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/derive", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "cbt_child", "id": "cap-child",
			"expires_at":     time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"repo":           "stickland1101/bridge", "lane": "lane-1",
			"lease": "lease-1", "backend": "colab", "kind": "git", "derived_from": "cap-parent",
		})
	})
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "renew-too-soon", "hint": "renewal arrived before the lease renew interval elapsed",
				"retry_after_s": 0.05,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-child", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"renew_count": 1,
		})
	})
	mux.HandleFunc("/v1/capability/revoke", func(w http.ResponseWriter, r *http.Request) {
		revokes.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newAdminClientForURL(srv.URL, nil)
	h, err := c.DeriveFromLease(context.Background(), "cbt_parent", DispatchSpec{
		Trace: "trace-1", Lane: "lane-1", Lease: "lease-1", Backend: "colab", Repo: "stickland1101/bridge.git",
	})
	if err != nil {
		t.Fatalf("DeriveFromLease: %v", err)
	}
	start := time.Now()
	got, err := h.Renew(time.Minute)
	if err != nil {
		t.Fatalf("Renew after too-soon backoff: %v", err)
	}
	if got.RenewCount != 1 || got.ID != "cap-child" {
		t.Fatalf("unexpected Renewed: %+v", got)
	}
	if n := attempts.Load(); n != 2 {
		t.Fatalf("renew attempts = %d, want 2 (too-soon + retry)", n)
	}
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Fatalf("renew returned after %s; retry_after=0.05s hint was not waited out", elapsed)
	}
	if n := revokes.Load(); n != 0 {
		t.Fatalf("too-soon renewal must never revoke, got %d revocations", n)
	}
}

// TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint pins the bound:
// after maxLeaseRenewTooSoonRetries waits the typed refusal surfaces with
// its hint intact, so a heartbeat caller can schedule around it (and must
// not revoke on it). The body retry_after_s wins over the header.
func TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint(t *testing.T) {
	var attempts atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "renew-too-soon", "retry_after_s": 0.01,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newAdminClientForURL(srv.URL, nil)
	_, err := c.renewLease(context.Background(), "cbt_child", "lease-1", "lane-1", time.Minute)
	if !IsRenewTooSoon(err) {
		t.Fatalf("exhausted too-soon must surface as IsRenewTooSoon, got %v", err)
	}
	if got := RenewTooSoonRetryAfter(err); got != 10*time.Millisecond {
		t.Fatalf("RetryAfter = %s, want 10ms (retry_after_s body wins over Retry-After header)", got)
	}
	if n := attempts.Load(); n != 1+maxLeaseRenewTooSoonRetries {
		t.Fatalf("renew attempts = %d, want %d (initial + bounded retries)", n, 1+maxLeaseRenewTooSoonRetries)
	}
}

// TestAdminClientRenewLeaseFatalSurfacesImmediately pins the other half:
// a genuine refusal (token-expired) is not retried, carries no retry hint,
// and is not IsRenewTooSoon — the caller keeps its fatal/revoke decision.
func TestAdminClientRenewLeaseFatalSurfacesImmediately(t *testing.T) {
	var attempts, revokes atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "token-expired"})
	})
	mux.HandleFunc("/v1/capability/revoke", func(w http.ResponseWriter, r *http.Request) {
		revokes.Add(1)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newAdminClientForURL(srv.URL, nil)
	_, err := c.renewLease(context.Background(), "cbt_child", "lease-1", "lane-1", time.Minute)
	if err == nil {
		t.Fatal("fatal refusal must return an error")
	}
	if IsRenewTooSoon(err) {
		t.Fatalf("token-expired must not classify as too-soon: %v", err)
	}
	var le *LeaseClientError
	if !errors.As(err, &le) || le.Code != CodeTokenExpired || le.Status != http.StatusUnauthorized {
		t.Fatalf("fatal refusal = %v, want typed token-expired/401", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("fatal refusal retried %d times, want exactly 1 attempt", n)
	}
	if n := revokes.Load(); n != 0 {
		t.Fatalf("renewLease itself must never revoke, got %d", n)
	}
}

// TestParseLeaseDenialRetryAfterSources covers both hint wirings the broker
// sends since the too-soon fix: the retry_after_s body field (precise,
// fractional) and the Retry-After header fallback (whole seconds).
func TestParseLeaseDenialRetryAfterSources(t *testing.T) {
	hdr := http.Header{}
	hdr.Set("Retry-After", "7")
	le := parseLeaseDenial(http.StatusTooManyRequests, hdr,
		[]byte(`{"code":"renew-too-soon","hint":"too soon"}`))
	if le.RetryAfter != 7*time.Second {
		t.Fatalf("header-only RetryAfter = %s, want 7s", le.RetryAfter)
	}
	le = parseLeaseDenial(http.StatusTooManyRequests, hdr,
		[]byte(`{"code":"renew-too-soon","retry_after":0.25}`))
	if le.RetryAfter != 250*time.Millisecond {
		t.Fatalf("retry_after alias RetryAfter = %s, want 250ms", le.RetryAfter)
	}
	if !strings.Contains(le.Error(), "retry_after=250ms") {
		t.Fatalf("error string must carry the hint for logs, got %q", le.Error())
	}
}

func TestAdminClientDeriveFromLeaseUsesParentBinding(t *testing.T) {
	parent := capabilityBinding{Repo: "stickland1101/bridge.git", Lane: "lane-parent", Lease: "lease-cred-prod", Backend: "pi-remote", Kind: KindGit}
	var derives atomic.Int64
	requests := make(chan leaseDeriveRequest, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/capability/self", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(capabilitySelfResponse{
			ID: "cap-parent", Kind: parent.Kind, Repo: parent.Repo, Lane: parent.Lane,
			Lease: parent.Lease, Backend: parent.Backend, Status: StatusActive,
		})
	})
	mux.HandleFunc("/v1/lease/derive", func(w http.ResponseWriter, r *http.Request) {
		derives.Add(1)
		var req leaseDeriveRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- req
		_ = json.NewEncoder(w).Encode(leaseDeriveResponse{
			Token: "cbt_child", ID: "cap-child", ExpiresAt: time.Now().Add(time.Hour),
			MaxExpiresAt: time.Now().Add(2 * time.Hour), DerivedFrom: "cap-parent",
			capabilityBinding: capabilityBinding{Repo: req.Repo, Lane: req.Lane, Lease: parent.Lease, Backend: parent.Backend, Kind: KindGit},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newAdminClientForURL(srv.URL, nil)
	if _, err := c.DeriveFromLease(context.Background(), "cbt_parent", DispatchSpec{
		Trace: "tr-1", Lane: "lane-child", Repo: parent.Repo,
	}); err != nil {
		t.Fatalf("DeriveFromLease with an empty lease/backend: %v", err)
	}
	if got := <-requests; got.Lease != parent.Lease || got.Backend != parent.Backend {
		t.Fatalf("derive request did not use the parent binding: %+v", got)
	}

	// A partially declared mismatch is refused locally, before any derive.
	_, err := c.DeriveFromLease(context.Background(), "cbt_parent", DispatchSpec{
		Trace: "tr-2", Lane: "lane-child", Repo: parent.Repo, Lease: "other-lease",
	})
	if !isDenialCode(err, CodeLeaseMismatch) {
		t.Fatalf("partial lease mismatch = %v, want %s", err, CodeLeaseMismatch)
	}
	if n := derives.Load(); n != 1 {
		t.Fatalf("derive calls = %d, want 1 (mismatch must not reach the broker)", n)
	}
}

func TestAdminClientDeriveFromLeaseSendsRepoBinding(t *testing.T) {
	requests := make(chan leaseDeriveRequest, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/derive", func(w http.ResponseWriter, r *http.Request) {
		var req leaseDeriveRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- req
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "cbt_child_repo", "id": "cap-child-repo",
			"expires_at":     time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"max_expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"repo":           req.Repo, "lane": "lane-b",
			"lease": "lease-1", "backend": "colab", "kind": "git", "derived_from": "cap-parent",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newAdminClientForURL(srv.URL, nil)
	h, err := c.DeriveFromLease(context.Background(), "cbt_parent", DispatchSpec{
		Trace: "trace-1", Lane: "lane-b", Lease: "lease-1", Backend: "colab",
		Repo: "stickland1101/colab-lab.git",
	})
	if err != nil {
		t.Fatalf("DeriveFromLease: %v", err)
	}
	if got := <-requests; got.Repo != "stickland1101/colab-lab.git" || got.Lane != "lane-b" ||
		got.Lease != "lease-1" || got.Backend != "colab" || got.Kind != KindGit {
		t.Fatal("derive request lost admitted coordinates or declared repo and kind")
	}
	if h.Repo != "stickland1101/colab-lab.git" {
		t.Fatalf("handle repo = %q, want declared binding", h.Repo)
	}
}

// productionRenewTooSoonFixture is the verbatim wire shape emitted by the
// broker's writeDenial for a renew-too-soon refusal: 429, Content-Type
// application/json, Cache-Control no-store, Retry-After (ceil seconds), and a
// JSON body with sorted map keys including the precise retry_after_s. The
// dispatch renewal path must parse this exact shape, not just synthetic
// one-field JSON.
const productionRenewTooSoonFixture = `{"code":"renew-too-soon","entry":"","hint":"renewal arrived before the lease renew interval elapsed","op":"","retry_after_s":29.84,"scope":"30s"}` + "\n"

func TestAdminClientRenewLeaseProductionRenewTooSoonFixture(t *testing.T) {
	var attempts, revokes atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lease/renew", func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(productionRenewTooSoonFixture))
	})
	mux.HandleFunc("/v1/capability/revoke", func(w http.ResponseWriter, r *http.Request) {
		revokes.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Parse the raw fixture through the shared parser: body retry_after_s wins
	// over the whole-second header and keeps millisecond precision.
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/json")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Retry-After", "30")
	le := parseLeaseDenial(http.StatusTooManyRequests, hdr, []byte(productionRenewTooSoonFixture))
	if le.Code != CodeRenewTooSoon {
		t.Fatalf("fixture code = %q, want %s", le.Code, CodeRenewTooSoon)
	}
	if le.Message != "renewal arrived before the lease renew interval elapsed" {
		t.Fatalf("fixture hint = %q", le.Message)
	}
	want := 29840 * time.Millisecond
	if le.RetryAfter < want || le.RetryAfter > want+time.Millisecond {
		t.Fatalf("fixture RetryAfter = %s, want ~%s (header 30s must not win)", le.RetryAfter, want)
	}

	// The admin client surfaces the fixture as the typed too-soon refusal and
	// begins waiting for the advertised 29.84s instead of failing opaquely.
	c := newAdminClientForURL(srv.URL, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.renewLease(ctx, "cbt_child", "lease-1", "lane-1", time.Minute)
	if !IsRenewTooSoon(err) {
		t.Fatalf("production fixture renew err = %v, want IsRenewTooSoon", err)
	}
	if got := RenewTooSoonRetryAfter(err); got < want || got > want+time.Millisecond {
		t.Fatalf("production fixture client RetryAfter = %s, want ~%s", got, want)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("renew attempts = %d, want 1 (waiting on the 29.84s fixture, cancelled)", got)
	}
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("renewLease returned before waiting on the fixture hint: %s", elapsed)
	}
	if got := revokes.Load(); got != 0 {
		t.Fatalf("renew-too-soon fixture must never revoke, got %d", got)
	}
}
