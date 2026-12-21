package lanequeue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- settlement fixtures ---------------------------------------------------

func newSettleFixture(t *testing.T) (*Store, *time.Time, *Settler, string, string) {
	t.Helper()
	s, now := testStore(t, 10)
	inboxRoot := t.TempDir()
	trRoot := t.TempDir()
	st := NewSettler(s, SettleConfig{
		TranscriptsDir: trRoot,
		InboxRoot:      inboxRoot,
		SettleAfter:    10 * time.Minute,
		ZombieAfter:    90 * time.Minute,
		SpawnAfter:     15 * time.Minute,
		BlockedGrace:   60 * time.Minute,
		Now:            func() time.Time { return *now },
	})
	return s, now, st, inboxRoot, trRoot
}

func dispatchSettleTicket(t *testing.T, s *Store, id, laneID, externalID string) Ticket {
	t.Helper()
	ctx := context.Background()
	res, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: id, AgentType: "pi", WorkingDir: "/work/x", LaneID: laneID,
		Prompt: "do " + id, TTL: 4 * time.Hour,
	})
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", id, err)
	}
	claimed, err := s.ClaimTicket(ctx, res.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket(%s) = %+v, %v", id, claimed, err)
	}
	tk, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", externalID, "test dispatch")
	if err != nil {
		t.Fatalf("MarkDispatched(%s): %v", id, err)
	}
	return tk
}

