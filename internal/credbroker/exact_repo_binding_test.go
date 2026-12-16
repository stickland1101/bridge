package credbroker

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestExactRepoBindingRegression is the generation-side regression for
// CRED-LEASE-EXACT-REPO-V4: wildcard repo bindings fail loud with a readable
// exact-single-repo error on both LeaseSpec and DispatchSpec validation, and
// the broker admin route refuses a raw wildcard bootstrap without minting a
// capability. Exact single-repo declarations keep working.
func TestExactRepoBindingRegression(t *testing.T) {
	wildcard := leaseTestSpec()
	wildcard.Repo = "stickland1101/*.git"
	if err := wildcard.Validate(nil); err == nil ||
		!strings.Contains(err.Error(), "wildcard") ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("LeaseSpec wildcard repo err = %v, want readable exact single repo error", err)
	}
	wildcardDispatch := dispatchSpec()
	wildcardDispatch.Repo = "stickland1101/*.git"
	if err := wildcardDispatch.Validate(); err == nil ||
		!strings.Contains(err.Error(), "wildcard") ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("DispatchSpec wildcard repo err = %v, want readable exact single repo error", err)
	}
	if err := ValidateExactRepoBinding("stickland1101/bridge.git"); err != nil {
		t.Fatalf("exact repo rejected: %v", err)
	}

	f := newLeaseFixture(t, true)
	if _, err := f.client.Bootstrap(context.Background(), wildcard); err == nil ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("client wildcard bootstrap err = %v, want exact single repo error", err)
	}
	if got := len(f.store.List()); got != 0 {
		t.Fatalf("client-refused wildcard bootstrap minted %d capabilities", got)
	}

	// Bypass the Go client to prove the broker validation itself is the gate.
	body := `{"trace":"tr-wild","lane":"lane-wild","backend":"colab","lease":"lease-wild","repo":"stickland1101/*.git","ttl_s":600,"max_ttl_s":1800,"renew_interval_s":60,"max_renews":3,"grants":[{"entry":"git/test","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"]}]}`
	resp, err := http.Post(f.admin.URL+"/v1/lease/bootstrap", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("raw wildcard bootstrap status = %d, want 400 body=%s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "exact single repo") {
		t.Fatalf("raw wildcard bootstrap body = %s, want readable exact single repo hint", raw)
	}
	if got := len(f.store.List()); got != 0 {
		t.Fatalf("broker-refused wildcard bootstrap minted %d capabilities", got)
	}

	exact := leaseTestSpec()
	exact.Repo = "stickland1101/bridge.git"
	sess, err := f.client.Bootstrap(context.Background(), exact)
	if err != nil {
		t.Fatalf("exact repo bootstrap rejected: %v", err)
	}
	if sess.Cap.Repo != "stickland1101/bridge.git" {
		t.Fatalf("issued repo = %q, want exact repo", sess.Cap.Repo)
	}
}

