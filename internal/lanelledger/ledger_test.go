package lanelledger

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	l, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, dir
}

func TestStateMachineLegacyAndTransitions(t *testing.T) {
	if got := CanonicalState("active"); got != StateRunning {
		t.Fatalf("active -> %s, want running", got)
	}
	if got := CanonicalState("completed"); got != StateSettled {
		t.Fatalf("completed -> %s, want settled", got)
	}
	if got := CanonicalState("cancelled"); got != StateAbandoned {
		t.Fatalf("cancelled -> %s", got)
	}
	if !CanTransition("completed", StateMerged) {
		t.Fatal("legacy completed -> merged must be allowed")
	}
	if !CanTransition(StateSettled, StateDeployed) {
		t.Fatal("settled -> deployed must be allowed")
	}
	if CanTransition(StateSettled, StateRunning) {
		t.Fatal("settled -> running must be rejected")
	}
	if !CanTransition(StateRunning, StateRunning) {
		t.Fatal("same-state no-op must be allowed")
	}
}

func TestRegisterIdempotentLifecycle(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	l.opts.Now = func() time.Time { return time.UnixMilli(now) }
	lane, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-1", State: StateQueued, Branch: "feat/x", Marker: "DONE-X",
		Model: "gpt-5", TaskClass: "code", QueuedAt: now,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if lane.State != StateQueued || lane.StateLabel == "" {
		t.Fatalf("unexpected lane: %+v", lane)
	}
	// Re-register without state must not churn or regress.
	before := lane.UpdatedAt
	same, err := l.Register(ctx, RegisterInput{LaneID: "lane-1"})
	if err != nil {
		t.Fatalf("re-register: %v", err)
	}
	if same.State != StateQueued || same.Branch != "feat/x" || same.UpdatedAt != before {
		t.Fatalf("no-op register changed lane: %+v", same)
	}
	if _, err := l.Register(ctx, RegisterInput{LaneID: "lane-1", State: StateRunning}); err != nil {
		t.Fatalf("to running: %v", err)
	}
	if _, err := l.Register(ctx, RegisterInput{LaneID: "lane-1", State: StateSettled}); err != nil {
		t.Fatalf("to settled: %v", err)
	}
	if _, err := l.Register(ctx, RegisterInput{LaneID: "lane-1", State: StateRunning}); err == nil {
		t.Fatal("settled -> running must fail")
	}
	evs, err := l.ListLaneEvents(ctx, "lane-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Kind == "illegal_transition" && e.FromState == StateSettled && e.ToState == StateRunning {
			found = true
		}
	}
	if !found {
		t.Fatalf("illegal transition was not journaled: %+v", evs)
	}
}

func writeTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendTranscript(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

func TestAnalyzeAndHeartbeatLiveness(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	root := filepath.Join(dir, "acp-transcripts")
	tr := filepath.Join(root, "sess-1.jsonl")
	writeTranscript(t, tr,
		`{"k":"turn_start","ts":1}`,
		`{"k":"text","text":"working"}`,
	)
	now := time.Now()
	l.opts.Now = func() time.Time { return now }
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-live", State: StateDispatching, SessionID: "sess-1",
		TranscriptPath: tr, Model: "m1", TaskClass: "code",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := l.Scan(ctx, ScanOptions{Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "no-inbox")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Transcripts.Live != 1 {
		t.Fatalf("first growth should be live: %+v", res.Transcripts)
	}
	lane, _ := l.Get(ctx, "lane-live")
	if !lane.HeartbeatLive || lane.State != StateRunning || lane.HeartbeatBytes == 0 {
		t.Fatalf("lane after live scan: %+v", lane)
	}
	// No growth: not live, still running before stall threshold.
	now = now.Add(2 * time.Second)
	res, _ = l.Scan(ctx, ScanOptions{Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "no-inbox"), StallAfter: 10 * time.Second})
	if res.Transcripts.Live != 0 {
		t.Fatalf("no growth must not be live: %+v", res.Transcripts)
	}
	lane, _ = l.Get(ctx, "lane-live")
	if lane.State != StateRunning {
		t.Fatalf("lane should still be running before stall: %s", lane.State)
	}
	now = now.Add(20 * time.Second)
	_, _ = l.Scan(ctx, ScanOptions{Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "no-inbox"), StallAfter: 10 * time.Second})
	lane, _ = l.Get(ctx, "lane-live")
	if lane.State != StateStalled {
		t.Fatalf("lane should be stalled: %s", lane.State)
	}
	// Growth revives.
	appendTranscript(t, tr, `{"k":"text","text":"more"}`)
	now = now.Add(2 * time.Second)
	res, _ = l.Scan(ctx, ScanOptions{Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "no-inbox"), StallAfter: 10 * time.Second})
	if res.Transcripts.Live != 1 {
		t.Fatalf("new bytes should revive: %+v", res.Transcripts)
	}
	lane, _ = l.Get(ctx, "lane-live")
	if lane.State != StateRunning {
		t.Fatalf("revived lane state: %s", lane.State)
	}
}

