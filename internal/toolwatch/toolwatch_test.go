package toolwatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

func TestWatchdogFirstFailFixtures(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)

	t.Run("frozen_batch_unclosed_and_connection_dead_is_dead", func(t *testing.T) {
		ev := Evidence{
			LaneID: "lane-frozen", OpenTools: []string{"tool_call tc-1 (bash)"},
			ToolCallID: "tc-1", CurrentTool: "bash",
			HeartbeatSeen: true, HeartbeatAt: now.Add(-14 * time.Hour),
			LastProgressAt: now.Add(-14 * time.Hour),
			LeaseExpiresAt: now.Add(-13 * time.Hour),
		}
		dec := Evaluate(ev, Thresholds{}, now)
		if dec.State != StateDead || !dec.Dead {
			t.Fatalf("want dead, got %+v", dec)
		}
		if dec.Reason != ReasonConnectionDead || !contains(dec.ConnectionProof, "lease_expired") {
			t.Fatalf("want lease connection proof, got reason=%s proof=%v", dec.Reason, dec.ConnectionProof)
		}
	})

	t.Run("frozen_batch_no_heartbeat_progress_dead_without_lease", func(t *testing.T) {
		ev := Evidence{
			LaneID: "lane-frozen2", OpenTools: []string{"tool_call tc-2 (wait)"},
			HeartbeatSeen: true, HeartbeatAt: now.Add(-2 * time.Hour),
			LastProgressAt: now.Add(-2 * time.Hour),
		}
		dec := Evaluate(ev, DefaultThresholds(), now)
		if dec.State != StateDead || dec.Reason != ReasonHeartbeatNoProgress {
			t.Fatalf("want dead by heartbeat/no-progress, got %+v", dec)
		}
		if !contains(dec.ConnectionProof, "heartbeat_stale") {
			t.Fatalf("missing heartbeat_stale proof: %v", dec.ConnectionProof)
		}
	})

	t.Run("7487_stop_long_with_heartbeat_is_suspect_not_killed", func(t *testing.T) {
		ev := Evidence{
			LaneID: "lane-7487", OpenTools: []string{"tool_call tc-9 (go test ./...)"},
			HeartbeatSeen: true, HeartbeatAt: now.Add(-3 * time.Second),
			ToolElapsedMS:  (45 * time.Minute).Milliseconds(),
			LastProgressAt: now.Add(-45 * time.Minute),
		}
		dec := Evaluate(ev, DefaultThresholds(), now)
		if dec.State != StateSuspect || dec.Dead || !dec.Suspect {
			t.Fatalf("want suspect (not dead), got %+v", dec)
		}
		if dec.Reason != ReasonStopLongHeartbeatPresent {
			t.Fatalf("want stop_long reason, got %s", dec.Reason)
		}
	})

	t.Run("long_go_test_heartbeat_alive_not_miskilled", func(t *testing.T) {
		ev := Evidence{
			LaneID: "lane-gotest", OpenTools: []string{"tool_call tc-gt (go test ./...)"},
			HeartbeatSeen: true, HeartbeatAt: now.Add(-10 * time.Second),
			ToolElapsedMS:  (25 * time.Minute).Milliseconds(),
			LastProgressAt: now.Add(-20 * time.Millisecond),
		}
		dec := Evaluate(ev, DefaultThresholds(), now)
		if dec.State != StateAlive || dec.Dead || dec.Suspect {
			t.Fatalf("long tool with heartbeat+progress must stay alive, got %+v", dec)
		}
		ev.LastProgressAt = now.Add(-25 * time.Minute)
		dec = Evaluate(ev, DefaultThresholds(), now)
		if dec.Dead || dec.State != StateSuspect {
			t.Fatalf("stale-progress+fresh-heartbeat must be suspect not dead, got %+v", dec)
		}
	})

	t.Run("waiting_token_exemption", func(t *testing.T) {
		ev := Evidence{
			LaneID: "lane-wait", OpenTools: []string{"tool_call tc-w (wait_actor)"},
			WaitingToken:  "wait-external-123",
			HeartbeatSeen: true, HeartbeatAt: now.Add(-3 * time.Hour),
			ToolElapsedMS: (4 * time.Hour).Milliseconds(),
		}
		dec := Evaluate(ev, DefaultThresholds(), now)
		if dec.State != StateAlive || dec.Dead || !dec.WaitingExempt {
			t.Fatalf("waiting_token must exempt from timeout/silence death, got %+v", dec)
		}
		ev.LeaseDead = true
		dec = Evaluate(ev, DefaultThresholds(), now)
		if dec.State != StateDead || !dec.Dead {
			t.Fatalf("explicit connection death must win, got %+v", dec)
		}
	})

	t.Run("zero_threshold_is_unlimited_escape", func(t *testing.T) {
		th := Thresholds{HeartbeatStaleAfter: 75 * time.Second}
		ev := Evidence{
			LaneID: "lane-unlimited", OpenTools: []string{"tool_call tc-u (x)"},
			HeartbeatSeen: true, HeartbeatAt: now.Add(-10 * time.Hour),
			ToolElapsedMS: (20 * time.Hour).Milliseconds(),
		}
		dec := Evaluate(ev, th, now)
		if dec.Dead {
			t.Fatalf("zero DeadAfter must disable dead escalation, got %+v", dec)
		}
	})
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestCollectEvidenceAndStreamDropFixture(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	tr := filepath.Join(dir, "transcript.jsonl")
	lines := []string{
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-1","title":"bash"}}`,
		`{"k":"update","p":{"sessionUpdate":"tool_call_update","toolCallId":"tc-1","status":"in_progress"}}`,
	}
	if err := os.WriteFile(tr, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "sessions.jsonl")
	hb := map[string]any{
		"ts": now.Add(-20 * time.Second).Unix(), "ts_ms": now.Add(-20 * time.Second).UnixMilli(),
		"id": "lane-log", "kind": "HEARTBEAT", "trace": "trace-lane-log",
		"current_tool": "bash", "tool_call_id": "tc-1", "tool_elapsed_ms": 5000,
	}
	raw, _ := json.Marshal(hb)
	if err := os.WriteFile(logPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	lane := lanelledger.Lane{
		LaneID: "lane-log", SessionID: "lane-log", Branch: "fix/x",
		TranscriptPath: tr, Folder: dir,
	}
	lane.Metadata = map[string]any{"trace": "trace-lane-log"}
	ev := CollectEvidence(lane, Options{Now: now, SessionLogPath: logPath, SkipExecDead: true})
	dec := Evaluate(ev, DefaultThresholds(), now)
	if dec.State != StateAlive || dec.Dead {
		t.Fatalf("live heartbeat + open tool should be alive, got %+v ev=%+v", dec, ev)
	}
	if len(ev.OpenTools) != 1 || ev.CurrentTool != "bash" || ev.WaitingToken != "" {
		t.Fatalf("unexpected collected evidence: %+v", ev)
	}

	info, err := dispatch.InspectTranscript(tr)
	if err != nil || len(info.OpenTools) != 1 {
		t.Fatalf("inspect open tools: %+v err=%v", info, err)
	}
	frames := string(dispatch.ToolFailureUpdateLines("sess-1", "transport_abnormal_close", info.OpenTools))
	if !strings.Contains(frames, `"status":"failed"`) || !strings.Contains(frames, "UNKNOWN") ||
		!strings.Contains(frames, `"toolCallId":"tc-1"`) || !strings.Contains(frames, `"sessionUpdate":"tool_call_update"`) {
		t.Fatalf("bad stream-drop failure frame: %s", frames)
	}
}

func TestReclaimShadowThenActiveWithRealLedgerAndQueue(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	queuePath := filepath.Join(dir, "queue.db")
	led, err := lanelledger.Open(ctx, lanelledger.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()
	q, err := lanequeue.Open(lanequeue.Options{Path: queuePath, LedgerPath: filepath.Join(dir, "dispatch.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	tr := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(tr, []byte(`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-1","title":"go test"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapDir := filepath.Join(dir, "session-git")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(snapDir, "trace-reclaim.json")
	if err := os.WriteFile(snapPath, []byte(`{"version":2,"head":"abc123","dirty":true,"repos":[{"path":"`+work+`","head":"abc123","branch":"fix/reclaim","dirty":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	orig, err := q.Enqueue(ctx, lanequeue.EnqueueRequest{
		DispatchID: "disp-orig-1", TicketID: "ticket-orig-1", AgentType: "task",
		EnvTier: "prod", LaneID: "lane-reclaim", WorkingDir: work,
		Prompt: "original task body", Model: "m1",
	})
	if err != nil {
		t.Fatalf("enqueue orig: %v", err)
	}
	lane, err := led.Register(ctx, lanelledger.RegisterInput{
		LaneID: "lane-reclaim", State: lanelledger.StateRunning, Branch: "fix/reclaim",
		Folder: work, TranscriptPath: tr, Head: "abc123", TicketID: orig.Ticket.TicketID,
		DispatchID: orig.Ticket.DispatchID, ExternalID: "trace-reclaim",
	})
	if err != nil {
		t.Fatal(err)
	}
	lane.Metadata = map[string]any{"trace": "trace-reclaim"}
	ev := Evidence{
		LaneID: lane.LaneID, OpenTools: []string{"tool_call tc-1 (go test)"},
		HeartbeatSeen: true, HeartbeatAt: now.Add(-3 * time.Hour),
		LastProgressAt: now.Add(-3 * time.Hour),
		LeaseExpiresAt: now.Add(-2 * time.Hour), Trace: "trace-reclaim",
	}
	dec := Evaluate(ev, DefaultThresholds(), now)
	if !dec.Dead {
		t.Fatalf("fixture must be dead: %+v", dec)
	}
	opts := ReclaimOptions{
		Now: now, SnapshotDir: snapDir, ReclaimDir: filepath.Join(dir, "reclaim"),
		Ledger: led, Queue: q, SkipRemote: true,
	}
	sres, err := Reclaim(ctx, lane, ev, dec, opts)
	if err != nil {
		t.Fatalf("shadow reclaim: %v", err)
	}
	if !sres.Shadow || !sres.Reclaimed || sres.Redispatch == nil || sres.Redispatch.Enqueued {
		t.Fatalf("shadow should generate ticket only: %+v", sres)
	}
	if sres.Outcome == nil || sres.Outcome.Outcome != lanelledger.OutcomeZombie || sres.Outcome.Mode != lanelledger.OutcomeModeShadow {
		t.Fatalf("outcome must align 7512 zombie/shadow: %+v", sres.Outcome)
	}
	if sres.Snapshot.Status != "found" || sres.Snapshot.Path != snapPath {
		t.Fatalf("snapshot not found: %+v", sres.Snapshot)
	}
	if _, err := os.Stat(sres.CheckpointPath); err != nil {
		t.Fatalf("checkpoint missing: %v", err)
	}
	if _, err := q.Get(ctx, sres.Redispatch.DispatchID); err == nil {
		t.Fatalf("shadow must not enqueue redispatch")
	}
	row, ok, err := led.GetOutcome(ctx, lane.LaneID)
	if err != nil || !ok || row.Outcome != lanelledger.OutcomeZombie {
		t.Fatalf("outcome row missing: %+v ok=%v err=%v", row, ok, err)
	}

	bad := opts
	bad.Activate = true
	if _, err := Reclaim(ctx, lane, ev, dec, bad); !errors.Is(err, ErrActivationNotReviewed) {
		t.Fatalf("active without reason should refuse, got %v", err)
	}
	if _, err := q.Get(ctx, sres.Redispatch.DispatchID); err == nil {
		t.Fatalf("refused active must not enqueue")
	}

	active := opts
	active.Activate = true
	active.ActivationReason = "smoke: reviewed shadow exit gate: " + ShadowExitConditions()
	ares, err := Reclaim(ctx, lane, ev, dec, active)
	if err != nil {
		t.Fatalf("active reclaim: %v", err)
	}
	if !ares.Redispatch.Enqueued || ares.Redispatch.Result == nil {
		t.Fatalf("active should enqueue: %+v", ares)
	}
	tk, err := q.Get(ctx, ares.Redispatch.DispatchID)
	if err != nil {
		t.Fatalf("redispatch ticket not in queue: %v", err)
	}
	if !strings.Contains(tk.Prompt, "original task body") || !strings.Contains(tk.Prompt, ares.CheckpointPath) ||
		!strings.Contains(tk.Prompt, "ticket-orig-1") || !strings.Contains(tk.Prompt, snapPath) {
		t.Fatalf("redispatch ticket missing original+checkpoint/snapshot: %s", tk.Prompt)
	}
}
