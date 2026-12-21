package lanelledger

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=settle-test", "GIT_AUTHOR_EMAIL=settle@example.invalid",
		"GIT_COMMITTER_NAME=settle-test", "GIT_COMMITTER_EMAIL=settle@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestSettleRefusesUnpushedBranch is the settlement half of the merge-source
// precheck: a lane whose branch is absent from origin must not settle.
func TestSettleRefusesUnpushedBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	l, dir := testLedger(t)
	ctx := context.Background()
	now := time.Now()
	l.opts.Now = func() time.Time { return now }

	remote := filepath.Join(dir, "remote.git")
	work := filepath.Join(dir, "work")
	gitRun(t, "", "init", "-q", "--bare", remote)
	gitRun(t, "", "init", "-q", work)
	gitRun(t, work, "config", "user.email", "settle@example.invalid")
	gitRun(t, work, "config", "user.name", "settle-test")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "base.txt")
	gitRun(t, work, "commit", "-q", "-m", "base")
	gitRun(t, work, "remote", "add", "origin", remote)
	gitRun(t, work, "push", "-q", "origin", "HEAD:main")

	// fix/pushed exists on origin; fix/unpushed exists only locally.
	gitRun(t, work, "checkout", "-q", "-b", "fix/pushed")
	if err := os.WriteFile(filepath.Join(work, "pushed.txt"), []byte("pushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "pushed.txt")
	gitRun(t, work, "commit", "-q", "-m", "pushed")
	gitRun(t, work, "push", "-q", "-u", "origin", "fix/pushed")
	gitRun(t, work, "checkout", "-q", "-b", "fix/unpushed")
	gitRun(t, work, "commit", "-q", "--allow-empty", "-m", "local only")

	tr := filepath.Join(dir, "turn.jsonl")
	writeTranscript(t, tr, `{"k":"turn_end","p":{"stopReason":"end_turn"}}`)

	_, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-unpushed", State: StateRunning, Branch: "fix/unpushed",
		Folder: work, TranscriptPath: tr,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.SettleLane(ctx, "lane-unpushed", SettleOptions{Now: now, SkipEvaluate: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Settled || res.Reason != "branch_unpushed" {
		t.Fatalf("unpushed branch must block settlement: %+v", res)
	}
	if !res.Evidence.BranchPushKnown || res.Evidence.BranchPushed {
		t.Fatalf("evidence: %+v", res.Evidence)
	}
	lane, _ := l.Get(ctx, "lane-unpushed")
	if lane.State == StateSettled {
		t.Fatalf("unpushed lane settled: %+v", lane)
	}

	_, err = l.Register(ctx, RegisterInput{
		LaneID: "lane-pushed", State: StateRunning, Branch: "fix/pushed",
		Folder: work, TranscriptPath: tr,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = l.SettleLane(ctx, "lane-pushed", SettleOptions{Now: now, SkipEvaluate: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Settled || res.Reason != "settled" || !res.Evidence.BranchPushed || !res.Evidence.RemoteVerified {
		t.Fatalf("pushed branch must settle: %+v", res)
	}

	// The explicit override settles a proven-absent branch, but records the
	// unpushed fact instead of pretending it was verified.
	_, err = l.Register(ctx, RegisterInput{
		LaneID: "lane-unpushed-allowed", State: StateRunning, Branch: "fix/unpushed",
		Folder: work, TranscriptPath: tr,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = l.SettleLane(ctx, "lane-unpushed-allowed", SettleOptions{
		Now: now, SkipEvaluate: true, AllowUnpushed: true, AllowNoHead: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Settled || res.Evidence.BranchPushed || !res.Evidence.BranchPushKnown {
		t.Fatalf("explicit override must settle while recording unpushed: %+v", res)
	}
}
