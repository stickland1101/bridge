package lanelledger

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

func TestClassifyLaneFiveFixturesAndNeverKillLive(t *testing.T) {
	now := int64(1_000_000_000)
	opts := ReconcileOptions{
		SpawnAfter: 15 * time.Minute, StallAfter: 10 * time.Minute,
		ZombieAfter: 90 * time.Minute, MergeAfter: 2 * time.Hour, MergeP0After: 6 * time.Hour,
	}
	base := Lane{LaneID: "lane-x", State: StateRunning, ExternalID: "ext", HeartbeatBytes: 100, DispatchedAt: now - int64(time.Hour/time.Millisecond)}
	cases := []struct {
		name      string
		lane      Lane
		tail      lanequeue.TailEvidence
		tailOK    bool
		size      int64
		stopped   int64
		wantClass string
		wantState string
		wantFail  string
	}{
		{
			name: "live growth even when DB says stalled", lane: func() Lane { l := base; l.State = StateStalled; return l }(),
			size: 150, stopped: int64(4 * time.Hour / time.Millisecond),
			wantClass: "live", wantState: StateRunning,
		},
		{
			name: "zombie stopped long", lane: base, size: 100,
			stopped:   int64(91 * time.Minute / time.Millisecond),
			wantClass: "zombie", wantState: StateStalled, wantFail: "zombie",
		},
		{
			name: "silent length", lane: base, size: 100, stopped: int64(time.Minute / time.Millisecond),
			tail: lanequeue.TailEvidence{Kind: "turn_end", HasTurnEnd: true, StopReason: "end_turn", HasTool: true, Silent: true}, tailOK: true,
			wantClass: "silent_length", wantState: StateStalled, wantFail: "silent_length",
		},
		{
			name: "no external id", lane: func() Lane {
				l := base
				l.State, l.ExternalID, l.HeartbeatBytes = StateDispatching, "", 0
				return l
			}(), size: 0, stopped: int64(time.Hour / time.Millisecond),
			wantClass: "no_external", wantState: StateAbandoned, wantFail: "no_external",
		},
		{
			name: "settled not merged overdue", lane: func() Lane {
				l := base
				l.State, l.SettledAt = StateSettled, now-int64(3*time.Hour/time.Millisecond)
				return l
			}(), size: 100, stopped: 0,
			wantClass: "merge_overdue", wantFail: "merge_overdue",
		},
		{
			name: "settled not merged P0", lane: func() Lane {
				l := base
				l.State, l.SettledAt = StateSettled, now-int64(7*time.Hour/time.Millisecond)
				return l
			}(), size: 100, stopped: 0,
			wantClass: "merge_overdue_p0", wantFail: "merge_overdue_p0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, _, state, failure := classifyLane(tc.lane, tc.tail, tc.tailOK, tc.size, tc.stopped, now, opts)
			if class != tc.wantClass {
				t.Fatalf("class=%q want %q", class, tc.wantClass)
			}
			if tc.wantState != "" && state != tc.wantState {
				t.Fatalf("state=%q want %q", state, tc.wantState)
			}
			if failure != tc.wantFail {
				t.Fatalf("failure=%q want %q", failure, tc.wantFail)
			}
		})
	}
}

func TestLaneEventJournal(t *testing.T) {
	l, _ := testLedger(t)
	ctx := t.Context()
	id, err := l.AppendLaneEvent(ctx, LaneEvent{
		LaneID: "lane-ev", Kind: "illegal_transition", FromState: StateSettled,
		ToState: StateRunning, Reason: "settled -> running rejected", Source: "test",
	})
	if err != nil || id == 0 {
		t.Fatalf("append: id=%d err=%v", id, err)
	}
	got, err := l.ListLaneEvents(ctx, "lane-ev", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("list: n=%d err=%v", len(got), err)
	}
	if got[0].Kind != "illegal_transition" || got[0].FromState != StateSettled || got[0].ToState != StateRunning {
		t.Fatalf("event=%+v", got[0])
	}
}

func TestReconcileLanesEndToEndAndMarkdown(t *testing.T) {
	l, dir := testLedger(t)
	ctx := t.Context()
	root := filepath.Join(dir, "acp-transcripts")
	tr := filepath.Join(root, "sess-live.jsonl")
	writeTranscript(t, tr, `{"k":"turn_start"}`, `{"k":"text","text":"working"}`)
	now := time.Now()
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-live", State: StateDispatching, ExternalID: "ext-live",
		Branch: "feat/x", Repo: "/repo/x", TranscriptPath: tr,
		DispatchedAt: now.Add(-time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.touchLane(ctx, "lane-live", func(x *Lane) error {
		x.HeartbeatBytes = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := l.ReconcileLanes(ctx, ReconcileOptions{
		Now: now, TranscriptRoot: root, InboxRoot: filepath.Join(dir, "inbox"),
		SkipCodegSync: true, SkipDispatchSync: true, SkipTaskSync: true,
		DisableSettle: true, DisableEvaluate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("rows=%d want 1 (%+v)", len(res.Rows), res)
	}
	if res.Rows[0].Class != "live" {
		t.Fatalf("class=%q reason=%q, want live (never kill growing transcript)", res.Rows[0].Class, res.Rows[0].Reason)
	}
	if res.Counts["running_live"] == 0 {
		t.Fatalf("counts missing running_live: %+v", res.Counts)
	}
	var md strings.Builder
	if _, err := l.ExportMarkdown(ctx, &md, MarkdownOptions{View: "all"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "LANE-LEDGER") || !strings.Contains(md.String(), "lane-live") {
		t.Fatalf("markdown missing lane: %s", md.String())
	}
}
