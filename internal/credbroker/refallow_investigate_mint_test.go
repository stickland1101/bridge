package credbroker

import (
	"strings"
	"testing"
)

func TestLeaseMintRefPolicyAndKeystoreCeiling(t *testing.T) {
	f := newLeaseFixture(t, false)
	kf := newKeyFixture(t)
	kf.put(KeyInput{
		Name: "git/test", Kind: KindGit, Secret: "ghs_mint_policy_fixture_0123456789",
		// A persisted, more permissive policy is not rewritten and does not
		// override the lane policy. It still restricts allowed lane patterns.
		Policy: KeyPolicy{Refs: []string{"refs/heads/fix/*", "refs/heads/investigate/*", "refs/heads/main", MergeRefBeta}},
	})
	issuer := NewLeaseIssuer(f.store, f.audit, map[string]Entry{
		"git/test": {Name: "git/test", Kind: KindGit, KeyRef: "git/test"},
	})
	issuer.Keys = kf.ks
	for _, tc := range []struct {
		name, repo, ref, merge string
		code                   DenialCode
	}{
		{"investigate despite entry ceiling", "owner/demo", "refs/heads/investigate/*", "", CodeScopeExceeded},
		{"feat beyond entry ceiling", "owner/demo", "refs/heads/feat/*", "", CodeScopeExceeded},
		{"protected main despite entry ceiling", "owner/demo", "refs/heads/main", "", CodeProtectedRef},
		{"main merge invalid", "owner/demo", "refs/heads/fix/*", "refs/heads/main", ""},
		{"wildcard merge invalid", "owner/*", "refs/heads/fix/*", MergeRefBeta, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := leaseTestSpec()
			s.Repo, s.Grants[0].RefAllow, s.Grants[0].MergeRef = tc.repo, []string{tc.ref}, tc.merge
			tok, cap, err := issuer.Bootstrap(s)
			if err == nil || tok != "" || cap != nil || len(f.store.List()) != 0 {
				t.Fatalf("invalid lease did not fail closed: %v", err)
			}
			if tc.code != "" && !isDenialCode(err, tc.code) {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
	found := false
	for _, ev := range readEvents(t, f.auditFn) {
		if ev.Event == "deny" && ev.Code == string(CodeScopeExceeded) && strings.Contains(ev.Detail, "keystore policy") {
			found = true
		}
	}
	if !found {
		t.Fatal("keystore ceiling refusal not audited")
	}
	s := leaseTestSpec()
	s.Grants[0].MergeRef = MergeRefBeta
	s.Grants[0].RefDeny = nil
	tok, _, err := issuer.Bootstrap(s)
	if err != nil {
		t.Fatalf("exact in-scope merge bootstrap: %v", err)
	}
	if _, d := f.store.Authorize(tok, "git/test", s.Repo, OpPush, MergeRefBeta); d != nil {
		t.Fatalf("explicit beta target denied: %v", d)
	}
}
