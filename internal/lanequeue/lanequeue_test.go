package lanequeue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/dispatch"
)

func testStore(t *testing.T, maxDepth int) (*Store, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	s, err := Open(Options{
		Path: filepath.Join(dir, "q.db"), MaxDepth: maxDepth,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, &now
}

func enqueueTest(t *testing.T, s *Store, id string, priority int) EnqueueResult {
	t.Helper()
	res, err := s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: id, AgentType: "pi", WorkingDir: "/work/x", Priority: priority,
		Prompt: "do " + id, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", id, err)
	}
	return res
}

func TestEnqueueDedupDepthAndView(t *testing.T) {
	s, _ := testStore(t, 2)
	ctx := context.Background()
	a := enqueueTest(t, s, "d-a", 1)
	b := enqueueTest(t, s, "d-b", 5)
	if a.Depth != 1 || b.Depth != 2 {
		t.Fatalf("depths a=%d b=%d", a.Depth, b.Depth)
	}
	dup := enqueueTest(t, s, "d-a", 99)
	if !dup.Dedup || dup.Ticket.TicketID != a.Ticket.TicketID {
		t.Fatalf("dedup = %+v, want original %s", dup, a.Ticket.TicketID)
	}
	_, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-c", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour,
	})
	var full *QueueFullError
	if !errors.As(err, &full) {
		t.Fatalf("depth cap err = %v, want QueueFullError", err)
	}
	if full.MaxDepth != 2 || full.Depth != 2 {
		t.Fatalf("full = %+v", full)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Queued != 2 || stats.Depth != 2 || stats.MaxDepth != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	view, err := ReadView(s.Path(), 10)
	if err != nil {
		t.Fatalf("ReadView: %v", err)
	}
	if view.Stats.Queued != 2 || len(view.Tickets) != 2 {
		t.Fatalf("view = %+v", view)
	}
	if view.Tickets[0].DispatchID != "d-b" {
		t.Fatalf("view order = %s, want d-b", view.Tickets[0].DispatchID)
	}
}

func TestAttemptEpochFencingRejectsOldAllowsCurrent(t *testing.T) {
	s, _ := testStore(t, 4)
	ctx := context.Background()
	enq := enqueueTest(t, s, "epoch-ticket", 1)
	if err := ValidateAttemptEpoch(1, 0); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("ValidateAttemptEpoch(1,0) err=%v want ErrStaleEpoch", err)
	}
	if err := ValidateAttemptEpoch(1, 1); err != nil {
		t.Fatalf("ValidateAttemptEpoch(1,1) err=%v", err)
	}
	a1, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || a1 == nil {
		t.Fatalf("claim 1: ticket=%+v err=%v", a1, err)
	}
	if a1.Attempts != 1 || a1.Epoch != 1 {
		t.Fatalf("claim 1 = attempts:%d epoch:%d, want 1/1", a1.Attempts, a1.Epoch)
	}
	// Requeue with the captured epoch 1, then let attempt 2 claim epoch 2.
	if _, err := s.RequeueFenced(ctx, a1.TicketID, a1.Epoch, "retry after transient", 0, false); err != nil {
		t.Fatalf("requeue epoch 1: %v", err)
	}
	a2, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || a2 == nil {
		t.Fatalf("claim 2: ticket=%+v err=%v", a2, err)
	}
	if a2.Attempts != 2 || a2.Epoch != 2 {
		t.Fatalf("claim 2 = attempts:%d epoch:%d, want 2/2", a2.Attempts, a2.Epoch)
	}

	// Old epoch writes are rejected on every fenced transition.
	if _, err := s.MarkDispatchedFenced(ctx, a2.TicketID, a1.Epoch, "b", "ext", "old"); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch mark dispatched err=%v want ErrStaleEpoch", err)
	}
	if _, err := s.RequeueFenced(ctx, a2.TicketID, a1.Epoch, "old requeue", 0, false); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch requeue err=%v want ErrStaleEpoch", err)
	}
	if _, err := s.CompleteFenced(ctx, a2.TicketID, a1.Epoch, "old complete"); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch complete err=%v want ErrStaleEpoch", err)
	}

	// Current epoch is allowed to mark dispatched and complete.
	dispatched, err := s.MarkDispatchedFenced(ctx, a2.TicketID, a2.Epoch, "backend-a", "ext-2", "current")
	if err != nil {
		t.Fatalf("current epoch mark dispatched: %v", err)
	}
	if dispatched.State != StateDispatched || dispatched.Epoch != 2 {
		t.Fatalf("dispatched=%+v", dispatched)
	}
	if _, err := s.CompleteFenced(ctx, a2.TicketID, a1.Epoch, "stale complete after dispatch"); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch complete after dispatch err=%v want ErrStaleEpoch", err)
	}
	done, err := s.CompleteFenced(ctx, a2.TicketID, a2.Epoch, "current complete")
	if err != nil {
		t.Fatalf("current epoch complete: %v", err)
	}
	if done.State != StateCompleted || done.Epoch != 2 {
		t.Fatalf("completed=%+v", done)
	}
}

// TestAttemptEpochFencingPreservesBetaTicketColumns is the v2 regression:
// adding epoch must not drop/overwrite beta lanequeue columns (env_tier,
// lane_id, session_tmp, resource caps) on claim, fenced writes, or reclaim.
func TestAttemptEpochFencingPreservesBetaTicketColumns(t *testing.T) {
	s, _ := testStore(t, 4)
	ctx := context.Background()
	res, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "epoch-beta-cols", AgentType: "pi", EnvTier: "prod",
		LaneID: "lane-epoch-v2", WorkingDir: "/work/x", Prompt: "p", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if res.Ticket.EnvTier != "prod" || res.Ticket.LaneID != "lane-epoch-v2" {
		t.Fatalf("enqueued ticket lost beta columns: %+v", res.Ticket)
	}
	a1, err := s.ClaimTicket(ctx, res.Ticket.TicketID)
	if err != nil || a1 == nil {
		t.Fatalf("claim 1: %+v err=%v", a1, err)
	}
	if a1.Epoch != 1 || a1.EnvTier != "prod" || a1.LaneID != "lane-epoch-v2" {
		t.Fatalf("claim 1 lost beta columns or epoch: %+v", a1)
	}
	if _, err := s.RequeueFenced(ctx, a1.TicketID, a1.Epoch, "retry", 0, false); err != nil {
		t.Fatalf("requeue epoch 1: %v", err)
	}
	a2, err := s.ClaimTicket(ctx, res.Ticket.TicketID)
	if err != nil || a2 == nil {
		t.Fatalf("claim 2: %+v err=%v", a2, err)
	}
	if a2.Epoch != 2 || a2.EnvTier != "prod" || a2.LaneID != "lane-epoch-v2" {
		t.Fatalf("claim 2 lost beta columns or epoch: %+v", a2)
	}
	// Stale epoch 1 write is rejected and must not mutate beta columns.
	if _, err := s.MarkDispatchedFenced(ctx, a2.TicketID, a1.Epoch, "b", "ext", "old"); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("stale mark dispatched err=%v want ErrStaleEpoch", err)
	}
	got, err := s.Get(ctx, a2.TicketID)
	if err != nil {
		t.Fatalf("get after stale write: %v", err)
	}
	if got.State != StateGranted || got.Epoch != 2 || got.EnvTier != "prod" || got.LaneID != "lane-epoch-v2" {
		t.Fatalf("stale write mutated ticket: %+v", got)
	}
	// Current epoch still works and preserves the beta columns.
	done, err := s.CompleteFenced(ctx, a2.TicketID, a2.Epoch, "current")
	if err != nil {
		t.Fatalf("complete epoch 2: %v", err)
	}
	if done.State != StateCompleted || done.Epoch != 2 || done.EnvTier != "prod" || done.LaneID != "lane-epoch-v2" {
		t.Fatalf("completed ticket lost beta columns: %+v", done)
	}
}