func writeSettleInbox(t *testing.T, root, lane, kind string, seq int, mt time.Time, externalID string) string {
	t.Helper()
	dir := filepath.Join(root, lane)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%d-%s-%s.json", seq, kind, mt.UTC().Format("20060102T150405Z"))
	path := filepath.Join(dir, name)
	payload := map[string]any{
		"v": 1, "lane_id": lane, "external_id": externalID, "seq": seq,
		"kind": kind, "ts": mt.UTC().Format(time.RFC3339),
		"summary": kind + " fixture",
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSettleTranscript(t *testing.T, root, pool, externalID string, mt time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, pool)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, externalID+".jsonl")
	if len(lines) > 0 {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendSettleTranscript(t *testing.T, path string, mt time.Time, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func runSettle(t *testing.T, st *Settler) SettleResult {
	t.Helper()
	res, err := st.Run(context.Background())
	if err != nil {
		t.Fatalf("settle run: %v", err)
	}
	return res
}

func settleTicket(t *testing.T, s *Store, ticketID string) Ticket {
	t.Helper()
	tk, err := s.Get(context.Background(), ticketID)
	if err != nil {
		t.Fatalf("Get(%s): %v", ticketID, err)
	}
	return tk
}

func settleEventDetails(t *testing.T, s *Store, ticketID string) []string {
	t.Helper()
	events, err := s.Events(context.Background(), ticketID)
	if err != nil {
		t.Fatalf("Events(%s): %v", ticketID, err)
	}
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Kind+"|"+e.Detail)
	}
	return out
}

func settleEventCount(t *testing.T, s *Store, ticketID string) int {
	t.Helper()
	events, err := s.Events(context.Background(), ticketID)
	if err != nil {
		t.Fatalf("Events(%s): %v", ticketID, err)
	}
	return len(events)
}

// --- FAIL_TO_PASS: six ticket shapes + live/usage/cancelled guards ----------

func TestSettleNormalDoneAndTurnEndCompletes(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-normal", "lane-1", "ext-normal")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-normal", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"read"}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"done reading"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn","model":"x"}}`)
	writeSettleInbox(t, inbox, "lane-1", "done", 1, now.Add(-time.Minute), "ext-normal")

	runSettle(t, st) // first observation is baseline only
	res := runSettle(t, st)
	if res.Completed != 1 {
		t.Fatalf("completed = %d, want 1 (%+v)", res.Completed, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateCompleted {
		t.Fatalf("state = %s, want completed (%+v)", got.State, got)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if !strings.Contains(details, "inbox+transcript") {
		t.Fatalf("completed event does not name evidence source:\n%s", details)
	}
}

func TestSettleTurnEndWithoutInboxCompletesAfterQuiet(t *testing.T) {
	s, now, st, _, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-noinbox", "lane-2", "ext-noinbox")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-noinbox", now.Add(-11*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"answer"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 1 {
		t.Fatalf("completed = %d, want 1 (%+v)", res.Completed, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if !strings.Contains(details, "no-inbox") {
		t.Fatalf("completed event should record no-inbox evidence:\n%s", details)
	}
}

func TestSettleSilentLengthFailsWithoutRedispatch(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-silent", "lane-3", "ext-silent")
	*now = now.Add(20 * time.Minute)
	// Tool ran, then the agent produced no text at all before end_turn:
	// pi washes stopReason=length into end_turn, so this is a silent length.
	writeSettleTranscript(t, tr, "pi-remote", "ext-silent", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn","model":"x"}}`)
	writeSettleInbox(t, inbox, "lane-3", "done", 1, now.Add(-time.Minute), "ext-silent")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Failed != 1 {
		t.Fatalf("failed = %d, want 1 (%+v)", res.Failed, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateFailed {
		t.Fatalf("state = %s, want failed", got.State)
	}
	if !strings.Contains(got.LastError, "silent_length") {
		t.Fatalf("last_error = %q, want silent_length", got.LastError)
	}
	if n, err := s.Stats(context.Background()); err != nil || n.Queued != 0 {
		t.Fatalf("silent length was re-queued: stats=%+v err=%v", n, err)
	}
}

func TestSettleExplicitLengthStopFails(t *testing.T) {
	s, now, st, _, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-length", "lane-3b", "ext-length")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-length", now.Add(-11*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`,
		`{"k":"turn_end","p":{"stopReason":"length"}}`)

	runSettle(t, st)
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateFailed || !strings.Contains(got.LastError, "silent_length") {
		t.Fatalf("ticket = %+v, want failed silent_length", got)
	}
}

func TestSettleBlockedWithinGraceIsNotTerminal(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-blocked", "lane-4", "ext-blocked")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-blocked", now.Add(-5*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeSettleInbox(t, inbox, "lane-4", "blocked", 1, now.Add(-5*time.Minute), "ext-blocked")

	runSettle(t, st)
	res := runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateDispatched {
		t.Fatalf("blocked within grace was terminalized: %+v (%+v)", got, res)
	}
}

func TestSettleZombieBecomesUnknownAndNeverRetries(t *testing.T) {
	s, now, st, _, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-zombie", "lane-5", "ext-zombie")
	*now = now.Add(100 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-zombie", now.Add(-91*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Unknown != 1 {
		t.Fatalf("unknown = %d, want 1 (%+v)", res.Unknown, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateUnknown {
		t.Fatalf("state = %s, want unknown (never failed/queued)", got.State)
	}
	before := settleEventCount(t, s, tk.TicketID)
	res = runSettle(t, st)
	if res.Scanned != 0 {
		t.Fatalf("unknown ticket was scanned again: %+v", res)
	}
	if after := settleEventCount(t, s, tk.TicketID); after != before {
		t.Fatalf("unknown terminalized twice: events %d -> %d", before, after)
	}
}

func TestSettleEmptyShellSpawnFailed(t *testing.T) {
	s, now, st, _, _ := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-shell", "lane-6", "")
	*now = now.Add(20 * time.Minute)

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Failed != 1 {
		t.Fatalf("failed = %d, want 1 (%+v)", res.Failed, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateFailed || !strings.Contains(got.LastError, "spawn") {
		t.Fatalf("ticket = %+v, want failed spawn", got)
	}
}

func TestSettleBindingMissingAnnotatesUnknownThenSpawnGrace(t *testing.T) {
	s, now, st, _, _ := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-bind", "", "")
	*now = now.Add(5 * time.Minute)

	runSettle(t, st)
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateDispatched {
		t.Fatalf("binding-missing ticket terminalized inside grace: %+v", got)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if !strings.Contains(details, "settle_binding_missing") {
		t.Fatalf("missing binding was not annotated:\n%s", details)
	}
	if n := strings.Count(details, "settle_binding_missing"); n != 1 {
		t.Fatalf("binding annotation repeated %d times:\n%s", n, details)
	}

	*now = now.Add(15 * time.Minute) // total 20m > spawn grace
	runSettle(t, st)
	got = settleTicket(t, s, tk.TicketID)
	if got.State != StateFailed || !strings.Contains(got.LastError, "spawn") {
		t.Fatalf("empty shell after grace = %+v, want failed spawn", got)
	}
}

func TestSettleLiveGrowthIsNeverTerminal(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-live", "lane-7", "ext-live")
	*now = now.Add(20 * time.Minute)
	path := writeSettleTranscript(t, tr, "pi-remote", "ext-live", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeSettleInbox(t, inbox, "lane-7", "done", 1, now.Add(-time.Minute), "ext-live")

	runSettle(t, st) // baseline
	appendSettleTranscript(t, path, *now,
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"grep"}}`)
	res := runSettle(t, st)
	if res.Live != 1 {
		t.Fatalf("live = %d, want 1 (%+v)", res.Live, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateDispatched {
		t.Fatalf("growing transcript was terminalized: %+v", got)
	}
}

func TestSettleUsageOnlyGrowthFollowsTurnEndRules(t *testing.T) {
	s, now, st, _, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-usage", "lane-8", "ext-usage")
	*now = now.Add(20 * time.Minute)
	path := writeSettleTranscript(t, tr, "pi-remote", "ext-usage", *now,
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"answer"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)

	runSettle(t, st) // baseline
	appendSettleTranscript(t, path, *now,
		`{"k":"usage_update","used":1,"size":100}`)
	*now = now.Add(11 * time.Minute)
	res := runSettle(t, st)
	if res.Live != 0 {
		t.Fatalf("usage-only growth counted as live: %+v", res)
	}
	if res.Completed != 1 {
		t.Fatalf("completed = %d, want 1 after turn_end rules (%+v)", res.Completed, res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
}

func TestSettleFirstBaselineDoesNotKillOldTranscript(t *testing.T) {
	s, now, st, _, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-base", "lane-9", "ext-base")
	*now = now.Add(100 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-base", now.Add(-95*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)

	res := runSettle(t, st)
	if got := settleTicket(t, s, tk.TicketID); got.State != StateDispatched {
		t.Fatalf("first observation terminalized: %+v (%+v)", got, res)
	}
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateUnknown {
		t.Fatalf("second observation = %+v, want unknown (not failed)", got)
	}
}

func TestSettleCancelledHintWithGrowthIsNeverTerminal(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-cancel", "lane-10", "ext-cancel")
	*now = now.Add(20 * time.Minute)
	path := writeSettleTranscript(t, tr, "pi-remote", "ext-cancel", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeSettleInbox(t, inbox, "lane-10", "cancelled", 1, now.Add(-time.Minute), "ext-cancel")

	runSettle(t, st)
	appendSettleTranscript(t, path, *now,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"still working"}}}`)
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateDispatched {
		t.Fatalf("cancelled hint + growth was terminalized: %+v", got)
	}
}

func TestSettleStaleInboxBeforeDispatchIsIgnored(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-stale-inbox", "lane-11", "ext-stale-inbox")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-stale-inbox", now.Add(-2*time.Minute),
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	// A done event from the previous task on the same lane predates dispatch.
	writeSettleInbox(t, inbox, "lane-11", "done", 1, now.Add(-21*time.Minute), "ext-stale-inbox")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 0 {
		t.Fatalf("stale inbox completed a fresh ticket: %+v", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateDispatched {
		t.Fatalf("stale inbox terminalized ticket: %+v", got)
	}

	*now = now.Add(10 * time.Minute)
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateCompleted {
		t.Fatalf("turn_end without inbox evidence = %+v, want completed after quiet", got)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if !strings.Contains(details, "no-inbox") {
		t.Fatalf("stale inbox should not be claimed as evidence:\n%s", details)
	}
}

func TestSettleForeignInboxExternalIsIgnored(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-foreign-inbox", "lane-13", "ext-mine")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-mine", now.Add(-2*time.Minute),
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	// Newest lane event names another dispatch: not evidence for this ticket.
	writeSettleInbox(t, inbox, "lane-13", "done", 2, now.Add(-time.Minute), "ext-other")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 0 {
		t.Fatalf("foreign inbox completed ticket: %+v", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateDispatched {
		t.Fatalf("foreign inbox terminalized ticket: %+v", got)
	}

	*now = now.Add(10 * time.Minute)
	runSettle(t, st)
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateCompleted {
		t.Fatalf("turn_end without matching inbox = %+v, want completed after quiet", got)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if strings.Contains(details, "source=inbox+transcript") {
		t.Fatalf("foreign inbox was claimed as evidence:\n%s", details)
	}
}

func TestSettleBlockedBeyondGraceBecomesUnknown(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-blocked-long", "lane-4b", "ext-blocked-long")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-blocked-long", now.Add(-5*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeSettleInbox(t, inbox, "lane-4b", "blocked", 1, now.Add(-time.Minute), "ext-blocked-long")
	*now = now.Add(61 * time.Minute) // blocked event is now 61m old

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Unknown != 1 {
		t.Fatalf("unknown = %d, want 1 (%+v)", res.Unknown, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateUnknown {
		t.Fatalf("state = %s, want unknown", got.State)
	}
	if n, err := s.Stats(context.Background()); err != nil || n.Queued != 0 {
		t.Fatalf("blocked grace was re-queued: stats=%+v err=%v", n, err)
	}
}

func TestSettleIsIdempotent(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	tk := dispatchSettleTicket(t, s, "d-idem", "lane-12", "ext-idem")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-idem", now.Add(-2*time.Minute),
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-12", "done", 1, now.Add(-time.Minute), "ext-idem")

	runSettle(t, st)
	runSettle(t, st)
	before := settleEventCount(t, s, tk.TicketID)
	res := runSettle(t, st)
	if res.Scanned != 0 || res.Completed != 0 {
		t.Fatalf("terminal ticket settled twice: %+v", res)
	}
	if after := settleEventCount(t, s, tk.TicketID); after != before {
		t.Fatalf("terminal ticket wrote more events: %d -> %d", before, after)
	}
}

func TestSettleSeesNewTranscriptWithinIndexTTL(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	dispatchSettleTicket(t, s, "d-index-1", "lane-index", "ext-index-1")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-index-1", now.Add(-2*time.Minute),
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-index", "done", 1, now.Add(-time.Minute), "ext-index-1")
	runSettle(t, st) // baseline; also fills the transcript index
	if res := runSettle(t, st); res.Completed != 1 {
		t.Fatalf("first ticket completed = %d, want 1 (%+v)", res.Completed, res)
	}

	// A refill dispatch creates its transcript immediately after the index was
	// built. It must become visible on the next settle pass, not 30s later.
	*now = now.Add(time.Minute)
	tk2 := dispatchSettleTicket(t, s, "d-index-2", "lane-index", "ext-index-2")
	*now = now.Add(time.Second)
	writeSettleTranscript(t, tr, "pi-remote", "ext-index-2", *now,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-index", "done", 2, *now, "ext-index-2")
	*now = now.Add(2 * time.Second)

	if res := runSettle(t, st); res.Baseline != 1 {
		t.Fatalf("new transcript baseline = %d, want 1 (%+v)", res.Baseline, res)
	}
	if res := runSettle(t, st); res.Completed != 1 {
		t.Fatalf("new transcript completed = %d, want 1 (%+v)", res.Completed, res)
	}
	if got := settleTicket(t, s, tk2.TicketID); got.State != StateCompleted {
		t.Fatalf("refilled ticket state = %s, want completed", got.State)
	}
}

// --- Engine integration: pause stops dispatch, not settlement ---------------

func TestEngineSettlesWhilePaused(t *testing.T) {
	s, now := testStore(t, 10)
	ctx := context.Background()
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-pause"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 2,
		Now: func() time.Time { return *now },
	}
	if _, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-pause", AgentType: "pi", WorkingDir: "/work/x", LaneID: "lane-pause",
		Prompt: "run", TTL: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := eng.Tick(ctx)
	if err != nil || len(res.Dispatched) != 1 {
		t.Fatalf("dispatch tick = %+v, %v", res, err)
	}
	tk := res.Dispatched[0]
	if _, err := s.Pause(ctx, "operator paused"); err != nil {
		t.Fatal(err)
	}

	inboxRoot, trRoot := t.TempDir(), t.TempDir()
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, trRoot, "pi-remote", "ext-pause", now.Add(-2*time.Minute),
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inboxRoot, "lane-pause", "done", 1, now.Add(-time.Minute), "ext-pause")
	eng.Settler = NewSettler(s, SettleConfig{
		TranscriptsDir: trRoot, InboxRoot: inboxRoot,
		SettleAfter: 10 * time.Minute, ZombieAfter: 90 * time.Minute,
		SpawnAfter: 15 * time.Minute, BlockedGrace: 60 * time.Minute,
		Now: func() time.Time { return *now },
	})

	res, err = eng.Tick(ctx) // baseline
	if err != nil || !res.Paused {
		t.Fatalf("pause tick = %+v, %v", res, err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Paused {
		t.Fatalf("tick did not report paused: %+v", res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateCompleted {
		t.Fatalf("pause stopped settlement: %+v", got)
	}
	if disp.calls != 1 {
		t.Fatalf("paused engine dispatched %d times, want 1", disp.calls)
	}
}

// --- active continue (silent end_turn) --------------------------------------

func newSettleContinueFixture(t *testing.T, limit int) (*Store, *time.Time, *Settler, string, string) {
	t.Helper()
	s, now := testStore(t, 10)
	inboxRoot := t.TempDir()
	trRoot := t.TempDir()
	st := NewSettler(s, SettleConfig{
		TranscriptsDir: trRoot,
		InboxRoot:      inboxRoot,
		SettleAfter:    10 * time.Minute,
		ZombieAfter:    90 * time.Minute,
		SpawnAfter:     15 * time.Minute,
		BlockedGrace:   60 * time.Minute,
		AutoContinue:   true,
		ContinueLimit:  limit,
		Now:            func() time.Time { return *now },
	})
	return s, now, st, inboxRoot, trRoot
}

func redispatchSettleTicket(t *testing.T, s *Store, now *time.Time, ticketID, externalID string) Ticket {
	t.Helper()
	*now = now.Add(time.Minute)
	ctx := context.Background()
	claimed, err := s.ClaimTicket(ctx, ticketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket(%s) = %+v, %v", ticketID, claimed, err)
	}
	tk, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", externalID, "continue dispatch")
	if err != nil {
		t.Fatalf("MarkDispatched(%s): %v", ticketID, err)
	}
	return tk
}

func writeSettleInboxWithBranch(t *testing.T, root, lane, kind string, seq int, mt time.Time, externalID, branch, marker string) {
	t.Helper()
	dir := filepath.Join(root, lane)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%s-%s.json", seq, kind, mt.UTC().Format("20060102T150405Z")))
	payload := map[string]any{
		"v": 1, "lane_id": lane, "external_id": externalID, "seq": seq,
		"kind": kind, "ts": mt.UTC().Format(time.RFC3339),
		"summary": kind + " fixture", "branch": branch, "marker": marker,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func continueEventCount(t *testing.T, s *Store, ticketID string) int {
	t.Helper()
	events, err := s.Events(context.Background(), ticketID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Kind == "settle_continue" {
			n++
		}
	}
	return n
}

// FAIL_TO_PASS: four silent shapes must be actively continued instead of
// terminalized, including a turn_end that is not the last event.
func TestSettleAutoContinuesSilentTurnShapes(t *testing.T) {
	short := strings.Repeat("x", 40)
	cases := []struct {
		name  string
		lines []string
	}{
		{"empty", []string{
			`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		}},
		{"short", []string{
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"` + short + `"}}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		}},
		{"repeated", []string{
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"same chunk"}}}`,
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"same chunk"}}}`,
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"same chunk"}}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		}},
		{"turn-end-not-last", []string{
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"` + short + `"}}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
			`{"k":"usage_update","p":{"inputTokens":10}}`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, now, st, _, tr := newSettleContinueFixture(t, 2)
			tk := dispatchSettleTicket(t, s, "d-cont-"+tc.name, "lane-cont-"+tc.name, "ext-cont-"+tc.name)
			*now = now.Add(20 * time.Minute)
			writeSettleTranscript(t, tr, "pi-remote", "ext-cont-"+tc.name, now.Add(-2*time.Minute), tc.lines...)

			runSettle(t, st) // baseline
			res := runSettle(t, st)
			if res.Continued != 1 {
				t.Fatalf("continued = %d, want 1 (%+v)", res.Continued, res)
			}
			got := settleTicket(t, s, tk.TicketID)
			if got.State != StateQueued {
				t.Fatalf("state = %s, want queued", got.State)
			}
			if !strings.Contains(got.Prompt, "checkpoint") || !strings.Contains(got.Prompt, "未推送") {
				t.Fatalf("continue prompt missing checkpoint/unpushed reminder:\n%s", got.Prompt)
			}
			if n := continueEventCount(t, s, tk.TicketID); n != 1 {
				t.Fatalf("settle_continue events = %d, want 1", n)
			}
		})
	}
}

// FAIL_TO_PASS: after the cap the gate records a shadow resplit proposal and
// terminates silent; it must not keep re-dispatching.
func TestSettleAutoContinueCapThenShadowSilent(t *testing.T) {
	s, now, st, _, tr := newSettleContinueFixture(t, 1)
	tk := dispatchSettleTicket(t, s, "d-cont-cap", "lane-cont-cap", "ext-cont-cap")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-cont-cap", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"too short"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)

	runSettle(t, st)
	if res := runSettle(t, st); res.Continued != 1 {
		t.Fatalf("first continue missing: %+v", res)
	}
	redispatchSettleTicket(t, s, now, tk.TicketID, "ext-cont-cap")
	runSettle(t, st) // baseline for the new epoch
	res := runSettle(t, st)
	if res.Failed != 1 {
		t.Fatalf("failed = %d, want 1 (%+v)", res.Failed, res)
	}
	got := settleTicket(t, s, tk.TicketID)
	if got.State != StateFailed {
		t.Fatalf("state = %s, want failed", got.State)
	}
	details := strings.Join(settleEventDetails(t, s, tk.TicketID), "\n")
	if !strings.Contains(details, "settle_shadow_resplit") || !strings.Contains(details, "shadow=true dispatched=false") {
		t.Fatalf("shadow resplit evidence missing:\n%s", details)
	}
	if n := continueEventCount(t, s, tk.TicketID); n != 1 {
		t.Fatalf("settle_continue events = %d, want 1 (cap)", n)
	}
}

// PASS_TO_PASS: the observed 100-500 normal short settlement band must not be
// continued even when the branch was never pushed.
func TestSettleNormalShortSettlementNotContinued(t *testing.T) {
	s, now, st, inbox, tr := newSettleContinueFixture(t, 2)
	tk := dispatchSettleTicket(t, s, "d-normal-short", "lane-normal-short", "ext-normal-short")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-normal-short", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"`+strings.Repeat("y", 180)+`"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-normal-short", "done", 1, now.Add(-time.Minute), "ext-normal-short")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 1 || res.Continued != 0 {
		t.Fatalf("res = %+v, want completed=1 continued=0", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
	if n := continueEventCount(t, s, tk.TicketID); n != 0 {
		t.Fatalf("normal short settlement was continued %d times", n)
	}
}

func TestSettleMarkerShortTurnCompletes(t *testing.T) {
	s, now, st, inbox, tr := newSettleContinueFixture(t, 2)
	tk := dispatchSettleTicket(t, s, "d-marker", "lane-marker", "ext-marker")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-marker", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"ok SILENT-AUTORETRY-REDACTION-DONE"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-marker", "done", 1, now.Add(-time.Minute), "ext-marker")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 1 || res.Continued != 0 {
		t.Fatalf("res = %+v", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
}

func TestSettlePushedBranchShortTurnCompletes(t *testing.T) {
	s, now, st, inbox, tr := newSettleContinueFixture(t, 2)
	tk := dispatchSettleTicket(t, s, "d-pushed", "lane-pushed", "ext-pushed")
	*now = now.Add(20 * time.Minute)
	writeSettleTranscript(t, tr, "pi-remote", "ext-pushed", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"short but pushed"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInboxWithBranch(t, inbox, "lane-pushed", "done", 1, now.Add(-time.Minute), "ext-pushed", "fix/pushed", "PUSHED-DONE")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 1 || res.Continued != 0 {
		t.Fatalf("res = %+v", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
}

// Low false positive: two identical chunks are not a loop.
func TestSettleTwoIdenticalChunksNotRepeated(t *testing.T) {
	s, now, st, inbox, tr := newSettleContinueFixture(t, 2)
	tk := dispatchSettleTicket(t, s, "d-two", "lane-two", "ext-two")
	*now = now.Add(20 * time.Minute)
	chunk := strings.Repeat("z", 60)
	writeSettleTranscript(t, tr, "pi-remote", "ext-two", now.Add(-2*time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"`+chunk+`"}}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"`+chunk+`"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	writeSettleInbox(t, inbox, "lane-two", "done", 1, now.Add(-time.Minute), "ext-two")

	runSettle(t, st)
	res := runSettle(t, st)
	if res.Completed != 1 || res.Continued != 0 {
		t.Fatalf("two identical chunks must not be a loop: %+v", res)
	}
	if got := settleTicket(t, s, tk.TicketID); got.State != StateCompleted {
		t.Fatalf("state = %s, want completed", got.State)
	}
}