func TestSettleAndAutoEvaluate(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	root := filepath.Join(dir, "acp-transcripts")
	tr := filepath.Join(root, "sess-s.jsonl")
	writeTranscript(t, tr,
		`{"k":"turn_start","ts":1}`,
		`{"k":"text","text":"MARKER-OK 任务完成 go test ./... ok"}`,
		`{"k":"usage","usage":{"context_tokens":12345}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"},"usage":{"total_tokens":2000}}`,
	)
	now := time.Now()
	l.opts.Now = func() time.Time { return now }
	_, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-settle", State: StateRunning, SessionID: "sess-s",
		Branch: "feat/x", Marker: "MARKER-OK", Head: "0123456789abcdef0123456789abcdef01234567",
		Model: "gpt-5", TaskClass: "code", TranscriptPath: tr,
		ContextPeak: 12345, CheckpointCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Scan(ctx, ScanOptions{Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "no-inbox")})
	if err != nil {
		t.Fatal(err)
	}
	if res.SettledN != 1 || res.Settled[0].Reason != "settled" {
		t.Fatalf("expected settled: %+v", res)
	}
	lane, _ := l.Get(ctx, "lane-settle")
	if lane.State != StateSettled || lane.SettledAt == 0 {
		t.Fatalf("lane not settled: %+v", lane)
	}
	ev, ok, err := l.GetEvaluation(ctx, "lane-settle")
	if err != nil || !ok {
		t.Fatalf("evaluation missing: %v %v", ev, err)
	}
	if ev.Verdict != "pass" || ev.Score < 80 || !ev.Quality.TestsPassed || ev.FailureClass != "none" {
		t.Fatalf("unexpected evaluation: %+v", ev)
	}
	if ev.Delivery.Score != 50 || !ev.Delivery.MarkerVerified || len(ev.TestEvidence) == 0 {
		t.Fatalf("delivery evidence: %+v", ev.Delivery)
	}
	snap, err := l.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Empty || len(snap.ByModel) != 1 || snap.ByModel[0].Pass != 1 {
		t.Fatalf("snapshot aggregate: %+v", snap)
	}
}

