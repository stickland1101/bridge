package mergequeue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------- fixture: a real temporary git repo ----------

type fixture struct {
	t    *testing.T
	dir  string
	base string
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "user.name", "fixture")
	runGit(t, dir, "config", "user.email", "fixture@example.invalid")
	writeFile(t, dir, "go.mod", "module example.com/fx\n\ngo 1.21\n")
	writeFile(t, dir, "shared/shared.go", "package shared\n\nconst Old = \"old\"\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base")
	runGit(t, dir, "branch", "beta", "main")
	// origin is the fixture itself: ls-remote/fetch see the same refs without
	// any network or credential involvement.
	runGit(t, dir, "remote", "add", "origin", dir)
	f := &fixture{t: t, dir: dir}
	f.base = f.head("main")
	return f
}

func (f *fixture) head(ref string) string {
	return strings.TrimSpace(runGit(f.t, f.dir, "rev-parse", ref))
}

// branch commits files on a new branch from main and returns its head.
func (f *fixture) branch(name string, files map[string]string) string {
	f.t.Helper()
	runGit(f.t, f.dir, "checkout", "-q", "main")
	runGit(f.t, f.dir, "checkout", "-q", "-b", name)
	for rel, content := range files {
		writeFile(f.t, f.dir, rel, content)
	}
	runGit(f.t, f.dir, "add", "-A")
	runGit(f.t, f.dir, "commit", "-q", "-m", "branch "+name)
	sha := f.head(name)
	runGit(f.t, f.dir, "checkout", "-q", "main")
	return sha
}

// editOnBeta commits a file directly on beta (baseline-red fixture).
func (f *fixture) editOnBeta(files map[string]string) string {
	f.t.Helper()
	runGit(f.t, f.dir, "checkout", "-q", "beta")
	for rel, content := range files {
		writeFile(f.t, f.dir, rel, content)
	}
	runGit(f.t, f.dir, "add", "-A")
	runGit(f.t, f.dir, "commit", "-q", "-m", "beta edit")
	sha := f.head("beta")
	runGit(f.t, f.dir, "checkout", "-q", "main")
	return sha
}

func smokeJSON(t *testing.T, branch, head string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "smoke-"+strings.ReplaceAll(branch, "/", "_")+".json")
	b, _ := json.Marshal(SmokeRegistration{Branch: branch, Head: head, Command: "go test ./...", Result: "pass"})
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bridge.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func enqueue(t *testing.T, s *Store, repo, branch, head string) Entry {
	t.Helper()
	e, err := s.Enqueue(context.Background(), EnqueueRequest{
		Repo: repo, Entry: branch + "@" + head, LaneID: "lane-test",
		Priority: PriorityP1, Smoke: smokeJSON(t, branch, head),
	})
	if err != nil {
		t.Fatalf("enqueue %s: %v", branch, err)
	}
	return e
}

func runOpts(t *testing.T, f *fixture, db, repo string) RunOptions {
	t.Helper()
	return RunOptions{
		RepoDir: f.dir, RepoKey: repo, Remote: "origin", IntegrationRef: "beta",
		DBPath: db, Owner: "test-owner", TmpDir: filepath.Join(t.TempDir(), "work"),
		LeaseTTL: 5 * time.Minute, MaxBatch: 5, GateTimeout: 2 * time.Minute,
		Shadow: true, BaselineGate: false,
	}
}

// ---------- enqueue validation ----------

func TestEnqueueRefusesMissingSmokeAndNamesBranch(t *testing.T) {
	s, _ := testStore(t)
	_, err := s.Enqueue(context.Background(), EnqueueRequest{
		Repo: "r", Entry: "fix/no-smoke@abcdef1", LaneID: "l", Priority: PriorityP0,
	})
	if !errors.Is(err, ErrSmokeMissing) {
		t.Fatalf("err=%v want ErrSmokeMissing", err)
	}
	if !strings.Contains(err.Error(), "fix/no-smoke") {
		t.Fatalf("error must name the branch: %v", err)
	}
}

