package lanequeue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRefillKeepsFirstPendingCompletion(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 10)
	if err := s.RequestRefill(ctx, "prior wake"); err != nil {
		t.Fatal(err)
	}
	last := *now
	if d, err := s.ClaimRefillTrigger(ctx, last, DefaultRefillRate); err != nil || !d.Triggered {
		t.Fatalf("prior refill: %+v err=%v", d, err)
	}
	a := claimStart(t, s, enqueueTest(t, s, "refill-a", 1).Ticket.TicketID, "repo:refs/heads/a", "root:a")
	b := claimStart(t, s, enqueueTest(t, s, "refill-b", 1).Ticket.TicketID, "repo:refs/heads/b", "root:b")
	acceptFresh(t, s, a)
	acceptFresh(t, s, b)
	verify := verifyStartFunc(func(_ context.Context, start DispatchStart) (string, error) {
		return "receipt:" + start.DispatchID, nil
	})
	*now = last.Add(time.Second)
	first := now.UnixMilli()
	if _, err := s.SettleDispatchStart(ctx, a, verify); err != nil {
		t.Fatal(err)
	}
	*now = last.Add(15 * time.Second)
	if _, err := s.SettleDispatchStart(ctx, b, verify); err != nil {
		t.Fatal(err)
	}
	*now = last.Add(29 * time.Second)
	if err := s.RequestRefill(ctx, "another wake hint"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || !d.Pending || !d.RateLimited ||
		d.Triggered || d.RequestedAtMS != first || d.NextAllowedAtMS != last.Add(30*time.Second).UnixMilli() {
		t.Fatalf("deferred refill: %+v err=%v; first request=%d", d, err, first)
	}
	*now = last.Add(30 * time.Second)
	if d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || !d.Triggered || d.RequestedAtMS != first {
		t.Fatalf("coalesced refill: %+v err=%v; first request=%d", d, err, first)
	}
}

// Model a healthy, backlogged single-driver receiver. Uses actual SQLite
// settlement and start transactions, a fake verifier and an injected clock;
// this is a scheduler/queue bound, not a measurement of live endpoint p95.
func TestFencedRefillLatencyHarness(t *testing.T) {
	const samples = 40
	ctx := context.Background()
	s, now := testStore(t, samples+2)
	for i := 0; i <= samples; i++ {
		enqueueTest(t, s, fmt.Sprintf("fenced-refill-%02d", i), samples-i)
	}
	claimNext := func() DispatchStart {
		t.Helper()
		ticket, err := s.ClaimNext(ctx)
		if err != nil || ticket == nil {
			t.Fatalf("claim replacement: %+v err=%v", ticket, err)
		}
		return DispatchStart{TicketID: ticket.TicketID, DispatchID: ticket.DispatchID,
			Epoch: ticket.Epoch, ResourceKey: "repo:refs/heads/reused", WorktreeKey: "root:reused"}
	}
	active := claimNext()
	acceptFresh(t, s, active)
	var latencies []time.Duration
	var lastRefill time.Time
	countDeferred := 0
	for i := 0; i < samples; i++ {
		// Vary the poll phase and time of completion within the rate window.
		*now = now.Add(time.Duration(1+i%12) * time.Second)
		verifiedAt := *now
		bound := active
		verify := verifyStartFunc(func(_ context.Context, start DispatchStart) (string, error) {
			if start != bound {
				return "", ErrUnverifiedCompletion
			}
			return "receipt:" + start.DispatchID, nil
		})
		if _, err := s.SettleDispatchStart(ctx, active, verify); err != nil {
			t.Fatal(err)
		}
		if n, err := s.ActiveSlots(ctx); n != 0 || err != nil {
			t.Fatalf("slot not released by settlement: n=%d err=%v", n, err)
		}
		// The normal path does not depend on inbox. Also exercise a duplicate
		// wake racing with the durable done request for a subset of samples.
		if i%4 == 0 {
			*now = now.Add(time.Second)
			if err := s.RequestRefill(ctx, "duplicate wake hint"); err != nil {
				t.Fatal(err)
			}
		}
		triggered := false
		for poll := verifiedAt.Add(time.Duration(1+i%3) * time.Second); poll.Sub(verifiedAt) < time.Minute; poll = poll.Add(3 * time.Second) {
			*now = poll
			d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate)
			if err != nil || d.RequestedAtMS != verifiedAt.UnixMilli() {
				t.Fatalf("sample %d: %+v err=%v", i, d, err)
			}
			if d.RateLimited {
				countDeferred++
				continue
			}
			if !d.Triggered || (!lastRefill.IsZero() && now.Sub(lastRefill) < 30*time.Second) {
				t.Fatalf("sample %d refill trigger/rate: %+v", i, d)
			}
			lastRefill = *now
			triggered = true
			break
		}
		if !triggered {
			t.Fatalf("sample %d timed out; do not drop non-acceptances", i)
		}
		active = claimNext()
		*now = now.Add(time.Second) // modeled receiver processing budget
		acceptFresh(t, s, active)
		events, err := s.Events(ctx, active.TicketID)
		if err != nil || len(events) == 0 || events[len(events)-1].Kind != "dispatch_start_accepted" {
			t.Fatalf("sample %d lacks durable acceptance: %+v err=%v", i, events, err)
		}
		acceptedAt := time.UnixMilli(events[len(events)-1].TSMS)
		latencies = append(latencies, acceptedAt.Sub(verifiedAt))
		if _, err := s.SettleDispatchStart(ctx, bound, verify); err != nil {
			t.Fatalf("duplicate done: %v", err)
		}
		if d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || d.Pending || d.Triggered {
			t.Fatalf("duplicate done refilled: %+v err=%v", d, err)
		}
	}
	if countDeferred == 0 {
		t.Fatal("rate-limit path was not exercised")
	}
	checkRefillP95(t, "modeled", latencies)
}