func TestOpenMigratesLegacyTicketsWithoutEpoch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	ledger := filepath.Join(dir, "dispatches.jsonl")
	s, err := Open(Options{Path: path, MaxDepth: 4, LedgerPath: ledger})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: "legacy-ticket", AgentType: "pi", WorkingDir: "/work/x", Prompt: "p", TTL: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`ALTER TABLE tickets DROP COLUMN epoch`); err != nil {
		t.Fatalf("simulate pre-fencing schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	// Read-only dash must still open the pre-migration DB, reporting epoch=0.
	view, err := ReadView(path, 10)
	if err != nil {
		t.Fatalf("ReadView legacy schema: %v", err)
	}
	if len(view.Tickets) != 1 || view.Tickets[0].Epoch != 0 {
		t.Fatalf("legacy view tickets=%+v", view.Tickets)
	}
	// Open migrates forward, then the first claim allocates epoch 1.
	s2, err := Open(Options{Path: path, MaxDepth: 4, LedgerPath: ledger})
	if err != nil {
		t.Fatalf("reopen legacy db: %v", err)
	}
	defer s2.Close()
	ctx := context.Background()
	t1, err := s2.ClaimNext(ctx)
	if err != nil || t1 == nil {
		t.Fatalf("claim migrated ticket=%+v err=%v", t1, err)
	}
	if t1.Epoch != 1 || t1.Attempts != 1 {
		t.Fatalf("migrated claim attempts=%d epoch=%d, want 1/1", t1.Attempts, t1.Epoch)
	}
}

func TestReadViewMissingDatabaseIsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "lane-queue.db")
	view, err := ReadView(path, 10)
	if err != nil {
		t.Fatalf("ReadView(missing): %v", err)
	}
	if view == nil || !view.Missing {
		t.Fatalf("view = %+v, want Missing=true", view)
	}
	if view.Stats.Total != 0 || view.Stats.Queued != 0 || len(view.Tickets) != 0 || len(view.Events) != 0 {
		t.Fatalf("missing db should be an empty view: %+v", view)
	}
	if view.GeneratedMS == 0 {
		t.Fatal("missing db view has no generated_ms")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadView must not create the db: stat err=%v", err)
	}
}

func TestReadViewCorruptDatabaseReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-queue.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view, err := ReadView(path, 10)
	if err == nil {
		t.Fatalf("ReadView(corrupt) = %+v, want error", view)
	}
	if !strings.Contains(err.Error(), "read lane queue") {
		t.Fatalf("corrupt db error = %v, want read context", err)
	}
}

func TestOpenInitializesMissingDatabaseIdempotently(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "state", "lane-queue.db")
	opts := Options{
		Path: path, MaxDepth: 7,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	}
	for i := 0; i < 2; i++ {
		s, err := Open(opts)
		if err != nil {
			t.Fatalf("Open #%d: %v", i+1, err)
		}
		stats, err := s.Stats(context.Background())
		if err != nil {
			s.Close()
			t.Fatalf("Stats #%d: %v", i+1, err)
		}
		if stats.MaxDepth != 7 || stats.Total != 0 {
			s.Close()
			t.Fatalf("stats #%d = %+v", i+1, stats)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i+1, err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Open did not create db: %v", err)
	}
	view, err := ReadView(path, 10)
	if err != nil {
		t.Fatalf("ReadView after init: %v", err)
	}
	if view.Missing || view.Stats.MaxDepth != 7 {
		t.Fatalf("initialized view = %+v", view)
	}
}

func TestOpenConcurrentMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared", "lane-queue.db")
	const workers = 8
	type result struct {
		store *Store
		err   error
	}
	results := make(chan result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, err := Open(Options{Path: path, LedgerPath: filepath.Join(dir, "dispatches.jsonl")})
			results <- result{store: s, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var stores []*Store
	for r := range results {
		if r.err != nil {
			for _, s := range stores {
				_ = s.Close()
			}
			t.Fatalf("concurrent Open: %v", r.err)
		}
		stores = append(stores, r.store)
	}
	for _, s := range stores {
		if _, err := s.Stats(context.Background()); err != nil {
			t.Errorf("Stats after concurrent Open: %v", err)
		}
		_ = s.Close()
	}
	view, err := ReadView(path, 10)
	if err != nil {
		t.Fatalf("ReadView after concurrent init: %v", err)
	}
	if view.Missing || view.Stats.Total != 0 {
		t.Fatalf("view after concurrent init = %+v", view)
	}
}

func TestClaimRequeueExpireCancel(t *testing.T) {
	s, now := testStore(t, 10)
	ctx := context.Background()
	a := enqueueTest(t, s, "d-a", 1)
	next, err := s.PeekNext(ctx)
	if err != nil || next == nil || next.TicketID != a.Ticket.TicketID {
		t.Fatalf("PeekNext = %+v, %v", next, err)
	}
	claimed, err := s.ClaimNext(ctx)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNext: %+v %v", claimed, err)
	}
	if claimed.State != StateGranted || claimed.Attempts != 1 {
		t.Fatalf("claimed = %+v", claimed)
	}
	if _, err := s.PeekNext(ctx); err != nil {
		t.Fatal(err)
	} else if n, _ := s.PeekNext(ctx); n != nil {
		t.Fatalf("peek after claim = %+v", n)
	}
	requeued, err := s.Requeue(ctx, claimed.TicketID, "temporary", time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}
	if requeued.State != StateQueued || requeued.NextAttemptAtMS != now.Add(time.Minute).UnixMilli() {
		t.Fatalf("requeued = %+v", requeued)
	}
	if n, _ := s.PeekNext(ctx); n != nil {
		t.Fatalf("backoff ticket claimed early: %+v", n)
	}
	*now = now.Add(2 * time.Minute)
	claimed, err = s.ClaimNext(ctx)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNext after backoff: %+v %v", claimed, err)
	}
	if _, err := s.Requeue(ctx, claimed.TicketID, "unknown: ambiguous", 0, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, claimed.TicketID)
	if err != nil || got.State != StateUnknown {
		t.Fatalf("unknown ticket = %+v %v", got, err)
	}

	// TTL expiry
	c := enqueueTest(t, s, "d-c", 0)
	*now = now.Add(2 * time.Hour)
	expired, err := s.Expire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(expired) != 1 || expired[0].TicketID != c.Ticket.TicketID {
		t.Fatalf("expired = %+v", expired)
	}

	// Cancel a queued ticket.
	d := enqueueTest(t, s, "d-d", 0)
	cancelled, err := s.Cancel(ctx, d.Ticket.TicketID, "test")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State != StateCancelled {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	if _, err := s.Cancel(ctx, d.Ticket.TicketID, "again"); err == nil {
		t.Fatal("second cancel should fail")
	}
}