// TestLeaseDeclarationRefAllowSubsetValidation proves the generation-side
// declaration gate rejects a ref_allow outside the lease declaration and other
// repo mismatches with readable errors before any derive request is sent.
func TestLeaseDeclarationRefAllowSubsetValidation(t *testing.T) {
	lease := leaseTestSpec()
	lease.Repo = "stickland1101/bridge.git"
	lease.Grants[0].RefAllow = []string{
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta", "refs/heads/crawl/*",
	}
	lease.Grants[0].AllowIntegration = true
	lease.Grants[0].RefDeny = nil
	if err := lease.Validate(nil); err != nil {
		t.Fatalf("lease fixture must validate: %v", err)
	}

	baseDecl := func() DispatchSpec {
		return DispatchSpec{
			Repo: "stickland1101/bridge.git",
			Grants: []Grant{{
				Entry: "git/test", Ops: []string{"fetch", "push"},
				RefAllow: []string{"refs/heads/fix/*", "refs/heads/crawl/*"},
			}},
		}
	}
	if err := ValidateLeaseDeclaration(lease, baseDecl()); err != nil {
		t.Fatalf("subset declaration rejected: %v", err)
	}
	// Empty grants inherit the lease unchanged (still requires exact repo if set).
	inherit := DispatchSpec{Repo: "stickland1101/bridge.git"}
	if err := ValidateLeaseDeclaration(lease, inherit); err != nil {
		t.Fatalf("inherit declaration rejected: %v", err)
	}
	if err := ValidateLeaseDeclaration(lease, DispatchSpec{}); err != nil {
		t.Fatalf("repo-less inherit declaration rejected: %v", err)
	}

	outside := baseDecl()
	outside.Grants[0].RefAllow = []string{"refs/heads/release/*"}
	if err := ValidateLeaseDeclaration(lease, outside); err == nil ||
		!strings.Contains(err.Error(), "outside the lease scope") {
		t.Fatalf("outside ref_allow err = %v, want outside the lease scope", err)
	}
	fullWildcard := baseDecl()
	fullWildcard.Grants[0].RefAllow = []string{"refs/heads/*"}
	if err := ValidateLeaseDeclaration(lease, fullWildcard); err == nil ||
		!strings.Contains(err.Error(), "full wildcard") {
		t.Fatalf("full wildcard declaration err = %v, want full wildcard", err)
	}
	wildcardRepo := baseDecl()
	wildcardRepo.Repo = "stickland1101/*.git"
	if err := ValidateLeaseDeclaration(lease, wildcardRepo); err == nil ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard declaration repo err = %v, want exact single repo", err)
	}
	otherRepo := baseDecl()
	otherRepo.Repo = "stickland1101/colab-lab.git"
	if err := ValidateLeaseDeclaration(lease, otherRepo); err == nil ||
		!strings.Contains(err.Error(), "outside lease repo") {
		t.Fatalf("other declaration repo err = %v, want outside lease repo", err)
	}
	betaNoFlag := baseDecl()
	betaNoFlag.Grants[0].RefAllow = []string{"refs/heads/beta"}
	if err := ValidateLeaseDeclaration(lease, betaNoFlag); err == nil ||
		!strings.Contains(err.Error(), "protected branch") {
		t.Fatalf("beta without allow_integration err = %v, want protected branch", err)
	}
	betaOK := baseDecl()
	betaOK.Grants[0].RefAllow = []string{"refs/heads/fix/*", "refs/heads/beta"}
	betaOK.Grants[0].AllowIntegration = true
	if err := ValidateLeaseDeclaration(lease, betaOK); err != nil {
		t.Fatalf("beta with allow_integration rejected: %v", err)
	}
}

// TestLeaseProductionBridgeRefAllowBootstrapsAndRenews pins the production
// bridge lease shape: one exact repo, the single-source BridgeLeaseRefAllow
// subset (fix/feat/investigate + beta + crawl/*) with allow_integration, a
// successful bootstrap and a successful renewal. The declaration below also
// names investigate/* so declaration-subset validation covers the lane
// prefix that used to drift out of sync between code, ceiling and lease.
func TestLeaseProductionBridgeRefAllowBootstrapsAndRenews(t *testing.T) {
	f := newLeaseFixture(t, true)
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	f.store.SetClock(func() time.Time { return now })

	spec := leaseTestSpec()
	spec.Trace, spec.Session = "tr-prod", "sess-prod"
	spec.Lane, spec.Lease = "lane-cred-prod", "lease-cred-prod"
	spec.Repo = "stickland1101/bridge.git"
	spec.TTL = 2 * time.Minute
	spec.MaxTTL = 6 * time.Minute
	spec.RenewInterval = 30 * time.Second
	spec.MaxRenews = 2
	spec.Grants = []Grant{{
		Entry:            "git/test",
		Ops:              []string{OpFetch, OpPush},
		RefAllow:         BridgeLeaseRefAllow(),
		AllowIntegration: true,
	}}
	if err := spec.Validate(nil); err != nil {
		t.Fatalf("production bridge lease spec must validate: %v", err)
	}
	sess, err := f.client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatalf("production bridge lease bootstrap rejected: %v", err)
	}
	if sess.Cap.Repo != "stickland1101/bridge.git" {
		t.Fatalf("bootstrapped repo = %q, want exact bridge repo", sess.Cap.Repo)
	}
	decl := DispatchSpec{
		Repo: "stickland1101/bridge.git",
		Grants: []Grant{{
			Entry:            "git/test",
			Ops:              []string{OpFetch, OpPush},
			RefAllow:         []string{"refs/heads/fix/*", "refs/heads/investigate/*", "refs/heads/beta"},
			AllowIntegration: true,
		}},
	}
	if err := ValidateLeaseDeclaration(spec, decl); err != nil {
		t.Fatalf("production bridge declaration subset rejected: %v", err)
	}

	now = now.Add(31 * time.Second)
	if err := sess.Renew(context.Background()); err != nil {
		t.Fatalf("production bridge lease renewal rejected: %v", err)
	}
	if sess.Cap.Repo != "stickland1101/bridge.git" {
		t.Fatalf("renewed repo = %q, want exact bridge repo", sess.Cap.Repo)
	}
	if sess.Cap.RenewCount != 1 || !sess.Cap.ExpiresAt.Equal(now.Add(spec.TTL)) {
		t.Fatalf("renew state count=%d expires=%s, want 1 / %s",
			sess.Cap.RenewCount, sess.Cap.ExpiresAt, now.Add(spec.TTL))
	}
}
