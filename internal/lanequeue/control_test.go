package lanequeue

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestSlotPolicyGuardrails(t *testing.T) {
	def := DefaultSlotPolicy()
	if def.Target != 13 || def.HardMax != 0 || def.Min != 8 || def.Desired != 13 {
		t.Fatalf("default policy = %+v, want target=13 hard_max=0 min=8 desired=13", def)
	}
	cases := []struct {
		name string
		in   SlotPolicy
		want int
	}{
		{"zero-defaults", SlotPolicy{}, 13},
		{"legacy-18-is-not-a-cap", SlotPolicy{Desired: 99}, 99},
		{"below-watermark-is-not-floored", SlotPolicy{Desired: 1}, 1},
		{"explicit-hard-limit", SlotPolicy{HardMax: 30, Desired: 99}, 30},
		{"explicit-hard-limit-below-watermark", SlotPolicy{HardMax: 3, Target: 13, Desired: 13}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in.Normalize()
			if got.Effective() != tc.want {
				t.Fatalf("Effective() = %d, want %d (normalized=%+v)", got.Effective(), tc.want, got)
			}
			if got.HardMax < 0 {
				t.Fatalf("hard_max must be 0 (unlimited) or positive: %+v", got)
			}
			if tc.in.Min <= 0 && got.Min != DefaultMinSlots {
				t.Fatalf("min watermark = %d, want default %d: %+v", got.Min, DefaultMinSlots, got)
			}
		})
	}
	if !(SlotPolicy{Desired: 1}).BelowWatermark() {
		t.Fatalf("desired 1 must report below_watermark")
	}
	if (SlotPolicy{Desired: 25}).BelowWatermark() {
		t.Fatalf("desired 25 must not report below_watermark")
	}

	s, _ := testStore(t, 10)
	ctx := context.Background()
	stored, err := s.SlotPolicy(ctx)
	if err != nil {
		t.Fatalf("SlotPolicy(new store): %v", err)
	}
	if stored.HardMax != 0 {
		t.Fatalf("new store hard_max=%d, want 0 (no default 18)", stored.HardMax)
	}
	applied, err := s.SetSlotPolicy(ctx, SlotPolicy{Target: 14, HardMax: 0, Min: 1, Desired: 99})
	if err != nil {
		t.Fatalf("SetSlotPolicy: %v", err)
	}
	if applied.Target != 14 || applied.HardMax != 0 || applied.Min != 1 || applied.Desired != 99 || applied.Effective() != 99 {
		t.Fatalf("applied policy = %+v, want target=14 hard=0 min=1 desired=99 effective=99", applied)
	}
	got, err := s.SlotPolicy(ctx)
	if err != nil {
		t.Fatalf("SlotPolicy: %v", err)
	}
	if got != applied {
		t.Fatalf("persisted policy = %+v, want %+v", got, applied)
	}
	var audits int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM events WHERE ticket_id='' AND kind=?`, eventSlotPolicyChanged).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("slot policy audit events = %d, want 1", audits)
	}
}

func TestEngineSlotPolicyNoDefaultCapAndNoFloor(t *testing.T) {
	s, _ := testStore(t, 30)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		enqueueTest(t, s, fmt.Sprintf("d-slot-%02d", i), 0)
	}
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 100}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 64}

	// Default target 13 wins even though capacity and MaxBatch are much larger.
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if res.SlotLimit != DefaultTargetSlots || len(res.Dispatched) != 13 ||
		res.ActiveSlots != 13 || disp.calls != 13 {
		t.Fatalf("target tick = %+v calls=%d", res, disp.calls)
	}

	// No default cap: Desired 25 is honoured verbatim, above the legacy 18.
	applied, err := s.SetSlotPolicy(ctx, SlotPolicy{Desired: 25})
	if err != nil {
		t.Fatalf("SetSlotPolicy(25): %v", err)
	}
	if applied.Effective() != 25 {
		t.Fatalf("desired 25 effective = %d, want 25", applied.Effective())
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(25): %v", err)
	}
	if res.SlotLimit != 25 || len(res.Dispatched) != 12 || res.ActiveSlots != 25 || disp.calls != 25 {
		t.Fatalf("no-cap tick = %+v calls=%d", res, disp.calls)
	}

	// Lowering desired below the 8 watermark is not floored; it is only a
	// warning. Active work already exceeds it, so nothing new is claimed.
	applied, err = s.SetSlotPolicy(ctx, SlotPolicy{Desired: 1})
	if err != nil {
		t.Fatalf("SetSlotPolicy(1): %v", err)
	}
	if applied.Effective() != 1 {
		t.Fatalf("desired 1 effective = %d, want 1 (no 8 floor)", applied.Effective())
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(1): %v", err)
	}
	if res.SlotLimit != 1 || len(res.Dispatched) != 0 || res.ActiveSlots != 25 || disp.calls != 25 {
		t.Fatalf("watermark tick = %+v calls=%d", res, disp.calls)
	}
	if !res.SlotWatermarkLow || res.SlotWatermark != DefaultMinSlots {
		t.Fatalf("watermark result = %+v, want low=%d watermark=%d", res, 1, DefaultMinSlots)
	}
	// The watermark is an event, not a truncation. Repeating the same low
	// state must not append a duplicate event.
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(1 repeat): %v", err)
	}
	var lowEvents int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE kind=?`, eventSlotWatermarkLow).Scan(&lowEvents); err != nil {
		t.Fatal(err)
	}
	if lowEvents != 1 {
		t.Fatalf("watermark events = %d, want 1 (transition only)", lowEvents)
	}

	// A positive HardMax is an explicit measured hard limit and still caps.
	applied, err = s.SetSlotPolicy(ctx, SlotPolicy{HardMax: 30, Desired: 99})
	if err != nil {
		t.Fatalf("SetSlotPolicy(explicit 30): %v", err)
	}
	if applied.Effective() != 30 {
		t.Fatalf("explicit hard limit effective = %d, want 30", applied.Effective())
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(explicit 30): %v", err)
	}
	if res.SlotLimit != 30 || len(res.Dispatched) != 5 || res.ActiveSlots != 30 || disp.calls != 30 {
		t.Fatalf("explicit-cap tick = %+v calls=%d", res, disp.calls)
	}
	var wmState string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSlotWatermarkLow).Scan(&wmState); err != nil {
		t.Fatal(err)
	}
	if wmState != "0" {
		t.Fatalf("watermark state = %q, want cleared 0 after raising", wmState)
	}
}

