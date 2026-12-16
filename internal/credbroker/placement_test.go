package credbroker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlacementNarrowsParentAndBindsDestination(t *testing.T) {
	ctx := context.Background()
	f := newLeaseFixture(t, true)
	admin := newAdminClientForURL(f.admin.URL, nil)
	wiki := leaseTestSpec()
	wiki.Repo = "stickland1101/one-agent.git"
	wiki.Grants[0].RefAllow = []string{"refs/heads/fix/*", "refs/heads/investigate/*"}
	wiki.Grants[0].RefDeny = append(wiki.Grants[0].RefDeny, "refs/heads/fix/blocked")
	parentToken, parent, err := f.srv.Lease.Bootstrap(wiki)
	if err != nil {
		t.Fatal(err)
	}
	spec := DispatchSpec{Trace: "placement", Lane: parent.Lane, Repo: wiki.Repo, Lease: "lease-new", Backend: "colab-f"}
	h, err := admin.DeriveForPlacement(ctx, parentToken, spec)
	if err != nil {
		t.Fatal(err)
	}
	cap, err := f.store.Lookup(h.Token)
	if err != nil {
		t.Fatal(err)
	}
	if h.Shared || cap.DerivedFrom != parent.ID || cap.Lease != spec.Lease || cap.Backend != spec.Backend || cap.Repo != spec.Repo ||
		!cap.MaxExpiresAt.Equal(parent.MaxExpiresAt) || cap.MaxRenews != parent.MaxRenews {
		t.Fatal("fresh child did not preserve scope/lifetime and bind the new placement")
	}
	if refs := cap.Grants[0].RefAllow; len(refs) != 1 || refs[0] != "refs/heads/fix/*" {
		t.Fatalf("unexpected ref_allow: %v", refs)
	}
	for _, tc := range []struct {
		repo, op, ref string
		want          DenialCode
	}{
		{spec.Repo, OpFetch, "", ""}, {spec.Repo, OpPush, "refs/heads/fix/good", ""},
		{"stickland1101/bridge.git", OpFetch, "", CodeRepoNotAllowed},
		{spec.Repo, OpPush, "refs/heads/investigate/probe", CodeScopeExceeded},
		{spec.Repo, OpPush, "refs/heads/fix/blocked", CodeProtectedRef},
		{spec.Repo, OpPush, "refs/heads/main", CodeProtectedRef},
	} {
		d := cap.Authorize(time.Now(), "git/test", tc.repo, tc.op, tc.ref)
		if tc.want == "" && d != nil || tc.want != "" && (d == nil || d.Code != tc.want) {
			t.Errorf("authorize %s %s %s: %v, want %q", tc.repo, tc.op, tc.ref, d, tc.want)
		}
	}
	if n, err := f.srv.Lease.End(spec.Lease, "", "placement testcase"); n != 1 || err != nil {
		t.Fatalf("destination end revoked %d: %v", n, err)
	}
	cap, _ = f.store.Lookup(h.Token)
	parent, _ = f.store.Lookup(parentToken)
	if cap.Status != StatusRevoked || parent.Status != StatusActive {
		t.Fatal("destination revocation missed the child or revoked the scope parent")
	}

	spec.Repo = "stickland1101/newapi.git"
	if _, err := admin.DeriveForPlacement(ctx, parentToken, spec); err == nil {
		t.Fatal("accepted another repository's scope parent")
	}
}

func TestIssuePlacementChecksTheActualResponseAndRevokesMismatch(t *testing.T) {
	var revoked atomic.Bool
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/capability/placement":
			json.NewEncoder(w).Encode(issueResponse{Token: "example-token", ID: "test-id", Repo: "owner/demo.git",
				Lane: "lane-1", Lease: "wrong-lease", Backend: "colab", ExpiresAt: time.Now(), MaxExpiry: time.Now().Add(time.Minute)})
		case "/v1/capability/revoke":
			revoked.Store(true)
			w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpSrv.Close()
	if _, err := newAdminClientForURL(httpSrv.URL, nil).IssueForPlacement(context.Background(), dispatchSpec()); err == nil || !revoked.Load() {
		t.Fatalf("mismatched response must be rejected and revoked (err=%v, revoked=%t)", err, revoked.Load())
	}
}

func TestPlacementAdminRejectsOutOfPolicyDeclarations(t *testing.T) {
	f := newLeaseFixture(t, true)
	admin := newAdminClientForURL(f.admin.URL, nil)
	for _, tc := range []struct{ repo, ref string }{
		{"owner/demo.git", "refs/heads/investigate/x"}, {"owner/demo.git", "refs/heads/main"},
		{"owner/demo.git", "refs/heads/*"}, {"owner/*", "refs/heads/fix/x"},
	} {
		req := issueRequest{Trace: "trace", Lane: "lane", Repo: tc.repo, Backend: "backend", Lease: "lease",
			Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch, OpPush}, RefAllow: []string{tc.ref}}}}
		if err := admin.post(context.Background(), "/v1/capability/placement", req, nil); err == nil {
			t.Errorf("placement accepted repo=%q ref=%q", tc.repo, tc.ref)
		}
	}
}
