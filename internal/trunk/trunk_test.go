package trunk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- train formation -------------------------------------------------------

func TestFormTrainOrdersDependenciesAndStableQueueOrder(t *testing.T) {
	changes := []Change{
		{ChangeID: "b", State: ChangeQueued, QueuedAtMS: 200, DependsOn: []string{"a"}},
		{ChangeID: "a", State: ChangeQueued, QueuedAtMS: 100},
		{ChangeID: "c", State: ChangeQueued, QueuedAtMS: 50, DependsOn: []string{"a"}},
	}
	train, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 1_000_000})
	if err != nil {
		t.Fatalf("FormTrain: %v", err)
	}
	if !ok {
		t.Fatal("expected a train from three ready changes")
	}
	// b and c depend on a while a is still queued, so they are not ready yet.
	got := train.ChangeIDs()
	if strings.Join(got, ",") != "a" {
		t.Fatalf("train order=%v want [a] while dependents wait for a to land", got)
	}
	if train.Reason != "oldest-age" {
		t.Fatalf("reason=%q want oldest-age", train.Reason)
	}
	// Once a has landed, the dependents become ready in stable queue order.
	changes[1].State = ChangeLanded
	train, ok, err = FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 1_000_000})
	if err != nil || !ok {
		t.Fatalf("FormTrain after land ok=%v err=%v", ok, err)
	}
	if got := train.ChangeIDs(); strings.Join(got, ",") != "c,b" {
		t.Fatalf("train order after land=%v want [c b] stable by queued time", got)
	}
}

func TestFormTrainP0IsSingleChangeImmediately(t *testing.T) {
	changes := []Change{
		{ChangeID: "p0", State: ChangeQueued, QueuedAtMS: 10, P0: true},
		{ChangeID: "n1", State: ChangeQueued, QueuedAtMS: 20},
	}
	train, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 30})
	if err != nil || !ok {
		t.Fatalf("FormTrain p0 ok=%v err=%v", ok, err)
	}
	if len(train.Changes) != 1 || train.Changes[0].ChangeID != "p0" || train.Reason != "p0" {
		t.Fatalf("p0 train=%+v want single p0", train)
	}
}

func TestFormTrainOldestAgeTriggersBelowBatch(t *testing.T) {
	changes := []Change{
		{ChangeID: "a", State: ChangeQueued, QueuedAtMS: 0},
		{ChangeID: "b", State: ChangeQueued, QueuedAtMS: 10},
	}
	// 15m old -> trigger.
	if tr, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, OldestAge: 15 * time.Minute, NowMS: 15 * 60 * 1000}); err != nil || !ok || tr.Reason != "oldest-age" {
		t.Fatalf("oldest-age trigger ok=%v err=%v train=%+v", ok, err, tr)
	}
	// 1m old -> below batch, no train.
	if _, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, OldestAge: 15 * time.Minute, NowMS: 60 * 1000}); err != nil || ok {
		t.Fatalf("young queue must not form: ok=%v err=%v", ok, err)
	}
}

func TestFormTrainDependencyNotReadyBlocks(t *testing.T) {
	changes := []Change{
		{ChangeID: "a", State: ChangeGateRed, QueuedAtMS: 1},
		{ChangeID: "b", State: ChangeQueued, QueuedAtMS: 2, DependsOn: []string{"a"}},
	}
	if _, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 1_000_000}); err != nil || ok {
		t.Fatalf("gate-red dependency must block: ok=%v err=%v", ok, err)
	}
	// Landed dependency is ready.
	changes[0].State = ChangeLanded
	tr, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 1_000_000})
	if err != nil || !ok || len(tr.Changes) != 1 || tr.Changes[0].ChangeID != "b" {
		t.Fatalf("landed dependency should release b: ok=%v err=%v train=%+v", ok, err, tr)
	}
}

