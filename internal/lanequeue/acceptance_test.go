package lanequeue

import (
	"context"
	"crypto/sha1"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestAcceptanceSameIdempotencyKeyConcurrentEnqueueNoDoubleDispatch covers
// acceptance item 2: concurrent enqueue of the same sha1(repo+branch) key must
// create exactly one ticket and one dispatch across separate Store handles
// (simulating two control-plane processes sharing the SQLite WAL queue).
func TestAcceptanceSameIdempotencyKeyConcurrentEnqueueNoDoubleDispatch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	dbPath := filepath.Join(dir, "q.db")
	ledgerPath := filepath.Join(dir, "dispatches.jsonl")
	open := func() *Store {
		s, err := Open(Options{
			Path: dbPath, MaxDepth: 16, LedgerPath: ledgerPath,
			Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	s1, s2 := open(), open()
	repo := "https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git"
	branch := "fix/lanequeue-mvp-backtest-20261216"
	sum := sha1.Sum([]byte(repo + branch))
	key := fmt.Sprintf("%x", sum)

	const workers = 24
	start := make(chan struct{})
	results := make([]EnqueueResult, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			store := s1
			if i%2 == 1 {
				store = s2
			}
			results[i], errs[i] = store.Enqueue(ctx, EnqueueRequest{
				DispatchID: key, AgentType: "pi", WorkingDir: "/work/repo",
				Prompt: "acceptance concurrent enqueue", TTL: time.Hour,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	fresh := 0
	firstTicketID := ""
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d Enqueue: %v", i, errs[i])
		}
		tid := results[i].Ticket.TicketID
		if firstTicketID == "" {
			firstTicketID = tid
		}
		if tid != firstTicketID {
			t.Fatalf("worker %d returned ticket %s, want shared %s", i, tid, firstTicketID)
		}
		if !results[i].Dedup {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("non-dedup enqueues = %d, want exactly 1", fresh)
	}
	stats, err := s1.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 || stats.Queued != 1 {
		t.Fatalf("stats after concurrent enqueue = %+v, want 1 queued ticket", stats)
	}
	events, err := s1.Events(ctx, firstTicketID)
	if err != nil {
		t.Fatal(err)
	}
	enqueuedEvents := 0
	for _, ev := range events {
		if ev.Kind == "enqueued" {
			enqueuedEvents++
		}
	}
	if enqueuedEvents != 1 {
		t.Fatalf("enqueued events = %d, want 1 (%+v)", enqueuedEvents, events)
	}

	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-key"}}
	eng := &Engine{Store: s1, Dispatcher: disp, Capacity: capacity, MaxBatch: 2}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || disp.calls != 1 {
		t.Fatalf("first tick dispatched=%d calls=%d, want 1/1", len(res.Dispatched), disp.calls)
	}
	// Re-sending the same idempotency key after dispatch must dedup to the
	// original dispatched ticket and must not trigger another dispatch.
	dup, err := s2.Enqueue(ctx, EnqueueRequest{
		DispatchID: key, AgentType: "pi", WorkingDir: "/work/repo",
		Prompt: "duplicate after dispatch", TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Dedup || dup.Ticket.TicketID != firstTicketID || dup.Ticket.State != StateDispatched {
		t.Fatalf("post-dispatch dedup = %+v, want original dispatched ticket", dup)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 0 || disp.calls != 1 {
		t.Fatalf("duplicate tick dispatched=%d calls=%d, want 0/1", len(res.Dispatched), disp.calls)
	}
}

// TestAcceptanceRefillAfterSettlementWithinOneMinute covers acceptance item 1:
// after a completion receipt (settlement event) frees the only slot, the next
// serve tick refills it well inside the 60s budget.
func TestAcceptanceRefillAfterSettlementWithinOneMinute(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 10)
	a := enqueueTest(t, s, "d-refill-a", 2)
	b := enqueueTest(t, s, "d-refill-b", 1)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-refill"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 2}

	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != a.Ticket.TicketID {
		t.Fatalf("initial dispatch = %+v, want %s", res.Dispatched, a.Ticket.TicketID)
	}
	// Slot is occupied while the session runs: no free capacity, nothing new.
	capacity.slots = nil
	*now = now.Add(3 * time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 0 {
		t.Fatalf("dispatched while slot busy: %+v", res.Dispatched)
	}

	settledAt := now.Add(time.Second)
	*now = settledAt
	done, err := s.Complete(ctx, a.Ticket.DispatchID, "session done")
	if err != nil {
		t.Fatal(err)
	}
	if done.State != StateCompleted {
		t.Fatalf("completed ticket = %+v", done)
	}
	// Settlement frees the slot; default serve tick interval is 3s.
	capacity.slots = []Slot{{Backend: "colab", Free: 1}}
	*now = settledAt.Add(3 * time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != b.Ticket.TicketID {
		t.Fatalf("refill dispatch = %+v, want %s", res.Dispatched, b.Ticket.TicketID)
	}
	latency := time.Duration(res.Dispatched[0].DispatchedAtMS-settledAt.UnixMilli()) * time.Millisecond
	if latency < 0 || latency > time.Minute {
		t.Fatalf("refill latency after settlement = %s, want <= 1m", latency)
	}
}

// TestAcceptancePauseBlocksDispatchAndResumeRollsBack covers acceptance item 3:
// pause blocks new claims/dispatch (including later ticks), and resume rolls the
// pause back without mutating queued tickets.
func TestAcceptancePauseBlocksDispatchAndResumeRollsBack(t *testing.T) {
	ctx := context.Background()
	s, _ := testStore(t, 10)
	a := enqueueTest(t, s, "d-pause-a", 2)
	b := enqueueTest(t, s, "d-pause-b", 1)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 2}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-pause"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 4}

	paused, err := s.Pause(ctx, "backtest pause")
	if err != nil {
		t.Fatal(err)
	}
	if !paused.Paused || paused.Reason != "backtest pause" {
		t.Fatalf("Pause = %+v", paused)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Paused || stats.PauseReason != "backtest pause" {
		t.Fatalf("paused stats = %+v", stats)
	}
	view, err := ReadView(s.Path(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Stats.Paused {
		t.Fatalf("ReadView stats not paused: %+v", view.Stats)
	}
	// Store-level claim guards must also refuse work while paused, even for
	// callers that bypass Engine.Tick.
	if got, err := s.ClaimTicket(ctx, a.Ticket.TicketID); err != nil {
		t.Fatal(err)
	} else if got != nil {
		t.Fatalf("ClaimTicket while paused = %+v, want nil", got)
	}
	if got, err := s.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	} else if got != nil {
		t.Fatalf("ClaimNext while paused = %+v, want nil", got)
	}

	for attempt := 0; attempt < 2; attempt++ {
		res, err := eng.Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Paused || len(res.Dispatched) != 0 || res.Attempted != 0 {
			t.Fatalf("paused tick %d = %+v, want no dispatch", attempt, res)
		}
		if disp.calls != 0 {
			t.Fatalf("paused tick %d dispatched %d tickets", attempt, disp.calls)
		}
	}
	for _, id := range []string{a.Ticket.TicketID, b.Ticket.TicketID} {
		got, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != StateQueued || got.Attempts != 0 {
			t.Fatalf("ticket %s changed while paused: %+v", id, got)
		}
	}

	if _, err := s.Resume(ctx, "backtest rollback"); err != nil {
		t.Fatal(err)
	}
	stats, err = s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Paused {
		t.Fatalf("stats still paused after resume: %+v", stats)
	}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Paused || len(res.Dispatched) != 2 || disp.calls != 2 {
		t.Fatalf("resume tick = %+v calls=%d, want 2 dispatched", res, disp.calls)
	}
	evs, err := s.Events(ctx, queueAuditTicketID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ev := range evs {
		seen[ev.Kind] = true
	}
	if !seen["paused"] || !seen["resumed"] {
		t.Fatalf("pause audit events missing: %+v", evs)
	}
}

// TestAcceptanceSlotHardCapNotExceeded covers acceptance item 4: even with a
// large backlog, one tick never exceeds the executor capacity snapshot
// (simulating target=13 and hard cap=18).
func TestAcceptanceSlotHardCapNotExceeded(t *testing.T) {
	for _, tc := range []struct {
		name string
		free int
	}{
		{name: "target13", free: 13},
		{name: "hard18", free: 18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, _ := testStore(t, 64)
			for i := 0; i < 30; i++ {
				enqueueTest(t, s, fmt.Sprintf("d-slot-%s-%02d", tc.name, i), 0)
			}
			capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: tc.free}}}
			disp := &fakeDispatcher{res: Result{ExternalID: "ext-slot"}}
			reserver := &fakeReserver{}
			eng := &Engine{
				Store: s, Dispatcher: disp, Capacity: capacity,
				Reserver: reserver, MaxBatch: 64, MaxAttempts: 5,
			}
			res, err := eng.Tick(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Dispatched) != tc.free || disp.calls != tc.free || res.Attempted != tc.free {
				t.Fatalf("dispatched=%d calls=%d attempted=%d, want cap %d",
					len(res.Dispatched), disp.calls, res.Attempted, tc.free)
			}
			if len(reserver.reserves) != tc.free {
				t.Fatalf("reservations=%d, want cap %d", len(reserver.reserves), tc.free)
			}
			stats, err := s.Stats(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if stats.Dispatched != tc.free || stats.Queued != 30-tc.free {
				t.Fatalf("stats = %+v, want dispatched=%d queued=%d", stats, tc.free, 30-tc.free)
			}
			queued, err := s.List(ctx, StateQueued, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, ticket := range queued {
				if ticket.Attempts != 0 {
					t.Fatalf("queued ticket was over-claimed: %+v", ticket)
				}
			}
		})
	}
}

// TestAcceptanceZombieReleasesSlot covers acceptance item 5: a dispatched
// ticket with no receipt past the 20m zombie window is reclaimed to unknown
// without auto-retry, and the freed slot dispatches the next queued ticket.
func TestAcceptanceZombieReleasesSlot(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 10)
	a := enqueueTest(t, s, "d-zombie-a", 2)
	b := enqueueTest(t, s, "d-zombie-b", 1)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-zombie"}}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity,
		DispatchedTTL: 20 * time.Minute, MaxBatch: 4,
	}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != a.Ticket.TicketID {
		t.Fatalf("initial dispatch = %+v, want %s", res.Dispatched, a.Ticket.TicketID)
	}
	capacity.slots = nil
	*now = now.Add(19 * time.Minute)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reclaimed != 0 || len(res.Dispatched) != 0 {
		t.Fatalf("before zombie window = %+v, want no reclaim/dispatch", res)
	}
	// At 21m the executor has reaped the zombie and freed the slot.
	*now = now.Add(2 * time.Minute)
	capacity.slots = []Slot{{Backend: "colab", Free: 1}}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reclaimed != 1 || len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != b.Ticket.TicketID {
		t.Fatalf("zombie reclaim tick = %+v, want reclaimed=1 and %s dispatched", res, b.Ticket.TicketID)
	}
	if disp.calls != 2 {
		t.Fatalf("dispatch calls = %d, want 2 (A then B)", disp.calls)
	}
	gotA, err := s.Get(ctx, a.Ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.State != StateUnknown {
		t.Fatalf("zombie ticket state = %s, want unknown", gotA.State)
	}
	gotB, err := s.Get(ctx, b.Ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if gotB.State != StateDispatched || gotB.Backend != "colab" {
		t.Fatalf("next ticket = %+v, want dispatched on colab", gotB)
	}
	// Unknown is terminal: a later tick must not redispatch A.
	capacity.slots = nil
	*now = now.Add(time.Second)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempted != 0 || disp.calls != 2 {
		t.Fatalf("post-zombie tick = %+v calls=%d, want no retry of unknown", res, disp.calls)
	}
}
