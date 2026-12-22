package branchcleanup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeCall struct {
	dir  string
	args []string
}

type fakeStep struct {
	res CmdResult
}

type fakeRunner struct {
	t       *testing.T
	steps   []fakeStep
	calls   []fakeCall
	failOnO int
}

func (f *fakeRunner) Run(_ context.Context, dir string, args ...string) CmdResult {
	f.calls = append(f.calls, fakeCall{dir: dir, args: append([]string(nil), args...)})
	if f.failOnO > 0 && len(f.calls) > f.failOnO {
		f.t.Fatalf("unexpected extra git call #%d: %v", len(f.calls), args)
	}
	if len(f.steps) == 0 {
		f.t.Fatalf("no scripted result for git %v", args)
	}
	st := f.steps[0]
	f.steps = f.steps[1:]
	return st.res
}

func ok(out string) fakeStep {
	return fakeStep{res: CmdResult{Stdout: out}}
}

func step(res CmdResult) fakeStep { return fakeStep{res: res} }

const oidA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const oidB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func lsLine(oid, ref string) string { return oid + "\t" + ref + "\n" }

func TestCleanupDeletesMergedBranchAndVerifiesAbsent(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic-20261216")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		ok("To https://example.invalid/repo.git\n - [deleted]         fix/topic-20261216\n"),
		ok(""),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", Remote: "origin", SourceBranch: "fix/topic-20261216",
		IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.OK || !res.Deleted || !res.VerifiedAbsent || !res.Merged {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.PreDeleteTip != oidA || res.PostDeleteTip != "" {
		t.Fatalf("tips: %+v", res)
	}
	if res.ExitCode() != ExitOK {
		t.Fatalf("exit code = %d", res.ExitCode())
	}
	if !strings.Contains(res.ReportMarker, "BRANCH-DELETE-VERIFIED refs/heads/fix/topic-20261216") {
		t.Fatalf("marker = %q", res.ReportMarker)
	}
	want := [][]string{
		{"ls-remote", "--heads", "origin", "refs/heads/fix/topic-20261216"},
		{"ls-remote", "--heads", "origin", "refs/heads/beta"},
		{"merge-base", "--is-ancestor", oidA, oidB},
		{"push", "origin", "--delete", "refs/heads/fix/topic-20261216"},
		{"ls-remote", "--heads", "origin", "refs/heads/fix/topic-20261216"},
	}
	if len(r.calls) != len(want) {
		t.Fatalf("calls = %d, want %d: %+v", len(r.calls), len(want), r.calls)
	}
	for i, w := range want {
		if strings.Join(r.calls[i].args, " ") != strings.Join(w, " ") {
			t.Fatalf("call %d args = %v, want %v", i, r.calls[i].args, w)
		}
		if r.calls[i].dir != "/work/repo" {
			t.Fatalf("call %d dir = %q", i, r.calls[i].dir)
		}
		for _, a := range r.calls[i].args {
			if a == "--force" || a == "-f" || strings.HasPrefix(a, "+") {
				t.Fatalf("delete call must never force: %v", r.calls[i].args)
			}
		}
	}
}

func TestCleanupAlreadyAbsentSkipsDelete(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{ok("")}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/gone", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusAlreadyAbsent || !res.OK || !res.VerifiedAbsent || res.Deleted {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 1 {
		t.Fatalf("expected only preflight ls-remote, got %+v", r.calls)
	}
}

func TestCleanupNeverDeletesProtectedBranches(t *testing.T) {
	cases := []struct {
		name string
		src  string
		keep []string
	}{
		{"beta", "beta", nil},
		{"main", "main", nil},
		{"master", "master", nil},
		{"backup exact", "backup", nil},
		{"backup namespace", "backup/20261215", nil},
		{"backup dash", "backup-before-hygiene", nil},
		{"backup suffix namespace", "colab-lab-backup-20261207", nil},
		{"backup suffix local", "colab-lab-backup-20261207-local", nil},
		{"live exact", "live", nil},
		{"live namespace", "live/prod-20261215", nil},
		{"live dash", "live-old", nil},
		{"custom keep namespace", "release/v1", []string{"release/*"}},
		{"custom keep full ref", "fix/keep", []string{"refs/heads/fix/keep"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{t: t, failOnO: 0}
			res, err := Cleanup(context.Background(), Options{
				Dir: "/work/repo", SourceBranch: tc.src,
				IntegrationRef: "beta", KeepPatterns: tc.keep, Runner: r,
			})
			if err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
			if res.Status != StatusSkippedProtected || !res.Protected {
				t.Fatalf("unexpected result: %+v", res)
			}
			if res.ExitCode() != ExitRefused {
				t.Fatalf("exit code = %d, want %d", res.ExitCode(), ExitRefused)
			}
			if len(r.calls) != 0 {
				t.Fatalf("protected branch must not touch git: %+v", r.calls)
			}
		})
	}
}

