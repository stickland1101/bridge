package lanequeue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestTaskClassDependsOnRoundTrip(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	res, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "dispatch-class-1", AgentType: "pi", WorkingDir: "/work/x",
		TTL: time.Hour, TaskClass: "backtest.gate", DependsOn: []string{"dispatch-pre-1", "dispatch-pre-2"},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if res.Ticket.TaskClass != "backtest.gate" ||
		!reflect.DeepEqual(res.Ticket.DependsOn, []string{"dispatch-pre-1", "dispatch-pre-2"}) {
		t.Fatalf("ticket = %+v", res.Ticket)
	}
	dup, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "dispatch-class-1", AgentType: "pi", WorkingDir: "/work/x",
		TTL: time.Hour, TaskClass: "backtest.post", DependsOn: []string{"dispatch-pre-3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Dedup || dup.Ticket.TaskClass != "backtest.gate" ||
		!reflect.DeepEqual(dup.Ticket.DependsOn, []string{"dispatch-pre-1", "dispatch-pre-2"}) {
		t.Fatalf("dedup ticket = %+v", dup)
	}
	got, err := s.Get(ctx, "dispatch-class-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskClass != "backtest.gate" || !reflect.DeepEqual(got.DependsOn, []string{"dispatch-pre-1", "dispatch-pre-2"}) {
		t.Fatalf("Get = %+v", got)
	}
	list, err := s.List(ctx, "", 10)
	if err != nil || len(list) != 1 || list[0].TaskClass != "backtest.gate" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	view, err := ReadView(s.Path(), 10)
	if err != nil {
		t.Fatalf("ReadView: %v", err)
	}
	if len(view.Tickets) != 1 || view.Tickets[0].TaskClass != "backtest.gate" ||
		!reflect.DeepEqual(view.Tickets[0].DependsOn, []string{"dispatch-pre-1", "dispatch-pre-2"}) {
		t.Fatalf("view = %+v", view)
	}

	bad := []EnqueueRequest{
		{DispatchID: "dispatch-bad-1", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour, TaskClass: "backtest gate"},
		{DispatchID: "dispatch-bad-2", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour, TaskClass: "-bad"},
		{DispatchID: "dispatch-bad-3", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour, DependsOn: []string{" "}},
		{DispatchID: "dispatch-bad-4", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour, DependsOn: []string{"dispatch-bad-4"}},
		// Duplicate depends_on entries were ErrInvalid in subitem1's
		// metadata model; subitem2's join model dedups them instead
		// (covered in lanequeue_test.go TestDependsOn*), so no bad case here.
	}
	for i, req := range bad {
		if _, err := s.Enqueue(ctx, req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("bad request %d err = %v, want ErrInvalid", i, err)
		}
	}
}

type captureDispatcher struct {
	got Request
}

func (d *captureDispatcher) Dispatch(ctx context.Context, req Request) (Result, error) {
	d.got = req
	return Result{ExternalID: "ext-1", Detail: "ok"}, nil
}

type staticCapacity struct {
	slots []Slot
}

func (c staticCapacity) FreeSlots(ctx context.Context, req CapacityRequest) ([]Slot, error) {
	return c.slots, nil
}

func TestEngineForwardsTaskClassAndDependsOn(t *testing.T) {
	s, now := testStore(t, 10)
	ctx := context.Background()
	// Subitem2 join semantics: a depends_on reference blocks readiness
	// until a ticket with that dispatch_id reaches completed (unknown
	// references do NOT count as complete), so complete the predecessor
	// first, then verify the dependent is forwarded with its metadata.
	pre, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "dispatch-pre-1", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTicket(ctx, pre.Ticket.TicketID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkDispatched(ctx, pre.Ticket.TicketID, "fake", "ext-pre-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "dispatch-pre-1", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "dispatch-engine-1", AgentType: "pi", WorkingDir: "/work/x",
		TTL: time.Hour, TaskClass: "backtest.gate", DependsOn: []string{"dispatch-pre-1"},
	}); err != nil {
		t.Fatal(err)
	}
	disp := &captureDispatcher{}
	engine := &Engine{
		Store: s, Dispatcher: disp,
		Capacity: staticCapacity{slots: []Slot{{Backend: "b1", Free: 1}}},
		Now:      func() time.Time { return *now },
	}
	res, err := engine.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(res.Dispatched) != 1 {
		t.Fatalf("tick result = %+v", res)
	}
	if disp.got.TaskClass != "backtest.gate" || !reflect.DeepEqual(disp.got.DependsOn, []string{"dispatch-pre-1"}) {
		t.Fatalf("dispatched request = %+v", disp.got)
	}
	if res.Dispatched[0].TaskClass != "backtest.gate" ||
		!reflect.DeepEqual(res.Dispatched[0].DependsOn, []string{"dispatch-pre-1"}) {
		t.Fatalf("dispatched ticket = %+v", res.Dispatched[0])
	}
}

func TestHTTPDispatcherForwardsTaskMetadata(t *testing.T) {
	t.Setenv("LANEQ_TEST_TOKEN_META", "tok")
	var payload dispatchPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	d := NewHTTPDispatcher(HTTPConfig{URL: srv.URL, TokenEnv: "LANEQ_TEST_TOKEN_META", Timeout: time.Second})
	_, err := d.Dispatch(context.Background(), Request{
		TicketID: "t1", DispatchID: "dispatch-meta-1", ClaimToken: "claim",
		AgentType: "pi", WorkingDir: "/work/x", Backend: "b1",
		TaskClass: "backtest.post", DependsOn: []string{"dispatch-pre-1", "dispatch-pre-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if payload.TaskClass != "backtest.post" ||
		!reflect.DeepEqual(payload.DependsOn, []string{"dispatch-pre-1", "dispatch-pre-2"}) {
		t.Fatalf("payload = %+v", payload)
	}
}

const legacyLaneSchemaV1 = `
CREATE TABLE tickets (
	ticket_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	agent_type TEXT NOT NULL,
	working_dir TEXT NOT NULL,
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 0,
	est_mb INTEGER NOT NULL DEFAULT 0,
	requested_backend TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	backend TEXT NOT NULL DEFAULT '',
	external_id TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	enqueued_at_ms INTEGER NOT NULL,
	deadline_ms INTEGER NOT NULL,
	granted_at_ms INTEGER NOT NULL DEFAULT 0,
	dispatched_at_ms INTEGER NOT NULL DEFAULT 0,
	finished_at_ms INTEGER NOT NULL DEFAULT 0,
	next_attempt_at_ms INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	updated_at_ms INTEGER NOT NULL
);
CREATE INDEX idx_lane_tickets_state_order
	ON tickets(state, priority DESC, enqueued_at_ms ASC, ticket_id ASC);
CREATE TABLE events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ticket_id TEXT NOT NULL,
	dispatch_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	ts_ms INTEGER NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_lane_events_ticket ON events(ticket_id, id);
CREATE TABLE meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

func TestLegacyV1MigrationAndReadOnlyCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(legacyLaneSchemaV1); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO tickets(
		ticket_id, dispatch_id, agent_type, working_dir, state, enqueued_at_ms, deadline_ms, updated_at_ms
	) VALUES('lq-legacy','dispatch-legacy','pi','/work/x','queued',1700000000000,1900000000000,1700000000000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO meta(key,value) VALUES
		('schema_version','1'),('max_depth','10'),('default_ttl_ms','2700000')`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// ReadView must remain read-only and tolerate the unmigrated v1 schema.
	view, err := ReadView(path, 10)
	if err != nil {
		t.Fatalf("ReadView(v1): %v", err)
	}
	if len(view.Tickets) != 1 || view.Tickets[0].DispatchID != "dispatch-legacy" ||
		view.Tickets[0].TaskClass != "" || len(view.Tickets[0].DependsOn) != 0 {
		t.Fatalf("v1 view = %+v", view)
	}

	// Open migrates additively and preserves the old ticket.
	store, err := Open(Options{Path: path, LedgerPath: filepath.Join(dir, "ledger.jsonl")})
	if err != nil {
		t.Fatalf("Open(v1): %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	hasClass, err := tableHasColumn(ctx, store.db, "tickets", "task_class")
	if err != nil || !hasClass {
		t.Fatalf("task_class column missing: %v", err)
	}
	hasDeps, err := tableHasColumn(ctx, store.db, "tickets", "depends_on")
	if err != nil || !hasDeps {
		t.Fatalf("depends_on column missing: %v", err)
	}
	var version string
	if err := store.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	// Merged schema: v2 task-metadata migration plus v3 env-tier migration
	// (backtest env separation) top out at version 3 (never downgraded).
	if version != "3" {
		t.Fatalf("schema_version = %q, want 3", version)
	}
	old, err := store.Get(ctx, "dispatch-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if old.TicketID != "lq-legacy" || old.TaskClass != "" || len(old.DependsOn) != 0 {
		t.Fatalf("legacy ticket after migration = %+v", old)
	}
	res, err := store.Enqueue(ctx, EnqueueRequest{
		DispatchID: "dispatch-new-1", AgentType: "pi", WorkingDir: "/work/x",
		TTL: time.Hour, TaskClass: "backtest.check", DependsOn: []string{"dispatch-legacy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ticket.TaskClass != "backtest.check" || !reflect.DeepEqual(res.Ticket.DependsOn, []string{"dispatch-legacy"}) {
		t.Fatalf("new ticket after migration = %+v", res.Ticket)
	}
}
