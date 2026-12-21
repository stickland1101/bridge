package lanequeue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
)

type verifyStartFunc func(context.Context, DispatchStart) (string, error)

func (f verifyStartFunc) VerifyDispatchCompletion(ctx context.Context, start DispatchStart) (string, error) {
	return f(ctx, start)
}

func claimStart(t *testing.T, s *Store, ticketID, resource, worktree string) DispatchStart {
	t.Helper()
	claim, err := s.ClaimTicket(context.Background(), ticketID)
	if err != nil || claim == nil {
		t.Fatalf("claim %s: %+v err=%v", ticketID, claim, err)
	}
	return DispatchStart{claim.TicketID, claim.DispatchID, claim.Epoch, resource, worktree}
}

func startRejected(t *testing.T, s *Store, start DispatchStart, want error) {
	t.Helper()
	if d, err := s.AcceptDispatchStart(context.Background(), start); d != (DispatchStartDecision{}) || !errors.Is(err, want) {
		t.Fatalf("start %+v: decision=%+v err=%v want %v", start, d, err, want)
	}
}

func acceptFresh(t *testing.T, s *Store, start DispatchStart) {
	t.Helper()
	if d, err := s.AcceptDispatchStart(context.Background(), start); err != nil || d != (DispatchStartDecision{Fresh: true}) {
		t.Fatalf("accept %+v: decision=%+v err=%v", start, d, err)
	}
}