func TestCleanupRefusesIntegrationTargetAsSource(t *testing.T) {
	r := &fakeRunner{t: t}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "refs/heads/beta",
		IntegrationRef: "refs/heads/beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusSkippedProtected || !res.Protected || len(r.calls) != 0 {
		t.Fatalf("result=%+v calls=%+v", res, r.calls)
	}
}

func TestCleanupRefusesUnmergedBranch(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/unmerged")),
		ok(lsLine(oidB, "refs/heads/beta")),
		step(CmdResult{ExitCode: 1}),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/unmerged", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusSkippedNotMerged || res.ExitCode() != ExitRefused {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 3 {
		t.Fatalf("unmerged branch must not be deleted: %+v", r.calls)
	}
	if got := strings.Join(r.calls[2].args, " "); got != "merge-base --is-ancestor "+oidA+" "+oidB {
		t.Fatalf("ancestry call = %q", got)
	}
}

func TestCleanupDeleteDeniedIsReportablePending(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{
			ExitCode: 128,
			Stderr:   "remote: {\"code\":\"delete-denied\",\"hint\":\"source branch is not merged into live beta\"}\nfatal: unable to access 'https://example/repo.git': The requested URL returned error: 403\n",
		}),
		ok(lsLine(oidA, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusPendingDeleteDenied || res.OK || res.Deleted || res.VerifiedAbsent {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.ExitCode() != ExitPending {
		t.Fatalf("exit code = %d, want %d", res.ExitCode(), ExitPending)
	}
	if res.DenialCode != "delete-denied" {
		t.Fatalf("denial = %q", res.DenialCode)
	}
	if res.PostDeleteTip != oidA {
		t.Fatalf("post tip = %q, want %q", res.PostDeleteTip, oidA)
	}
	if !strings.Contains(res.ReportMarker, "BRANCH-DELETE-PENDING refs/heads/fix/topic code=delete-denied") {
		t.Fatalf("marker = %q", res.ReportMarker)
	}
	if !strings.Contains(res.ReportAction, "lane_notify") || !strings.Contains(res.ReportAction, "settlement report") {
		t.Fatalf("action = %q", res.ReportAction)
	}
	if len(r.calls) != 5 {
		t.Fatalf("expected preflight/live-integration/ancestry/delete/post ls-remote, got %d", len(r.calls))
	}
}

func TestCleanupClassifiesProtectedRefAndHTTP403(t *testing.T) {
	cases := []struct {
		name   string
		stdout string
		stderr string
		denial string
	}{
		{"protected-ref code", "", "remote: protected-ref refs/heads/main", "protected-ref"},
		{"http 403", "", "fatal: unable to access 'https://example/repo.git': The requested URL returned error: 403", "delete-denied"},
		{"denyDeletes", "", "remote: deletion prohibited by receive.denyDeletes", "delete-disabled"},
		{"permission denied", "", "remote: Permission denied", "delete-denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{t: t, steps: []fakeStep{
				ok(lsLine(oidA, "refs/heads/fix/topic")),
				ok(lsLine(oidB, "refs/heads/beta")),
				ok(""),
				step(CmdResult{ExitCode: 1, Stdout: tc.stdout, Stderr: tc.stderr}),
				ok(lsLine(oidA, "refs/heads/fix/topic")),
			}}
			res, err := Cleanup(context.Background(), Options{
				Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
			})
			if err != nil {
				t.Fatalf("Cleanup: %v", err)
			}
			if res.Status != StatusPendingDeleteDenied {
				t.Fatalf("status = %q, result=%+v", res.Status, res)
			}
			if res.DenialCode != tc.denial {
				t.Fatalf("denial = %q, want %q", res.DenialCode, tc.denial)
			}
			if !strings.Contains(res.ReportMarker, "BRANCH-DELETE-PENDING") {
				t.Fatalf("marker = %q", res.ReportMarker)
			}
		})
	}
}

