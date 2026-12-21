package dynconc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/telemetry"
)

func testStore(t *testing.T) *bridgedb.Store {
	t.Helper()
	db, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path: filepath.Join(t.TempDir(), "bridge.db"),
		Role: "dynconc-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func controlFiles(t *testing.T, dir string, memMB int64, load float64) (string, string) {
	t.Helper()
	mem := filepath.Join(dir, "meminfo")
	la := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(mem, []byte(fmt.Sprintf("MemAvailable: %d kB\n", memMB*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(la, []byte(fmt.Sprintf("%.2f 0.1 0.1 1/1 1\n", load)), 0o600); err != nil {
		t.Fatal(err)
	}
	return mem, la
}

func TestCollectEmptyDBIsUnknownNotZero(t *testing.T) {
	db := testStore(t)
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.1)
	now := time.Now()
	col := &Collector{DB: db, Now: func() time.Time { return now }, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if obs.Demand.Known {
		t.Fatalf("empty DB produced known demand=%v (must be UNKNOWN)", obs.Demand.Ready)
	}
	if obs.Demand.Transition == "queue_truth" {
		t.Fatalf("empty queue DB must not be queue truth: %+v", obs.Demand)
	}
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped > 13 {
		t.Fatalf("unknown demand raised concurrency to %d", dec.Clamped)
	}
}

func TestCollectQueueTruthOnceQueueRuns(t *testing.T) {
	db := testStore(t)
	now := time.Now().UnixMilli()
	if err := insertQueueFixture(context.Background(), db, 3, false, now); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: time.Now, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if !obs.Demand.Known || obs.Demand.Source != "queue" || obs.Demand.Transition != "queue_truth" {
		t.Fatalf("demand=%+v want queue truth", obs.Demand)
	}
	if obs.Demand.Ready == nil || *obs.Demand.Ready != 3 {
		t.Fatalf("ready=%v want 3", obs.Demand.Ready)
	}
	if obs.Demand.P0 == nil || *obs.Demand.P0 != 1 {
		t.Fatalf("p0=%v want 1", obs.Demand.P0)
	}
}

func TestCollectStaleTelemetryIsStaleSupply(t *testing.T) {
	db := testStore(t)
	now := time.Now()
	snap := telemetry.NewMeasured("exec-a", now.UnixMilli(), 8192, true, 4096, true, 0.1, true, 1, true)
	if _, err := db.UpsertExecutorTelemetry(context.Background(), snap, now.Add(-28*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: func() time.Time { return now }, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if obs.Supply.Known || obs.Supply.Status != StatusStale {
		t.Fatalf("supply=%+v want stale/unknown", obs.Supply)
	}
	if obs.Supply.Executors[0].UnknownReason != "telemetry_stale" {
		t.Fatalf("unknown_reason=%q", obs.Supply.Executors[0].UnknownReason)
	}
}

func TestCollectHeartbeatTableReuse(t *testing.T) {
	db := testStore(t)
	ctx := context.Background()
	now := time.Now()
	// executor_heartbeat_state comes from the shared heartbeat migration
	// (execmodel); this package only reads it.
	if _, err := db.SQL().ExecContext(ctx, `INSERT INTO executor_heartbeat_state
		(executor,state,reason,source,lease_kind,lease_expires_at_ms,cpu_cores,mem_total_mb,mem_avail_mb,load1,sessions,last_frame_at_ms,consecutive_healthy,updated_at_ms)
		VALUES('exec-a','HEALTHY','ok','resident','resident',?,4,8192,4096,0.2,2,?,3,?)`,
		now.Add(time.Hour).UnixMilli(), now.Add(-10*time.Minute).UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: func() time.Time { return now }, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(ctx)
	if obs.Supply.Known || obs.Supply.Status != StatusStale {
		t.Fatalf("stale heartbeat supply=%+v", obs.Supply)
	}
	e := obs.Supply.Executors[0]
	if e.State != ExecutorUnknown || e.UnknownReason != "heartbeat_stale" {
		t.Fatalf("executor=%+v", e)
	}
	if e.LeaseRemainingS == nil || *e.LeaseRemainingS <= 0 || e.Source != "resident" {
		t.Fatalf("lease info not reused: %+v", e)
	}
	// Fresh frame recovers measured headroom.
	if _, err := db.SQL().ExecContext(ctx, `UPDATE executor_heartbeat_state SET last_frame_at_ms=?`, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	obs = col.Collect(ctx)
	if !obs.Supply.Known || !obs.Supply.HeadroomKnown || obs.Supply.Status != StatusOK {
		t.Fatalf("fresh heartbeat supply=%+v", obs.Supply)
	}
}

func TestRunTickPersistsDecisionAndFourMetricGroups(t *testing.T) {
	db := testStore(t)
	now := time.Now().UnixMilli()
	if err := insertQueueFixture(context.Background(), db, 6, false, now); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.2)
	if _, err := SavePolicy(context.Background(), db, DefaultPolicy()); err != nil {
		t.Fatal(err)
	}
	col := &Collector{DB: db, Now: time.Now, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	dec, _, pol, err := RunTick(context.Background(), db, col)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Revision != 1 {
		t.Fatalf("policy revision=%d", pol.Revision)
	}
	tick, err := db.LatestDynconcTick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tick.TickID != dec.TickID || tick.Clamped != dec.Clamped || tick.Mode != "shadow" {
		t.Fatalf("tick=%+v dec=%+v", tick, dec)
	}
	metrics, err := db.ReadDynconcMetrics(context.Background(), tick.TickID)
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != 4 {
		t.Fatalf("metrics=%d want 4: %+v", len(metrics), metrics)
	}
	state, err := LoadState(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if state.Target != dec.Clamped {
		t.Fatalf("state target=%d dec=%d", state.Target, dec.Clamped)
	}
}

func TestRunFixtures(t *testing.T) {
	results, err := RunFixtures(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 7 {
		t.Fatalf("results=%d want 7", len(results))
	}
	for _, r := range results {
		if !r.Passed {
			t.Errorf("fixture %s FAILED: want %s got %s detail=%s", r.Name, r.Want, r.Got, r.Detail)
		}
	}
}

func TestCollectPlanFallbackAndWeightProvenance(t *testing.T) {
	db := testStore(t)
	dir := t.TempDir()
	plan := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(plan, []byte(`[
		{"id":"t1","task_class":"merge","priority":1500},
		{"id":"t2","task_class":"go-test","priority":10},
		{"id":"t3","title":"docs update"}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: time.Now, PlanPath: plan, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if !obs.Demand.Known || obs.Demand.Source != SourcePlan {
		t.Fatalf("demand=%+v want plan fallback", obs.Demand)
	}
	if obs.Demand.Ready == nil || *obs.Demand.Ready != 3 {
		t.Fatalf("ready=%v want 3", obs.Demand.Ready)
	}
	if obs.Demand.P0 == nil || *obs.Demand.P0 != 1 {
		t.Fatalf("p0=%v want 1", obs.Demand.P0)
	}
	if obs.Demand.WeightSources["class_merge"] != 1 {
		t.Fatalf("weight sources=%v want class_merge provenance", obs.Demand.WeightSources)
	}
}

func TestCollectLedgerOpenEntries(t *testing.T) {
	db := testStore(t)
	dir := t.TempDir()
	ledger := filepath.Join(dir, "ledger.jsonl")
	lines := `{"ticket_id":"a","state":"started","priority":5}
{"ticket_id":"b","state":"completed"}
{"ticket_id":"a","state":"completed"}
{"ticket_id":"c","state":"queued","task_class":"go-test"}
`
	if err := os.WriteFile(ledger, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: time.Now, LedgerPath: ledger, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if !obs.Demand.Known || obs.Demand.Source != SourceLedger {
		t.Fatalf("demand=%+v want ledger fallback", obs.Demand)
	}
	if obs.Demand.Ready == nil || *obs.Demand.Ready != 1 {
		t.Fatalf("ready=%v want 1 (only c is open; a was completed)", obs.Demand.Ready)
	}
}

func TestCollectQueueBeatsPlanOnceRunning(t *testing.T) {
	db := testStore(t)
	now := time.Now().UnixMilli()
	if err := insertQueueFixture(context.Background(), db, 2, false, now); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	plan := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(plan, []byte(`[{"id":"legacy"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, la := controlFiles(t, dir, 4096, 0.1)
	col := &Collector{DB: db, Now: time.Now, PlanPath: plan, MeminfoPath: mem, LoadavgPath: la, DFPath: dir}
	obs := col.Collect(context.Background())
	if obs.Demand.Source != "queue" || obs.Demand.Transition != "queue_truth" {
		t.Fatalf("demand=%+v want queue truth over plan", obs.Demand)
	}
}
