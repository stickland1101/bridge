package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func mustReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "checktrack", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

func mustParseCheckFixture(t *testing.T, format, name string, opts CheckIngestOptions) CheckRunInput {
	t.Helper()
	in, err := ParseCheckInput(format, mustReadFixture(t, name), opts)
	if err != nil {
		t.Fatalf("parse %s as %s: %v", name, format, err)
	}
	return in
}

func checkCounts(t *testing.T, s *Store) CheckStats {
	t.Helper()
	st, err := s.CheckStats(context.Background())
	if err != nil {
		t.Fatalf("CheckStats: %v", err)
	}
	return st
}

// TestCheckTrackingSchemaFreshAndEmpty covers "库不存在建库建表" and "空库":
// Open creates the three tables, records v14 with its exact checksum, and a
// zero-byte existing file is upgraded the same way.
func TestCheckTrackingSchemaFreshAndEmpty(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		make func(t *testing.T) string
	}{
		{"missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), "bridge.db") }},
		{"empty", func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "bridge.db")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.make(t)
			st, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			h := st.Health(ctx)
			if h.Status != "ok" || h.SchemaVersion != checkTrackingSchemaVersion || h.BinarySchemaVersion != checkTrackingSchemaVersion {
				t.Fatalf("health=%+v", h)
			}
			for _, table := range []string{"check_runs", "check_cases", "expected_runs"} {
				var n int
				if err := st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
					t.Fatalf("table %s n=%d err=%v", table, n, err)
				}
			}
			var name, checksum string
			if err := st.db.QueryRow(`SELECT name,checksum FROM schema_migrations WHERE version=?`, checkTrackingSchemaVersion).Scan(&name, &checksum); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("%x", sha256.Sum256([]byte(schemaV14)))
			if name != "check_tracking" || checksum != want {
				t.Fatalf("v14 ledger name=%q checksum=%q want %q", name, checksum, want)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			// Reopen is idempotent: no checksum drift, no duplicate migration row.
			again, err := Open(ctx, Options{Path: path, NoRegister: true})
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer again.Close()
			var applied int
			if err := again.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != len(migrations) {
				t.Fatalf("reopen migrations=%d err=%v want %d", applied, err, len(migrations))
			}
		})
	}
}

// TestCheckTrackingSchemaV13Upgrade covers "旧库加表": an existing v13 DB
// gains the three tables in place and keeps its old rows/migration ledger.
func TestCheckTrackingSchemaV13Upgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v13.db")
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaMigrationsSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version > 13 {
			continue
		}
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(m.SQL)))
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("seed v%d: %v", m.Version, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
			VALUES(?,?,?,1,'v13-fixture')`, m.Version, m.Name, sum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO lane_events(lane_id,kind,created_at) VALUES('lane-old','settled',123)`); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("v13 fixture version=%d err=%v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("v13 -> v14: %v", err)
	}
	defer st.Close()
	if h := st.Health(ctx); h.SchemaVersion != checkTrackingSchemaVersion {
		t.Fatalf("health=%+v", h)
	}
	for _, table := range []string{"check_runs", "check_cases", "expected_runs"} {
		var n int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("upgraded table %s n=%d err=%v", table, n, err)
		}
	}
	var lane string
	if err := st.db.QueryRow(`SELECT lane_id FROM lane_events WHERE lane_id='lane-old'`).Scan(&lane); err != nil || lane != "lane-old" {
		t.Fatalf("old lane_events row lost: %q err=%v", lane, err)
	}
}

func TestCheckTrackingIngestIdempotentAndConflict(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	in := mustParseCheckFixture(t, CheckFormatUnified, "unified-old.json", CheckIngestOptions{})
	run, ingested, err := st.IngestCheckRun(ctx, in)
	if err != nil || !ingested {
		t.Fatalf("first ingest: run=%+v ingested=%v err=%v", run, ingested, err)
	}
	run2, ingested2, err := st.IngestCheckRun(ctx, in)
	if err != nil || ingested2 {
		t.Fatalf("second ingest: run=%+v ingested=%v err=%v", run2, ingested2, err)
	}
	if run2.RunID != run.RunID || run2.IngestedAtMS != run.IngestedAtMS {
		t.Fatalf("idempotent ingest changed row: %+v -> %+v", run, run2)
	}
	if s := checkCounts(t, st); s.Runs != 1 || s.Cases != 3 {
		t.Fatalf("counts after double ingest=%+v want runs=1 cases=3", s)
	}
	conflict := in
	conflict.Cases = append([]CheckCaseInput(nil), in.Cases...)
	conflict.Cases[0].DurationMS++
	if _, _, err := st.IngestCheckRun(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting re-ingest err=%v want ErrConflict", err)
	}
	if s := checkCounts(t, st); s.Runs != 1 || s.Cases != 3 {
		t.Fatalf("conflict changed counts=%+v", s)
	}
}