func TestDoneEventRefillTriggerRateLimitedAt30s(t *testing.T) {
	s, nowPtr := testStore(t, 30)
	ctx := context.Background()
	enqueueTest(t, s, "d-refill-done", 10)
	enqueueTest(t, s, "d-refill-1", 1)
	enqueueTest(t, s, "d-refill-2", 1)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 10,
		Now: func() time.Time { return *nowPtr },
	}

	// Dispatch exactly the highest-priority ticket with one free slot.
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("initial Tick: %v", err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-refill-done" || res.RefillTriggered {
		t.Fatalf("initial tick = %+v", res)
	}

	// Completing emits the done event and queues a refill trigger.
	if _, err := s.Complete(ctx, "d-refill-done", "receipt observed"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	events, err := s.Events(ctx, res.Dispatched[0].TicketID)
	if err != nil {
		t.Fatal(err)
	}
	foundDone := false
	for _, ev := range events {
		if ev.Kind == "done" {
			foundDone = true
		}
	}
	if !foundDone {
		t.Fatalf("completion events missing done trigger: %+v", events)
	}

	// First done trigger is due immediately and refills both waiting tickets.
	capacity.slots = []Slot{{Backend: "colab", Free: 100}}
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(first done): %v", err)
	}
	if !res.RefillTriggered || res.RefillRateLimited || len(res.Dispatched) != 2 || disp.calls != 3 {
		t.Fatalf("first refill = %+v calls=%d", res, disp.calls)
	}

	// Second done arrives immediately (inside 30s): queue another ticket and
	// verify both Tick and Refill hold the backfill until the rate window ends.
	if _, err := s.Complete(ctx, "d-refill-1", "second done"); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	enqueueTest(t, s, "d-refill-3", 1)
	*nowPtr = nowPtr.Add(10 * time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(rate-limited): %v", err)
	}
	if !res.RefillRateLimited || res.RefillTriggered || len(res.Dispatched) != 0 {
		t.Fatalf("rate-limited tick = %+v", res)
	}
	third, err := s.Get(ctx, "d-refill-3")
	if err != nil || third.State != StateQueued || third.Attempts != 0 {
		t.Fatalf("queued ticket during rate limit = %+v err=%v", third, err)
	}
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(rate-limited): %v", err)
	}
	if !res.RefillRateLimited || res.RefillTriggered || len(res.Dispatched) != 0 {
		t.Fatalf("rate-limited refill = %+v", res)
	}

	// Still inside the window at +25s.
	*nowPtr = nowPtr.Add(15 * time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(+25s): %v", err)
	}
	if !res.RefillRateLimited || len(res.Dispatched) != 0 {
		t.Fatalf("+25s tick = %+v", res)
	}

	// At +30s the coalesced pending trigger fires and dispatches the queued ticket.
	*nowPtr = nowPtr.Add(5 * time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(+30s): %v", err)
	}
	if !res.RefillTriggered || res.RefillRateLimited || len(res.Dispatched) != 1 ||
		res.Dispatched[0].DispatchID != "d-refill-3" {
		t.Fatalf("+30s tick = %+v", res)
	}

	// With no pending done trigger, Refill is a no-op; backlog is left for Tick.
	enqueueTest(t, s, "d-refill-4", 1)
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(no trigger): %v", err)
	}
	if res.RefillTriggered || res.RefillRateLimited || len(res.Dispatched) != 0 {
		t.Fatalf("no-trigger refill = %+v", res)
	}
	fourth, err := s.Get(ctx, "d-refill-4")
	if err != nil || fourth.State != StateQueued {
		t.Fatalf("d-refill-4 after no-trigger refill = %+v err=%v", fourth, err)
	}
}