func TestCleanupDeleteFailureOtherThanDeniedIsBlocking(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{ExitCode: 1, Stderr: "fatal: protocol error: bad line length character"}),
		ok(lsLine(oidA, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleteFailed || res.ExitCode() != ExitError {
		t.Fatalf("unexpected result: %+v exit=%d", res, res.ExitCode())
	}
	if res.DenialCode != "delete-failed" {
		t.Fatalf("denial = %q", res.DenialCode)
	}
	if !strings.Contains(res.ReportMarker, "BRANCH-DELETE-FAILED") || !strings.Contains(res.ReportAction, "lane_notify blocked") {
		t.Fatalf("marker/action = %q / %q", res.ReportMarker, res.ReportAction)
	}
}

func TestCleanupRetriesTransientHTTP502OnceAfterTipCheck(t *testing.T) {
	oldBackoff := transientRetryBackoff
	transientRetryBackoff = 0
	t.Cleanup(func() { transientRetryBackoff = oldBackoff })

	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{ExitCode: 128, Stderr: "error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502\nsend-pack: unexpected disconnect while reading sideband packet\n"}),
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok("deleted after retry"),
		ok(""),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.OK || !res.Deleted || !res.VerifiedAbsent {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 7 {
		t.Fatalf("calls = %d, want 7: %+v", len(r.calls), r.calls)
	}
	if got := strings.Join(r.calls[3].args, " "); got != "push origin --delete refs/heads/fix/topic" {
		t.Fatalf("first delete call = %q", got)
	}
	if got := strings.Join(r.calls[5].args, " "); got != "push origin --delete refs/heads/fix/topic" {
		t.Fatalf("retry delete call = %q", got)
	}
	for _, c := range []fakeCall{r.calls[3], r.calls[5]} {
		for _, a := range c.args {
			if a == "--force" || a == "-f" || strings.HasPrefix(a, "+") {
				t.Fatalf("transient retry must never force: %v", c.args)
			}
		}
	}
}

func TestCleanupTransient502ButRemoteAbsentIsVerifiedDeleted(t *testing.T) {
	oldBackoff := transientRetryBackoff
	transientRetryBackoff = 0
	t.Cleanup(func() { transientRetryBackoff = oldBackoff })

	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{ExitCode: 128, Stderr: "error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502"}),
		ok(""),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.OK || !res.Deleted || !res.VerifiedAbsent {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 5 {
		t.Fatalf("calls = %d, want 5 (no retry after remote is already absent): %+v", len(r.calls), r.calls)
	}
}

func TestCleanupRetriesTransientHTTP502OnlyOnce(t *testing.T) {
	oldBackoff := transientRetryBackoff
	transientRetryBackoff = 0
	t.Cleanup(func() { transientRetryBackoff = oldBackoff })

	transientFail := step(CmdResult{ExitCode: 128, Stderr: "error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502"})
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		transientFail,
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		transientFail,
		ok(lsLine(oidA, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleteFailed || res.ExitCode() != ExitError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 7 {
		t.Fatalf("calls = %d, want 7 (one retry only): %+v", len(r.calls), r.calls)
	}
}

func TestCleanupTransientRetryStopsWhenTipChanged(t *testing.T) {
	oldBackoff := transientRetryBackoff
	transientRetryBackoff = 0
	t.Cleanup(func() { transientRetryBackoff = oldBackoff })

	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{ExitCode: 128, Stderr: "error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502"}),
		ok(lsLine(oidB, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleteFailed || res.ExitCode() != ExitError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 6 {
		t.Fatalf("calls = %d, want 6 (no retry when post tip changed): %+v", len(r.calls), r.calls)
	}
	if got := strings.Join(r.calls[4].args, " "); !strings.HasPrefix(got, "ls-remote ") {
		t.Fatalf("call 4 = %q, expected post-failure ls-remote, not delete retry", got)
	}
}

func TestCleanupTransientFailureClassification(t *testing.T) {
	for _, s := range []string{
		"error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502",
		"error: RPC failed; HTTP 520 curl 22 The requested URL returned error: 520",
		"fatal: unable to access 'https://example/repo.git': The requested URL returned error: 522",
		"fatal: unable to access 'https://example/repo.git': The requested URL returned error: 524",
		"fatal: unable to access 'https://example/repo.git': The requested URL returned error: 429",
		"error: RPC failed; curl 56 Recv failure: Connection reset by peer",
		"send-pack: unexpected disconnect while reading sideband packet",
	} {
		if !isTransientDeleteFailure("", s, "") {
			t.Errorf("expected transient classification for %q", s)
		}
	}
	for _, s := range []string{
		"fatal: unable to access 'https://example/repo.git': The requested URL returned error: 403",
		"error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400\nsend-pack: unexpected disconnect while reading sideband packet",
		"remote: protected-ref refs/heads/main",
		"fatal: protocol error: bad line length character",
	} {
		if isTransientDeleteFailure("", s, "") {
			t.Errorf("unexpected transient classification for %q", s)
		}
	}
}

func TestCleanupVerificationSeesBranchStillPresent(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		ok("deleted"),
		ok(lsLine(oidB, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusVerifyFailed || res.OK || res.Deleted || res.VerifiedAbsent {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.PostDeleteTip != oidB || res.DenialCode != "still-present" {
		t.Fatalf("post=%q denial=%q", res.PostDeleteTip, res.DenialCode)
	}
	if !strings.Contains(res.ReportMarker, "code=verify-failed") || res.ExitCode() != ExitError {
		t.Fatalf("result = %+v", res)
	}
}

func TestCleanupVerificationCommandFails(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		ok("deleted"),
		step(CmdResult{ExitCode: 128, Stderr: "fatal: unable to access"}),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusVerifyFailed || res.VerifiedAbsent || res.Deleted {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.ReportMarker, "code=verify-ls-remote-failed") {
		t.Fatalf("marker = %q", res.ReportMarker)
	}
	if !strings.Contains(res.ReportAction, "lane_notify blocked") {
		t.Fatalf("action = %q", res.ReportAction)
	}
}

func TestCleanupPreflightFailureReturnsError(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		step(CmdResult{ExitCode: 128, Stderr: "fatal: could not read Username"}),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err == nil {
		t.Fatal("expected error on preflight failure")
	}
	if res.Status != StatusError || res.ExitCode() != ExitError {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestCleanupAncestryCheckErrorReturnsError(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		step(CmdResult{ExitCode: 128, Stderr: "fatal: Not a valid commit name"}),
		ok(""),
		step(CmdResult{ExitCode: 128, Stderr: "fatal: Not a valid commit name"}),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err == nil {
		t.Fatal("expected error on ancestry infrastructure failure")
	}
	if res.Status != StatusError || res.ExitCode() != ExitError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(r.calls) != 5 {
		t.Fatalf("expected ls-remote/manual fetch retry sequence, got %+v", r.calls)
	}
	if got := strings.Join(r.calls[3].args, " "); got != "fetch --no-tags origin refs/heads/beta refs/heads/fix/topic" {
		t.Fatalf("fetch call = %q", got)
	}
}

func TestCleanupRejectsInvalidBranchNames(t *testing.T) {
	cases := []string{
		"", " ", "-flag", "foo bar", "foo..bar", "foo//bar", "foo.lock",
		"/foo", "foo/", "foo@{1}", "foo~1", "foo^1", "foo:bar", "foo?",
		"foo*", "foo[0]", "foo\\bar", "HEAD", "@", "refs/tags/v1", "refs/remotes/origin/main",
	}
	for _, src := range cases {
		t.Run(src, func(t *testing.T) {
			r := &fakeRunner{t: t}
			_, err := Cleanup(context.Background(), Options{
				Dir: "/work/repo", SourceBranch: src, IntegrationRef: "beta", Runner: r,
			})
			if err == nil {
				t.Fatalf("invalid source %q accepted", src)
			}
			if len(r.calls) != 0 {
				t.Fatalf("invalid input reached git: %+v", r.calls)
			}
		})
	}
}

func TestCleanupNormalizesRefsAndRemoteIntegration(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		ok("deleted"),
		ok(""),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", Remote: "upstream",
		SourceBranch: "refs/heads/fix/topic", IntegrationRef: "upstream/beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := strings.Join(r.calls[1].args, " "); got != "ls-remote --heads upstream refs/heads/beta" {
		t.Fatalf("live integration call = %q", got)
	}
	if got := strings.Join(r.calls[2].args, " "); got != "merge-base --is-ancestor "+oidA+" "+oidB {
		t.Fatalf("ancestry call = %q", got)
	}
	if got := strings.Join(r.calls[3].args, " "); got != "push upstream --delete refs/heads/fix/topic" {
		t.Fatalf("delete call = %q", got)
	}
	if res.IntegrationRef != "refs/remotes/upstream/beta" || res.IntegrationTip != oidB {
		t.Fatalf("integration metadata = %+v", res)
	}
}

func TestCleanupRedactsTokenAndURLUserInfoFromOutput(t *testing.T) {
	secret := "cbt_0123456789abcdef0123456789abcdef"
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/topic")),
		ok(lsLine(oidB, "refs/heads/beta")),
		ok(""),
		step(CmdResult{ExitCode: 1, Stderr: "fatal: unable to access 'https://user:" + secret + "@example/repo.git': " + secret}),
		ok(lsLine(oidA, "refs/heads/fix/topic")),
	}}
	res, err := Cleanup(context.Background(), Options{
		Dir: "/work/repo", SourceBranch: "fix/topic", IntegrationRef: "beta", Runner: r,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if strings.Contains(res.DeleteOutput, secret) {
		t.Fatalf("delete output leaked token: %q", res.DeleteOutput)
	}
	if !strings.Contains(res.DeleteOutput, "<redacted>@") || !strings.Contains(res.DeleteOutput, "<redacted-token>") {
		t.Fatalf("expected redaction markers: %q", res.DeleteOutput)
	}
}

func TestExitCodes(t *testing.T) {
	cases := map[string]int{
		StatusDeleted:             ExitOK,
		StatusAlreadyAbsent:       ExitOK,
		StatusSkippedProtected:    ExitRefused,
		StatusSkippedNotMerged:    ExitRefused,
		StatusPendingDeleteDenied: ExitPending,
		StatusDeleteFailed:        ExitError,
		StatusVerifyFailed:        ExitError,
		StatusError:               ExitError,
	}
	for status, want := range cases {
		if got := (Result{Status: status}).ExitCode(); got != want {
			t.Errorf("%s exit=%d want %d", status, got, want)
		}
	}
}

func TestGitRunnerEndToEndCleanupWithStaleLocalIntegration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, remote, "init", "--bare", "-q")
	runGitTest(t, work, "init", "-q")
	runGitTest(t, work, "config", "user.name", "test")
	runGitTest(t, work, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "base.txt")
	runGitTest(t, work, "commit", "-q", "-m", "base")
	base := strings.TrimSpace(runGitTest(t, work, "rev-parse", "HEAD"))
	runGitTest(t, work, "branch", "-M", "beta")
	runGitTest(t, work, "remote", "add", "origin", remote)
	runGitTest(t, work, "push", "-q", "origin", "beta")

	runGitTest(t, work, "checkout", "-q", "-b", "fix/topic")
	if err := os.WriteFile(filepath.Join(work, "topic.txt"), []byte("topic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "topic.txt")
	runGitTest(t, work, "commit", "-q", "-m", "topic")
	runGitTest(t, work, "push", "-q", "origin", "fix/topic")

	// Merge and push beta, then move the local beta ref back to the stale base.
	runGitTest(t, work, "checkout", "-q", "beta")
	runGitTest(t, work, "merge", "-q", "--no-ff", "fix/topic", "-m", "merge topic")
	runGitTest(t, work, "push", "-q", "origin", "beta")
	runGitTest(t, work, "checkout", "-q", "--detach")
	runGitTest(t, work, "branch", "-f", "beta", base)

	res, err := Cleanup(context.Background(), Options{
		Dir: work, Remote: "origin", SourceBranch: "fix/topic",
		IntegrationRef: "beta",
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.Deleted || !res.VerifiedAbsent || res.ExitCode() != ExitOK {
		t.Fatalf("stale local integration ref must not block cleanup: %+v", res)
	}
	out := runGitTest(t, work, "ls-remote", "--heads", "origin", "refs/heads/fix/topic")
	if strings.TrimSpace(out) != "" {
		t.Fatalf("source branch still advertised: %q", out)
	}
}

func TestGitRunnerEndToEndCleanupFetchesLiveIntegrationTip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	merger := filepath.Join(root, "merger")
	for _, d := range []string{remote, work, merger} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, remote, "init", "--bare", "-q")
	runGitTest(t, work, "init", "-q")
	runGitTest(t, work, "config", "user.name", "test")
	runGitTest(t, work, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "base.txt")
	runGitTest(t, work, "commit", "-q", "-m", "base")
	runGitTest(t, work, "branch", "-M", "beta")
	runGitTest(t, work, "remote", "add", "origin", remote)
	runGitTest(t, work, "push", "-q", "origin", "beta")

	runGitTest(t, work, "checkout", "-q", "-b", "fix/topic")
	if err := os.WriteFile(filepath.Join(work, "topic.txt"), []byte("topic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "topic.txt")
	runGitTest(t, work, "commit", "-q", "-m", "topic")
	runGitTest(t, work, "push", "-q", "origin", "fix/topic")

	// A different checkout performs and pushes the merge, so the work repo has
	// never seen the live beta merge commit or updated remote-tracking ref.
	runGitTest(t, merger, "clone", "-q", remote, ".")
	runGitTest(t, merger, "config", "user.name", "test")
	runGitTest(t, merger, "config", "user.email", "test@example.invalid")
	runGitTest(t, merger, "checkout", "-q", "-b", "beta", "origin/beta")
	runGitTest(t, merger, "fetch", "-q", "origin", "refs/heads/fix/topic:refs/remotes/origin/fix/topic")
	runGitTest(t, merger, "merge", "-q", "--no-ff", "origin/fix/topic", "-m", "merge topic")
	runGitTest(t, merger, "push", "-q", "origin", "beta")

	res, err := Cleanup(context.Background(), Options{
		Dir: work, Remote: "origin", SourceBranch: "fix/topic",
		IntegrationRef: "beta",
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.Deleted || !res.VerifiedAbsent || res.ExitCode() != ExitOK {
		t.Fatalf("cleanup must confirm live remote ancestry: %+v", res)
	}
	out := runGitTest(t, work, "ls-remote", "--heads", "origin", "refs/heads/fix/topic")
	if strings.TrimSpace(out) != "" {
		t.Fatalf("source branch still advertised: %q", out)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func TestGitRunnerEndToEndCleanup(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, remote, "init", "--bare", "-q")
	runGitTest(t, work, "init", "-q")
	runGitTest(t, work, "config", "user.name", "test")
	runGitTest(t, work, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "base.txt")
	runGitTest(t, work, "commit", "-q", "-m", "base")
	runGitTest(t, work, "branch", "-M", "beta")
	runGitTest(t, work, "remote", "add", "origin", remote)
	runGitTest(t, work, "push", "-q", "origin", "beta")

	runGitTest(t, work, "checkout", "-q", "-b", "fix/topic")
	if err := os.WriteFile(filepath.Join(work, "topic.txt"), []byte("topic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "topic.txt")
	runGitTest(t, work, "commit", "-q", "-m", "topic")
	runGitTest(t, work, "push", "-q", "origin", "fix/topic")

	// Merged branch is deleted and ls-remote verifies absence.
	runGitTest(t, work, "checkout", "-q", "beta")
	runGitTest(t, work, "merge", "-q", "--no-ff", "fix/topic", "-m", "merge topic")
	runGitTest(t, work, "push", "-q", "origin", "beta")

	res, err := Cleanup(context.Background(), Options{
		Dir: work, Remote: "origin", SourceBranch: "fix/topic",
		IntegrationRef: "beta",
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.Status != StatusDeleted || !res.Deleted || !res.VerifiedAbsent || res.ExitCode() != ExitOK {
		t.Fatalf("unexpected result: %+v", res)
	}
	out := runGitTest(t, work, "ls-remote", "--heads", "origin", "refs/heads/fix/topic")
	if strings.TrimSpace(out) != "" {
		t.Fatalf("source branch still advertised: %q", out)
	}

	// Protected beta is refused without touching the remote.
	res, err = Cleanup(context.Background(), Options{
		Dir: work, Remote: "origin", SourceBranch: "beta",
		IntegrationRef: "beta",
	})
	if err != nil {
		t.Fatalf("protected Cleanup: %v", err)
	}
	if res.Status != StatusSkippedProtected || !res.Protected || res.ExitCode() != ExitRefused {
		t.Fatalf("unexpected protected result: %+v", res)
	}
	out = runGitTest(t, work, "ls-remote", "--heads", "origin", "refs/heads/beta")
	if !strings.Contains(out, "refs/heads/beta") {
		t.Fatalf("protected beta disappeared: %q", out)
	}
}
