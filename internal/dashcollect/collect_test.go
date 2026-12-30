package dashcollect

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/stateowner"
	"github.com/stickland1101/bridge/internal/testsock"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeFixtures(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	backends := filepath.Join(dir, "backends.json")
	leases := filepath.Join(dir, "leases.json")
	colab := filepath.Join(dir, "colab-lease.json")
	kaggle := filepath.Join(dir, "kaggle-lease.json")
	modelscope := filepath.Join(dir, "modelscope-lease.json")
	modelscopeAI := filepath.Join(dir, "modelscope-ai-lease.json")
	sessions := filepath.Join(dir, "sessions.jsonl")

	writeFile(t, backends, `{"backends":[
		{"name":"local-a","local":true,"priority":10,"session":true,"exec":true,"max_concurrent":2},
		{"name":"colab-a","url":"http://127.0.0.1:19001","priority":5,"kind":"colab","session":true,"max_concurrent":1}
	]}`)
	writeFile(t, leases, `{"version":1,"leases":{"k1":{
		"key":"k1","agent":"pi","backend":"local","mode":"local","pid":123,
		"created_at":1700000000,"heartbeat_at":1700000005,
		"session_id":"secret-session","resume_token":"secret-token"
	}}}`)
	writeFile(t, colab, `{"version":1,"leases":[{
		"id":"cl1","backend":"colab-a","status":"active","role":"active",
		"started":1700000000,"updated":1700000005,"expires_at":1700003600
	}]}`)
	writeFile(t, kaggle, `{"version":1,"leases":[]}`)
	writeFile(t, modelscope, `{"version":1,"leases":[]}`)
	writeFile(t, modelscopeAI, `{"version":1,"leases":[{
		"id":"ms-ai1","backend":"ms-ai-a","kind":"modelscope","status":"active","role":"active",
		"started":1700000000,"updated":1700000006,"expires_at":1700003600
	}]}`)
	writeFile(t, sessions, strings.Join([]string{
		`{"ts":1700000000,"id":"s1","kind":"START","trace":"tr-1"}`,
		`{"ts":1700000001,"id":"s1","kind":"CONNECT","backend":"colab-a","trace":"tr-1"}`,
		`{"ts":1700000005,"id":"s1","kind":"END","backend":"colab-a","code":0,"trace":"tr-1","ms":5000}`,
	}, "\n")+"\n")
	return Options{
		DBPath: dbPath, BackendsPath: backends, LeasesPath: leases,
		ColabLeasePath: colab, KaggleLeasePath: kaggle, ModelScopeLeasePath: modelscope,
		ModelScopeAILeasePath: modelscopeAI,
		SessionsPath:          sessions,
		Now:                   func() time.Time { return time.Unix(1700000100, 0) },
	}
}