func TestCheckTrackingBadInputNoPartialWrite(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := ParseCheckInput(CheckFormatUnified, mustReadFixture(t, "bad.json"), CheckIngestOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad json err=%v want ErrInvalid", err)
	}
	bad := CheckRunInput{
		RunID: "bad-trigger", Repo: "bridge", Head: "h", Suite: "s", Trigger: "sometimes",
		StartedAtMS: 1000, Conclusion: CheckConclusionPass,
	}
	if _, _, err := st.IngestCheckRun(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad trigger err=%v want ErrInvalid", err)
	}
	bad.Trigger = "lane"
	bad.Cases = []CheckCaseInput{{Name: "T", Attempt: 1, Conclusion: "GREEN"}}
	if _, _, err := st.IngestCheckRun(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad case conclusion err=%v want ErrInvalid", err)
	}
	bad.Cases = []CheckCaseInput{{Name: "T", Attempt: 1, Conclusion: CheckConclusionPass, FailureFingerprint: "not-a-hash"}}
	if _, _, err := st.IngestCheckRun(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad fingerprint err=%v want ErrInvalid", err)
	}
	if s := checkCounts(t, st); s.Runs != 0 || s.Cases != 0 {
		t.Fatalf("rejected inputs wrote rows: %+v", s)
	}
	// A run that claims PASS while one case failed is rejected as a lying
	// green, not silently stored.
	lying := CheckRunInput{
		RunID: "lying", Repo: "bridge", Head: "h", Suite: "s", Trigger: "lane", StartedAtMS: 1000,
		Conclusion: CheckConclusionPass,
		Cases:      []CheckCaseInput{{Name: "T", Attempt: 1, Conclusion: CheckConclusionFail}},
	}
	if _, _, err := st.IngestCheckRun(ctx, lying); !errors.Is(err, ErrInvalid) {
		t.Fatalf("lying green err=%v want ErrInvalid", err)
	}
}