func TestFailureClassificationAndSettlementGuards(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	now := time.Now()
	l.opts.Now = func() time.Time { return now }
	root := filepath.Join(dir, "acp-transcripts")
	tr := filepath.Join(root, "tail.jsonl")
	// Tail not turn_end => cannot settle.
	writeTranscript(t, tr, `{"k":"text","text":"still going"}`)
	_, _ = l.Register(ctx, RegisterInput{LaneID: "lane-tail", State: StateRunning, TranscriptPath: tr, Branch: "b", Head: "0123456789abcdef0123456789abcdef01234567"})
	sr, err := l.SettleLane(ctx, "lane-tail", SettleOptions{Now: now, TranscriptRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if sr.Settled || sr.Reason == "" {
		t.Fatalf("tail must not settle: %+v", sr)
	}
	// Marker mismatch blocks settlement.
	tr2 := filepath.Join(root, "marker.jsonl")
	writeTranscript(t, tr2, `{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	_, _ = l.Register(ctx, RegisterInput{LaneID: "lane-marker", State: StateRunning, Marker: "WANT", Branch: "b", Head: "0123456789abcdef0123456789abcdef01234567", TranscriptPath: tr2})
	sr, _ = l.SettleLane(ctx, "lane-marker", SettleOptions{Now: now, TranscriptRoot: root})
	if sr.Settled || !strings.Contains(sr.Reason, "marker") {
		t.Fatalf("marker mismatch must fail: %+v", sr)
	}
	// Failure classification via blocked inbox summary.
	_, _ = l.Register(ctx, RegisterInput{LaneID: "lane-fail", State: StateBlocked, LastError: "lease expired; claim token fenced", Model: "m", TaskClass: "code"})
	ev, err := l.EvaluateLane(ctx, "lane-fail", EvalOptions{Now: now, TranscriptRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if ev.FailureClass != "lease" || ev.Verdict != "fail" || !strings.Contains(ev.Conclusion, "lease") {
		t.Fatalf("failure eval: %+v", ev)
	}
	if normalizeFailureClass("任务过大") != "task_too_large" || classifyFailure("context window exceeded", 0, StateBlocked) != "task_too_large" {
		t.Fatal("task_too_large classification broken")
	}
}

func TestInboxIdempotent(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	now := time.Now()
	inbox := filepath.Join(dir, "lane-inbox", "lane-inbox-1")
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := now.UTC().Format("20060102T150405Z")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(inbox, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("1-start-"+ts+".json", `{"summary":"started","branch":"feat/inbox","external_id":"ext-1"}`)
	write("2-milestone-"+ts+".json", `{"summary":"checkpoint 1"}`)
	write("3-done-"+ts+".json", `{"summary":"done","branch":"feat/inbox","marker":"M-INBOX","commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	r1, err := l.IngestInbox(ctx, filepath.Join(dir, "lane-inbox"), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Available || r1.New != 3 {
		t.Fatalf("first inbox: %+v", r1)
	}
	lane, err := l.Get(ctx, "lane-inbox-1")
	if err != nil {
		t.Fatal(err)
	}
	if lane.State != StateRunning || lane.CheckpointCount != 1 || lane.Marker != "M-INBOX" || lane.Branch != "feat/inbox" {
		t.Fatalf("inbox lane: %+v", lane)
	}
	r2, err := l.IngestInbox(ctx, filepath.Join(dir, "lane-inbox"), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if r2.New != 0 || r2.Skipped != 3 {
		t.Fatalf("second inbox must be idempotent: %+v", r2)
	}
	lane2, _ := l.Get(ctx, "lane-inbox-1")
	if lane2.CheckpointCount != 1 {
		t.Fatalf("checkpoint double counted: %d", lane2.CheckpointCount)
	}
}

func TestBackfillIdempotentAndEmpty(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	now := time.Now()

	// Missing codeg DB is an empty state, not an error.
	miss, err := l.Backfill(ctx, BackfillOptions{Now: now, CodegDB: filepath.Join(dir, "missing.db"), InboxRoot: filepath.Join(dir, "no-inbox"), TranscriptRoot: filepath.Join(dir, "no-tr")})
	if err != nil || miss.Available || miss.Reason == "" {
		t.Fatalf("missing codeg: %+v %v", miss, err)
	}

	// Empty ledger snapshot.
	l2, _ := testLedger(t)
	snap, err := l2.Snapshot(ctx)
	if err != nil || !snap.Empty || len(snap.Lanes) != 0 {
		t.Fatalf("empty snapshot: %+v %v", snap, err)
	}
	rec, err := l2.ReconcilePlan(ctx, filepath.Join(dir, "missing-PLAN.md"))
	if err != nil || rec.PlanAvailable || len(rec.PlanItems) != 0 {
		t.Fatalf("missing plan: %+v %v", rec, err)
	}

	// Fixture codeg DB with one completed conversation + transcript.
	codeg := filepath.Join(dir, "codeg.db")
	db, err := sql.Open("sqlite", "file:"+codeg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE conversations (
		id TEXT PRIMARY KEY, title TEXT, status TEXT, model TEXT, task_class TEXT,
		working_dir TEXT, branch TEXT, marker TEXT, created_at INTEGER, updated_at INTEGER)`)
	if err != nil {
		t.Fatal(err)
	}
	created := now.Add(-time.Hour).UnixMilli()
	updated := now.Add(-30 * time.Minute).UnixMilli()
	_, err = db.Exec(`INSERT INTO conversations(id,title,status,model,task_class,working_dir,branch,marker,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, "conv-1", "done task", "completed", "gpt-5", "code", dir, "feat/bf", "BF-MARK", created, updated)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	trRoot := filepath.Join(dir, "tr")
	writeTranscript(t, filepath.Join(trRoot, "conv-1.jsonl"),
		`{"k":"text","text":"BF-MARK go test ./... ok"}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)

	b1, err := l.Backfill(ctx, BackfillOptions{Now: now, CodegDB: codeg, TranscriptRoot: trRoot, InboxRoot: filepath.Join(dir, "no-inbox")})
	if err != nil {
		t.Fatal(err)
	}
	if !b1.Available || b1.Scanned != 1 || b1.Imported != 1 || b1.Evaluated != 1 {
		t.Fatalf("backfill first: %+v", b1)
	}
	ev1, ok, _ := l.GetEvaluation(ctx, "conv-1")
	if !ok {
		t.Fatal("backfill evaluation missing")
	}
	b2, err := l.Backfill(ctx, BackfillOptions{Now: now.Add(time.Minute), CodegDB: codeg, TranscriptRoot: trRoot, InboxRoot: filepath.Join(dir, "no-inbox")})
	if err != nil {
		t.Fatal(err)
	}
	if b2.Imported != 0 || b2.Unchanged != 1 {
		t.Fatalf("backfill not idempotent: %+v", b2)
	}
	ev2, _, _ := l.GetEvaluation(ctx, "conv-1")
	if ev2.EvaluatedAt != ev1.EvaluatedAt || ev2.Score != ev1.Score {
		t.Fatalf("evaluation rewritten on rerun: %+v vs %+v", ev1, ev2)
	}
	// Old row outside window is skipped.
	_, err = l.Register(ctx, RegisterInput{LaneID: "old-lane", State: StateQueued, CreatedAt: now.Add(-10 * 24 * time.Hour).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	lane, _ := l.Get(ctx, "conv-1")
	if lane.State != StateSettled || lane.Model != "gpt-5" || lane.Folder != dir {
		t.Fatalf("backfilled lane: %+v", lane)
	}
}