func openReadOnly(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestCollectOncePopulatesFourDomainsIdempotently(t *testing.T) {
	opts := writeFixtures(t)
	for pass := 0; pass < 2; pass++ {
		res, err := CollectOnce(context.Background(), opts)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if !res.OK || !res.Components.Present || !res.Leases.Present || !res.Sessions.Present || !res.Events.Present {
			t.Fatalf("pass %d: unexpected result %+v", pass, res)
		}
		if res.Components.Rows != 2 || res.Leases.Rows != 3 || res.Sessions.Rows != 1 || res.Events.Rows != 3 {
			t.Fatalf("pass %d: unexpected rows %+v", pass, res)
		}
		if res.Leases.LiveRows == nil || *res.Leases.LiveRows != 2 {
			t.Fatalf("pass %d: leases lifecycle=%d must expose live=2 separately: %+v", pass, res.Leases.Rows, res.Leases)
		}
		if len(res.Skipped) != 0 {
			t.Fatalf("pass %d: unexpected skipped %v", pass, res.Skipped)
		}
	}

	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: opts.DBPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if h := store.Health(context.Background()); h.Status != "ok" {
		t.Fatalf("health not ok: %+v", h)
	}
	if h := store.Health(context.Background()); h.SchemaVersion != bridgedb.CurrentSchemaVersion {
		t.Fatalf("schema=%d want %d", h.SchemaVersion, bridgedb.CurrentSchemaVersion)
	}

	db := openReadOnly(t, opts.DBPath)
	var journal string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Fatalf("journal_mode=%q want wal", journal)
	}
	want := map[string]int{"backends": 2, "leases": 3, "sessions": 1, "events": 3, "source_observations": 4}
	for table, n := range want {
		if got := countRows(t, db, table); got != n {
			t.Fatalf("%s rows=%d want %d (idempotency)", table, got, n)
		}
	}
	var meta string
	if err := db.QueryRow("SELECT metadata_json FROM leases WHERE lease_id='k1'").Scan(&meta); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(meta, "secret-token") || strings.Contains(meta, "secret-session") {
		t.Fatalf("lease metadata leaked session credentials: %s", meta)
	}
	for _, source := range []string{
		bridgedb.SourceDashComponents, bridgedb.SourceDashLeases,
		bridgedb.SourceDashSessions, bridgedb.SourceDashEvents,
	} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM source_observations WHERE source=?", source).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("source_observations %s rows=%d want 1", source, n)
		}
	}
}

func TestRunWithTimeoutRepeatsAndStops(t *testing.T) {
	opts := writeFixtures(t)
	var passes int32
	opts.Now = func() time.Time {
		atomic.AddInt32(&passes, 1)
		return time.Unix(1700000100, 0)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunWithTimeout(ctx, opts, 20*time.Millisecond, time.Second, nil)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&passes) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWithTimeout: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWithTimeout did not stop after cancel")
	}
	if got := atomic.LoadInt32(&passes); got < 2 {
		t.Fatalf("passes=%d want >=2 (ticker must repeat)", got)
	}
}

func TestCollectOnceMissingSourcesEmptyStateNoError(t *testing.T) {
	dir := t.TempDir()
	opts := Options{
		DBPath:              filepath.Join(dir, "bridge.db"),
		BackendsPath:        filepath.Join(dir, "missing-backends.json"),
		LeasesPath:          filepath.Join(dir, "missing-leases.json"),
		ColabLeasePath:      filepath.Join(dir, "missing-colab.json"),
		KaggleLeasePath:     filepath.Join(dir, "missing-kaggle.json"),
		ModelScopeLeasePath: filepath.Join(dir, "missing-modelscope.json"),
		SessionsPath:        filepath.Join(dir, "missing-sessions.jsonl"),
		Now:                 func() time.Time { return time.Unix(1700000100, 0) },
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("missing sources must be empty state, got %v", err)
	}
	if !res.OK {
		t.Fatalf("not ok: %+v", res)
	}
	for name, d := range map[string]DomainResult{
		"components": res.Components, "leases": res.Leases,
		"sessions": res.Sessions, "events": res.Events,
	} {
		if d.Present || d.Rows != 0 || d.Observation != nil {
			t.Fatalf("%s should be empty/unobserved: %+v", name, d)
		}
	}
	if len(res.Skipped) == 0 {
		t.Fatal("expected skipped source diagnostics")
	}
	db := openReadOnly(t, opts.DBPath)
	for _, table := range []string{"backends", "leases", "sessions", "events"} {
		if got := countRows(t, db, table); got != 0 {
			t.Fatalf("%s rows=%d want 0", table, got)
		}
	}
	if got := countRows(t, db, "source_observations"); got != 0 {
		t.Fatalf("missing sources must not publish fake observations, got %d", got)
	}
	var journal string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Fatalf("journal_mode=%q want wal", journal)
	}
}

