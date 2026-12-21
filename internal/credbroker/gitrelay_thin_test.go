package credbroker

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// thinTestContent returns a large blob whose small marker difference makes
// pack-objects emit a REF_DELTA against the previous version. A stateless-RPC
// push uses --thin, so the base blob is omitted from the incoming pack.
func thinTestContent(marker string) string {
	var b strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&b, "line %05d: payload payload payload payload payload payload\n", i)
	}
	b.WriteString("marker=" + marker + "\n")
	return b.String()
}

// TestE2EThinPackPushAncestry covers the real smart-HTTP shape: the push pack
// is thin and its REF_DELTA base lives on another upstream branch (main), or
// on the existing lane branch tip. Policy must stay intact: protected refs,
// force/non-fast-forward updates are still refused.
func TestE2EThinPackPushAncestry(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	// Seed a large file on main directly, outside the relay, so a lane edit
	// produces a thin delta pack based on main's blob.
	upstreamWork := filepath.Join(t.TempDir(), "upstream-big")
	e.mustRun("", "clone", "-q", e.bare, upstreamWork)
	e.commit(upstreamWork, "big.txt", thinTestContent("upstream-main"), "seed big file")
	e.mustRun(upstreamWork, "push", "-q", "origin", "HEAD:refs/heads/main")
	mainTip := e.bareRev("refs/heads/main")

	work := e.clone("thin-work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/thin")
	e.commit(work, "big.txt", thinTestContent("lane-new-branch"), "thin pack new branch")
	firstTip := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/thin")...); err != nil {
		t.Fatalf("thin pack push of a new fix branch must succeed: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/thin"); got != firstTip {
		t.Fatalf("upstream fix/thin = %s, want %s", got, firstTip)
	}

	// A second edit on the existing lane branch is a fast-forward with a
	// thin delta based on that branch's previous tip.
	e.commit(work, "big.txt", thinTestContent("lane-fast-forward"), "thin pack fast-forward")
	secondTip := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/thin")...); err != nil {
		t.Fatalf("thin pack fast-forward push must succeed: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/thin"); got != secondTip {
		t.Fatalf("upstream fix/thin = %s, want %s", got, secondTip)
	}

	// Protected refs stay refused even when the pack is thin and otherwise
	// fast-forwardable.
	e.commit(work, "big.txt", thinTestContent("protected-main"), "would update main")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/main")...); err == nil {
		t.Fatalf("push to protected main must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/main"); got != mainTip {
		t.Fatalf("protected main moved: %s != %s", got, mainTip)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != "refs/heads/main" {
		t.Fatalf("want protected-ref deny on refs/heads/main, got %+v", ev)
	}

	// A force push with a thin pack must still fail as non-fast-forward and
	// leave the upstream lane branch untouched.
	bad := e.clone("thin-force")
	e.fetch(bad)
	e.mustRun(bad, "checkout", "-q", "-B", "fix/thin", "origin/fix/thin")
	e.mustRun(bad, "reset", "-q", "--hard", "origin/main")
	e.commit(bad, "big.txt", thinTestContent("forced-thin"), "forced thin rewrite")
	if out, err := e.run(bad, append(authArgs(e.token), "push", "-q", "--force", "origin", "HEAD:refs/heads/fix/thin")...); err == nil {
		t.Fatalf("forced thin push must fail:\n%s", out)
	}
	if got := e.bareRev("refs/heads/fix/thin"); got != secondTip {
		t.Fatalf("force push moved fix/thin: %s != %s", got, secondTip)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) || ev.Scope != "refs/heads/fix/thin" {
		t.Fatalf("want non-fast-forward deny on refs/heads/fix/thin, got %+v", ev)
	}
}

// TestE2EThinPackHistoricalBase forces a thin delta against an object that is
// reachable only from history (main's previous tip), not from the current
// depth-1 snapshot of any branch. The broker must deepen the mirror to resolve
// it instead of falsely denying a valid fast-forward/new-branch update.
func TestE2EThinPackHistoricalBase(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	upstreamWork := filepath.Join(t.TempDir(), "upstream-history")
	e.mustRun("", "clone", "-q", e.bare, upstreamWork)
	e.commit(upstreamWork, "big.txt", thinTestContent("history-A"), "history A")
	oldCommit := strings.TrimSpace(mustStdout(t, upstreamWork, e, "rev-parse", "HEAD"))
	// Make main's current snapshot completely different, so the new branch's
	// blob deltas against the historical A blob rather than main's tip blob.
	var different strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&different, "completely different content %05d abcdefghijklmnopqrstuvwxyz\n", i)
	}
	e.commit(upstreamWork, "big.txt", different.String(), "history B")
	e.mustRun(upstreamWork, "push", "-q", "origin", "HEAD:refs/heads/main")

	work := e.clone("history-work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/history", oldCommit)
	e.commit(work, "big.txt", thinTestContent("history-C"), "branch from old history")
	tip := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/history")...); err != nil {
		t.Fatalf("thin pack based on historical object must succeed: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/history"); got != tip {
		t.Fatalf("upstream fix/history = %s, want %s", got, tip)
	}
}

// TestE2EShallowClonePush covers ordinary pushes from a shallow lane clone.
// Git announces the shallow boundary as pkt-lines before the command list;
// those must not be mistaken for malformed commands, and the thin pack still
// needs the ancestry mirror to resolve its base.
func TestE2EShallowClonePush(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	upstreamWork := filepath.Join(t.TempDir(), "upstream-shallow")
	e.mustRun("", "clone", "-q", e.bare, upstreamWork)
	e.commit(upstreamWork, "big.txt", thinTestContent("shallow-base"), "seed big file")
	e.mustRun(upstreamWork, "push", "-q", "origin", "HEAD:refs/heads/main")

	work := e.clone("shallow-work", "--depth=1")
	e.mustRun(work, "checkout", "-q", "-b", "fix/shallow")
	e.commit(work, "big.txt", thinTestContent("shallow-lane"), "shallow clone push")
	tip := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/shallow")...); err != nil {
		t.Fatalf("push from shallow clone must succeed: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/shallow"); got != tip {
		t.Fatalf("upstream fix/shallow = %s, want %s", got, tip)
	}
}