func TestEnqueueRefusesSmokePinnedToOtherHead(t *testing.T) {
	s, _ := testStore(t)
	smoke := smokeJSON(t, "fix/a", "1234567")
	_, err := s.Enqueue(context.Background(), EnqueueRequest{
		Repo: "r", Entry: "fix/a@abcdef1", LaneID: "l", Smoke: smoke,
	})
	if !errors.Is(err, ErrSmokeMissing) || !strings.Contains(err.Error(), "fix/a") {
		t.Fatalf("err=%v want smoke mismatch naming fix/a", err)
	}
}

func TestEnqueueRejectsBadEntry(t *testing.T) {
	s, _ := testStore(t)
	for _, raw := range []string{"no-at-sign", "branch@", "@abcdef1", "branch@xyz1234", "branch@abc"} {
		if _, _, err := ParseEntry(raw); err == nil {
			t.Fatalf("ParseEntry(%q) accepted", raw)
		}
	}
	if _, err := s.Enqueue(context.Background(), EnqueueRequest{Repo: "r", Entry: "b@abcdef1"}); !errors.Is(err, ErrSmokeMissing) {
		t.Fatalf("entry without smoke err=%v", err)
	}
}

func TestQueueOrderP0ThenAge(t *testing.T) {
	s, _ := testStore(t)
	now := time.Now()
	mk := func(branch, head, prio string, at time.Time) {
		if _, err := s.Enqueue(context.Background(), EnqueueRequest{
			Repo: "r", Entry: branch + "@" + head, Priority: prio,
			Smoke: smokeJSON(t, branch, head), Now: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mk("p1-old", "aaaaaaa", PriorityP1, now.Add(-3*time.Hour))
	mk("p0-new", "bbbbbbb", PriorityP0, now)
	mk("p2", "ccccccc", PriorityP2, now.Add(-4*time.Hour))
	mk("p1-young", "ddddddd", PriorityP1, now)
	es, err := s.List(context.Background(), "r", StateQueued, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, e.Branch)
	}
	want := "p0-new,p1-old,p1-young,p2"
	if strings.Join(got, ",") != want {
		t.Fatalf("order=%v want %s", got, want)
	}
}

// ---------- lease ----------

func TestLeaseBlocksSecondMergeAndTakesOverExpired(t *testing.T) {
	f := newFixture(t)
	clean := f.branch("fix/clean", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/clean", clean)
	ctx := context.Background()
	now := time.Now()
	first, err := s.AcquireLease(ctx, "r", "owner-first", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, runOpts(t, f, db, "r"))
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("second merge err=%v want ErrLeaseHeld", err)
	}
	if res.Conclusion != "LOCKED" || res.Lease.Owner != "owner-first" {
		t.Fatalf("second merge result=%+v", res)
	}

	// Expire the lease: the next run must take it over and record the owner.
	if _, err := s.db.ExecContext(ctx, `UPDATE merge_leases SET expires_at_ms = ? WHERE repo = 'r'`, now.Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	opts := runOpts(t, f, db, "r")
	opts.Owner = "owner-second"
	res, err = Run(ctx, opts)
	if err != nil {
		t.Fatalf("takeover run: %v", err)
	}
	if !res.Lease.TakenOver || res.Lease.PrevOwner != "owner-first" {
		t.Fatalf("lease=%+v want takeover from owner-first", res.Lease)
	}
	if res.Conclusion != "PASS" {
		t.Fatalf("takeover run conclusion=%s gate=%+v", res.Conclusion, res.Gate)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM merge_lease_events WHERE repo='r' AND owner='owner-second' AND kind='taken-over'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("taken-over events=%d want 1", n)
	}
	_ = first
}

// ---------- gate / attribution fixtures ----------

// mixedPackageFixture: A removes shared.Old, B adds b.go using shared.Old.
// Each branch alone is green; the combined tree is red without a git conflict.
func mixedPackageFixture(t *testing.T, f *fixture) (a, b string) {
	a = f.branch("fix/removes-old", map[string]string{
		"shared/shared.go": "package shared\n\nconst New = \"new\"\n",
		"a/a.go":           "package a\n\nimport \"example.com/fx/shared\"\n\nfunc A() string { return shared.New }\n",
	})
	b = f.branch("fix/uses-old", map[string]string{
		"b/b.go": "package b\n\nimport \"example.com/fx/shared\"\n\nfunc B() string { return shared.Old }\n",
	})
	return
}

func TestMixedPackageBatchCaughtWhereOldCriterionWouldPass(t *testing.T) {
	f := newFixture(t)
	a, b := mixedPackageFixture(t, f)
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/removes-old", a)
	enqueue(t, s, "r", "fix/uses-old", b)
	opts := runOpts(t, f, db, "r")

	// Old criterion: each branch alone is green.
	for _, one := range []BranchSpec{{Entry: Entry{Branch: "fix/removes-old", HeadSHA: a}, Head: a},
		{Entry: Entry{Branch: "fix/uses-old", HeadSHA: b}, Head: b}} {
		ev := evaluate(context.Background(), opts, f.base, []BranchSpec{one}, filepath.Join(opts.TmpDir, "cache"), filepath.Join(opts.TmpDir, "pre"))
		if ev.Gate.Status != GatePass {
			t.Fatalf("fixture precondition: %s alone gate=%s %+v", one.Entry.Branch, ev.Gate.Status, ev.Gate)
		}
		ev.Candidate.Cleanup(context.Background())
	}

	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Gate.Status != GateRed {
		t.Fatalf("combined gate=%s want RED (%+v)", res.Gate.Status, res.Gate)
	}
	got := strings.Join(res.Ejected, ",")
	if !strings.Contains(got, "fix/removes-old") || !strings.Contains(got, "fix/uses-old") {
		t.Fatalf("ejected=%v want both interaction branches named", res.Ejected)
	}
	if res.Conclusion != "FAIL" {
		t.Fatalf("conclusion=%s want FAIL (all branches ejected)", res.Conclusion)
	}
}

func TestCleanBatchPassesShadowWithoutPush(t *testing.T) {
	f := newFixture(t)
	c := f.branch("fix/c", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	d := f.branch("fix/d", map[string]string{"d/d.go": "package d\n\nfunc D() int { return 2 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/c", c)
	enqueue(t, s, "r", "fix/d", d)
	before := f.head("beta")
	res, err := Run(context.Background(), runOpts(t, f, db, "r"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Conclusion != "PASS" || res.Gate.Status != GatePass {
		t.Fatalf("conclusion=%s gate=%+v", res.Conclusion, res.Gate)
	}
	if res.BetaPush.Executed || (res.WouldPush != nil && res.WouldPush.Executed) {
		t.Fatalf("shadow executed a push: %+v", res.BetaPush)
	}
	if after := f.head("beta"); after != before {
		t.Fatalf("shadow moved beta %s -> %s", before, after)
	}
	if res.DeleteCapability {
		t.Fatal("delete capability must be false")
	}
	if len(res.DeleteBranches) != 2 {
		t.Fatalf("delete list=%v", res.DeleteBranches)
	}
	if res.WouldPush == nil || !res.WouldPush.FastForward {
		t.Fatalf("would_push=%+v", res.WouldPush)
	}
	// JSON aligns with check_runs/check_cases ingest.
	raw, _ := json.Marshal(res)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	cr, _ := m["check_run"].(map[string]any)
	for _, k := range []string{"run_id", "started_at_ms", "finished_at_ms", "repo", "head_sha", "suite", "trigger_source", "duration_ms", "conclusion", "input_format", "source_ref", "cases"} {
		if _, ok := cr[k]; !ok {
			t.Fatalf("check_run missing %q: %v", k, cr)
		}
	}
	if cr["suite"] != "merge" || cr["trigger_source"] != "merge" || cr["conclusion"] != "PASS" {
		t.Fatalf("check_run=%v", cr)
	}
}

func TestConflictBranchEjectedRestPasses(t *testing.T) {
	f := newFixture(t)
	e := f.branch("fix/conflict-e", map[string]string{"shared/shared.go": "package shared\n\nconst Old = \"e\"\n"})
	ff := f.branch("fix/conflict-f", map[string]string{"shared/shared.go": "package shared\n\nconst Old = \"f\"\n"})
	c := f.branch("fix/clean-c", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/conflict-e", e)
	enqueue(t, s, "r", "fix/conflict-f", ff)
	enqueue(t, s, "r", "fix/clean-c", c)
	res, err := Run(context.Background(), runOpts(t, f, db, "r"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Ejected) != 1 || res.Ejected[0] != "fix/conflict-f" {
		t.Fatalf("ejected=%v want [fix/conflict-f]", res.Ejected)
	}
	if res.Conclusion != "PASS" || res.Outcome != "partial" {
		t.Fatalf("conclusion=%s outcome=%s gate=%+v", res.Conclusion, res.Outcome, res.Gate)
	}
	for _, b := range res.Branches {
		if b.Branch == "fix/conflict-f" && b.Class != ClassConflict {
			t.Fatalf("conflict class=%q want %q", b.Class, ClassConflict)
		}
	}
}

func TestRedBranchAttributedAndOtherPasses(t *testing.T) {
	f := newFixture(t)
	bad := f.branch("fix/broken", map[string]string{"g/g.go": "package g\n\nfunc G() { this is not go }\n"})
	good := f.branch("fix/good", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/broken", bad)
	enqueue(t, s, "r", "fix/good", good)
	res, err := Run(context.Background(), runOpts(t, f, db, "r"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Ejected) != 1 || res.Ejected[0] != "fix/broken" {
		t.Fatalf("ejected=%v want [fix/broken]", res.Ejected)
	}
	var class string
	for _, b := range res.Branches {
		if b.Branch == "fix/broken" {
			class = b.Class
		}
	}
	if class != ClassCode {
		t.Fatalf("broken class=%q want %q", class, ClassCode)
	}
	if res.Conclusion != "PASS" {
		t.Fatalf("remaining branch should pass, conclusion=%s gate=%+v", res.Conclusion, res.Gate)
	}
}

func TestBetaBaselineRedStopsQueue(t *testing.T) {
	f := newFixture(t)
	f.editOnBeta(map[string]string{"bad/bad.go": "package bad\n\nfunc X() { broken }\n"})
	clean := f.branch("fix/clean", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/clean", clean)
	opts := runOpts(t, f, db, "r")
	opts.BaselineGate = true
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "beta-baseline-red" || res.Conclusion != "FAIL" {
		t.Fatalf("outcome=%s conclusion=%s", res.Outcome, res.Conclusion)
	}
	if res.BaselineGate == nil || res.BaselineGate.Status != GateRed {
		t.Fatalf("baseline gate=%+v", res.BaselineGate)
	}
	if paused, _ := s.Paused(context.Background(), "r"); paused == "" {
		t.Fatal("queue must be paused on a red beta baseline")
	}
	es, _ := s.List(context.Background(), "r", StateBlocked, 0)
	if len(es) != 1 {
		t.Fatalf("blocked entries=%d want 1", len(es))
	}
}

func TestGateDelegatesToCheckEntry(t *testing.T) {
	f := newFixture(t)
	writeFile(t, f.dir, "scripts/check.sh", "#!/usr/bin/env bash\necho \"FAKE_CHECK_ARGS: $*\"\nexit 0\n")
	runGit(t, f.dir, "add", "-A")
	runGit(t, f.dir, "commit", "-q", "-m", "fake check entry")
	runGit(t, f.dir, "branch", "-f", "beta", "main")
	clean := f.branch("fix/clean", map[string]string{"c/c.go": "package c\n\nfunc C() int { return 1 }\n"})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/clean", clean)
	res, err := Run(context.Background(), runOpts(t, f, db, "r"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Gate.Source != "check.sh" {
		t.Fatalf("gate source=%q want check.sh", res.Gate.Source)
	}
	if !strings.Contains(res.Gate.Output, "FAKE_CHECK_ARGS:") ||
		!strings.Contains(res.Gate.Output, "--profile merge") ||
		!strings.Contains(res.Gate.Output, "-C") {
		t.Fatalf("check entry not invoked with the merge profile: %q", res.Gate.Output)
	}
}

func TestPushGuardRequiresExplicitSwitches(t *testing.T) {
	f := newFixture(t)
	s, db := testStore(t)
	_ = s
	opts := runOpts(t, f, db, "r")
	opts.PushBeta = true
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "allow-beta-push") {
		t.Fatalf("err=%v want allow-beta-push refusal", err)
	}
	opts.AllowBetaPush = true
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "escape-reason") {
		t.Fatalf("err=%v want escape-reason refusal", err)
	}
}

func TestBatchSizePolicyAdjustsOnFailureRate(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	size, _, err := s.EffectiveBatchSize(ctx, "r", 5)
	if err != nil || size != 5 {
		t.Fatalf("initial size=%d err=%v want 5", size, err)
	}
	if next, _ := s.RecordBatchOutcome(ctx, "r", false, 5); next != 2 {
		t.Fatalf("after red=%d want 2", next)
	}
	if next, _ := s.RecordBatchOutcome(ctx, "r", false, 5); next != 1 {
		t.Fatalf("after second red=%d want 1", next)
	}
	for i := 0; i < 5; i++ {
		s.RecordBatchOutcome(ctx, "r", true, 5)
	}
	if size, _, _ = s.EffectiveBatchSize(ctx, "r", 5); size != 2 {
		t.Fatalf("after five greens=%d want 2", size)
	}
}

func TestMergeGateEntryStillRunsAffectedTests(t *testing.T) {
	f := newFixture(t)
	mark := filepath.Join(t.TempDir(), "merge-gate-calls")
	t.Setenv("MQ_MARK", mark)
	writeFile(t, f.dir, "scripts/merge-gate.sh", "#!/usr/bin/env bash\necho \"$*\" >> \"$MQ_MARK\"\necho FAKE_MERGE_GATE_PASS\nexit 0\n")
	runGit(t, f.dir, "add", "-A")
	runGit(t, f.dir, "commit", "-q", "-m", "fake merge gate")
	runGit(t, f.dir, "branch", "-f", "beta", "main")
	bad := f.branch("fix/bad-test", map[string]string{
		"p/p.go":      "package p\n\nfunc P() int { return 1 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) { t.Fatal(\"boom\") }\n",
	})
	s, db := testStore(t)
	enqueue(t, s, "r", "fix/bad-test", bad)
	res, err := Run(context.Background(), runOpts(t, f, db, "r"))
	if err != nil {
		t.Fatal(err)
	}
	if calls, _ := os.ReadFile(mark); !strings.Contains(string(calls), "-C") {
		t.Fatalf("merge-gate.sh was not invoked (mark=%q)", calls)
	}
	if len(res.Ejected) != 1 || res.Ejected[0] != "fix/bad-test" {
		t.Fatalf("ejected=%v want [fix/bad-test] (affected test failure must not be masked by a green merge-gate entry)", res.Ejected)
	}
	var class string
	for _, b := range res.Branches {
		if b.Branch == "fix/bad-test" {
			class = b.Class
		}
	}
	if class != ClassCode {
		t.Fatalf("class=%q want %q", class, ClassCode)
	}
	if res.CheckRun.Conclusion != "FAIL" {
		t.Fatalf("check_run conclusion=%q want FAIL", res.CheckRun.Conclusion)
	}
}
