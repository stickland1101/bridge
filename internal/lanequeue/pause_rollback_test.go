package lanequeue

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Regression harness for the lane-queue pause-rollback contract:
//   - pause (including one landing mid-tick) means zero new dispatches;
//   - resume rolls the pause back and queued work dispatches again;
//   - a duplicate done event neither re-queues a refill trigger nor
//     dispatches any ticket twice;
//   - an explicit measured hard slot cap blocks new dispatches until a done
//     frees a slot. The cap is configured on purpose; 18 is not a default.

func dispatchCounts(reqs []Request) map[string]int {
	counts := map[string]int{}
	for _, r := range reqs {
		counts[r.DispatchID]++
	}
	return counts
}

func metaString(t *testing.T, s *Store, key string) string {
	t.Helper()
	val, err := s.metaValue(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return val
}

func TestDuplicateDoneDoesNotDoubleDispatch(t *testing.T) {
	s, nowPtr := testStore(t, 10)
	ctx := context.Background()
	enqueueTest(t, s, "d-dup-a", 30)
	enqueueTest(t, s, "d-dup-b", 20)
	enqueueTest(t, s, "d-dup-c", 10)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 10,
		Now: func() time.Time { return *nowPtr },
	}

	// One free slot: only A dispatches.
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("initial Tick: %v", err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-dup-a" || disp.calls != 1 {
		t.Fatalf("initial tick = %+v calls=%d", res, disp.calls)
	}

	// First done queues the refill trigger; record its timestamps.
	if _, err := s.Complete(ctx, "d-dup-a", "done once"); err != nil {
		t.Fatalf("Complete(A): %v", err)
	}
	if got := metaString(t, s, metaRefillPending); got != "1" {
		t.Fatalf("refill pending after done = %q, want 1", got)
	}
	requestedAt := metaString(t, s, metaRefillRequestedAt)

	// Duplicate done events (legacy and fenced) must be rejected and must
	// not touch the pending trigger queued by the first done.
	aTicket, err := s.Get(ctx, "d-dup-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "d-dup-a", "duplicate done"); !errors.Is(err, ErrNotCompletable) {
		t.Fatalf("duplicate legacy Complete err = %v, want ErrNotCompletable", err)
	}
	if _, err := s.CompleteFenced(ctx, aTicket.TicketID, aTicket.Epoch, "duplicate done fenced"); !errors.Is(err, ErrNotCompletable) {
		t.Fatalf("duplicate fenced Complete err = %v, want ErrNotCompletable", err)
	}
	if got := metaString(t, s, metaRefillPending); got != "1" {
		t.Fatalf("refill pending after duplicate done = %q, want 1 (first trigger preserved)", got)
	}
	if got := metaString(t, s, metaRefillRequestedAt); got != requestedAt {
		t.Fatalf("refill requested_at moved by duplicate done: %q -> %q", requestedAt, got)
	}

	// The single queued trigger refills B and C exactly once each.
	capacity.slots = []Slot{{Backend: "colab", Free: 100}}
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill: %v", err)
	}
	if !res.RefillTriggered || len(res.Dispatched) != 2 || disp.calls != 3 {
		t.Fatalf("refill = %+v calls=%d", res, disp.calls)
	}
	counts := dispatchCounts(disp.reqs)
	for _, id := range []string{"d-dup-a", "d-dup-b", "d-dup-c"} {
		if counts[id] != 1 {
			t.Fatalf("dispatch count[%s] = %d, want exactly 1 (all=%v)", id, counts[id], counts)
		}
	}

	// A duplicate done after the trigger was consumed must not re-queue a
	// trigger: Refill and Tick both stay quiet with an empty queue.
	if _, err := s.Complete(ctx, "d-dup-a", "late duplicate done"); !errors.Is(err, ErrNotCompletable) {
		t.Fatalf("late duplicate Complete err = %v, want ErrNotCompletable", err)
	}
	if got := metaString(t, s, metaRefillPending); got != "0" {
		t.Fatalf("refill pending after late duplicate = %q, want 0", got)
	}
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill after duplicate: %v", err)
	}
	if res.RefillTriggered || len(res.Dispatched) != 0 || disp.calls != 3 {
		t.Fatalf("refill after duplicate = %+v calls=%d", res, disp.calls)
	}

	// A legitimate done for B still works, is rate-limited to the 30s window,
	// and its duplicate does not extend the window or double-dispatch D.
	if _, err := s.Complete(ctx, "d-dup-b", "b done"); err != nil {
		t.Fatalf("Complete(B): %v", err)
	}
	if _, err := s.Complete(ctx, "d-dup-b", "b duplicate done"); !errors.Is(err, ErrNotCompletable) {
		t.Fatalf("duplicate Complete(B) err = %v, want ErrNotCompletable", err)
	}
	enqueueTest(t, s, "d-dup-d", 5)
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(rate window): %v", err)
	}
	if res.RefillTriggered || !res.RefillRateLimited || len(res.Dispatched) != 0 || disp.calls != 3 {
		t.Fatalf("rate-window refill = %+v calls=%d", res, disp.calls)
	}
	*nowPtr = nowPtr.Add(31 * time.Second)
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(after window): %v", err)
	}
	if !res.RefillTriggered || len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-dup-d" || disp.calls != 4 {
		t.Fatalf("post-window refill = %+v calls=%d", res, disp.calls)
	}
	counts = dispatchCounts(disp.reqs)
	for _, id := range []string{"d-dup-a", "d-dup-b", "d-dup-c", "d-dup-d"} {
		if counts[id] != 1 {
			t.Fatalf("final dispatch count[%s] = %d, want exactly 1 (all=%v)", id, counts[id], counts)
		}
	}
}

