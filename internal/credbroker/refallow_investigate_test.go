package credbroker

import "testing"

func TestE2EInvestigatePushDeniedEvenWithIntegration(t *testing.T) {
	grants := DefaultGrants("git/test")
	grants[0].MergeRef = MergeRefBeta
	e := newE2E(t, grants)
	work := e.clone("work")
	const ref = "refs/heads/investigate/team/topic"
	e.commit(work, "topic.md", "topic\n", "topic")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:"+ref)...); err == nil {
		t.Fatalf("investigate push unexpectedly allowed: %s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeScopeExceeded) || ev.Scope != ref {
		t.Fatalf("investigate push denial = %+v", ev)
	}
	if e.bareRev(ref) != "" {
		t.Fatal("investigate push created the upstream ref")
	}
}

func TestRefSubsumptionRequiresProvableNarrowing(t *testing.T) {
	for _, tc := range []struct {
		parent, child string
		want          bool
	}{
		{"refs/heads/fix/*", "refs/heads/fix/team/*", true},
		{"refs/heads/fix/*", "refs/heads/fix/mock-*", true},
		{"refs/heads/fix/team/*", "refs/heads/fix/team/1", true},
		{"refs/heads/fix/team/*", "refs/heads/fix/*", false},
		{"refs/heads/fix/*/team*", "refs/heads/fix/*", false},
		{"refs/heads/fix/?/team*", "refs/heads/fix/a/*", false},
		{"refs/heads/fix/*", "refs/heads/feat/*", false},
		{"refs/heads/fix/topic", "refs/heads/fix/*", false},
	} {
		if got := globSubsumes(tc.parent, tc.child); got != tc.want {
			t.Errorf("globSubsumes(%q, %q) = %t, want %t", tc.parent, tc.child, got, tc.want)
		}
	}
}
