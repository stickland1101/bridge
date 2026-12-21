package credbroker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDispatchAndLeaseClientsRejectMismatchedBrokerBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*capabilityBinding)
	}{
		{"repo", func(b *capabilityBinding) { b.Repo = "owner/other" }},
		{"wildcard repo", func(b *capabilityBinding) { b.Repo = "owner/*" }},
		{"lane", func(b *capabilityBinding) { b.Lane = "another-lane" }},
		{"lease", func(b *capabilityBinding) { b.Lease = "another-lease" }},
		{"backend", func(b *capabilityBinding) { b.Backend = "another-executor" }},
		{"missing backend", func(b *capabilityBinding) { b.Backend = "" }},
		{"kind", func(b *capabilityBinding) { b.Kind = KindAI }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			lease := leaseTestSpec()
			spec := DispatchSpec{Repo: lease.Repo, Trace: lease.Trace, Lane: lease.Lane,
				Lease: lease.Lease, Backend: lease.Backend, Grants: lease.Grants}
			b, err := spec.binding()
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&b)
			now := time.Now()
			revokes := make(chan revokeRequest, 4)
			mux := http.NewServeMux()
			mux.HandleFunc("/v1/capability", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, issueResponse{Token: "cbt_issue", ID: "cap-issue", capabilityBinding: b,
					ExpiresAt: now.Add(time.Minute), MaxExpiry: now.Add(time.Hour)})
			})
			mux.HandleFunc("/v1/lease/bootstrap", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, leaseBootstrapResponse{Token: "cbt_bootstrap", ID: "cap-bootstrap", capabilityBinding: b})
			})
			mux.HandleFunc("/v1/lease/derive", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, leaseDeriveResponse{Token: "cbt_child", ID: "cap-child", capabilityBinding: b, DerivedFrom: "cap-parent",
					ExpiresAt: now.Add(time.Minute), MaxExpiresAt: now.Add(time.Hour)})
			})
			mux.HandleFunc("/v1/capability/revoke", func(w http.ResponseWriter, r *http.Request) {
				var req revokeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				revokes <- req
				writeJSON(w, http.StatusOK, map[string]int{"revoked": 1})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			admin, host := newAdminClientForURL(srv.URL, nil), newLeaseClientForURL(srv.URL, nil)
			if h, err := admin.Issue(ctx, spec); err == nil || h != nil {
				t.Fatal("issue trusted a mismatched reply")
			}
			if s, err := host.Bootstrap(ctx, lease); err == nil || s != nil {
				t.Fatal("bootstrap trusted a mismatched reply")
			}
			if h, err := admin.DeriveFromLease(ctx, "cbt_parent", spec); err == nil || h != nil {
				t.Fatal("admin derive trusted a mismatched reply")
			}
			if s, shared, err := host.Derive(ctx, "cbt_parent", DeriveSpec{Lane: spec.Lane,
				Lease: spec.Lease, Backend: spec.Backend, Repo: spec.Repo, Kind: KindGit}); err == nil || s != nil || shared {
				t.Fatal("lease derive trusted a mismatched reply")
			}
			for _, want := range []revokeRequest{
				{Token: "cbt_issue", Reason: "issue-binding-mismatch"},
				{Token: "cbt_bootstrap", Reason: "bootstrap-binding-mismatch"},
				{Token: "cbt_child", Reason: "derive-binding-mismatch"},
				{Token: "cbt_child", Reason: "derive-binding-mismatch"},
			} {
				select {
				case got := <-revokes:
					if got != want {
						t.Fatal("wrong token or reason in candidate cleanup")
					}
				default:
					t.Fatal("mismatched candidate was not revoked")
				}
			}
		})
	}
}

func TestDeriveInconsistentSharedResponseNeverOwnsParent(t *testing.T) {
	const parent = "cbt_parent"
	req := leaseDeriveRequest{Token: parent, Repo: "owner/demo", Lane: "lane", Lease: "lease", Backend: "executor", Kind: KindGit}
	binding := capabilityBinding{Repo: req.Repo, Lane: req.Lane, Lease: req.Lease, Backend: req.Backend, Kind: req.Kind}
	for _, out := range []leaseDeriveResponse{
		{Token: parent, DerivedFrom: "cap-parent", capabilityBinding: binding},
		{Token: parent, Shared: true, DerivedFrom: "cap-parent", capabilityBinding: binding},
		{Token: "cbt_different", Shared: true, capabilityBinding: binding},
	} {
		if out.validate(req) == nil || out.ownsChild(parent) {
			t.Fatal("inconsistent share must neither escape nor revoke a possible parent")
		}
	}
}
