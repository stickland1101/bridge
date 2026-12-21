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

// outcomeRepo creates a bare origin plus a work clone with main pushed. It
// returns the work dir; branches are created per fixture.
func outcomeRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	work := filepath.Join(dir, "work")
	gitRun(t, "", "init", "-q", "--bare", remote)
	gitRun(t, "", "init", "-q", work)
	gitRun(t, work, "config", "user.email", "outcome@example.invalid")
	gitRun(t, work, "config", "user.name", "outcome-test")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "base.txt")
	gitRun(t, work, "commit", "-q", "-m", "base")
	gitRun(t, work, "branch", "-M", "main")
	gitRun(t, work, "remote", "add", "origin", remote)
	gitRun(t, work, "push", "-q", "origin", "HEAD:main")
	return work
}

func outcomeCommit(t *testing.T, work, branch string) string {
	t.Helper()
	gitRun(t, work, "checkout", "-q", "-B", branch, "main")
	if err := os.WriteFile(filepath.Join(work, strings.ReplaceAll(branch, "/", "_")+".txt"), []byte(branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-q", "-m", branch)
	return gitRun(t, work, "rev-parse", "HEAD")
}

func normalOutcomeTranscript(t *testing.T, path, marker string) {
	t.Helper()
	long := strings.Repeat("完成工作并给出结论。", 30)
	writeTranscript(t, path,
		`{"k":"turn_start","ts":1}`,
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"`+marker+` `+long+`"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
	)
}

// 7469 shape: a report/* branch whose push was refused (403) must not be
// counted as verified just because the lane says DONE.
func TestOutcomeReportBranchUnpushed(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	work := outcomeRepo(t)
	tr := filepath.Join(dir, "report.jsonl")
	normalOutcomeTranscript(t, tr, "LANE-REPORT-DONE")
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-7469", State: StateSettled, Branch: "report/one-20261221",
		Marker: "LANE-REPORT-DONE", Model: "m1", Folder: work, TranscriptPath: tr,
	}); err != nil {
		t.Fatal(err)
	}
	o, err := l.RecordOutcome(ctx, "lane-7469", OutcomeOptions{Now: time.Now(), GitTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if o.Outcome != OutcomeUnpushed || o.RemoteState != OutcomeRemoteAbsent {
		t.Fatalf("report branch outcome = %+v, want unpushed/absent", o)
	}
	lane, _ := l.Get(ctx, "lane-7469")
	if lane.State != StateSettled {
		t.Fatalf("outcome pass mutated lane: %+v", lane)
	}
}

// 7369 shape: DONE with no pushed head is unpushed, never settled_verified.
func TestOutcomeUnpushedDone(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	work := outcomeRepo(t)
	tr := filepath.Join(dir, "unpushed.jsonl")
	normalOutcomeTranscript(t, tr, "LANE-UNPUSHED-DONE")
	head := outcomeCommit(t, work, "fix/unpushed-done") // committed locally, not pushed
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-7369", State: StateSettled, Branch: "fix/unpushed-done",
		Marker: "LANE-UNPUSHED-DONE", Model: "m1", Folder: work, TranscriptPath: tr,
		Head: head, Evidence: map[string]any{"inbox_done": true},
	}); err != nil {
		t.Fatal(err)
	}
	o, err := l.RecordOutcome(ctx, "lane-7369", OutcomeOptions{Now: time.Now(), GitTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if o.Outcome != OutcomeUnpushed || o.RemoteState != OutcomeRemoteAbsent {
		t.Fatalf("unpushed DONE outcome = %+v", o)
	}
}

// 7462 shape: turn_end/end_turn with no text after the tool is silent for
// every model, not only the length-stop model the old 6015 guard knew.
func TestOutcomeSilentEmptyEndTurnModelIndependent(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	for i, model := range []string{"deepseek-v3", "claude-sonnet", "gemini-2.5", "gpt-5"} {
		laneID := "lane-7462-" + strings.ReplaceAll(model, ".", "-")
		tr := filepath.Join(dir, laneID+".jsonl")
		writeTranscript(t, tr,
			`{"k":"turn_start","ts":1}`,
			`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		)
		if _, err := l.Register(ctx, RegisterInput{
			LaneID: laneID, State: StateRunning, Branch: "fix/silent",
			Marker: "M-SILENT", Model: model, TranscriptPath: tr,
		}); err != nil {
			t.Fatal(err)
		}
		o, err := l.RecordOutcome(ctx, laneID, OutcomeOptions{Now: time.Now(), SkipRemote: true, Mode: OutcomeModeShadow})
		if err != nil {
			t.Fatal(err)
		}
		if o.Outcome != OutcomeSilentDegenerate {
			t.Fatalf("model %s outcome = %s (%v), want silent_degenerate", model, o.Outcome, o.Evidence)
		}
		_ = i
	}
}

// 7493 shape: a long-stalled tool tail is a zombie classification. The lane
// itself is left untouched (no session kill, no DB rewrite).
func TestOutcomeToolHangZombie(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	now := time.Now()
	tr := filepath.Join(dir, "hang.jsonl")
	writeTranscript(t, tr,
		`{"k":"turn_start","ts":1}`,
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}`,
	)
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-7493", State: StateRunning, Branch: "fix/hang",
		Model: "m1", TranscriptPath: tr,
		CreatedAt: now.Add(-2 * time.Hour).UnixMilli(), UpdatedAt: now.Add(-time.Hour).UnixMilli(), DispatchedAt: now.Add(-time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	o, err := l.RecordOutcome(ctx, "lane-7493", OutcomeOptions{Now: now, SkipRemote: true, StallAfter: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if o.Outcome != OutcomeZombie {
		t.Fatalf("tool hang outcome = %+v, want zombie", o)
	}
	lane, _ := l.Get(ctx, "lane-7493")
	if lane.State != StateRunning {
		t.Fatalf("zombie classification mutated lane state: %+v", lane)
	}
}

// PASS_TO_PASS: a genuinely pushed branch with marker and a real closing text.
func TestOutcomePushedVerified(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	work := outcomeRepo(t)
	head := outcomeCommit(t, work, "fix/pushed-ok")
	gitRun(t, work, "push", "-q", "origin", "fix/pushed-ok")
	tr := filepath.Join(dir, "pushed.jsonl")
	normalOutcomeTranscript(t, tr, "LANE-PUSHED-DONE")
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-p2p", State: StateSettled, Branch: "fix/pushed-ok",
		Marker: "LANE-PUSHED-DONE", Model: "m1", Folder: work, TranscriptPath: tr, Head: head,
	}); err != nil {
		t.Fatal(err)
	}
	o, err := l.RecordOutcome(ctx, "lane-p2p", OutcomeOptions{Now: time.Now(), GitTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if o.Outcome != OutcomeSettledVerified || o.RemoteState != OutcomeRemoteExists || o.RemoteHead != head {
		t.Fatalf("pushed PASS_TO_PASS outcome = %+v", o)
	}
}

// A verified head is cached for the TTL; after the TTL the missing branch is
// re-probed and becomes unpushed. No full ref listing is involved.
func TestOutcomeRemoteCacheTTL(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	work := outcomeRepo(t)
	head := outcomeCommit(t, work, "fix/cache-me")
	gitRun(t, work, "push", "-q", "origin", "fix/cache-me")
	tr := filepath.Join(dir, "cache.jsonl")
	normalOutcomeTranscript(t, tr, "LANE-CACHE-DONE")
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-cache", State: StateSettled, Branch: "fix/cache-me",
		Marker: "LANE-CACHE-DONE", Folder: work, TranscriptPath: tr, Head: head,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first, err := l.RecordOutcome(ctx, "lane-cache", OutcomeOptions{Now: now, GitTimeout: 5 * time.Second, CacheTTL: 10 * time.Minute})
	if err != nil || first.Outcome != OutcomeSettledVerified {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	gitRun(t, work, "push", "-q", "origin", "--delete", "fix/cache-me")
	second, err := l.RecordOutcome(ctx, "lane-cache", OutcomeOptions{Now: now.Add(time.Minute), GitTimeout: 5 * time.Second, CacheTTL: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != OutcomeSettledVerified || !evidenceBool(second.Evidence, "remote_cached") {
		t.Fatalf("cached second = %+v, want verified/cached", second)
	}
	third, err := l.RecordOutcome(ctx, "lane-cache", OutcomeOptions{Now: now.Add(11 * time.Minute), GitTimeout: 5 * time.Second, CacheTTL: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if third.Outcome != OutcomeUnpushed || third.RemoteState != OutcomeRemoteAbsent {
		t.Fatalf("after TTL = %+v, want unpushed/absent", third)
	}
}
