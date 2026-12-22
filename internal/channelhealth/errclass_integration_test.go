package channelhealth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// TestV2BadRequestNeverTripsBreaker pins the errclass 400 rule end-to-end:
// repeated 400s keep the breaker closed and the consecutive counter at zero.
func TestV2BadRequestNeverTripsBreaker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"bad_request","message":"caller bug"}}`)
	}))
	defer srv.Close()

	cfg := v2SingleConfig(srv.URL)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	opts := ProbeOptions{
		Now: func() time.Time { return now }, Lookup: testLookup("SECRET_400"),
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	}
	for i := 0; i < 3; i++ {
		rep, err := ProbeAll(cfg, statePath, opts)
		if err != nil {
			t.Fatal(err)
		}
		r := rep.Results[0]
		if r.Classification != ClassBadRequest {
			t.Fatalf("attempt %d classification=%s want %s: %+v", i, r.Classification, ClassBadRequest, r)
		}
		if r.State != CircuitClosed || r.ConsecutiveFailures != 0 || r.CooldownUntilMS != 0 {
			t.Fatalf("400 must never trip the breaker (attempt %d): %+v", i, r)
		}
		st, err := LoadState(statePath)
		if err != nil {
			t.Fatal(err)
		}
		cst := st.Channels["subq"]
		if cst.State != CircuitClosed || cst.ConsecutiveFailures != 0 || cst.CooldownUntilMS != 0 {
			t.Fatalf("persisted 400 state must stay closed/uncounted (attempt %d): %+v", i, cst)
		}
	}
}

// TestV2GatewayTimeoutBoundedRetry pins the 504 rule: one probe performs the
// bounded in-place retries (3 attempts total), then counts as a single
// consecutive failure; the second probe opens the breaker.
func TestV2GatewayTimeoutBoundedRetry(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, `{"error":{"code":"gateway_timeout"}}`)
	}))
	defer srv.Close()

	cfg := v2SingleConfig(srv.URL)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	now := time.Date(2026, 12, 23, 4, 10, 0, 0, time.UTC)
	opts := ProbeOptions{
		Now: func() time.Time { return now }, Lookup: testLookup("SECRET_504"),
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	}
	rep, err := ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Results[0]
	if r.Requests != 3 {
		t.Fatalf("504 bounded retry requests=%d want 3: %+v", r.Requests, r)
	}
	if r.Classification != ClassTimeout || r.State != CircuitClosed || r.ConsecutiveFailures != 1 {
		t.Fatalf("504 after bounded retry must count exactly one failure: %+v", r)
	}
	if requests != 3 {
		t.Fatalf("upstream requests=%d want 3", requests)
	}

	rep, err = ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	r = rep.Results[0]
	if r.State != CircuitOpen || r.ConsecutiveFailures != 2 {
		t.Fatalf("second 504 probe must open: %+v", r)
	}
}