// Optional 60s+ local pilot with real 30s windows, persistent SQLite, and
// monotonic wall timing. Start/verify are in-process; no service is started.
func TestFencedRefillWallClockPilot(t *testing.T) {
	if os.Getenv("BRIDGE_TEST_WALL_REFILL") != "1" {
		t.Skip("set BRIDGE_TEST_WALL_REFILL=1 for the real-time local pilot")
	}
	const batch, rounds = 12, 2
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	s, err := Open(Options{Path: filepath.Join(dir, "queue.db"), LedgerPath: filepath.Join(dir, "dispatch.jsonl"), MaxDepth: batch * (rounds + 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ids []string
	for i := 0; i < batch*(rounds+1); i++ {
		ids = append(ids, enqueueTest(t, s, fmt.Sprintf("wall-refill-%02d", i), 1).Ticket.TicketID)
	}
	var latencies []time.Duration
	acceptBatch := func(round int, verified []time.Time) []DispatchStart {
		t.Helper()
		starts := make([]DispatchStart, batch)
		for i := range starts {
			start := claimStart(t, s, ids[round*batch+i], fmt.Sprintf("repo:refs/heads/lane-%d", i), fmt.Sprintf("root:%d", i))
			acceptFresh(t, s, start)
			if verified != nil {
				// Measure after acknowledged commit, not the event's precommit timestamp.
				latencies = append(latencies, time.Since(verified[i]))
			}
			if d, err := s.AcceptDispatchStart(ctx, start); err != nil || d != (DispatchStartDecision{}) {
				t.Fatalf("replacement replay admitted a second start: %+v err=%v", d, err)
			}
			starts[i] = start
		}
		return starts
	}
	if err := s.RequestRefill(ctx, "initial pilot refill"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.ClaimRefillTrigger(ctx, time.Time{}, DefaultRefillRate); err != nil || !d.Triggered {
		t.Fatalf("initial batch trigger: %+v err=%v", d, err)
	}
	active := acceptBatch(0, nil)
	for round := 1; round <= rounds; round++ {
		verified := make([]time.Time, batch)
		for i, start := range active {
			verify := verifyStartFunc(func(_ context.Context, got DispatchStart) (string, error) {
				if got != start {
					return "", ErrUnverifiedCompletion
				}
				verified[i] = time.Now()
				return "receipt:" + start.DispatchID, nil
			})
			if _, err := s.SettleDispatchStart(ctx, start, verify); err != nil {
				t.Fatal(err)
			}
		}
		ticker := time.NewTicker(3 * time.Second)
		due := false
		for !due {
			d, err := s.ClaimRefillTrigger(ctx, time.Time{}, DefaultRefillRate)
			if err != nil || (!d.Triggered && (!d.Pending || !d.RateLimited)) {
				ticker.Stop()
				t.Fatalf("round %d lost refill: %+v err=%v", round, d, err)
			}
			due = d.Triggered
			if !due {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					ticker.Stop()
					t.Fatalf("round %d missed acceptance: %v", round, ctx.Err())
				}
			}
		}
		ticker.Stop()
		active = acceptBatch(round, verified)
	}
	checkRefillP95(t, "local wall-clock pilot", latencies)
}

func checkRefillP95(t *testing.T, label string, latencies []time.Duration) {
	t.Helper()
	slices.Sort(latencies)
	p95 := latencies[(95*len(latencies)+99)/100-1] // nearest rank
	t.Logf("%s verified-done -> durable replacement acceptance: n=%d p95=%s max=%s", label, len(latencies), p95, latencies[len(latencies)-1])
	if p95 >= time.Minute {
		t.Fatalf("p95=%s, want <60s", p95)
	}
}