func TestFormTrainCapZeroUnlimitedAndBatchFloor(t *testing.T) {
	var changes []Change
	for _, id := range []string{"a", "b", "c", "d"} {
		changes = append(changes, Change{ChangeID: id, State: ChangeQueued, QueuedAtMS: int64(len(changes) + 1)})
	}
	// Batch < 3 is normalized to the minimum 3.
	tr, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 1, NowMS: 10})
	if err != nil || !ok || len(tr.Changes) != 4 {
		t.Fatalf("batch floor/cap0 ok=%v err=%v n=%d want 4", ok, err, len(tr.Changes))
	}
	tr, ok, err = FormTrain("bridge", changes, FormOptions{Batch: 3, TrainCap: 2, NowMS: 10})
	if err != nil || !ok || len(tr.Changes) != 2 {
		t.Fatalf("cap2 ok=%v err=%v n=%d want 2", ok, err, len(tr.Changes))
	}
}

func TestFormTrainIgnoresNonQueued(t *testing.T) {
	changes := []Change{
		{ChangeID: "a", State: ChangeInTrain, QueuedAtMS: 1},
		{ChangeID: "b", State: ChangeLanded, QueuedAtMS: 2},
		{ChangeID: "c", State: ChangeGateRed, QueuedAtMS: 3},
	}
	if _, ok, err := FormTrain("bridge", changes, FormOptions{Batch: 3, NowMS: 1_000_000}); err != nil || ok {
		t.Fatalf("non-queued changes must not form a train: ok=%v err=%v", ok, err)
	}
}

// --- git candidate ---------------------------------------------------------

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, name, content, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", msg)
	return gitRun(t, dir, "rev-parse", "HEAD")
}

func newGateFixtureRepo(t *testing.T) (dir, mainHead string) {
	t.Helper()
	dir = t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "test")
	mainHead = commitFile(t, dir, "base.txt", "base\n", "base")
	return dir, mainHead
}

func TestBuildCandidateCombinesShortBranchesOntoMain(t *testing.T) {
	repo, mainHead := newGateFixtureRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "fix/a", mainHead)
	aHead := commitFile(t, repo, "a.txt", "a\n", "a")
	gitRun(t, repo, "checkout", "-q", "-b", "fix/b", mainHead)
	bHead := commitFile(t, repo, "b.txt", "b\n", "b")
	gitRun(t, repo, "checkout", "-q", "main")

	changes := []Change{
		{ChangeID: "a", Branch: "fix/a", HeadSHA: aHead},
		{ChangeID: "b", Branch: "fix/b", HeadSHA: bHead},
	}
	cand, err := BuildCandidate(context.Background(), ExecGit{}, CandidateOptions{
		RepoDir: repo, MainRef: "refs/heads/main", Changes: changes,
	})
	if err != nil {
		t.Fatalf("BuildCandidate: %v", err)
	}
	defer cand.Cleanup()
	if cand.ParentSHA != mainHead {
		t.Fatalf("candidate parent=%s want main %s", cand.ParentSHA, mainHead)
	}
	if cand.HeadSHA == mainHead || cand.TreeHash == "" {
		t.Fatalf("candidate head=%s tree=%s must be a new commit with tree", cand.HeadSHA, cand.TreeHash)
	}
	if !isHexOID(cand.HeadSHA) || !isHexOID(cand.TreeHash) || !isHexOID(cand.ParentSHA) {
		t.Fatalf("candidate OIDs must be non-zero hex: %+v", cand)
	}
	for _, name := range []string{"base.txt", "a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(cand.Dir, name)); err != nil {
			t.Fatalf("candidate working tree missing %s: %v", name, err)
		}
	}
}

func TestBuildCandidateConflictIsClassified(t *testing.T) {
	repo, mainHead := newGateFixtureRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "fix/a", mainHead)
	aHead := commitFile(t, repo, "same.txt", "a\n", "a")
	gitRun(t, repo, "checkout", "-q", "-b", "fix/b", mainHead)
	bHead := commitFile(t, repo, "same.txt", "b\n", "b")
	gitRun(t, repo, "checkout", "-q", "main")

	_, err := BuildCandidate(context.Background(), ExecGit{}, CandidateOptions{
		RepoDir: repo, MainRef: "main",
		Changes: []Change{{ChangeID: "a", Branch: "fix/a", HeadSHA: aHead}, {ChangeID: "b", Branch: "fix/b", HeadSHA: bHead}},
	})
	if !errors.Is(err, ErrCandidateConflict) {
		t.Fatalf("err=%v want ErrCandidateConflict", err)
	}
}

