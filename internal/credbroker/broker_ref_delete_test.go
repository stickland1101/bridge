package credbroker

import (
	"os"
	"strings"
	"testing"
)

func TestDeleteGrantKeystoreAndIssuanceGates(t *testing.T) {
	f := newKeyFixture(t)
	f.put(KeyInput{Name: "git/github", Kind: KindGit, Secret: "ghs_delgate_fake_0123456789abcdef"})
	g := Grant{Entry: "git/github", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"}, Delete: true}
	const repo = "stickland1101/bridge.git"
	if err := f.ks.CheckGrant(g.Entry, KindGit, repo, g); !isDenialCode(err, CodeDeleteDenied) {
		t.Fatalf("entry without AllowDelete: got %v, want delete-denied", err)
	}
	f.put(KeyInput{Name: "git/github-delete", Kind: KindGit, Secret: "ghs_delgate_allow_fake_0123456789",
		Policy: KeyPolicy{Repos: []string{"stickland1101/bridge"}, Refs: []string{"refs/heads/fix/*"}, AllowDelete: true}})
	g.Entry = "git/github-delete"
	if err := f.ks.CheckGrant(g.Entry, KindGit, repo, g); err != nil {
		t.Fatalf("in-scope explicit delete: %v", err)
	}
	outside := g
	outside.RefAllow = []string{"refs/heads/feat/*"}
	if err := f.ks.CheckGrant(g.Entry, KindGit, repo, outside); !isDenialCode(err, CodeScopeExceeded) {
		t.Fatalf("delete outside entry refs: got %v, want scope-exceeded", err)
	}
	lease := leaseTestSpec()
	lease.Grants[0].Delete = true
	if err := lease.Validate(nil); err == nil || !strings.Contains(err.Error(), "delete") {
		t.Fatalf("lease declaration with Delete: %v", err)
	}
	dispatch := dispatchSpec()
	dispatch.Grants[0].Delete = true
	for _, validate := range []func() error{dispatch.Validate, dispatch.ValidateLeaseGrants} {
		if err := validate(); err == nil || !strings.Contains(err.Error(), "delete") {
			t.Fatalf("dispatch declaration with Delete: %v", err)
		}
	}
	_, _, err := newTestStore(t).Issue(IssueInput{Repo: repo, Grants: []Grant{{
		Entry: "git/test", Ops: []string{OpPush}, MergeRef: MergeRefBeta, Delete: true,
	}}})
	if err == nil || !strings.Contains(err.Error(), "delete") {
		t.Fatalf("merge grant combined with Delete: %v", err)
	}
}

func TestE2EMergedSourceBranchDeleteAuthorization(t *testing.T) {
	e := newE2E(t, DefaultGrants("git/test"))
	work := e.clone("work")
	const merged = "refs/heads/fix/merged"
	const feat = "refs/heads/feat/merged"
	const unmerged = "refs/heads/fix/unmerged"
	e.commit(work, "topic.md", "topic\n", "topic")
	e.mustRun(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:"+merged, "HEAD:"+feat)...)
	// Simulate integration on a trusted side of the test repository.
	e.mustRun(work, "push", "-q", e.bare, "HEAD:"+MergeRefBeta)
	e.commit(work, "unmerged.md", "unmerged\n", "unmerged")
	e.mustRun(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:"+unmerged)...)

	issueFor := func(grants []Grant) string {
		t.Helper()
		tok, _, err := e.store.Issue(IssueInput{Trace: "tr-delete", Repo: e.cap.Repo, Grants: grants})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	deleteGrant := Grant{Entry: "git/test", Ops: []string{OpPush}, RefAllow: DefaultLaneRefAllow(), Delete: true}
	deleteToken := issueFor([]Grant{deleteGrant})
	outside := deleteGrant
	outside.RefAllow = []string{"refs/heads/fix/other"}
	mergeToken := issueFor([]Grant{{Entry: "git/test", Ops: []string{OpPush}, MergeRef: MergeRefBeta}})
	for _, tc := range []struct {
		name, token, ref string
		want             DenialCode
	}{
		{"delete outside scope", issueFor([]Grant{outside}), merged, CodeScopeExceeded},
		{"unmerged even with delete", deleteToken, unmerged, CodeDeleteDenied},
		{"main with delete", deleteToken, "refs/heads/main", CodeProtectedRef},
		{"beta with merge authority", mergeToken, MergeRefBeta, CodeDeleteDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := e.bareRev(tc.ref)
			if before == "" {
				t.Fatalf("fixture is missing %s", tc.ref)
			}
			if out, err := e.run(work, append(authArgs(tc.token), "push", "-q", "origin", "--delete", tc.ref)...); err == nil {
				t.Fatalf("delete %s unexpectedly allowed: %s", tc.ref, out)
			}
			if ev := e.lastDeny(); ev == nil || ev.Code != string(tc.want) || ev.Scope != tc.ref {
				t.Fatalf("delete %s = %+v, want %s", tc.ref, ev, tc.want)
			}
			if e.bareRev(tc.ref) != before {
				t.Fatalf("denied delete changed %s", tc.ref)
			}
		})
	}
	// Without a live beta, even a source previously merged cannot be deleted,
	// including with an ordinary delete-less lane capability.
	tip := e.bareRev(MergeRefBeta)
	e.mustRun(e.bare, "update-ref", "-d", MergeRefBeta)
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", merged)...); err == nil {
		t.Fatalf("delete without a live beta unexpectedly allowed: %s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) || ev.Scope != merged {
		t.Fatalf("delete without beta = %+v, want delete-denied", ev)
	}
	if e.bareRev(merged) != tip {
		t.Fatal("denied delete changed merged source")
	}
	e.mustRun(e.bare, "update-ref", MergeRefBeta, tip)
	for _, ref := range []string{merged, feat} {
		if e.cap.Grants[0].Delete {
			t.Fatal("default lane capability must not carry Delete")
		}
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", ref)...); err != nil || e.bareRev(ref) != "" {
			t.Fatalf("ordinary merged delete for %s: %v\n%s", ref, err, out)
		}
	}
	assertNoSecrets(t, e.auditFn, deleteToken, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}

func TestProtectedDeletePatternsMirrorBranchCleanup(t *testing.T) {
	cap := refPolicyCapability([]string{"refs/heads/*"}, false, nil)
	cap.Grants[0].Delete = true
	for _, ref := range []string{
		"refs/heads/main", "refs/heads/master", "refs/heads/beta",
		"refs/heads/backup", "refs/heads/backup/20261215", "refs/heads/backup-before-hygiene",
		"refs/heads/backup_20261215",
		"refs/heads/colab-lab-backup", "refs/heads/colab-lab-backup-20261207",
		"refs/heads/colab-lab-backup-20261207-local", "refs/heads/colab-lab-backup.epoch",
		"refs/heads/local_backup", "refs/heads/local_backup-20261207",
		"refs/heads/live", "refs/heads/live/prod-20261215", "refs/heads/live-old",
		"refs/heads/live_20261215",
		"refs/heads/crawl", "refs/heads/crawl/full-20261126", "refs/heads/crawl-old",
		"refs/heads/crawl_20261222",
		"refs/heads/in-flight", "refs/heads/in-flight/lane-1", "refs/heads/in-flight-lane",
		"refs/heads/inflight", "refs/heads/inflight/lane-1", "refs/heads/inflight_lane",
		"refs/heads/fix/foo-in-flight", "refs/heads/fix/foo-inflight-2",
	} {
		if !protectedDelete(ref) {
			t.Fatalf("%q must be protected from deletion", ref)
		}
		if d := cap.checkDeleteGrant("git/test", ref); d == nil || d.Code != CodeDeleteDenied {
			t.Fatalf("delete %q = %+v, want %s", ref, d, CodeDeleteDenied)
		}
	}
	for _, ref := range []string{"refs/heads/fix/x", "refs/heads/feat/y"} {
		if protectedDelete(ref) {
			t.Fatalf("%q must be a deletable source candidate", ref)
		}
		if d := cap.checkDeleteGrant("git/test", ref); d != nil {
			t.Fatalf("delete candidate %q denied at static gate: %+v", ref, d)
		}
	}
}

func TestDeleteCandidateDoesNotNeedDeleteFlag(t *testing.T) {
	cap := refPolicyCapability(DefaultLaneRefAllow(), false, nil)
	for _, ref := range []string{"refs/heads/fix/x", "refs/heads/feat/y"} {
		if d := cap.checkDeleteGrant("git/test", ref); d != nil {
			t.Fatalf("ordinary lane delete candidate %q denied at static gate: %+v", ref, d)
		}
	}
	for _, ref := range []string{
		"refs/heads/main", "refs/heads/beta", "refs/heads/backup-20261207",
		"refs/heads/crawl/w", "refs/heads/in-flight/w", "refs/heads/fix/in-flight-w",
	} {
		if d := cap.checkDeleteGrant("git/test", ref); d == nil || d.Code != CodeDeleteDenied {
			t.Fatalf("delete %q = %+v, want %s", ref, d, CodeDeleteDenied)
		}
	}
}
