package lanequeue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Acceptance harness for the lane-queue phase-1 contract:
//   - a done event refills a freed slot within 60s, coalesced to a 30s rate;
//   - repeating an idempotency key never double-dispatches;
//   - pause means zero dispatches and resume restores them;
//   - depends_on joins block until every dependency completed, cycles fail;
//   - the slot guardrail starts at target 13 with no default hard cap;
//     a desired value above the legacy 18 is honoured verbatim.
//
// Every subtest uses a fresh store and an injected fake clock so the timing
// assertions are deterministic and can be replayed in CI.

func acceptanceEnv(t *testing.T) (*Store, *time.Time, *fakeCapacity, *fakeDispatcher, *Engine) {
	t.Helper()
	s, nowPtr := testStore(t, 64)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 100}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 64,
		Now: func() time.Time { return *nowPtr },
	}
	return s, nowPtr, capacity, disp, eng
}

func acceptanceEnqueue(t *testing.T, s *Store, dispatchID string, priority int, deps ...string) EnqueueResult {
	t.Helper()
	res, err := s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: dispatchID, AgentType: "pi", WorkingDir: "/work/x",
		Priority: priority, Prompt: "acceptance " + dispatchID,
		TTL: time.Hour, DependsOn: deps,
	})
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", dispatchID, err)
	}
	return res
}

func acceptanceTick(t *testing.T, eng *Engine) TickResult {
	t.Helper()
	res, err := eng.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	return res
}

func acceptanceRefill(t *testing.T, eng *Engine) TickResult {
	t.Helper()
	res, err := eng.Refill(context.Background())
	if err != nil {
		t.Fatalf("Refill: %v", err)
	}
	return res
}

func acceptanceHasEvent(t *testing.T, s *Store, ticketID, kind string) {
	t.Helper()
	events, err := s.Events(context.Background(), ticketID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Kind == kind {
			return
		}
	}
	t.Fatalf("ticket %s missing %q event: %+v", ticketID, kind, events)
}