func TestEnqueueRejectsUnfinishedLedgerClaim(t *testing.T) {
	s, _ := testStore(t, 10)
	ev, err := dispatch.Claim(s.LedgerPath(), dispatch.ClaimRequest{
		DispatchID: "d-ledger", ClaimToken: "tok", Agent: "pi", WorkingDir: "/work/x",
		PromptSHA256: "hash", Trace: "test", PID: os.Getpid(),
	})
	if err != nil || ev.Status != dispatch.ClaimStarted {
		t.Fatalf("claim = %+v %v", ev, err)
	}
	_, err = s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: "d-ledger", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour,
	})
	if !errors.Is(err, ErrDispatchConflict) {
		t.Fatalf("err = %v, want ErrDispatchConflict", err)
	}
}

type fakeCapacity struct {
	mu    sync.Mutex
	slots []Slot
	err   error
	reqs  []CapacityRequest
}

func (f *fakeCapacity) FreeSlots(ctx context.Context, req CapacityRequest) ([]Slot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return append([]Slot(nil), f.slots...), f.err
}

type fakeDispatcher struct {
	mu    sync.Mutex
	reqs  []Request
	res   Result
	err   error
	calls int
}

func (f *fakeDispatcher) Dispatch(ctx context.Context, req Request) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.reqs = append(f.reqs, req)
	return f.res, f.err
}

func TestEngineDispatchAndUnknown(t *testing.T) {
	s, _ := testStore(t, 10)
	dir := t.TempDir()
	ctx := context.Background()
	// WorkingDir is deliberately not required to exist locally: the endpoint
	// resolves it. Enqueue a real dir anyway to keep the test representative.
	okRes, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-ok", AgentType: "pi", WorkingDir: dir, TTL: time.Hour,
		Prompt: "run", Priority: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	okID := okRes.Ticket.TicketID
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-1", Detail: "accepted"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 5}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(res.Dispatched) != 1 || disp.calls != 1 {
		t.Fatalf("result = %+v calls=%d", res, disp.calls)
	}
	got, _ := s.Get(ctx, okID)
	if got.State != StateDispatched || got.Backend != "colab" || got.ExternalID != "ext-1" {
		t.Fatalf("ticket = %+v", got)
	}
	if len(disp.reqs) != 1 || disp.reqs[0].Backend != "colab" || disp.reqs[0].ClaimToken == "" {
		t.Fatalf("request = %+v", disp.reqs)
	}
	events, err := dispatch.ReadEvents(s.LedgerPath(), "d-ok")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, e := range events {
		kinds[e.Kind] = true
	}
	if !kinds[dispatch.KindStarted] || !kinds[dispatch.KindAccepted] {
		t.Fatalf("ledger kinds = %v", kinds)
	}

	// No free capacity: nothing is claimed, ticket stays queued.
	waitRes, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-wait", AgentType: "pi", WorkingDir: dir, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitID := waitRes.Ticket.TicketID
	capacity.slots = nil
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 0 || disp.calls != 1 {
		t.Fatalf("no-capacity tick = %+v calls=%d", res, disp.calls)
	}
	waiting, _ := s.Get(ctx, waitID)
	if waiting.State != StateQueued || waiting.Attempts != 0 {
		t.Fatalf("waiting = %+v, want untouched queued", waiting)
	}

	// Ambiguous endpoint outcome -> unknown, never auto-retry.
	capacity.slots = []Slot{{Backend: "colab", Free: 1}}
	disp.err = fmt.Errorf("%w: timeout", ErrDispatchUnknown)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(ctx, waitID)
	if got.State != StateUnknown || !strings.Contains(got.LastError, "unknown") {
		t.Fatalf("unknown ticket = %+v", got)
	}
	if res.Failed != 1 {
		t.Fatalf("res = %+v", res)
	}
}