func TestCollectOnceExistingEmptySourcesPublishObservedEmpty(t *testing.T) {
	dir := t.TempDir()
	backends := filepath.Join(dir, "backends.json")
	leases := filepath.Join(dir, "leases.json")
	colab := filepath.Join(dir, "colab-lease.json")
	kaggle := filepath.Join(dir, "kaggle-lease.json")
	modelscope := filepath.Join(dir, "modelscope-lease.json")
	sessions := filepath.Join(dir, "sessions.jsonl")
	writeFile(t, backends, `{"backends":[]}`)
	writeFile(t, leases, `{"version":1,"leases":{}}`)
	writeFile(t, colab, `{"version":1,"leases":[]}`)
	writeFile(t, kaggle, `{"version":1,"leases":[]}`)
	writeFile(t, modelscope, `{"version":1,"leases":[]}`)
	writeFile(t, sessions, "")
	opts := Options{
		DBPath: filepath.Join(dir, "bridge.db"), BackendsPath: backends, LeasesPath: leases,
		ColabLeasePath: colab, KaggleLeasePath: kaggle, ModelScopeLeasePath: modelscope,
		SessionsPath: sessions, Now: func() time.Time { return time.Unix(1700000100, 0) },
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("existing empty sources: %v", err)
	}
	if !res.OK || !res.Components.Present || !res.Leases.Present || !res.Sessions.Present || !res.Events.Present {
		t.Fatalf("expected observed empty snapshot, got %+v", res)
	}
	if res.Components.Rows != 0 || res.Leases.Rows != 0 || res.Sessions.Rows != 0 || res.Events.Rows != 0 {
		t.Fatalf("expected zero rows, got %+v", res)
	}
	db := openReadOnly(t, opts.DBPath)
	if got := countRows(t, db, "source_observations"); got != 4 {
		t.Fatalf("observed empty source_observations=%d want 4", got)
	}
}