func acceptanceMeta(t *testing.T, s *Store, key string) string {
	t.Helper()
	val, err := s.metaValue(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return val
}

func TestLaneQueueBackfillAcceptanceHarness(t *testing.T) {
	ctx := context.Background()

	t.Run("done-refill-latency-under-60s-and-30s-rate", func(t *testing.T) {
		s, nowPtr, capacity, disp, eng := acceptanceEnv(t)
		capacity.slots = []Slot{{Backend: "colab", Free: 1}}
		acceptanceEnqueue(t, s, "d-lat-a", 30)
		acceptanceEnqueue(t, s, "d-lat-b", 20)
		acceptanceEnqueue(t, s, "d-lat-c", 10)

		res := acceptanceTick(t, eng)
		if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-lat-a" {
			t.Fatalf("initial tick = %+v", res)
		}

		// Completing the only in-flight ticket emits the done event.
		doneAt := *nowPtr
		if _, err := s.Complete(ctx, "d-lat-a", "receipt observed"); err != nil {
			t.Fatalf("Complete(d-lat-a): %v", err)
		}
		acceptanceHasEvent(t, s, res.Dispatched[0].TicketID, "done")

		// The first done trigger is consumed immediately and refills the slot.
		*nowPtr = nowPtr.Add(5 * time.Second)
		res = acceptanceRefill(t, eng)
		if !res.RefillTriggered || res.RefillRateLimited ||
			len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-lat-b" {
			t.Fatalf("first done refill = %+v", res)
		}
		if latency := nowPtr.Sub(doneAt); latency >= time.Minute {
			t.Fatalf("backfill latency = %s, want < 60s", latency)
		}

		// A second done inside the 30s window stays pending, then fires at +30s.
		lastRefill := *nowPtr
		doneAt = *nowPtr
		if _, err := s.Complete(ctx, "d-lat-b", "second done"); err != nil {
			t.Fatalf("Complete(d-lat-b): %v", err)
		}
		*nowPtr = lastRefill.Add(29 * time.Second)
		res = acceptanceRefill(t, eng)
		if !res.RefillRateLimited || res.RefillTriggered || len(res.Dispatched) != 0 {
			t.Fatalf("refill at +29s = %+v, want rate-limited no-op", res)
		}
		if pending := acceptanceMeta(t, s, metaRefillPending); pending != "1" {
			t.Fatalf("pending trigger at +29s = %q, want 1", pending)
		}

		*nowPtr = lastRefill.Add(DefaultRefillRate)
		res = acceptanceRefill(t, eng)
		if !res.RefillTriggered || res.RefillRateLimited ||
			len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-lat-c" {
			t.Fatalf("refill at +30s = %+v", res)
		}
		if latency := nowPtr.Sub(doneAt); latency >= time.Minute {
			t.Fatalf("coalesced backfill latency = %s, want < 60s", latency)
		}
		if gap := nowPtr.Sub(lastRefill); gap != DefaultRefillRate {
			t.Fatalf("refill gap = %s, want %s", gap, DefaultRefillRate)
		}
		if calls := disp.calls; calls != 3 {
			t.Fatalf("dispatcher calls = %d, want 3", calls)
		}
	})

	t.Run("idempotency-key-never-double-dispatches", func(t *testing.T) {
		s, _, capacity, disp, eng := acceptanceEnv(t)
		capacity.slots = []Slot{{Backend: "colab", Free: 8}}
		const key = "d-idem-key"
		const workers = 8

		var wg sync.WaitGroup
		results := make([]EnqueueResult, workers)
		errs := make([]error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i], errs[i] = s.Enqueue(context.Background(), EnqueueRequest{
					DispatchID: key, AgentType: "pi", WorkingDir: "/work/x",
					Prompt: "idempotent enqueue", TTL: time.Hour,
				})
			}(i)
		}
		wg.Wait()

		canonical := results[0].Ticket.TicketID
		fresh := 0
		for i := range results {
			if errs[i] != nil {
				t.Fatalf("concurrent Enqueue[%d]: %v", i, errs[i])
			}
			if results[i].Ticket.TicketID != canonical {
				t.Fatalf("concurrent Enqueue[%d] ticket = %s, want %s",
					i, results[i].Ticket.TicketID, canonical)
			}
			if results[i].Dedup {
				continue
			}
			fresh++
		}
		if fresh != 1 {
			t.Fatalf("fresh inserts = %d, want exactly 1", fresh)
		}
		queued, err := s.List(ctx, StateQueued, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(queued) != 1 {
			t.Fatalf("queued tickets = %d, want 1", len(queued))
		}

		res := acceptanceTick(t, eng)
		if len(res.Dispatched) != 1 || disp.calls != 1 {
			t.Fatalf("tick after duplicate enqueues = %+v calls=%d", res, disp.calls)
		}

		// Replaying the key after completion resolves to the same ticket and
		// must not dispatch it a second time.
		if _, err := s.Complete(ctx, key, "done"); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		replay := acceptanceEnqueue(t, s, key, 0)
		if !replay.Dedup || replay.Ticket.TicketID != canonical || replay.Ticket.State != StateCompleted {
			t.Fatalf("post-completion replay = %+v", replay)
		}
		res = acceptanceTick(t, eng)
		if len(res.Dispatched) != 0 || disp.calls != 1 {
			t.Fatalf("tick after replay = %+v calls=%d, want zero double dispatch", res, disp.calls)
		}
	})

	t.Run("pause-zero-dispatch-then-resume-recovers", func(t *testing.T) {
		s, nowPtr, capacity, disp, eng := acceptanceEnv(t)
		capacity.slots = []Slot{{Backend: "colab", Free: 1}}
		acceptanceEnqueue(t, s, "d-pause-a", 20)
		acceptanceEnqueue(t, s, "d-pause-b", 10)

		res := acceptanceTick(t, eng)
		if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-pause-a" || disp.calls != 1 {
			t.Fatalf("initial tick = %+v calls=%d", res, disp.calls)
		}
		if _, err := s.Pause(ctx, "acceptance pause"); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		if _, err := s.Complete(ctx, "d-pause-a", "done while paused"); err != nil {
			t.Fatalf("Complete while paused: %v", err)
		}
		// Even after the refill window has elapsed, pause wins: no dispatch.
		*nowPtr = nowPtr.Add(2 * time.Minute)
		res = acceptanceTick(t, eng)
		if !res.Paused || len(res.Dispatched) != 0 || disp.calls != 1 {
			t.Fatalf("paused tick = %+v calls=%d", res, disp.calls)
		}
		waiting, err := s.Get(ctx, "d-pause-b")
		if err != nil {
			t.Fatal(err)
		}
		if waiting.State != StateQueued || waiting.Attempts != 0 {
			t.Fatalf("ticket mutated while paused: %+v", waiting)
		}

		if _, err := s.Resume(ctx, "acceptance resume"); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		res = acceptanceTick(t, eng)
		if res.Paused || !res.RefillTriggered ||
			len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-pause-b" {
			t.Fatalf("resumed tick = %+v", res)
		}
		if disp.calls != 2 {
			t.Fatalf("dispatcher calls after resume = %d, want 2", disp.calls)
		}
	})

	t.Run("depends-on-join-and-cycle", func(t *testing.T) {
		s, _, capacity, _, eng := acceptanceEnv(t)
		capacity.slots = []Slot{{Backend: "colab", Free: 8}}
		acceptanceEnqueue(t, s, "d-join", 100, "d-parent-1", "d-parent-2")
		acceptanceEnqueue(t, s, "d-parent-1", 10)
		acceptanceEnqueue(t, s, "d-parent-2", 10)

		// Forward references are allowed, but the join waits for both parents.
		res := acceptanceTick(t, eng)
		if len(res.Dispatched) != 2 {
			t.Fatalf("tick with blocked join dispatched %d tickets: %+v", len(res.Dispatched), res)
		}
		for _, tk := range res.Dispatched {
			if tk.DispatchID == "d-join" {
				t.Fatalf("join dispatched before dependencies: %+v", tk)
			}
		}

		// One completed dependency is not enough.
		if _, err := s.Complete(ctx, "d-parent-1", "done"); err != nil {
			t.Fatalf("Complete(parent-1): %v", err)
		}
		peek, err := s.PeekNext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if peek != nil {
			t.Fatalf("join became ready after one dependency: %+v", peek)
		}

		// Both completed: the join is dispatched on the next pass.
		if _, err := s.Complete(ctx, "d-parent-2", "done"); err != nil {
			t.Fatalf("Complete(parent-2): %v", err)
		}
		res = acceptanceTick(t, eng)
		if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-join" {
			t.Fatalf("tick after join satisfied = %+v", res)
		}

		// A cycle is rejected at enqueue and leaves no ticket behind.
		acceptanceEnqueue(t, s, "d-cycle-a", 0, "d-cycle-b")
		_, err = s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "d-cycle-b", AgentType: "pi", WorkingDir: "/work/x",
			Prompt: "cycle", TTL: time.Hour, DependsOn: []string{"d-cycle-a"},
		})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("cycle enqueue err = %v, want ErrDependencyCycle", err)
		}
		if _, err := s.Get(ctx, "d-cycle-b"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("cycle ticket persisted: err=%v", err)
		}
	})

	t.Run("slot-guardrail-target-13-no-default-cap", func(t *testing.T) {
		s, _, capacity, disp, eng := acceptanceEnv(t)
		capacity.slots = []Slot{{Backend: "colab", Free: 100}}
		for i := 0; i < 25; i++ {
			acceptanceEnqueue(t, s, fmt.Sprintf("d-slot-%02d", i), 0)
		}

		res := acceptanceTick(t, eng)
		if res.SlotLimit != DefaultTargetSlots || len(res.Dispatched) != 13 ||
			res.ActiveSlots != 13 || disp.calls != 13 {
			t.Fatalf("target tick = %+v calls=%d", res, disp.calls)
		}

		// With no default hard cap, Desired 99 is limited only by the work
		// actually queued (25 total), not by a bridge-invented 18.
		if _, err := s.SetSlotPolicy(ctx, SlotPolicy{Desired: 99}); err != nil {
			t.Fatalf("SetSlotPolicy(high): %v", err)
		}
		res = acceptanceTick(t, eng)
		if res.SlotLimit != 99 || len(res.Dispatched) != 12 ||
			res.ActiveSlots != 25 || disp.calls != 25 {
			t.Fatalf("no-cap tick = %+v calls=%d", res, disp.calls)
		}

		// All queued work is active; another tick may not claim anything.
		res = acceptanceTick(t, eng)
		if len(res.Dispatched) != 0 || res.ActiveSlots != 25 || disp.calls != 25 {
			t.Fatalf("saturated tick = %+v calls=%d", res, disp.calls)
		}
	})
}
