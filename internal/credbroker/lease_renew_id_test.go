package credbroker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Fail-first regression for the one-shot resign self-chain: /v1/lease/renew
// returns id but LeaseSession.Renew kept Cap.ID empty, so `bridge cred lease
// renew` emitted {"id":""} and colab-lab could not tell the issued capability
// id from an empty field.
func TestLeaseSessionRenewAdoptsID(t *testing.T) {
	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/lease/renew" {
			t.Errorf("path=%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cap-renewed", "expires_at": now.Add(10 * time.Minute),
			"max_expires_at": now.Add(time.Hour), "renew_count": 3, "max_renews": 8,
		})
	}))
	defer srv.Close()
	c := &LeaseClient{base: srv.URL, hc: srv.Client()}
	sess := &LeaseSession{
		Client: c, Token: "cbt_fixture0123456789abcdef",
		TTL: 10 * time.Minute,
		Cap: &Capability{ID: "cap-old", Lease: "lease-1", Lane: "lane-1"},
	}
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if sess.Cap.ID != "cap-renewed" {
		t.Fatalf("Cap.ID=%q, want cap-renewed (renew response id was dropped)", sess.Cap.ID)
	}
	if sess.Cap.RenewCount != 3 {
		t.Fatalf("RenewCount=%d, want 3", sess.Cap.RenewCount)
	}
}