func TestCollectOnceColabOnlyStillPublishesLeases(t *testing.T) {
	dir := t.TempDir()
	colab := filepath.Join(dir, "colab-lease.json")
	writeFile(t, colab, `{"version":1,"leases":[{
		"id":"cl-only","backend":"colab-a","status":"active","role":"active",
		"started":1700000000,"updated":1700000005,"expires_at":1700003600
	}]}`)
	opts := Options{
		DBPath:              filepath.Join(dir, "bridge.db"),
		BackendsPath:        filepath.Join(dir, "missing-backends.json"),
		LeasesPath:          filepath.Join(dir, "missing-leases.json"),
		ColabLeasePath:      colab,
		KaggleLeasePath:     filepath.Join(dir, "missing-kaggle.json"),
		ModelScopeLeasePath: filepath.Join(dir, "missing-modelscope.json"),
		SessionsPath:        filepath.Join(dir, "missing-sessions.jsonl"),
		Now:                 func() time.Time { return time.Unix(1700000100, 0) },
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Leases.Present || res.Leases.Rows != 1 || res.Components.Present || res.Sessions.Present {
		t.Fatalf("unexpected result %+v", res)
	}
	db := openReadOnly(t, opts.DBPath)
	if got := countRows(t, db, "leases"); got != 1 {
		t.Fatalf("leases rows=%d want 1", got)
	}
	if got := countRows(t, db, "source_observations"); got != 1 {
		t.Fatalf("source_observations=%d want 1", got)
	}
}

func TestLeaseSourcesPathContract(t *testing.T) {
	t.Setenv("BRIDGE_KAGGLE_LEASE", "")
	t.Setenv("BRIDGE_MODELSCOPE_LEASE", "")
	srcs := LeaseSources("", "", "", "")
	want := []string{sched.DefaultColabLeasePath(), sched.DefaultKaggleLeasePath(), sched.DefaultModelScopeLeasePath()}
	if len(srcs) != len(want) {
		t.Fatalf("default sources=%+v want %d sources", srcs, len(want))
	}
	for i := range want {
		if i >= len(srcs) || srcs[i].Path != want[i] {
			t.Fatalf("default source %d = %q want %q (sources=%+v)", i, srcs[i].Path, want[i], srcs)
		}
	}
	t.Setenv("BRIDGE_KAGGLE_LEASE", "/env/kaggle-lease.json")
	if got := LeaseSources("", "", "", "")[1].Path; got != "/env/kaggle-lease.json" {
		t.Fatalf("kaggle env default not honored: %q", got)
	}
	explicit := LeaseSources("/x/colab.json", "/x/kaggle.json", "/x/modelscope.json", "/x/modelscope-ai.json")
	for i, want := range []string{"/x/colab.json", "/x/kaggle.json", "/x/modelscope.json", "/x/modelscope-ai.json"} {
		if explicit[i].Path != want {
			t.Fatalf("explicit source %d = %q want %q", i, explicit[i].Path, want)
		}
	}
}

// A long-running session can accumulate far more events than the 8 KiB
// metadata cap. Collection must bound the embedded summary instead of
// aborting the whole pass.
func TestCollectOnceBoundsLargeSessionMetadata(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions.jsonl")
	var body strings.Builder
	for i := 0; i < 400; i++ {
		body.WriteString(fmt.Sprintf(
			`{"ts":%d,"id":"s-big","kind":"HEARTBEAT","backend":"colab-a","trace":"tr-big","ms":%d,"reason":"%s"}`+"\n",
			1700000000+i, i, strings.Repeat("x", 40)))
	}
	writeFile(t, sessions, body.String())
	opts := Options{
		DBPath:       filepath.Join(dir, "bridge.db"),
		SessionsPath: sessions,
		Now:          func() time.Time { return time.Unix(1700001000, 0) },
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect large session: %v", err)
	}
	if !res.OK || res.Sessions.Rows != 1 || res.Events.Rows != 400 {
		t.Fatalf("unexpected result: %+v", res)
	}

	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: opts.DBPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, obs, err := store.ListDashSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || obs.Revision == 0 {
		t.Fatalf("rows=%d obs=%+v", len(rows), obs)
	}
	if len(rows[0].MetadataJSON) > 8192 {
		t.Fatalf("metadata_json=%d bytes exceeds importer cap", len(rows[0].MetadataJSON))
	}
	if !strings.Contains(rows[0].MetadataJSON, `"events"`) {
		t.Fatalf("expected newest events to be kept: %s", rows[0].MetadataJSON)
	}
}

func TestCollectOnceSocketMissingSourcesStayNoData(t *testing.T) {
	dir := testsock.Dir(t, "b-collect-")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "bridge.db")
	socket := filepath.Join(dir, "owner.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- stateowner.Serve(ctx, socket, bridgedb.Options{Path: dbPath, NoRegister: true})
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("owner: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("owner did not shut down")
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owner socket not ready")
		}
		select {
		case err := <-done:
			t.Fatalf("owner exited before ready: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	at := time.Unix(1700000100, 0)
	opts := Options{
		DBPath:              dbPath,
		Socket:              socket,
		BackendsPath:        filepath.Join(dir, "missing-backends.json"),
		LeasesPath:          filepath.Join(dir, "missing-leases.json"),
		ColabLeasePath:      filepath.Join(dir, "missing-colab.json"),
		KaggleLeasePath:     filepath.Join(dir, "missing-kaggle.json"),
		ModelScopeLeasePath: filepath.Join(dir, "missing-modelscope.json"),
		SessionsPath:        filepath.Join(dir, "missing-sessions.jsonl"),
		Now:                 func() time.Time { return at },
	}
	res, err := CollectOnce(ctx, opts)
	if err != nil {
		t.Fatalf("missing sources through owner: %v", err)
	}
	if !res.OK || res.Target != dbPath || res.ObservedAtMS != at.UnixMilli() {
		t.Fatalf("unexpected result: %+v", res)
	}
	for name, d := range map[string]DomainResult{
		"components": res.Components, "leases": res.Leases,
		"sessions": res.Sessions, "events": res.Events,
	} {
		if d.Present || d.Rows != 0 || d.Observation != nil {
			t.Fatalf("%s must remain no_data/no observation: %+v", name, d)
		}
	}
	if len(res.Skipped) < 4 {
		t.Fatalf("missing sources not reported as skipped: %v", res.Skipped)
	}
	stop()
	checkCtx := context.Background()
	store, err := bridgedb.Open(checkCtx, bridgedb.Options{Path: dbPath, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, source := range []string{
		bridgedb.SourceDashComponents, bridgedb.SourceDashLeases,
		bridgedb.SourceDashSessions, bridgedb.SourceDashEvents,
	} {
		if _, err := store.ReadSourceObservation(checkCtx, source); !errors.Is(err, bridgedb.ErrNotFound) {
			t.Fatalf("missing source %s published observation: %v", source, err)
		}
	}
}

func TestCollectOnceRetriesTransientWriterLock(t *testing.T) {
	opts := writeFixtures(t)
	opts.LockTimeout = 2 * time.Second
	if err := os.MkdirAll(filepath.Dir(opts.DBPath), 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(opts.DBPath+".writer.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := fslock.Lock(holder, true); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = fslock.Unlock(holder)
		_ = holder.Close()
		close(released)
	}()
	start := time.Now()
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect did not take over released lock: %v", err)
	}
	if !res.OK || !res.Components.Present {
		t.Fatalf("unexpected result: %+v", res)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("collect returned without backing off: %v", elapsed)
	}
	<-released
}

func realSQLiteBusyError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(0)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(2)
	ctx := context.Background()
	c1, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := c1.ExecContext(ctx, "CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := c1.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	c2, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_, busyErr := c2.ExecContext(ctx, "BEGIN IMMEDIATE")
	_, _ = c1.ExecContext(ctx, "ROLLBACK")
	if busyErr == nil {
		t.Fatal("expected SQLITE_BUSY from second immediate transaction")
	}
	return busyErr
}

// TestCollectOnceRetriesSupplyBusyWithVisibility is the fail-first fixture for
// the production `supply:... SQLITE_BUSY` line: the domain transaction commits,
// then the separate supply transaction loses a transient writer race. The
// collector must classify that busy as retryable, back off and retry the pass,
// and expose the retry/class instead of reporting a permanent NOT OK.
func TestCollectOnceRetriesSupplyBusyWithVisibility(t *testing.T) {
	busyErr := realSQLiteBusyError(t)
	opts := writeFixtures(t)
	opts.LockTimeout = 2 * time.Second
	orig := syncDashSnapshot
	t.Cleanup(func() { syncDashSnapshot = orig })
	var calls int32
	syncDashSnapshot = func(ctx context.Context, store *bridgedb.Store, snap bridgedb.DashSnapshot) (bridgedb.DashSyncResult, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			return bridgedb.DashSyncResult{
				Target: opts.DBPath, ObservedAtMS: snap.ObservedAtMS,
				SupplyError: busyErr.Error(),
			}, nil
		}
		return orig(ctx, store, snap)
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("transient supply busy must be retried, got error: %v (res=%+v)", err, res)
	}
	if !res.OK {
		t.Fatalf("transient supply busy must recover to OK, got %+v", res)
	}
	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("snapshot sync calls=%d want >=2 after busy retry", got)
	}
	if strings.Contains(strings.Join(res.Skipped, ","), "supply:") {
		t.Fatalf("recovered busy must not remain in skipped: %v", res.Skipped)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	busy, ok := body["busy"].(map[string]any)
	if !ok {
		t.Fatalf("busy classification/visibility missing from result: %s", raw)
	}
	if busy["class"] != "sqlite_busy" {
		t.Fatalf("busy class=%v want sqlite_busy (result=%s)", busy["class"], raw)
	}
	if retries, _ := busy["retries"].(float64); retries < 1 {
		t.Fatalf("busy retries=%v want >=1 (result=%s)", busy["retries"], raw)
	}
	if waited, _ := busy["waited_ms"].(float64); waited <= 0 {
		t.Fatalf("busy waited_ms=%v want >0 (result=%s)", busy["waited_ms"], raw)
	}
	if !strings.Contains(res.Summary(), "busy=sqlite_busy") {
		t.Fatalf("summary missing busy visibility: %s", res.Summary())
	}
	db := openReadOnly(t, opts.DBPath)
	if n := countRows(t, db, "pool_watermark"); n == 0 {
		t.Fatal("retried pass did not write a real pool_watermark row")
	}
}

func TestCollectOnceOwnerSupplyBusyRetriesOverSocket(t *testing.T) {
	busyErr := realSQLiteBusyError(t)
	dir := testsock.Dir(t, "b-ownerbusy-")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "bridge.db")
	socket := filepath.Join(dir, "owner.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	var requests int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in bridgedb.DashSnapshot
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		n := atomic.AddInt32(&requests, 1)
		out := bridgedb.DashSyncResult{Target: dbPath, ObservedAtMS: in.ObservedAtMS}
		if n == 1 {
			out.SupplyError = busyErr.Error()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	at := time.Unix(1700000100, 0)
	opts := Options{
		DBPath:              dbPath,
		Socket:              socket,
		BackendsPath:        filepath.Join(dir, "missing-backends.json"),
		LeasesPath:          filepath.Join(dir, "missing-leases.json"),
		ColabLeasePath:      filepath.Join(dir, "missing-colab.json"),
		KaggleLeasePath:     filepath.Join(dir, "missing-kaggle.json"),
		ModelScopeLeasePath: filepath.Join(dir, "missing-modelscope.json"),
		SessionsPath:        filepath.Join(dir, "missing-sessions.jsonl"),
		Now:                 func() time.Time { return at },
		LockTimeout:         2 * time.Second,
	}
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("owner transient supply busy must be retried: %v (res=%+v)", err, res)
	}
	if !res.OK {
		t.Fatalf("owner transient supply busy must recover to OK: %+v", res)
	}
	if got := atomic.LoadInt32(&requests); got < 2 {
		t.Fatalf("owner requests=%d want >=2 after busy retry", got)
	}
	if res.Busy == nil || res.Busy.Class != BusyClassSQLiteBusy || res.Busy.Retries < 1 {
		t.Fatalf("owner busy visibility missing: %+v", res.Busy)
	}
	if !strings.Contains(res.Summary(), "busy=sqlite_busy") {
		t.Fatalf("owner summary missing busy visibility: %s", res.Summary())
	}
}

func TestCollectOnceBusyKeepsLastKnownGood(t *testing.T) {
	opts := writeFixtures(t)
	if _, err := CollectOnce(context.Background(), opts); err != nil {
		t.Fatalf("seed collect: %v", err)
	}
	db := openReadOnly(t, opts.DBPath)
	wantComponents := countRows(t, db, "backends")
	wantEvents := countRows(t, db, "events")
	opts.LockTimeout = 100 * time.Millisecond
	holder, err := os.OpenFile(opts.DBPath+".writer.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := fslock.Lock(holder, true); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fslock.Unlock(holder) }()
	res, err := CollectOnce(context.Background(), opts)
	if !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		t.Fatalf("err=%v want ErrSQLiteWriterBusy (res=%+v)", err, res)
	}
	if got := countRows(t, db, "backends"); got != wantComponents {
		t.Fatalf("components changed on failed collect: got %d want %d", got, wantComponents)
	}
	if got := countRows(t, db, "events"); got != wantEvents {
		t.Fatalf("events changed on failed collect: got %d want %d", got, wantEvents)
	}
}

func TestCollectOnceStaleOwnerSocketTakesOver(t *testing.T) {
	opts := writeFixtures(t)
	dir := testsock.Dir(t, "b-stale-")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "owner.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("stale socket fixture: %v", err)
	}
	opts.Socket = socket
	opts.LockTimeout = 2 * time.Second
	res, err := CollectOnce(context.Background(), opts)
	if err != nil {
		t.Fatalf("stale owner socket should fall back to the free writer lock: %v", err)
	}
	if !res.OK || !res.Components.Present || !res.Sessions.Present {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(strings.Join(res.Skipped, ","), "owner:stale-takeover") {
		t.Fatalf("takeover not reported: %v", res.Skipped)
	}
	db := openReadOnly(t, opts.DBPath)
	if got := countRows(t, db, "backends"); got != 2 {
		t.Fatalf("backends=%d want 2", got)
	}
}

func TestCollectOnceConcurrentCollectsBothSucceed(t *testing.T) {
	opts := writeFixtures(t)
	opts.LockTimeout = 5 * time.Second
	var wg sync.WaitGroup
	errs := make([]error, 2)
	results := make([]Result, 2)
	for i := range errs {
		o := opts
		o.InboxRoot = filepath.Join(t.TempDir(), fmt.Sprintf("inbox-%d", i))
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = CollectOnce(context.Background(), o)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("collector %d: %v (result=%+v)", i, err, results[i])
		}
		if !results[i].OK {
			t.Fatalf("collector %d not ok: %+v", i, results[i])
		}
	}
	db := openReadOnly(t, opts.DBPath)
	for table, want := range map[string]int{"backends": 2, "sessions": 1, "events": 3} {
		if got := countRows(t, db, table); got != want {
			t.Fatalf("%s=%d want %d after concurrent collects", table, got, want)
		}
	}
}

func TestSessionsFromEventsAtClosesStaleHeartbeatAndKeepsIdentity(t *testing.T) {
	now := time.Unix(10_000, 0)
	events := []sessionlog.Event{{
		TS: now.Add(-11 * time.Minute).Unix(), ID: "s-stale", Kind: "start",
		LaneID: "lane-a", ExternalID: "ext-a",
	}}
	got := SessionsFromEventsAt(events, now.UnixMilli(), 10*time.Minute)
	if len(got) != 1 {
		t.Fatalf("sessions=%d want 1", len(got))
	}
	if got[0].State == "active" {
		t.Fatalf("stale heartbeat stayed active: %+v", got[0])
	}
	if got[0].LaneID != "lane-a" || got[0].ExternalID != "ext-a" {
		t.Fatalf("identity lost: %+v", got[0])
	}
}

// TestCollectOnceSourceReadErrorStillSamplesSupply: one malformed legacy
// source must not abort the whole pass before the supply watermark is written.
// The pass reports the read error, but components are still published and
// pool_watermark still gets a real row.
func TestCollectOnceSourceReadErrorStillSamplesSupply(t *testing.T) {
	opts := writeFixtures(t)
	writeFile(t, opts.SessionsPath, "{\"ts\":1700000000,\"id\":\"s1\",\"kind\":\"START\"}\nnot-json\n")

	res, err := CollectOnce(context.Background(), opts)
	if err == nil {
		t.Fatal("malformed session tail must be reported")
	}
	if !strings.Contains(err.Error(), "sessions") {
		t.Fatalf("error must name the failing source: %v", err)
	}
	if !res.Components.Present {
		t.Fatalf("components must still be published: %+v", res)
	}
	if res.Sessions.Present || res.Events.Present {
		t.Fatalf("unreadable sessions must stay no_data: %+v", res)
	}
	db := openReadOnly(t, opts.DBPath)
	if n := countRows(t, db, "pool_watermark"); n == 0 {
		t.Fatal("supply watermark was not sampled after a source read error")
	}
}

func TestFinishDashSupplyErrorIsNotOK(t *testing.T) {
	res := Result{}
	finishDashSupply(&res, Options{InboxRoot: t.TempDir()}, bridgedb.DashSyncResult{SupplyError: "insert failed"})
	if res.OK {
		t.Fatal("supply write error must not be reported as OK")
	}
	ok := Result{}
	finishDashSupply(&ok, Options{InboxRoot: t.TempDir()}, bridgedb.DashSyncResult{})
	if !ok.OK {
		t.Fatal("successful supply write must be OK")
	}
}