func TestBuildCandidateRejectsMissingBranchAndDirtyMain(t *testing.T) {
	repo, _ := newGateFixtureRepo(t)
	_, err := BuildCandidate(context.Background(), ExecGit{}, CandidateOptions{
		RepoDir: repo, MainRef: "main",
		Changes: []Change{{ChangeID: "gone", Branch: "fix/does-not-exist"}},
	})
	if err == nil {
		t.Fatal("missing branch must fail")
	}
	if _, err := BuildCandidate(context.Background(), ExecGit{}, CandidateOptions{
		RepoDir: repo, MainRef: "refs/heads/no-such-main", Changes: []Change{},
	}); err == nil {
		t.Fatal("missing main ref must fail closed")
	}
}

// --- gate evaluation -------------------------------------------------------

type fakeRunner struct {
	name string
	rc   int
	out  string
	err  error
	used int
}

func (f *fakeRunner) Name() string { return f.name }
func (f *fakeRunner) Run(ctx context.Context, req GateRequest) (GateRunResult, error) {
	f.used++
	if f.err != nil {
		return GateRunResult{}, f.err
	}
	return GateRunResult{Runner: f.name, RC: f.rc, Output: f.out, Command: "fake " + f.name}, nil
}

type fakeStore struct {
	rows []GateRecord
}

func (s *fakeStore) LookupTree(ctx context.Context, repo, treeHash string) (GateRecord, bool, error) {
	for i := len(s.rows) - 1; i >= 0; i-- {
		if s.rows[i].Repo == repo && s.rows[i].TreeHash == treeHash && s.rows[i].Verdict == VerdictGreen {
			return s.rows[i], true, nil
		}
	}
	return GateRecord{}, false, nil
}

func (s *fakeStore) RecordRun(ctx context.Context, in GateRecord) (GateRecord, error) {
	in.RunID = "run-" + string(rune('0'+len(s.rows)))
	s.rows = append(s.rows, in)
	return in, nil
}

func TestClassifyGateNeverTreatsEscapedAsPass(t *testing.T) {
	cases := []struct {
		rc   int
		out  string
		want Verdict
	}{
		{0, "MERGE_GATE=PASS\n", VerdictGreen},
		{0, "MERGE_GATE=ESCAPED\n", VerdictUnknown},
		{1, "MERGE_GATE=RED\n", VerdictRed},
		{2, "MERGE_GATE=UNKNOWN\n", VerdictUnknown},
		{3, "usage\n", VerdictUnknown},
		{0, "", VerdictGreen},
		{1, "", VerdictRed},
		{0, "MERGE_GATE=UNKNOWN\n", VerdictUnknown},
		{1, "MERGE_GATE=PASS\n", VerdictUnknown},
	}
	for _, c := range cases {
		if got := ClassifyGate(c.rc, c.out); got != c.want {
			t.Fatalf("ClassifyGate(rc=%d,out=%q)=%s want %s", c.rc, c.out, got, c.want)
		}
	}
}

func TestEvaluateSwapsRunnerOnUnknownAndCachesGreen(t *testing.T) {
	ctx := context.Background()
	unknown := &fakeRunner{name: "r1", rc: 2, out: "MERGE_GATE=UNKNOWN\n"}
	pass := &fakeRunner{name: "r2", rc: 0, out: "MERGE_GATE=PASS\n"}
	store := &fakeStore{}
	dec, err := Evaluate(ctx, EvaluateRequest{
		Repo: "bridge", TrainID: "train-1",
		Candidate: Candidate{ParentSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeHash: strings.Repeat("c", 40)},
		Runners:   []GateRunner{unknown, pass},
	}, store, func() time.Time { return time.UnixMilli(1000) })
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if dec.Verdict != VerdictGreen || dec.Runner != "r2" {
		t.Fatalf("decision=%+v want GREEN by r2", dec)
	}
	if unknown.used != 1 || pass.used != 1 {
		t.Fatalf("runner usage r1=%d r2=%d want 1/1", unknown.used, pass.used)
	}
	if len(store.rows) != 2 {
		t.Fatalf("gate rows=%d want 2 (unknown then pass)", len(store.rows))
	}
	// Cache hit: a second evaluation for the same tree runs no runner.
	before := len(store.rows)
	dec, err = Evaluate(ctx, EvaluateRequest{
		Repo: "bridge", TrainID: "train-2",
		Candidate: Candidate{ParentSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeHash: strings.Repeat("c", 40)},
		Runners:   []GateRunner{unknown, pass},
	}, store, func() time.Time { return time.UnixMilli(2000) })
	if err != nil || dec.Verdict != VerdictGreen || dec.Runner != "cache" {
		t.Fatalf("cache decision=%+v err=%v", dec, err)
	}
	if unknown.used != 1 || pass.used != 1 || len(store.rows) != before {
		t.Fatalf("cache must not rerun or append: r1=%d r2=%d rows=%d", unknown.used, pass.used, len(store.rows))
	}
}