func TestHTTPDispatcher(t *testing.T) {
	t.Setenv("LANEQ_TEST_TOKEN", "s3cret-token")
	var gotAuth, gotIdem string
	var payload dispatchPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdem = r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"external_id":"ext-9","detail":"queued"}`)
	}))
	defer srv.Close()
	d := NewHTTPDispatcher(HTTPConfig{URL: srv.URL, TokenEnv: "LANEQ_TEST_TOKEN", Timeout: time.Second})
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	res, err := d.Dispatch(context.Background(), Request{
		TicketID: "t1", DispatchID: "d1", ClaimToken: "claim", AgentType: "pi",
		WorkingDir: "/work/x", Prompt: "hello", Backend: "colab",
		DependsOn: []string{"dep-1", "dep-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExternalID != "ext-9" || gotAuth != "Bearer s3cret-token" || gotIdem != "d1" {
		t.Fatalf("res=%+v auth=%q idem=%q", res, gotAuth, gotIdem)
	}
	if payload.Prompt != "hello" || payload.TicketID != "t1" || payload.WorkingDir != "/work/x" {
		t.Fatalf("payload = %+v", payload)
	}
	if len(payload.DependsOn) != 2 || payload.DependsOn[0] != "dep-1" || payload.DependsOn[1] != "dep-2" {
		t.Fatalf("payload depends_on = %v", payload.DependsOn)
	}

	// fail-closed configuration
	missing := NewHTTPDispatcher(HTTPConfig{TokenEnv: "LANEQ_TEST_TOKEN"})
	if err := missing.Check(); !errors.Is(err, ErrDispatchNotConfigured) {
		t.Fatalf("missing URL err = %v", err)
	}
	noToken := NewHTTPDispatcher(HTTPConfig{URL: srv.URL, TokenEnv: "LANEQ_NO_SUCH_TOKEN"})
	noToken.cfg.Token = ""
	if err := noToken.Check(); !errors.Is(err, ErrDispatchNotConfigured) {
		t.Fatalf("missing token err = %v", err)
	}
	if strings.Contains(fmt.Sprint(noToken.Check()), "s3cret-token") {
		t.Fatal("token leaked in error")
	}

	cases := []struct {
		status int
		body   string
		want   error
	}{
		{http.StatusTooManyRequests, `{}`, nil},
		{http.StatusBadGateway, `{}`, ErrDispatchUnknown},
		{http.StatusRequestTimeout, `{}`, ErrDispatchUnknown},
		{http.StatusBadRequest, `{"error":"bad"}`, ErrDispatchRejected},
	}
	for _, tc := range cases {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		dd := NewHTTPDispatcher(HTTPConfig{URL: ts.URL, Token: "t", Timeout: time.Second})
		_, err := dd.Dispatch(context.Background(), Request{DispatchID: "d", TicketID: "t"})
		ts.Close()
		if tc.want != nil {
			if !errors.Is(err, tc.want) {
				t.Fatalf("status %d err = %v, want %v", tc.status, err, tc.want)
			}
		} else {
			var rl *RateLimitError
			if !errors.As(err, &rl) || rl.RetryAfter != 7*time.Second {
				t.Fatalf("429 err = %v", err)
			}
		}
	}
}

func TestFreeSessionsAndDefaultPath(t *testing.T) {
	if got := FreeSessions(clientHealth(3, 10, 2, 1)); got != 1 {
		t.Fatalf("FreeSessions = %d, want 1", got)
	}
	if got := FreeSessions(clientHealth(10, 10, 0, 0)); got != 0 {
		t.Fatalf("full FreeSessions = %d", got)
	}
	t.Setenv("BRIDGE_LANE_QUEUE", "/tmp/custom-laneq.db")
	if got := DefaultPath(); got != "/tmp/custom-laneq.db" {
		t.Fatalf("DefaultPath = %q", got)
	}
}

// clientHealth is a tiny constructor so this test does not depend on the
// internal/client package's full literal shape.
func clientHealth(active, max int, queued, free int) (h client.Health) {
	h.Sessions = int64(active)
	h.MaxSessions = max
	h.Queued = queued
	h.FreeSessions = free
	return
}

type fakeReserver struct {
	mu       sync.Mutex
	reserves []string
	releases []string
	err      error
}

func (f *fakeReserver) ReserveInflight(ctx context.Context, backend string, estMB int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.reserves = append(f.reserves, backend)
	return nil
}

func (f *fakeReserver) ReleaseInflight(ctx context.Context, backend string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases = append(f.releases, backend)
	return nil
}

func TestEngineBatchRespectsFreeSlotsAndRotates(t *testing.T) {
	s, _ := testStore(t, 20)
	ctx := context.Background()
	for _, id := range []string{"d-1", "d-2", "d-3", "d-4", "d-5", "d-6"} {
		enqueueTest(t, s, id, 0)
	}
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab-a", Free: 2}, {Backend: "colab-b", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	reserver := &fakeReserver{}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, Reserver: reserver, MaxBatch: 10}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(res.Dispatched) != 3 || disp.calls != 3 || res.Attempted != 3 {
		t.Fatalf("batch = %+v calls=%d", res, disp.calls)
	}
	if res.FreeSlots != 3 {
		t.Fatalf("FreeSlots = %d, want 3", res.FreeSlots)
	}
	gotBackends := make([]string, 0, len(res.Dispatched))
	for _, ticket := range res.Dispatched {
		gotBackends = append(gotBackends, ticket.Backend)
	}
	want := []string{"colab-a", "colab-b", "colab-a"}
	if strings.Join(gotBackends, ",") != strings.Join(want, ",") {
		t.Fatalf("backends = %v, want %v", gotBackends, want)
	}
	if strings.Join(reserver.reserves, ",") != strings.Join(want, ",") {
		t.Fatalf("reservations = %v, want %v", reserver.reserves, want)
	}
	if len(reserver.releases) != 0 {
		t.Fatalf("successful dispatches must keep reservations: %v", reserver.releases)
	}
	tickets, err := s.List(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	queued := 0
	for _, ticket := range tickets {
		if ticket.State == StateQueued {
			queued++
			if ticket.Attempts != 0 {
				t.Fatalf("queued ticket was claimed/oversold: %+v", ticket)
			}
		}
	}
	if queued != 3 {
		t.Fatalf("queued = %d, want 3", queued)
	}
}

func TestEngineSingleFreeSlotIsNotReused(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enqueueTest(t, s, "d-a", 0)
	enqueueTest(t, s, "d-b", 0)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	reserver := &fakeReserver{}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, Reserver: reserver, MaxBatch: 64}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || disp.calls != 1 || res.Attempted != 1 {
		t.Fatalf("single-slot tick = %+v calls=%d", res, disp.calls)
	}
	if len(reserver.reserves) != 1 || len(reserver.releases) != 0 {
		t.Fatalf("reservations = %v releases=%v", reserver.reserves, reserver.releases)
	}
	tickets, err := s.List(ctx, StateQueued, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 1 || tickets[0].Attempts != 0 {
		t.Fatalf("remaining queued tickets = %+v", tickets)
	}
}

func TestEngineReleasesInflightOnDefiniteFailure(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-fail", 0)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 2}}}
	disp := &fakeDispatcher{err: errors.New("connection refused")}
	reserver := &fakeReserver{}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, Reserver: reserver, MaxBatch: 5}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Requeued != 1 || len(res.Dispatched) != 0 {
		t.Fatalf("tick = %+v", res)
	}
	if len(reserver.reserves) != 1 || len(reserver.releases) != 1 ||
		reserver.reserves[0] != "colab" || reserver.releases[0] != "colab" {
		t.Fatalf("reservations = %v releases=%v", reserver.reserves, reserver.releases)
	}
	got, err := s.Get(ctx, enq.Ticket.TicketID)
	if err != nil || got.State != StateQueued || got.Attempts != 1 {
		t.Fatalf("ticket = %+v err=%v", got, err)
	}
}

func TestRecoverStaleDispatchedToUnknown(t *testing.T) {
	s, now := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-stale", 0)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext-stale"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, DispatchedTTL: 10 * time.Minute, MaxBatch: 2}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Reclaimed != 0 {
		t.Fatalf("dispatch tick = %+v", res)
	}
	*now = now.Add(11 * time.Minute)
	capacity.slots = nil
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1 (%+v)", res.Reclaimed, res)
	}
	got, err := s.Get(ctx, enq.Ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateUnknown || !strings.Contains(got.LastError, "receipt missing") {
		t.Fatalf("stale ticket = %+v", got)
	}
	events, err := dispatch.ReadEvents(s.LedgerPath(), "d-stale")
	if err != nil {
		t.Fatal(err)
	}
	foundUnknown := false
	for _, e := range events {
		if e.Kind == dispatch.KindUnknown {
			foundUnknown = true
		}
	}
	if !foundUnknown {
		t.Fatalf("ledger has no unknown event: %+v", events)
	}
	// Unknown is terminal and must not be re-dispatched on the next tick.
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempted != 0 || len(res.Dispatched) != 0 {
		t.Fatalf("unknown was retried: %+v", res)
	}
}

func TestCompleteKeepsCompletedOutOfStaleRecovery(t *testing.T) {
	s, now := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-complete", 0)
	claimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket = %+v %v", claimed, err)
	}
	dispatched, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", "ext-complete", "ok")
	if err != nil {
		t.Fatal(err)
	}
	if dispatched.State != StateDispatched {
		t.Fatalf("dispatched = %+v", dispatched)
	}
	done, err := s.Complete(ctx, "d-complete", "receipt observed")
	if err != nil || done.State != StateCompleted {
		t.Fatalf("Complete = %+v %v", done, err)
	}
	*now = now.Add(time.Hour)
	reclaimed, err := s.RecoverStaleDispatched(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed) != 0 {
		t.Fatalf("completed ticket was reclaimed: %+v", reclaimed)
	}
	got, err := s.Get(ctx, enq.Ticket.TicketID)
	if err != nil || got.State != StateCompleted {
		t.Fatalf("ticket = %+v err=%v", got, err)
	}
}

func TestClaimTicketClaimsExactPeekedTicket(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	low := enqueueTest(t, s, "d-low", 0)
	high := enqueueTest(t, s, "d-high", 10)
	next, err := s.PeekNext(ctx)
	if err != nil || next == nil || next.TicketID != high.Ticket.TicketID {
		t.Fatalf("PeekNext = %+v %v", next, err)
	}
	got, err := s.ClaimTicket(ctx, low.Ticket.TicketID)
	if err != nil || got == nil || got.TicketID != low.Ticket.TicketID {
		t.Fatalf("ClaimTicket(low) = %+v %v", got, err)
	}
	if again, err := s.ClaimTicket(ctx, low.Ticket.TicketID); err != nil || again != nil {
		t.Fatalf("second ClaimTicket(low) = %+v %v", again, err)
	}
	next, err = s.PeekNext(ctx)
	if err != nil || next == nil || next.TicketID != high.Ticket.TicketID {
		t.Fatalf("PeekNext after exact claim = %+v %v", next, err)
	}
}

func TestHibernateFreesSlotAndWakeReclaims(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-hib", 5)
	claimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || claimed == nil || claimed.State != StateGranted || claimed.Attempts != 1 {
		t.Fatalf("ClaimTicket = %+v %v", claimed, err)
	}
	if !claimed.OccupiesSlot() {
		t.Fatalf("granted ticket should occupy slot: %+v", claimed)
	}
	if n, err := s.OccupiedSlots(ctx); err != nil || n != 1 {
		t.Fatalf("OccupiedSlots before hibernate = %d, %v", n, err)
	}

	hib, err := s.Hibernate(ctx, enq.Ticket.TicketID, "waiting on external CI")
	if err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if hib.State != StateHibernated || hib.OccupiesSlot() {
		t.Fatalf("hibernated ticket = %+v", hib)
	}
	if n, err := s.OccupiedSlots(ctx); err != nil || n != 0 {
		t.Fatalf("OccupiedSlots after hibernate = %d, %v, want 0", n, err)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Hibernated != 1 || stats.OccupiedSlots != 0 || stats.Depth != 0 {
		t.Fatalf("stats after hibernate = %+v", stats)
	}
	// A hibernated ticket must not be recovered as a stale grant.
	if rec, err := s.RecoverStale(ctx, time.Nanosecond); err != nil || rec != 0 {
		t.Fatalf("RecoverStale touched hibernated ticket: rec=%d err=%v", rec, err)
	}
	// The freed slot can be used by another queued ticket.
	other := enqueueTest(t, s, "d-other", 1)
	otherClaimed, err := s.ClaimTicket(ctx, other.Ticket.TicketID)
	if err != nil || otherClaimed == nil {
		t.Fatalf("ClaimTicket(other) = %+v %v", otherClaimed, err)
	}
	if n, err := s.OccupiedSlots(ctx); err != nil || n != 1 {
		t.Fatalf("OccupiedSlots with other active = %d, %v", n, err)
	}

	woken, err := s.Wake(ctx, enq.Ticket.TicketID, claimed.Attempts)
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if woken.State != StateQueued || woken.OccupiesSlot() {
		t.Fatalf("woken ticket = %+v", woken)
	}
	reclaimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || reclaimed == nil {
		t.Fatalf("ClaimTicket after wake = %+v %v", reclaimed, err)
	}
	if reclaimed.State != StateGranted || reclaimed.Attempts != claimed.Attempts+1 {
		t.Fatalf("reclaimed = %+v, want attempts %d", reclaimed, claimed.Attempts+1)
	}
	events, err := s.Events(ctx, enq.Ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, ev := range events {
		kinds[ev.Kind] = true
	}
	if !kinds["hibernated"] || !kinds["woken"] {
		t.Fatalf("audit events = %+v", events)
	}
}

func TestWakeRejectsStaleFence(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-stale-wake", 0)
	first, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || first == nil {
		t.Fatalf("first claim = %+v %v", first, err)
	}
	if _, err := s.Hibernate(ctx, enq.Ticket.TicketID, "parked"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wake(ctx, enq.Ticket.TicketID, first.Attempts+1); !errors.Is(err, ErrStaleWake) {
		t.Fatalf("wake with future fence err = %v, want ErrStaleWake", err)
	}
	if _, err := s.Wake(ctx, enq.Ticket.TicketID, first.Attempts); err != nil {
		t.Fatalf("current wake: %v", err)
	}
	// Duplicate wake after the ticket already resumed is stale.
	if _, err := s.Wake(ctx, enq.Ticket.TicketID, first.Attempts); !errors.Is(err, ErrStaleWake) {
		t.Fatalf("duplicate wake err = %v, want ErrStaleWake", err)
	}
	second, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || second == nil || second.Attempts != first.Attempts+1 {
		t.Fatalf("second claim = %+v %v", second, err)
	}
	if _, err := s.Hibernate(ctx, enq.Ticket.TicketID, "parked again"); err != nil {
		t.Fatal(err)
	}
	// Old generation's wake must not revive the newer claim.
	if _, err := s.Wake(ctx, enq.Ticket.TicketID, first.Attempts); !errors.Is(err, ErrStaleWake) {
		t.Fatalf("old-generation wake err = %v, want ErrStaleWake", err)
	}
	got, err := s.Get(ctx, enq.Ticket.TicketID)
	if err != nil || got.State != StateHibernated {
		t.Fatalf("ticket after stale wake = %+v err=%v", got, err)
	}
	if _, err := s.Wake(ctx, enq.Ticket.DispatchID, second.Attempts); err != nil {
		t.Fatalf("current-generation wake by dispatch_id: %v", err)
	}
}

func TestEngineHibernateReleasesInflightSlot(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-eng-hib", 0)
	claimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket = %+v %v", claimed, err)
	}
	if _, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", "ext-hib", "ok"); err != nil {
		t.Fatal(err)
	}
	reserver := &fakeReserver{}
	eng := &Engine{Store: s, Reserver: reserver}
	hib, err := eng.Hibernate(ctx, enq.Ticket.TicketID, "waiting external condition")
	if err != nil {
		t.Fatalf("Engine.Hibernate: %v", err)
	}
	if hib.State != StateHibernated {
		t.Fatalf("hibernated = %+v", hib)
	}
	if len(reserver.releases) != 1 || reserver.releases[0] != "colab" {
		t.Fatalf("inflight releases = %v, want [colab]", reserver.releases)
	}
	if n, err := s.OccupiedSlots(ctx); err != nil || n != 0 {
		t.Fatalf("OccupiedSlots after Engine.Hibernate = %d, %v", n, err)
	}
}

// V2 regression (beta merge): hibernating a dispatched ticket must not be
// treated as lease death by either recovery path, and Stats must keep beta's
// env-tier depth semantics (Depth excludes backtest) while reporting the
// hibernated ticket and zero occupied/active slots.
func TestHibernateWithBacktestTierStatsAndRecovery(t *testing.T) {
	s := testTierStore(t, 10, 10)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-hib-tier", 5)
	claimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket = %+v %v", claimed, err)
	}
	if _, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", "ext-hib-tier", "ok"); err != nil {
		t.Fatal(err)
	}
	enqueueTest(t, s, "d-prod-queued", 1)
	if _, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-bt-hib", AgentType: "pi", EnvTier: "backtest", LaneID: "lane-bt",
		WorkingDir: "/work/backtest/lane-bt/repo", TTL: time.Hour,
	}); err != nil {
		t.Fatalf("backtest enqueue: %v", err)
	}
	if _, err := s.Hibernate(ctx, enq.Ticket.TicketID, "waiting on external CI"); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	// Neither grant-lease recovery nor dispatched receipt recovery may touch
	// a hibernated ticket: waiting is not lease death, so no migration.
	if rec, err := s.RecoverStale(ctx, time.Nanosecond); err != nil || rec != 0 {
		t.Fatalf("RecoverStale touched hibernated: rec=%d err=%v", rec, err)
	}
	if out, err := s.RecoverStaleDispatched(ctx, time.Nanosecond); err != nil || len(out) != 0 {
		t.Fatalf("RecoverStaleDispatched touched hibernated: out=%v err=%v", out, err)
	}
	got, err := s.Get(ctx, enq.Ticket.TicketID)
	if err != nil || got.State != StateHibernated {
		t.Fatalf("after recovery passes = %+v err=%v, want hibernated", got, err)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Hibernated != 1 || stats.OccupiedSlots != 0 || stats.Dispatched != 0 {
		t.Fatalf("stats after hibernate = %+v", stats)
	}
	if stats.Queued != 2 || stats.BacktestQueued != 1 || stats.BacktestDepth != 1 || stats.Depth != 1 {
		t.Fatalf("tier depth after hibernate = %+v, want Depth=1 (prod only) BacktestDepth=1", stats)
	}
	if active, err := s.ActiveSlots(ctx); err != nil || active != 0 {
		t.Fatalf("ActiveSlots (beta slot guardrail) after hibernate = %d, %v, want 0", active, err)
	}
	if _, err := s.Wake(ctx, enq.Ticket.TicketID, claimed.Attempts); err != nil {
		t.Fatalf("Wake: %v", err)
	}
	reclaimed, err := s.ClaimTicket(ctx, enq.Ticket.TicketID)
	if err != nil || reclaimed == nil || reclaimed.State != StateGranted || reclaimed.Attempts != claimed.Attempts+1 {
		t.Fatalf("reclaimed = %+v err=%v, want granted attempts=%d (claim not lost)", reclaimed, err, claimed.Attempts+1)
	}
	// Export snapshot populates OccupiedSlots consistently with Stats.
	exp, err := ExportSnapshot(ctx, s.opts.Path)
	if err != nil {
		t.Fatalf("ExportSnapshot: %v", err)
	}
	if exp.Stats.OccupiedSlots != 1 || exp.Stats.Granted != 1 || exp.Stats.Hibernated != 0 {
		t.Fatalf("export stats = %+v, want OccupiedSlots=1 Granted=1", exp.Stats)
	}
}

// V2 regression: queued tickets are not hibernatable, and a second
// Engine.Hibernate on an already hibernated ticket must not release its
// in-flight reservation again.
func TestHibernateRejectsQueuedAndEngineIdempotentRelease(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	queued := enqueueTest(t, s, "d-hib-queued", 0)
	if _, err := s.Hibernate(ctx, queued.Ticket.TicketID, "too early"); !errors.Is(err, ErrNotHibernatable) {
		t.Fatalf("Hibernate(queued) err = %v, want ErrNotHibernatable", err)
	}
	claimed, err := s.ClaimTicket(ctx, queued.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket = %+v %v", claimed, err)
	}
	if _, err := s.MarkDispatched(ctx, claimed.TicketID, "colab", "ext-hib-idem", "ok"); err != nil {
		t.Fatal(err)
	}
	reserver := &fakeReserver{}
	eng := &Engine{Store: s, Reserver: reserver}
	for i := 0; i < 2; i++ {
		hib, err := eng.Hibernate(ctx, queued.Ticket.TicketID, "waiting external condition")
		if err != nil || hib.State != StateHibernated {
			t.Fatalf("Engine.Hibernate call %d = %+v err=%v", i, hib, err)
		}
	}
	if len(reserver.releases) != 1 {
		t.Fatalf("inflight releases = %v, want exactly [colab] once (no double release)", reserver.releases)
	}
}
func dependsEnqueue(t *testing.T, s *Store, dispatchID string, priority int, deps ...string) EnqueueResult {
	t.Helper()
	res, err := s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: dispatchID, AgentType: "pi", WorkingDir: "/work/x",
		Priority: priority, DependsOn: deps, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Enqueue(%s deps=%v): %v", dispatchID, deps, err)
	}
	return res
}

func TestDependsOnBlocksUntilAllDependenciesCompleted(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	a := enqueueTest(t, s, "d-dep-a", 0)
	b := enqueueTest(t, s, "d-dep-b", 0)
	join := dependsEnqueue(t, s, "d-dep-join", 100, a.Ticket.TicketID, b.Ticket.DispatchID)
	wantDeps := []string{a.Ticket.TicketID, b.Ticket.DispatchID}
	if strings.Join(join.Ticket.DependsOn, ",") != strings.Join(wantDeps, ",") {
		t.Fatalf("enqueue depends_on = %v, want %v", join.Ticket.DependsOn, wantDeps)
	}
	got, err := s.Get(ctx, join.Ticket.TicketID)
	if err != nil || strings.Join(got.DependsOn, ",") != strings.Join(wantDeps, ",") {
		t.Fatalf("Get depends_on = %v err=%v", got.DependsOn, err)
	}
	list, err := s.List(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	foundJoin := false
	for _, ticket := range list {
		if ticket.TicketID == join.Ticket.TicketID {
			foundJoin = true
			if strings.Join(ticket.DependsOn, ",") != strings.Join(wantDeps, ",") {
				t.Fatalf("List depends_on = %v, want %v", ticket.DependsOn, wantDeps)
			}
		}
	}
	if !foundJoin {
		t.Fatal("List missing join ticket")
	}
	view, err := ReadView(s.Path(), 100)
	if err != nil {
		t.Fatal(err)
	}
	foundJoin = false
	for _, ticket := range view.Tickets {
		if ticket.TicketID == join.Ticket.TicketID {
			foundJoin = true
			if strings.Join(ticket.DependsOn, ",") != strings.Join(wantDeps, ",") {
				t.Fatalf("ReadView depends_on = %v, want %v", ticket.DependsOn, wantDeps)
			}
		}
	}
	if !foundJoin {
		t.Fatal("ReadView missing join ticket")
	}

	peeked, err := s.PeekNext(ctx)
	if err != nil || peeked == nil || peeked.TicketID == join.Ticket.TicketID {
		t.Fatalf("PeekNext before deps = %+v err=%v", peeked, err)
	}
	if blocked, err := s.ClaimTicket(ctx, join.Ticket.TicketID); err != nil || blocked != nil {
		t.Fatalf("ClaimTicket(join) before deps = %+v err=%v", blocked, err)
	}

	claimedA, err := s.ClaimTicket(ctx, a.Ticket.TicketID)
	if err != nil || claimedA == nil {
		t.Fatalf("ClaimTicket(a) = %+v err=%v", claimedA, err)
	}
	if _, err := s.MarkDispatched(ctx, a.Ticket.TicketID, "colab", "ext-a", "ok"); err != nil {
		t.Fatal(err)
	}
	// dispatched is not completed: join must stay blocked and b stays next.
	peeked, err = s.PeekNext(ctx)
	if err != nil || peeked == nil || peeked.TicketID != b.Ticket.TicketID {
		t.Fatalf("PeekNext with a dispatched = %+v err=%v", peeked, err)
	}
	if blocked, err := s.ClaimTicket(ctx, join.Ticket.TicketID); err != nil || blocked != nil {
		t.Fatalf("ClaimTicket(join) with a dispatched = %+v err=%v", blocked, err)
	}
	if _, err := s.Complete(ctx, a.Ticket.DispatchID, "done"); err != nil {
		t.Fatal(err)
	}

	claimedB, err := s.ClaimNext(ctx)
	if err != nil || claimedB == nil || claimedB.TicketID != b.Ticket.TicketID {
		t.Fatalf("ClaimNext b = %+v err=%v", claimedB, err)
	}
	if _, err := s.MarkDispatched(ctx, b.Ticket.TicketID, "colab", "ext-b", "ok"); err != nil {
		t.Fatal(err)
	}
	// b dispatched but not completed still blocks the join.
	if peeked, err := s.PeekNext(ctx); err != nil || peeked != nil {
		t.Fatalf("PeekNext with b dispatched = %+v err=%v", peeked, err)
	}
	if _, err := s.Complete(ctx, b.Ticket.DispatchID, "done"); err != nil {
		t.Fatal(err)
	}
	ready, err := s.PeekNext(ctx)
	if err != nil || ready == nil || ready.TicketID != join.Ticket.TicketID {
		t.Fatalf("PeekNext after deps done = %+v err=%v", ready, err)
	}
	if strings.Join(ready.DependsOn, ",") != strings.Join(wantDeps, ",") {
		t.Fatalf("PeekNext depends_on = %v, want %v", ready.DependsOn, wantDeps)
	}
	claimedJoin, err := s.ClaimNext(ctx)
	if err != nil || claimedJoin == nil || claimedJoin.TicketID != join.Ticket.TicketID {
		t.Fatalf("ClaimNext join = %+v err=%v", claimedJoin, err)
	}
	if _, err := s.MarkDispatched(ctx, claimedJoin.TicketID, "colab", "ext-join", "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, join.Ticket.DispatchID, "done"); err != nil {
		t.Fatal(err)
	}
}

func TestDependsOnForwardReferenceDedupAndTerminalNonCompletion(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	join := dependsEnqueue(t, s, "d-forward-join", 100, "d-future", "d-future")
	if len(join.Ticket.DependsOn) != 1 || join.Ticket.DependsOn[0] != "d-future" {
		t.Fatalf("dedup depends_on = %v", join.Ticket.DependsOn)
	}
	if peeked, err := s.PeekNext(ctx); err != nil || peeked != nil {
		t.Fatalf("PeekNext with forward ref = %+v err=%v", peeked, err)
	}
	if claimed, err := s.ClaimNext(ctx); err != nil || claimed != nil {
		t.Fatalf("ClaimNext with forward ref = %+v err=%v", claimed, err)
	}
	events, err := s.Events(ctx, join.Ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	foundDetail := false
	for _, ev := range events {
		if ev.Kind == "enqueued" && strings.Contains(ev.Detail, "depends_on=d-future") {
			foundDetail = true
		}
	}
	if !foundDetail {
		t.Fatalf("enqueued event missing depends_on detail: %+v", events)
	}

	future := enqueueTest(t, s, "d-future", 0)
	peeked, err := s.PeekNext(ctx)
	if err != nil || peeked == nil || peeked.TicketID != future.Ticket.TicketID {
		t.Fatalf("PeekNext after future enqueued = %+v err=%v", peeked, err)
	}
	if blocked, err := s.ClaimTicket(ctx, join.Ticket.TicketID); err != nil || blocked != nil {
		t.Fatalf("ClaimTicket(join) while future queued = %+v err=%v", blocked, err)
	}
	if _, err := s.ClaimTicket(ctx, future.Ticket.TicketID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkDispatched(ctx, future.Ticket.TicketID, "colab", "ext-future", "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, future.Ticket.DispatchID, "done"); err != nil {
		t.Fatal(err)
	}
	ready, err := s.PeekNext(ctx)
	if err != nil || ready == nil || ready.TicketID != join.Ticket.TicketID {
		t.Fatalf("PeekNext after future done = %+v err=%v", ready, err)
	}
	claimed, err := s.ClaimTicket(ctx, join.Ticket.TicketID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimTicket(join) after future done = %+v err=%v", claimed, err)
	}
	if _, err := s.MarkDispatched(ctx, join.Ticket.TicketID, "colab", "ext-join", "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, join.Ticket.TicketID, "done"); err != nil {
		t.Fatal(err)
	}

	cancelled := enqueueTest(t, s, "d-cancel-dep", 0)
	if _, err := s.Cancel(ctx, cancelled.Ticket.TicketID, "no longer needed"); err != nil {
		t.Fatal(err)
	}
	blockedByCancel := dependsEnqueue(t, s, "d-blocked-cancel", 100, cancelled.Ticket.TicketID)
	if peeked, err := s.PeekNext(ctx); err != nil || peeked != nil {
		t.Fatalf("PeekNext with cancelled dep = %+v err=%v", peeked, err)
	}
	if claimed, err := s.ClaimTicket(ctx, blockedByCancel.Ticket.TicketID); err != nil || claimed != nil {
		t.Fatalf("ClaimTicket with cancelled dep = %+v err=%v", claimed, err)
	}
	got, err := s.Get(ctx, blockedByCancel.Ticket.TicketID)
	if err != nil || got.State != StateQueued {
		t.Fatalf("blocked-by-cancel ticket = %+v err=%v", got, err)
	}
}

func TestDependsOnCycleDetection(t *testing.T) {
	ctx := context.Background()
	t.Run("self_dispatch_id", func(t *testing.T) {
		s, _ := testStore(t, 10)
		_, err := s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "cycle-self", AgentType: "pi", WorkingDir: "/work/x",
			DependsOn: []string{"cycle-self"}, TTL: time.Hour,
		})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("err = %v, want ErrDependencyCycle", err)
		}
		stats, _ := s.Stats(ctx)
		if stats.Total != 0 {
			t.Fatalf("cycle leaked ticket: %+v", stats)
		}
	})
	t.Run("self_ticket_id", func(t *testing.T) {
		s, _ := testStore(t, 10)
		_, err := s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "cycle-disp-self", TicketID: "cycle-ticket-self",
			AgentType: "pi", WorkingDir: "/work/x",
			DependsOn: []string{"cycle-ticket-self"}, TTL: time.Hour,
		})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("err = %v, want ErrDependencyCycle", err)
		}
		stats, _ := s.Stats(ctx)
		if stats.Total != 0 {
			t.Fatalf("cycle leaked ticket: %+v", stats)
		}
	})
	t.Run("two_node_forward_reference", func(t *testing.T) {
		s, _ := testStore(t, 10)
		dependsEnqueue(t, s, "cycle-a", 0, "cycle-b")
		_, err := s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "cycle-b", AgentType: "pi", WorkingDir: "/work/x",
			DependsOn: []string{"cycle-a"}, TTL: time.Hour,
		})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("err = %v, want ErrDependencyCycle", err)
		}
		stats, _ := s.Stats(ctx)
		if stats.Queued != 1 || stats.Total != 1 {
			t.Fatalf("stats = %+v, want only cycle-a", stats)
		}
	})
	t.Run("three_node_cycle", func(t *testing.T) {
		s, _ := testStore(t, 10)
		dependsEnqueue(t, s, "cycle-a", 0, "cycle-b")
		dependsEnqueue(t, s, "cycle-b", 0, "cycle-c")
		_, err := s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "cycle-c", AgentType: "pi", WorkingDir: "/work/x",
			DependsOn: []string{"cycle-a"}, TTL: time.Hour,
		})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("err = %v, want ErrDependencyCycle", err)
		}
		stats, _ := s.Stats(ctx)
		if stats.Queued != 2 || stats.Total != 2 {
			t.Fatalf("stats = %+v, want cycle-a and cycle-b", stats)
		}
	})
	t.Run("dag_allowed", func(t *testing.T) {
		s, _ := testStore(t, 10)
		a := dependsEnqueue(t, s, "dag-a", 0)
		dependsEnqueue(t, s, "dag-b", 0, a.Ticket.DispatchID)
		dependsEnqueue(t, s, "dag-c", 0, a.Ticket.DispatchID, "dag-b")
		stats, _ := s.Stats(ctx)
		if stats.Queued != 3 {
			t.Fatalf("stats = %+v, want 3", stats)
		}
	})
	t.Run("rejects_empty_and_whitespace_refs", func(t *testing.T) {
		s, _ := testStore(t, 10)
		for i, deps := range [][]string{{""}, {"   "}, {"bad ref"}, {strings.Repeat("x", maxDispatchIDBytes+1)}} {
			_, err := s.Enqueue(ctx, EnqueueRequest{
				DispatchID: fmt.Sprintf("bad-dep-%d", i), AgentType: "pi", WorkingDir: "/work/x",
				DependsOn: deps, TTL: time.Hour,
			})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("deps=%v err=%v, want ErrInvalid", deps, err)
			}
		}
		stats, _ := s.Stats(ctx)
		if stats.Total != 0 {
			t.Fatalf("invalid deps leaked tickets: %+v", stats)
		}
	})
}

func TestEngineDependsOnSkipsBlockedUntilComplete(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	dep := enqueueTest(t, s, "d-engine-dep", 0)
	join := dependsEnqueue(t, s, "d-engine-join", 100, dep.Ticket.DispatchID)
	capacity := &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 5}}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 10}

	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick 1: %v", err)
	}
	if len(res.Dispatched) != 1 || disp.calls != 1 || res.Dispatched[0].DispatchID != dep.Ticket.DispatchID {
		t.Fatalf("Tick 1 = %+v calls=%d reqs=%+v", res, disp.calls, disp.reqs)
	}
	got, err := s.Get(ctx, join.Ticket.TicketID)
	if err != nil || got.State != StateQueued || got.Attempts != 0 {
		t.Fatalf("blocked join after Tick 1 = %+v err=%v", got, err)
	}
	if _, err := s.Complete(ctx, dep.Ticket.DispatchID, "done"); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick 2: %v", err)
	}
	if len(res.Dispatched) != 1 || disp.calls != 2 || res.Dispatched[0].DispatchID != join.Ticket.DispatchID {
		t.Fatalf("Tick 2 = %+v calls=%d reqs=%+v", res, disp.calls, disp.reqs)
	}
	if len(disp.reqs) != 2 || len(disp.reqs[1].DependsOn) != 1 ||
		disp.reqs[1].DependsOn[0] != dep.Ticket.DispatchID {
		t.Fatalf("join dispatch request depends_on = %+v", disp.reqs)
	}
}

func TestReadViewOldSchemaWithoutDepsTable(t *testing.T) {
	s, _ := testStore(t, 10)
	enq := enqueueTest(t, s, "d-old-schema", 0)
	if _, err := s.db.Exec(`DROP TABLE ticket_deps`); err != nil {
		t.Fatalf("drop ticket_deps: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	view, err := ReadView(s.Path(), 10)
	if err != nil {
		t.Fatalf("ReadView(old schema): %v", err)
	}
	if len(view.Tickets) != 1 || view.Tickets[0].TicketID != enq.Ticket.TicketID {
		t.Fatalf("old schema view tickets = %+v", view.Tickets)
	}
	if len(view.Tickets[0].DependsOn) != 0 {
		t.Fatalf("old schema depends_on = %v, want empty", view.Tickets[0].DependsOn)
	}
}

func TestUnifiedShadowMirrorPreservesDependsOn(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "lane-queue.db")
	unifiedPath := filepath.Join(dir, "bridge.db")
	s, err := Open(Options{
		Path: legacyPath, MaxDepth: 10, UnifiedPath: unifiedPath,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	dep := dependsEnqueue(t, s, "d-uni-dep", 0)
	join := dependsEnqueue(t, s, "d-uni-join", 10, dep.Ticket.DispatchID)
	if err := s.MirrorError(); err != nil {
		t.Fatalf("MirrorError: %v", err)
	}
	view, err := ReadUnifiedView(ctx, unifiedPath, 10, 0)
	if err != nil {
		t.Fatalf("ReadUnifiedView: %v", err)
	}
	found := false
	for _, ticket := range view.Tickets {
		if ticket.TicketID == join.Ticket.TicketID {
			found = true
			if len(ticket.DependsOn) != 1 || ticket.DependsOn[0] != dep.Ticket.DispatchID {
				t.Fatalf("unified depends_on = %v", ticket.DependsOn)
			}
		}
	}
	if !found {
		t.Fatalf("unified view missing join ticket: %+v", view.Tickets)
	}
}