// pausingDispatcher pauses the queue from inside the first Dispatch call,
// simulating an operator pause that lands while a tick is in flight.
type pausingDispatcher struct {
	store  *Store
	calls  int
	reqs   []Request
	paused bool
}

func (d *pausingDispatcher) Dispatch(ctx context.Context, req Request) (Result, error) {
	d.calls++
	d.reqs = append(d.reqs, req)
	if !d.paused {
		d.paused = true
		if _, err := d.store.Pause(ctx, "mid-tick pause"); err != nil {
			return Result{}, err
		}
	}
	return Result{ExternalID: "ext"}, nil
}

func TestPauseLandingMidTickStopsNewDispatch(t *testing.T) {
	s, nowPtr := testStore(t, 10)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		enqueueTest(t, s, fmt.Sprintf("d-midpause-%d", i), 50-i*10)
	}
	disp := &pausingDispatcher{store: s}
	eng := &Engine{
		Store: s, Dispatcher: disp,
		Capacity: &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 100}}},
		MaxBatch: 10,
		Now:      func() time.Time { return *nowPtr },
	}

	// The first (already in-flight) dispatch completes; every later claim in
	// the same tick must be refused once the pause lands.
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(mid-tick pause): %v", err)
	}
	if !res.Paused || len(res.Dispatched) != 1 || disp.calls != 1 {
		t.Fatalf("mid-tick paused tick = %+v calls=%d", res, disp.calls)
	}
	queued, err := s.List(ctx, StateQueued, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 4 {
		t.Fatalf("queued after mid-tick pause = %d, want 4", len(queued))
	}
	for _, q := range queued {
		if q.Attempts != 0 {
			t.Fatalf("ticket %s mutated after pause: %+v", q.DispatchID, q)
		}
	}

	// Refill while paused also dispatches nothing and consumes nothing.
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(paused): %v", err)
	}
	if !res.Paused || len(res.Dispatched) != 0 || disp.calls != 1 {
		t.Fatalf("paused refill = %+v calls=%d", res, disp.calls)
	}

	// Resume rolls the pause back; the remaining four dispatch, each once.
	if _, err := s.Resume(ctx, "rollback mid-tick pause"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(after resume): %v", err)
	}
	if res.Paused || len(res.Dispatched) != 4 || disp.calls != 5 {
		t.Fatalf("resumed tick = %+v calls=%d", res, disp.calls)
	}
	counts := dispatchCounts(disp.reqs)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("d-midpause-%d", i)
		if counts[id] != 1 {
			t.Fatalf("dispatch count[%s] = %d, want exactly 1 (all=%v)", id, counts[id], counts)
		}
	}
}

func TestExplicitHardCapBlocksUntilDoneFreesSlot(t *testing.T) {
	s, nowPtr := testStore(t, 30)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		enqueueTest(t, s, fmt.Sprintf("d-hardcap-%02d", i), 100-i)
	}
	// 18 here is an explicit measured hard limit, not a default.
	if _, err := s.SetSlotPolicy(ctx, SlotPolicy{HardMax: 18, Desired: 99}); err != nil {
		t.Fatalf("SetSlotPolicy: %v", err)
	}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{
		Store: s, Dispatcher: disp,
		Capacity: &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 100}}},
		MaxBatch: 64,
		Now:      func() time.Time { return *nowPtr },
	}

	// Desired=99 is truncated by the explicit hard cap: exactly 18 dispatch.
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(to cap): %v", err)
	}
	if res.SlotLimit != 18 || len(res.Dispatched) != 18 ||
		res.ActiveSlots != 18 || disp.calls != 18 {
		t.Fatalf("cap tick = %+v calls=%d", res, disp.calls)
	}

	// At the hard cap, further ticks dispatch nothing despite free capacity.
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(at cap): %v", err)
	}
	if len(res.Dispatched) != 0 || disp.calls != 18 {
		t.Fatalf("at-cap tick = %+v calls=%d, want zero new dispatches", res, disp.calls)
	}

	// A done frees exactly one slot; the refill backfills exactly one ticket
	// (the highest-priority queued one), restoring the cap.
	if _, err := s.Complete(ctx, "d-hardcap-00", "done frees a slot"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(after done): %v", err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-hardcap-18" ||
		res.ActiveSlots != 18 || disp.calls != 19 {
		t.Fatalf("backfill tick = %+v calls=%d", res, disp.calls)
	}

	// Back at the cap: the last queued ticket stays queued.
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick(back at cap): %v", err)
	}
	if len(res.Dispatched) != 0 || disp.calls != 19 {
		t.Fatalf("back-at-cap tick = %+v calls=%d", res, disp.calls)
	}
	last, err := s.Get(ctx, "d-hardcap-19")
	if err != nil || last.State != StateQueued || last.Attempts != 0 {
		t.Fatalf("d-hardcap-19 = %+v err=%v, want untouched queued", last, err)
	}
	counts := dispatchCounts(disp.reqs)
	if counts["d-hardcap-19"] != 0 {
		t.Fatalf("d-hardcap-19 dispatched %d times past the hard cap", counts["d-hardcap-19"])
	}
}