func startEventCount(t *testing.T, s *Store, ticketID, kind string) int {
	t.Helper()
	events, err := s.Events(context.Background(), ticketID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, event := range events {
		if event.Kind == kind {
			n++
		}
	}
	return n
}

func TestDispatchStartRejectsInvalidGrants(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 16)
	id := enqueueTest(t, s, "first-start", 1).Ticket.TicketID
	a1 := claimStart(t, s, id, "repo:refs/heads/a", "root:a")
	if _, err := s.RequeueFenced(ctx, id, a1.Epoch, "proven not sent", 0, false); err != nil {
		t.Fatal(err)
	}
	startRejected(t, s, a1, ErrDispatchNotGrantable)
	a2 := claimStart(t, s, id, a1.ResourceKey, a1.WorktreeKey)
	startRejected(t, s, a1, ErrStaleEpoch)
	b := a2
	b.Epoch++
	startRejected(t, s, b, ErrStaleEpoch)
	b.Epoch = 0
	startRejected(t, s, b, ErrStaleEpoch)
	b = a2
	b.DispatchID = "other-dispatch"
	startRejected(t, s, b, ErrDispatchStartConflict)
	b = a2
	b.WorktreeKey = ""
	startRejected(t, s, b, ErrInvalid)

	if _, err := s.Pause(ctx, "test pause"); err != nil {
		t.Fatal(err)
	}
	startRejected(t, s, a2, ErrDispatchNotGrantable)
	if _, err := s.Resume(ctx, "test pause rollback"); err != nil {
		t.Fatal(err)
	}
	deadline, err := s.Enqueue(ctx, EnqueueRequest{DispatchID: "short-ttl", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	short := claimStart(t, s, deadline.Ticket.TicketID, "repo:refs/heads/b", "root:b")
	*now = now.Add(time.Second)
	startRejected(t, s, short, ErrDispatchNotGrantable) // exact enqueue deadline
	if expired, err := s.Expire(ctx); err != nil || len(expired) != 1 || expired[0].TicketID != short.TicketID {
		t.Fatalf("expire unstarted short ticket: %+v err=%v", expired, err)
	}
	*now = now.Add(DefaultGrantLease - time.Second)
	startRejected(t, s, a2, ErrDispatchNotGrantable) // exact grant deadline
	if n, err := s.RecoverStale(ctx, DefaultGrantLease); n != 1 || err != nil {
		t.Fatalf("recover not started = %d err=%v", n, err)
	}
	a3 := claimStart(t, s, id, a2.ResourceKey, a2.WorktreeKey)
	if a3.Epoch != a2.Epoch+1 {
		t.Fatalf("after recovery epoch %d, previous %d", a3.Epoch, a2.Epoch)
	}
	startRejected(t, s, a2, ErrStaleEpoch)
	acceptFresh(t, s, a3)
}

func TestDispatchStartOneFreshAcrossHandlesAndReopen(t *testing.T) {
	ctx := context.Background()
	s, _ := testStore(t, 16)
	other, err := Open(s.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start := claimStart(t, s, enqueueTest(t, s, "concurrent-start", 1).Ticket.TicketID, "repo:refs/heads/main", "root:1")
	if _, err := s.GetDispatchStartStatus(ctx, start); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unstarted status = %v want not found", err)
	}
	gate := make(chan struct{})
	var wg sync.WaitGroup
	var decisions [12]DispatchStartDecision
	for i := range decisions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			store := s
			if i%2 == 1 {
				store = other
			}
			d, err := store.AcceptDispatchStart(ctx, start)
			if err != nil {
				t.Errorf("accept %d: %v", i, err)
			}
			decisions[i] = d
		}()
	}
	close(gate)
	wg.Wait()
	n := 0
	for _, d := range decisions {
		if d.Fresh {
			n++
		}
		if d.Settled {
			t.Fatal("unsettled replay reported settlement")
		}
	}
	if events := startEventCount(t, s, start.TicketID, "dispatch_start_accepted"); n != 1 || events != 1 {
		t.Fatalf("%d fresh permissions, %d accepted events; want 1 of each", n, events)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if status, err := reopened.GetDispatchStartStatus(ctx, start); err != nil || status.AcceptedAtMS != reopened.nowMS() || status.TerminalReceiptRef != "" {
		t.Fatalf("status after reopen: %+v err=%v", status, err)
	}
	if d, err := reopened.AcceptDispatchStart(ctx, start); d != (DispatchStartDecision{}) || err != nil {
		t.Fatalf("durable replay must not launch: %+v err=%v", d, err)
	}
	changed := start
	changed.ResourceKey += "-different"
	startRejected(t, reopened, changed, ErrDispatchStartConflict)
	if _, err := reopened.GetDispatchStartStatus(ctx, changed); !errors.Is(err, ErrDispatchStartConflict) {
		t.Fatalf("read status of conflicting binding: %v", err)
	}
}

func TestDispatchStartSerializesWithRecoverStale(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 16)
	other, err := Open(s.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start := claimStart(t, s, enqueueTest(t, s, "recover-vs-start", 1).Ticket.TicketID, "repo:refs/heads/a", "root:a")
	// A shorter legacy recovery configuration makes both operations eligible.
	// Whichever takes the write lock first, a fresh start cannot be requeued.
	*now = now.Add(time.Second)
	begin := make(chan struct{})
	recovered := make(chan error, 1)
	go func() {
		<-begin
		n, err := other.RecoverStale(ctx, time.Second)
		if n != 1 && err == nil {
			err = fmt.Errorf("recovered %d, want 1", n)
		}
		recovered <- err
	}()
	close(begin)
	d, acceptErr := s.AcceptDispatchStart(ctx, start)
	if err := <-recovered; err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, start.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Fresh {
		if acceptErr != nil || got.State != StateUnknown {
			t.Fatalf("accepted race: decision=%+v err=%v state=%s", d, acceptErr, got.State)
		}
		if n, err := s.ActiveSlots(ctx); err != nil || n != 1 {
			t.Fatalf("quarantine active slots=%d err=%v", n, err)
		}
	} else if !errors.Is(acceptErr, ErrDispatchNotGrantable) || got.State != StateQueued {
		t.Fatalf("recovered-before-accept race: decision=%+v err=%v state=%s", d, acceptErr, got.State)
	}
}

func TestDispatchStartQuarantineAndVerifiedSettlement(t *testing.T) {
	ctx := context.Background()
	s, now := testStore(t, 16)
	start := claimStart(t, s, enqueueTest(t, s, "held-start", 1).Ticket.TicketID, "repo:refs/heads/a", "root:a")
	acceptFresh(t, s, start)
	if _, err := s.RequeueFenced(ctx, start.TicketID, start.Epoch, "transport lost", 0, false); !errors.Is(err, ErrDispatchStartHeld) {
		t.Fatalf("requeue unresolved start: %v", err)
	}
	if _, err := s.Cancel(ctx, start.TicketID, "operator"); !errors.Is(err, ErrDispatchStartHeld) {
		t.Fatalf("cancel unresolved start: %v", err)
	}
	if _, err := s.CompleteFenced(ctx, start.TicketID, start.Epoch, "inbox done"); !errors.Is(err, ErrDispatchStartHeld) {
		t.Fatalf("complete unresolved start: %v", err)
	}
	*now = now.Add(time.Hour)
	if expired, err := s.Expire(ctx); err != nil || len(expired) != 0 {
		t.Fatalf("expire accepted start: %+v err=%v", expired, err)
	}
	if n, err := s.RecoverStale(ctx, DefaultGrantLease); err != nil || n != 1 {
		t.Fatalf("recover accepted start: n=%d err=%v", n, err)
	}
	if got, err := s.Get(ctx, start.TicketID); err != nil || got.State != StateUnknown {
		t.Fatalf("recovered state: %+v err=%v", got, err)
	}
	if n, err := s.ActiveSlots(ctx); err != nil || n != 1 {
		t.Fatalf("quarantined start lost slot: n=%d err=%v", n, err)
	}
	if d, err := s.AcceptDispatchStart(ctx, start); d != (DispatchStartDecision{}) || err != nil {
		t.Fatalf("replay in quarantine: %+v err=%v", d, err)
	}

	byRef := claimStart(t, s, enqueueTest(t, s, "branch-collision", 1).Ticket.TicketID, start.ResourceKey, "root:b")
	byRoot := claimStart(t, s, enqueueTest(t, s, "root-collision", 1).Ticket.TicketID, "repo:refs/heads/c", start.WorktreeKey)
	startRejected(t, s, byRef, ErrDispatchResourceBusy)
	startRejected(t, s, byRoot, ErrDispatchResourceBusy)
	bad := verifyStartFunc(func(context.Context, DispatchStart) (string, error) {
		return "", errors.New("no immutable stop proof")
	})
	for _, verifier := range []DispatchCompletionVerifier{nil, bad} {
		if _, err := s.SettleDispatchStart(ctx, start, verifier); !errors.Is(err, ErrUnverifiedCompletion) {
			t.Fatalf("unverified settlement: %v", err)
		}
	}
	if dec, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || dec.Pending || dec.Triggered {
		t.Fatalf("unverified settlement signalled refill: %+v err=%v", dec, err)
	}

	verify := verifyStartFunc(func(_ context.Context, binding DispatchStart) (string, error) {
		if binding != start {
			return "", errors.New("wrong execution generation")
		}
		return "receipt:verified-1", nil
	})
	if _, err := s.Pause(ctx, "pause while settling"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SettleDispatchStart(ctx, start, verify); err != nil || got.State != StateCompleted || got.Epoch != start.Epoch {
		t.Fatalf("verified settlement: %+v err=%v", got, err)
	}
	if n, err := s.ActiveSlots(ctx); err != nil || n != 2 { // only the two waiting grants
		t.Fatalf("after settlement active slots=%d err=%v", n, err)
	}
	if d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || !d.Triggered || d.RequestedAtMS != now.UnixMilli() {
		t.Fatalf("completion did not request refill: %+v err=%v", d, err)
	}
	if _, err := s.SettleDispatchStart(ctx, start, verify); err != nil {
		t.Fatalf("same receipt replay: %v", err)
	}
	otherReceipt := verifyStartFunc(func(context.Context, DispatchStart) (string, error) { return "receipt:conflict", nil })
	if _, err := s.SettleDispatchStart(ctx, start, otherReceipt); !errors.Is(err, ErrDispatchStartConflict) {
		t.Fatalf("conflicting receipt replay: %v", err)
	}
	stale := start
	stale.Epoch++
	if _, err := s.SettleDispatchStart(ctx, stale, otherReceipt); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("future epoch settlement: %v", err)
	}
	if n := startEventCount(t, s, start.TicketID, "done"); n != 1 {
		t.Fatalf("done events=%d want 1", n)
	}
	if d, err := s.ClaimRefillTrigger(ctx, *now, DefaultRefillRate); err != nil || d.Triggered || d.Pending {
		t.Fatalf("duplicate done requested refill: %+v err=%v", d, err)
	}
	if d, err := s.AcceptDispatchStart(ctx, start); d != (DispatchStartDecision{Settled: true}) || err != nil {
		t.Fatalf("settled replay: %+v err=%v", d, err)
	}
	if status, err := s.GetDispatchStartStatus(ctx, start); err != nil || status.TerminalReceiptRef != "receipt:verified-1" {
		t.Fatalf("status after settlement: %+v err=%v", status, err)
	}
	startRejected(t, s, byRef, ErrDispatchNotGrantable)
	if _, err := s.Resume(ctx, "rollback pause"); err != nil {
		t.Fatal(err)
	}
	acceptFresh(t, s, byRef)
	acceptFresh(t, s, byRoot)
}

func TestRecoverStaleLegacyEvidenceFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kinds     []string
		readError bool
	}{
		{name: "started then abandoned", kinds: []string{dispatch.KindStarted, dispatch.KindAbandoned}},
		{name: "receipt", kinds: []string{dispatch.KindReceipt}},
		{name: "unreadable primary ledger", readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, now := testStore(t, 16)
			start := claimStart(t, s, enqueueTest(t, s, "legacy-recover", 1).Ticket.TicketID, "unused-ref", "unused-root")
			if tc.readError {
				if err := os.Mkdir(s.LedgerPath(), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, kind := range tc.kinds {
				if _, err := dispatch.AppendEvent(s.LedgerPath(), dispatch.Event{DispatchID: start.DispatchID, Kind: kind}); err != nil {
					t.Fatal(err)
				}
			}
			*now = now.Add(DefaultGrantLease)
			if n, err := s.RecoverStale(ctx, DefaultGrantLease); n != 1 || err != nil {
				t.Fatalf("RecoverStale = %d err=%v", n, err)
			}
			if got, err := s.Get(ctx, start.TicketID); err != nil || got.State != StateUnknown || got.Epoch != start.Epoch {
				t.Fatalf("legacy delivery evidence was lost: %+v err=%v", got, err)
			}
			if claim, err := s.ClaimTicket(ctx, start.TicketID); claim != nil || err != nil {
				t.Fatalf("ambiguous legacy ticket was claimable: %+v err=%v", claim, err)
			}
		})
	}
}