func TestPauseBlocksDispatchAndResumeRollsBack(t *testing.T) {
	s, nowPtr := testStore(t, 10)
	ctx := context.Background()
	enqueueTest(t, s, "d-pause-1", 2)
	enqueueTest(t, s, "d-pause-2", 1)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 10,
		Now: func() time.Time { return *nowPtr },
	}

	paused, err := s.Pause(ctx, "maintenance rollback")
	if err != nil || !paused.Paused || paused.Reason != "maintenance rollback" {
		t.Fatalf("Pause = %+v err=%v", paused, err)
	}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(paused): %v", err)
	}
	if !res.Paused || len(res.Dispatched) != 0 || disp.calls != 0 {
		t.Fatalf("paused tick = %+v calls=%d", res, disp.calls)
	}
	first, _ := s.Get(ctx, "d-pause-1")
	if first.State != StateQueued || first.Attempts != 0 {
		t.Fatalf("ticket mutated while paused: %+v", first)
	}

	// Resume rolls back the pause; queued work dispatches normally.
	resumed, err := s.Resume(ctx, "rollback complete")
	if err != nil || resumed.Paused {
		t.Fatalf("Resume = %+v err=%v", resumed, err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(resumed): %v", err)
	}
	if res.Paused || len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-pause-1" {
		t.Fatalf("resumed tick = %+v", res)
	}

	// Pause again, complete the in-flight ticket, and verify the pending done
	// trigger is preserved (not consumed) while paused, then fires after resume.
	if _, err := s.Pause(ctx, "second pause"); err != nil {
		t.Fatalf("second Pause: %v", err)
	}
	if _, err := s.Complete(ctx, "d-pause-1", "done while paused"); err != nil {
		t.Fatalf("Complete while paused: %v", err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(paused with pending refill): %v", err)
	}
	if !res.Paused || res.RefillTriggered || len(res.Dispatched) != 0 {
		t.Fatalf("paused pending refill tick = %+v", res)
	}
	var pending string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaRefillPending).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != "1" {
		t.Fatalf("refill pending while paused = %q, want 1", pending)
	}
	if _, err := s.Resume(ctx, "rollback second pause"); err != nil {
		t.Fatalf("second Resume: %v", err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(resumed pending refill): %v", err)
	}
	if !res.RefillTriggered || res.Paused || len(res.Dispatched) != 1 ||
		res.Dispatched[0].DispatchID != "d-pause-2" {
		t.Fatalf("resumed pending refill tick = %+v", res)
	}
}