func TestEvaluateAllUnknownStaysUnknownAndRedStops(t *testing.T) {
	ctx := context.Background()
	u1 := &fakeRunner{name: "u1", rc: 2, out: "MERGE_GATE=UNKNOWN"}
	u2 := &fakeRunner{name: "u2", rc: 0, out: "MERGE_GATE=ESCAPED"}
	store := &fakeStore{}
	dec, err := Evaluate(ctx, EvaluateRequest{
		Repo: "bridge", TrainID: "t",
		Candidate: Candidate{ParentSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeHash: strings.Repeat("d", 40)},
		Runners:   []GateRunner{u1, u2},
	}, store, func() time.Time { return time.UnixMilli(1000) })
	if err != nil || dec.Verdict != VerdictUnknown {
		t.Fatalf("all-unknown decision=%+v err=%v", dec, err)
	}
	red := &fakeRunner{name: "red", rc: 1, out: "MERGE_GATE=RED"}
	after := &fakeRunner{name: "after", rc: 0, out: "MERGE_GATE=PASS"}
	dec, err = Evaluate(ctx, EvaluateRequest{
		Repo: "bridge", TrainID: "t2",
		Candidate: Candidate{ParentSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeHash: strings.Repeat("e", 40)},
		Runners:   []GateRunner{red, after},
	}, store, func() time.Time { return time.UnixMilli(2000) })
	if err != nil || dec.Verdict != VerdictRed {
		t.Fatalf("red decision=%+v err=%v", dec, err)
	}
	if after.used != 0 {
		t.Fatalf("runner after RED must not run: used=%d", after.used)
	}
}

func TestBisectRedKicksOnlyOffendingChange(t *testing.T) {
	changes := []Change{{ChangeID: "a"}, {ChangeID: "b"}, {ChangeID: "c"}, {ChangeID: "d"}}
	tested := 0
	kicked, err := BisectRed(context.Background(), changes, func(ctx context.Context, subset []Change) (Verdict, error) {
		tested++
		for _, c := range subset {
			if c.ChangeID == "c" {
				return VerdictRed, nil
			}
		}
		return VerdictGreen, nil
	})
	if err != nil {
		t.Fatalf("BisectRed: %v", err)
	}
	if len(kicked) != 1 || kicked[0].ChangeID != "c" {
		t.Fatalf("kicked=%v want only c", kicked)
	}
	if tested == 0 || tested > len(changes) {
		t.Fatalf("bisect tests=%d want 1..%d", tested, len(changes))
	}
}

func TestApplyBisectResultKicksRedRequeuesHealthyWithoutMutatingInput(t *testing.T) {
	in := []Change{
		{ChangeID: "a", State: ChangeInTrain},
		{ChangeID: "b", State: ChangeInTrain},
		{ChangeID: "c", State: ChangeGateRed},
		{ChangeID: "d", State: ChangeQueued},
	}
	got := ApplyBisectResult(in, []Change{{ChangeID: "b"}})
	want := []string{ChangeQueued, ChangeGateRed, ChangeQueued, ChangeQueued}
	for i, c := range got {
		if c.State != want[i] {
			t.Fatalf("got[%d]=%s want %s", i, c.State, want[i])
		}
	}
	if in[0].State != ChangeInTrain || in[1].State != ChangeInTrain {
		t.Fatalf("ApplyBisectResult mutated input: %+v", in)
	}
}

// --- shadow lander ---------------------------------------------------------

