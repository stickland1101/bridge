package lanequeue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/envsep"
)

func testTierStore(t *testing.T, maxDepth, maxBT int) *Store {
	t.Helper()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	s, err := Open(Options{
		Path: filepath.Join(dir, "q.db"), MaxDepth: maxDepth, MaxBacktestDepth: maxBT,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
		EnvPolicy: envsep.Policy{
			BacktestMaxMemMB: 1024, BacktestMaxCPUPct: 50,
			BacktestMaxDiskMB: 8192, BacktestMaxRuntimeS: 7200,
		},
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestBacktestQueueQuotaSeparateFromLaneSlots(t *testing.T) {
	s := testTierStore(t, 2, 1)
	ctx := context.Background()
	enqueueTest(t, s, "d-p1", 1)
	enqueueTest(t, s, "d-p2", 1)
	_, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-p3", AgentType: "pi", WorkingDir: "/work/x", TTL: time.Hour,
	})
	var full *QueueFullError
	if !errors.As(err, &full) || full.Tier != "prod" || full.MaxDepth != 2 {
		t.Fatalf("prod full err = %v", err)
	}

	bt, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-bt1", AgentType: "pi", EnvTier: "backtest", LaneID: "lane-bt",
		WorkingDir: "/work/backtest/lane-bt/repo", EstMB: 256, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("backtest enqueue must not consume prod lane quota: %v", err)
	}
	tk := bt.Ticket
	if tk.EnvTier != "backtest" || tk.LaneID != "lane-bt" ||
		tk.SessionTmp != "/tmp/lane-lane-bt" ||
		tk.MaxMemMB != 1024 || tk.MaxCPUPct != 50 || tk.MaxDiskMB != 8192 || tk.MaxRuntimeS != 7200 {
		t.Fatalf("backtest ticket fields = %+v", tk)
	}
	_, err = s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-bt2", AgentType: "pi", EnvTier: "backtest", LaneID: "lane-bt",
		WorkingDir: "/work/backtest/lane-bt/repo", TTL: time.Hour,
	})
	full = nil
	if !errors.As(err, &full) || full.Tier != "backtest" || full.MaxDepth != 1 {
		t.Fatalf("backtest full err = %v", err)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Queued != 3 || stats.Depth != 2 || stats.MaxDepth != 2 ||
		stats.BacktestQueued != 1 || stats.BacktestDepth != 1 || stats.MaxBacktestDepth != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestBacktestWorkspaceAndLimitsValidation(t *testing.T) {
	s := testTierStore(t, 10, 10)
	ctx := context.Background()
	cases := []struct {
		name string
		req  EnqueueRequest
	}{
		{"missing-lane-id", EnqueueRequest{DispatchID: "x1", AgentType: "pi", EnvTier: "backtest", WorkingDir: "/work/backtest/x/repo", TTL: time.Hour}},
		{"wrong-root", EnqueueRequest{DispatchID: "x2", AgentType: "pi", EnvTier: "backtest", LaneID: "x", WorkingDir: "/work/x", TTL: time.Hour}},
		{"other-lane", EnqueueRequest{DispatchID: "x3", AgentType: "pi", EnvTier: "backtest", LaneID: "x", WorkingDir: "/work/backtest/y/repo", TTL: time.Hour}},
		{"prod-in-backtest-root", EnqueueRequest{DispatchID: "x4", AgentType: "pi", WorkingDir: "/work/backtest/x/repo", TTL: time.Hour}},
		{"over-mem-cap", EnqueueRequest{DispatchID: "x5", AgentType: "pi", EnvTier: "backtest", LaneID: "x", WorkingDir: "/work/backtest/x/repo", EstMB: 2048, TTL: time.Hour}},
		{"bad-tier", EnqueueRequest{DispatchID: "x6", AgentType: "pi", EnvTier: "dev", WorkingDir: "/work/x", TTL: time.Hour}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Enqueue(ctx, tc.req); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestMigrationFromV1AddsTierColumns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "q.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	v1 := `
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
CREATE TABLE events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ticket_id TEXT NOT NULL,
	dispatch_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	ts_ms INTEGER NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES ('schema_version','1');
INSERT INTO tickets(ticket_id,dispatch_id,agent_type,working_dir,state,enqueued_at_ms,deadline_ms,updated_at_ms)
VALUES('lq-old','d-old','pi','/work/x','queued',1,9999999999999,1);`
	if _, err := db.Exec(v1); err != nil {
		t.Fatalf("create v1: %v", err)
	}
	_ = db.Close()

	s, err := Open(Options{
		Path: path, MaxDepth: 10, MaxBacktestDepth: 2,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
		Now:        func() time.Time { return time.UnixMilli(2) },
	})
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer s.Close()
	old, err := s.Get(context.Background(), "lq-old")
	if err != nil {
		t.Fatalf("Get old ticket: %v", err)
	}
	if old.EnvTier != "prod" || old.LaneID != "" {
		t.Fatalf("migrated ticket = %+v", old)
	}
	if _, err := s.Enqueue(context.Background(), EnqueueRequest{
		DispatchID: "d-new-bt", AgentType: "pi", EnvTier: "backtest", LaneID: "lane-m",
		WorkingDir: "/work/backtest/lane-m/repo", TTL: time.Hour,
	}); err != nil {
		t.Fatalf("enqueue after migration: %v", err)
	}
}

type tierCapacity struct {
	mu    sync.Mutex
	slots map[string][]Slot
	reqs  []CapacityRequest
}

func (f *tierCapacity) FreeSlots(ctx context.Context, req CapacityRequest) ([]Slot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return append([]Slot(nil), f.slots[req.EnvTier]...), nil
}

func TestEngineBacktestDoesNotBlockProdAndPassesLimits(t *testing.T) {
	s := testTierStore(t, 10, 10)
	ctx := context.Background()
	prodRes, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-prod", AgentType: "pi", WorkingDir: "/work/x", Priority: 1, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	btRes, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-bt", AgentType: "pi", EnvTier: "backtest", LaneID: "lane-bt",
		WorkingDir: "/work/backtest/lane-bt/repo", Priority: 10, EstMB: 128, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	cap := &tierCapacity{slots: map[string][]Slot{
		"prod": {{Backend: "colab-prod", Free: 1}},
	}}
	disp := &fakeDispatcher{res: Result{ExternalID: "ext"}}
	eng := &Engine{Store: s, Dispatcher: disp, Capacity: cap, MaxBatch: 5}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != prodRes.Ticket.TicketID {
		t.Fatalf("tick must skip blocked backtest tier and dispatch prod: %+v", res)
	}
	bt, _ := s.Get(ctx, btRes.Ticket.TicketID)
	if bt.State != StateQueued || bt.Attempts != 0 {
		t.Fatalf("backtest ticket touched without capacity: %+v", bt)
	}
	if len(cap.reqs) < 2 || cap.reqs[0].EnvTier != "backtest" || cap.reqs[1].EnvTier != "prod" {
		t.Fatalf("capacity queries = %+v", cap.reqs)
	}

	// Now give backtest its own dedicated backend; prod has none.
	cap.slots = map[string][]Slot{
		"backtest": {{Backend: "colab-bt", Free: 1}},
	}
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].TicketID != btRes.Ticket.TicketID {
		t.Fatalf("backtest dispatch = %+v", res)
	}
	req := disp.reqs[len(disp.reqs)-1]
	if req.EnvTier != "backtest" || req.LaneID != "lane-bt" ||
		req.SessionTmp != "/tmp/lane-lane-bt" || req.MaxMemMB != 1024 ||
		req.MaxCPUPct != 50 || req.MaxDiskMB != 8192 || req.MaxRuntimeS != 7200 ||
		req.Backend != "colab-bt" {
		t.Fatalf("dispatch request = %+v", req)
	}
}

func TestHTTPDispatcherBacktestPayload(t *testing.T) {
	var payload dispatchPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"external_id":"ext-bt"}`)
	}))
	defer srv.Close()
	d := NewHTTPDispatcher(HTTPConfig{URL: srv.URL, Token: "t", Timeout: time.Second})
	_, err := d.Dispatch(context.Background(), Request{
		TicketID: "t-bt", DispatchID: "d-bt", AgentType: "pi",
		EnvTier: "backtest", LaneID: "lane-bt", WorkingDir: "/work/backtest/lane-bt/repo",
		SessionTmp: "/tmp/lane-lane-bt", MaxMemMB: 1024, MaxCPUPct: 50,
		MaxDiskMB: 8192, MaxRuntimeS: 7200, Backend: "colab-bt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if payload.EnvTier != "backtest" || payload.LaneID != "lane-bt" ||
		payload.SessionTmp != "/tmp/lane-lane-bt" || payload.MaxMemMB != 1024 ||
		payload.MaxCPUPct != 50 || payload.MaxDiskMB != 8192 || payload.MaxRuntimeS != 7200 {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestBacktestDepthHardLimit(t *testing.T) {
	dir := t.TempDir()
	// 0 = unlimited: the old 64-slot invented ceiling must not reject an
	// explicit depth.
	if _, err := Open(Options{
		Path: filepath.Join(dir, "q.db"), MaxBacktestDepth: 65,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	}); err != nil {
		t.Fatalf("default hard limit rejected explicit depth: %v", err)
	}
	// An explicit positive hard limit is still enforced.
	_, err := Open(Options{
		Path: filepath.Join(dir, "q2.db"), MaxBacktestDepth: 65, HardMaxBacktestDepth: 64,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestMigrationPreservesReferenceV2TaskMetadataSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "q.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Minimal DB shape produced by fix/backtest-check-gate-post-20261216
	// @b3b9a22: schema v2 with task_class/depends_on and no env-tier columns.
	v2 := `
CREATE TABLE tickets (
	ticket_id TEXT PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	agent_type TEXT NOT NULL,
	working_dir TEXT NOT NULL,
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	task_class TEXT NOT NULL DEFAULT '',
	depends_on TEXT NOT NULL DEFAULT '[]',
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
CREATE TABLE events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ticket_id TEXT NOT NULL,
	dispatch_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	ts_ms INTEGER NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES ('schema_version','2');
INSERT INTO tickets(ticket_id,dispatch_id,agent_type,working_dir,task_class,depends_on,state,enqueued_at_ms,deadline_ms,updated_at_ms)
VALUES('lq-v2','d-v2','pi','/work/x','backtest.check','[]','queued',1,9999999999999,1);`
	if _, err := db.Exec(v2); err != nil {
		t.Fatalf("create reference v2: %v", err)
	}
	_ = db.Close()

	s, err := Open(Options{
		Path: path, MaxDepth: 10, MaxBacktestDepth: 2,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
		Now:        func() time.Time { return time.UnixMilli(2) },
	})
	if err != nil {
		t.Fatalf("Open reference-v2 db: %v", err)
	}
	defer s.Close()
	old, err := s.Get(context.Background(), "lq-v2")
	if err != nil {
		t.Fatalf("Get old ticket: %v", err)
	}
	if old.EnvTier != "prod" {
		t.Fatalf("migrated ticket env tier = %q", old.EnvTier)
	}
	var version, taskClass string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "3" {
		t.Fatalf("schema_version = %q, want 3", version)
	}
	if err := s.db.QueryRow(`SELECT task_class FROM tickets WHERE ticket_id='lq-v2'`).Scan(&taskClass); err != nil {
		t.Fatal(err)
	}
	if taskClass != "backtest.check" {
		t.Fatalf("reference task_class lost: %q", taskClass)
	}
}