func TestCheckTrackingQueriesUnknownAndFlaky(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ingest := func(in CheckRunInput) {
		t.Helper()
		if _, _, err := st.IngestCheckRun(ctx, in); err != nil {
			t.Fatalf("ingest %s: %v", in.RunID, err)
		}
	}
	ingest(mustParseCheckFixture(t, CheckFormatGoTestJSON, "go-test.json", CheckIngestOptions{
		Repo: "bridge", Head: "gohead", Suite: "go-demo", Trigger: "lane", LaneID: "lane-x",
	}))
	ingest(mustParseCheckFixture(t, CheckFormatJUnit, "junit.xml", CheckIngestOptions{
		Repo: "bridge", Head: "junithead", Suite: "py-demo", Trigger: "merge",
	}))
	ingest(mustParseCheckFixture(t, CheckFormatUnified, "unified-unknown.json", CheckIngestOptions{}))
	ingest(mustParseCheckFixture(t, CheckFormatUnified, "flaky-pass.json", CheckIngestOptions{}))
	ingest(mustParseCheckFixture(t, CheckFormatUnified, "flaky-fail.json", CheckIngestOptions{}))

	last, err := st.LastCheckForModule(ctx, "github.com/stickland1101/bridge/internal/demo")
	if err != nil || !last.Found || last.Conclusion != CheckConclusionFail || last.CaseName != "TestFail" {
		t.Fatalf("last go module=%+v err=%v", last, err)
	}
	unknown, err := st.LastCheckForModule(ctx, "internal/nightly")
	if err != nil || !unknown.Found || unknown.Conclusion != CheckConclusionUnknown {
		t.Fatalf("last unknown module=%+v err=%v want UNKNOWN", unknown, err)
	}
	missing, err := st.LastCheckForModule(ctx, "no/such/module")
	if err != nil || missing.Found || missing.Conclusion != "" {
		t.Fatalf("missing module=%+v err=%v want explicit no data", missing, err)
	}
	reds, err := st.CheckReds(ctx, "github.com/stickland1101/bridge/internal/demo", 10)
	if err != nil || reds.RunsInWindow != 1 || reds.Reds != 1 {
		t.Fatalf("reds=%+v err=%v", reds, err)
	}
	flaky, err := st.FlakyCheckCandidates(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range flaky {
		if it.Suite == "flaky-suite" && len(it.Conclusions) == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("flaky candidates=%+v missing flaky-suite conflict", flaky)
	}
}

func TestCheckTrackingDeadmanNeverGreen(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SetExpectedRun(ctx, ExpectedRunInput{Name: "nightly-x", ExpectedIntervalMS: 3600000, GraceMS: 300000, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	items, err := st.EvaluateDeadman(ctx, 1000)
	if err != nil || len(items) != 1 || !items[0].Overdue || items[0].Reason != "never_seen" {
		t.Fatalf("never seen items=%+v err=%v (absence must be overdue)", items, err)
	}
	in := mustParseCheckFixture(t, CheckFormatUnified, "unified-old.json", CheckIngestOptions{})
	if _, _, err := st.IngestCheckRun(ctx, in); err != nil {
		t.Fatal(err)
	}
	items, err = st.EvaluateDeadman(ctx, in.StartedAtMS)
	if err != nil || len(items) != 1 || items[0].Overdue || items[0].Reason != "fresh" {
		t.Fatalf("fresh items=%+v err=%v", items, err)
	}
	items, err = st.EvaluateDeadman(ctx, in.StartedAtMS+3600000+300000+1)
	if err != nil || len(items) != 1 || !items[0].Overdue || items[0].Reason != "stale" {
		t.Fatalf("stale items=%+v err=%v", items, err)
	}
	// A late ingest of an older run must not resurrect the dead-man row.
	late := in
	late.RunID = "late-older"
	late.StartedAtMS = in.StartedAtMS - 10000
	if _, _, err := st.IngestCheckRun(ctx, late); err != nil {
		t.Fatal(err)
	}
	exp, err := st.ListExpectedRuns(ctx)
	if err != nil || len(exp) != 1 || exp[0].LastRunID != in.RunID || exp[0].LastSeenAtMS != in.StartedAtMS {
		t.Fatalf("late ingest regressed expected row: %+v err=%v", exp, err)
	}
	// Disabled expectations are not evaluated (but stay listed).
	if _, err := st.SetExpectedRun(ctx, ExpectedRunInput{Name: "disabled", ExpectedIntervalMS: 1000, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	items, err = st.EvaluateDeadman(ctx, in.StartedAtMS)
	if err != nil || len(items) != 1 {
		t.Fatalf("disabled expectation evaluated: %+v err=%v", items, err)
	}
}

// TestCheckTrackingConcurrentIngest covers "并发ingest": one Store serializes
// BEGIN IMMEDIATE transactions, distinct runs all land, and the same run racing
// itself is counted exactly once.
func TestCheckTrackingConcurrentIngest(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(id string, started int64) CheckRunInput {
		return CheckRunInput{
			RunID: id, Repo: "bridge", Head: "concurrent", Suite: "conc", Trigger: "lane",
			StartedAtMS: started, DurationMS: 5, Format: CheckFormatUnified,
			Cases: []CheckCaseInput{{Name: "T-" + id, Module: "internal/conc", Attempt: 1,
				Conclusion: CheckConclusionPass, DurationMS: 1}},
		}
	}
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := st.IngestCheckRun(ctx, mk(fmt.Sprintf("distinct-%d", i), int64(1000+i)))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("distinct concurrent ingest: %v", err)
		}
	}
	if s := checkCounts(t, st); s.Runs != n || s.Cases != n {
		t.Fatalf("after distinct concurrency=%+v want runs=cases=%d", s, n)
	}

	same := mk("same-run", 5000)
	var (
		wg2     sync.WaitGroup
		mu      sync.Mutex
		inserts int
	)
	errs2 := make(chan error, n)
	for i := 0; i < n; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			_, ingested, err := st.IngestCheckRun(ctx, same)
			if ingested {
				mu.Lock()
				inserts++
				mu.Unlock()
			}
			errs2 <- err
		}()
	}
	wg2.Wait()
	close(errs2)
	for err := range errs2 {
		if err != nil {
			t.Fatalf("same-run concurrent ingest: %v", err)
		}
	}
	if inserts != 1 {
		t.Fatalf("same run inserted %d times want 1", inserts)
	}
	if s := checkCounts(t, st); s.Runs != n+1 {
		t.Fatalf("after same-run concurrency=%+v want runs=%d", s, n+1)
	}
}

// TestCheckTrackingFailureTextIsHashedOnly pins the privacy contract: the
// stored failure identity is a 64-hex digest and the raw message never
// appears in a column.
func TestCheckTrackingFailureTextIsHashedOnly(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	in := mustParseCheckFixture(t, CheckFormatUnified, "unified-old.json", CheckIngestOptions{})
	if _, _, err := st.IngestCheckRun(ctx, in); err != nil {
		t.Fatal(err)
	}
	rows, err := st.db.QueryContext(ctx, `SELECT case_name, failure_fingerprint FROM check_cases WHERE conclusion='FAIL'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name, fp string
		if err := rows.Scan(&name, &fp); err != nil {
			t.Fatal(err)
		}
		seen++
		if !isLowerHex64(fp) {
			t.Fatalf("case %s fingerprint=%q want 64 lowercase hex", name, fp)
		}
	}
	if seen == 0 {
		t.Fatal("no failing case recorded")
	}
	cols, err := st.db.QueryContext(ctx, `PRAGMA table_info(check_cases)`)
	if err != nil {
		t.Fatal(err)
	}
	defer cols.Close()
	for cols.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := cols.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		switch name {
		case "failure_text", "failure_message", "output", "stack":
			t.Fatalf("check_cases stores raw failure column %q", name)
		}
	}
}