func greenLandRequest() LandRequest {
	return LandRequest{
		Repo: "stickland1101/bridge", TrainID: "train-1",
		Candidate:        Candidate{ParentSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeHash: strings.Repeat("c", 40)},
		TestedTreeHash:   strings.Repeat("c", 40),
		Verdict:          VerdictGreen,
		LiveMainHead:     strings.Repeat("a", 40),
		ExpectedMainHead: strings.Repeat("a", 40),
		Whitelist:        map[string]string{"stickland1101/bridge": "git/github"},
		Env:              map[string]string{EnvTrunkLandEnabled: "1"},
	}
}

func TestDecideLandShadowRecordsWouldLandAndNeverPushes(t *testing.T) {
	pushes := 0
	push := func(ctx context.Context, repo, ref, oldSHA, newSHA string) error { pushes++; return nil }
	res, err := DecideLand(context.Background(), greenLandRequest(), push)
	if err != nil {
		t.Fatalf("DecideLand: %v", err)
	}
	if !res.OK || !res.Eligible || res.Mode != "shadow" || res.Action != "would-land" {
		t.Fatalf("shadow result=%+v want would-land", res)
	}
	if pushes != 0 {
		t.Fatalf("shadow pushed %d times, want 0", pushes)
	}
}

func TestDecideLandDeniedClosedByDefaultSwitch(t *testing.T) {
	req := greenLandRequest()
	req.Env = map[string]string{} // unset switch is denied closed
	pushes := 0
	res, err := DecideLand(context.Background(), req, func(ctx context.Context, repo, ref, oldSHA, newSHA string) error { pushes++; return nil })
	if err != nil {
		t.Fatalf("DecideLand: %v", err)
	}
	if res.OK || res.Eligible || res.Code != CodeLandDisabled || pushes != 0 {
		t.Fatalf("disabled result=%+v pushes=%d want denied closed", res, pushes)
	}
}

func TestDecideLandRealRequiresBothSwitches(t *testing.T) {
	req := greenLandRequest()
	req.Env = map[string]string{EnvTrunkLandEnabled: "1", EnvTrunkLandReal: "1"}
	pushes := 0
	res, err := DecideLand(context.Background(), req, func(ctx context.Context, repo, ref, oldSHA, newSHA string) error {
		pushes++
		if ref != "refs/heads/main" || oldSHA != req.LiveMainHead || newSHA != req.Candidate.HeadSHA {
			t.Fatalf("push args ref=%s old=%s new=%s", ref, oldSHA, newSHA)
		}
		return nil
	})
	if err != nil || !res.OK || res.Mode != "real" || res.Action != "pushed" || pushes != 1 {
		t.Fatalf("real result=%+v err=%v pushes=%d", res, err, pushes)
	}
}

func TestDecideLandRejectsUnverifiedOrStale(t *testing.T) {
	push := func(ctx context.Context, repo, ref, oldSHA, newSHA string) error { return nil }
	cases := []struct {
		name string
		mod  func(*LandRequest)
		code string
	}{
		{"not-green", func(r *LandRequest) { r.Verdict = VerdictUnknown }, CodeTrainNotGreen},
		{"tree-mismatch", func(r *LandRequest) { r.TestedTreeHash = strings.Repeat("d", 40) }, CodeTreeMismatch},
		{"main-advanced", func(r *LandRequest) { r.LiveMainHead = strings.Repeat("e", 40) }, CodeMainAdvanced},
		{"cas-mismatch", func(r *LandRequest) { r.ExpectedMainHead = strings.Repeat("e", 40) }, CodeMainAdvanced},
		{"not-whitelisted", func(r *LandRequest) { r.Repo = "evil/repo" }, CodeRepoDenied},
		{"zero-oid", func(r *LandRequest) { r.Candidate.HeadSHA = "0000000000000000000000000000000000000000" }, CodeInvalidOID},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := greenLandRequest()
			c.mod(&req)
			res, err := DecideLand(context.Background(), req, push)
			if err != nil {
				t.Fatalf("DecideLand: %v", err)
			}
			if res.OK || res.Code != c.code {
				t.Fatalf("result=%+v want denied %s", res, c.code)
			}
		})
	}
}
