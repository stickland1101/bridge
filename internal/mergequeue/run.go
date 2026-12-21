package mergequeue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// RunOptions configures one serial merge-queue pass.
type RunOptions struct {
	RepoDir        string
	RepoKey        string
	Remote         string
	IntegrationRef string // beta
	DBPath         string
	Owner          string
	LaneID         string
	TmpDir         string
	LeaseTTL       time.Duration
	MaxBatch       int
	GateTimeout    time.Duration
	Shadow         bool // default true; only computes the candidate tree + report
	PushBeta       bool
	AllowBetaPush  bool
	EscapeReason   string
	BaselineGate   bool
	Now            func() time.Time
}

func (o *RunOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// WouldPush is the shadow fast-forward plan. It is never executed in shadow.
type WouldPush struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Ref         string `json:"ref"`
	FastForward bool   `json:"fast_forward"`
	Executed    bool   `json:"executed"`
}

// BetaPush records the explicit push outcome (guarded; never used by this lane).
type BetaPush struct {
	Requested bool   `json:"requested"`
	Allowed   bool   `json:"allowed"`
	Executed  bool   `json:"executed"`
	Ref       string `json:"ref,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Output    string `json:"output,omitempty"`
}

// BranchResult is one branch's disposition in the run.
type BranchResult struct {
	Branch       string   `json:"branch"`
	HeadSHA      string   `json:"head_sha"`
	State        string   `json:"state"`
	Class        string   `json:"class,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	ChangedFiles []string `json:"changed_files,omitempty"`
}

// CheckCase mirrors the check_cases ingest row.
type CheckCase struct {
	Name               string `json:"name"`
	Module             string `json:"module"`
	Attempt            int    `json:"attempt"`
	Conclusion         string `json:"conclusion"`
	DurationMS         int64  `json:"duration_ms"`
	FailureFingerprint string `json:"failure_fingerprint"`
	SourceRef          string `json:"source_ref"`
}

// CheckRun mirrors the check-DB check_runs ingest row (check-DB schema v14, 7476/7465 shape).
type CheckRun struct {
	RunID         string      `json:"run_id"`
	StartedAtMS   int64       `json:"started_at_ms"`
	FinishedAtMS  int64       `json:"finished_at_ms"`
	Repo          string      `json:"repo"`
	HeadSHA       string      `json:"head_sha"`
	Suite         string      `json:"suite"`
	TriggerSource string      `json:"trigger_source"`
	LaneID        string      `json:"lane_id"`
	DurationMS    int64       `json:"duration_ms"`
	Conclusion    string      `json:"conclusion"`
	InputFormat   string      `json:"input_format"`
	SourceRef     string      `json:"source_ref"`
	Cases         []CheckCase `json:"cases"`
	// MissingFields is honest about what this lane could not populate for
	// ingest (the check DB itself lives on the in-flight 7465/7476 branches).
	MissingFields []string `json:"missing_fields,omitempty"`
}

// RunResult is the stable JSON consumed by the check DB and the merge report.
type RunResult struct {
	Schema           string         `json:"schema"`
	RunID            string         `json:"run_id"`
	Repo             string         `json:"repo"`
	Mode             string         `json:"mode"` // shadow | push
	BaseRef          string         `json:"base_ref"`
	BaseSHA          string         `json:"base_sha"`
	CandidateSHA     string         `json:"candidate_sha,omitempty"`
	BatchID          string         `json:"batch_id,omitempty"`
	BatchSize        int            `json:"batch_size"`
	BatchSizePolicy  string         `json:"batch_size_policy"`
	StartedAtMS      int64          `json:"started_at_ms"`
	FinishedAtMS     int64          `json:"finished_at_ms"`
	DurationMS       int64          `json:"duration_ms"`
	Conclusion       string         `json:"conclusion"` // PASS | FAIL | UNKNOWN | LOCKED
	Outcome          string         `json:"outcome,omitempty"`
	Gate             GateResult     `json:"gate"`
	BaselineGate     *GateResult    `json:"baseline_gate,omitempty"`
	Branches         []BranchResult `json:"branches,omitempty"`
	AlreadyMerged    []string       `json:"already_merged,omitempty"`
	Ejected          []string       `json:"ejected,omitempty"`
	Blocked          []string       `json:"blocked,omitempty"`
	DeleteBranches   []string       `json:"delete_branches,omitempty"`
	DeleteCapability bool           `json:"delete_capability"`
	WouldPush        *WouldPush     `json:"would_push,omitempty"`
	BetaPush         BetaPush       `json:"beta_push"`
	Lease            Lease          `json:"lease"`
	CheckRun         CheckRun       `json:"check_run"`
	Notes            []string       `json:"notes,omitempty"`
}

type culprit struct {
	Branch string
	Class  string
	Reason string
}

type evalResult struct {
	Candidate *Candidate
	Gate      GateResult
}

// Run executes one serial merge pass: lease -> batch -> per-branch ancestry ->
// merge -> combined-tree gate -> attribution/ejection -> retest -> report.
// Shadow is the default; a beta push needs both PushBeta and AllowBetaPush.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	now := opts.now()
	start := now
	if opts.RepoDir == "" {
		return RunResult{}, fmt.Errorf("mergequeue: repo dir is required")
	}
	if opts.RepoKey == "" {
		opts.RepoKey = filepath.Base(filepath.Clean(opts.RepoDir))
	}
	if opts.Remote == "" {
		opts.Remote = branchcleanup.DefaultRemote
	}
	if opts.IntegrationRef == "" {
		opts.IntegrationRef = "beta"
	}
	if opts.Owner == "" {
		opts.Owner = DefaultOwner()
	}
	if opts.TmpDir == "" {
		dbDir := filepath.Dir(DefaultPath())
		if opts.DBPath != "" {
			dbDir = filepath.Dir(opts.DBPath)
		}
		opts.TmpDir = filepath.Join(dbDir, "merge-work")
	}
	if opts.LeaseTTL <= 0 {
		opts.LeaseTTL = 10 * time.Minute
	}
	if opts.PushBeta && !opts.AllowBetaPush {
		return RunResult{}, fmt.Errorf("mergequeue: -push-beta requires -allow-beta-push (refusing)")
	}
	if opts.PushBeta && strings.TrimSpace(opts.EscapeReason) == "" {
		return RunResult{}, fmt.Errorf("mergequeue: -push-beta requires -escape-reason (refusing)")
	}
	mode := "shadow"
	if opts.PushBeta {
		mode = "push"
		opts.Shadow = false
	}

	store, err := Open(opts.DBPath)
	if err != nil {
		return RunResult{}, err
	}
	defer store.Close()

	res := RunResult{
		Schema: "bridge.merge.result.v1", RunID: NewID("merge"), Repo: opts.RepoKey,
		StartedAtMS: start.UnixMilli(),
		Mode:        mode, BaseRef: normalizeRef(opts.IntegrationRef), BatchSizePolicy: "",
		DeleteCapability: false,
		BetaPush:         BetaPush{Requested: opts.PushBeta, Allowed: opts.AllowBetaPush},
	}
	lease, err := store.AcquireLease(ctx, opts.RepoKey, opts.Owner, opts.LeaseTTL, now)
	res.Lease = lease
	if err != nil {
		if errors.Is(err, ErrLeaseHeld) {
			res.Conclusion = "LOCKED"
			res.Outcome = "lease-held"
			res.Notes = append(res.Notes, "another merge owns the lease; no tree was built")
			res.FinishedAtMS = opts.now().UnixMilli()
			res.DurationMS = res.FinishedAtMS - start.UnixMilli()
			res.CheckRun = buildCheckRun(res, opts, nil)
			return res, err
		}
		return RunResult{}, err
	}
	defer func() {
		_ = store.ReleaseLease(context.Background(), opts.RepoKey, opts.Owner, opts.now())
	}()
	if lease.TakenOver {
		res.Notes = append(res.Notes, "took over expired lease from "+lease.PrevOwner)
	}

	if paused, _ := store.Paused(ctx, opts.RepoKey); paused != "" {
		res.Conclusion = "UNKNOWN"
		res.Outcome = "queue-paused"
		res.Notes = append(res.Notes, "queue paused: "+paused)
		res.FinishedAtMS = opts.now().UnixMilli()
		res.DurationMS = res.FinishedAtMS - start.UnixMilli()
		res.CheckRun = buildCheckRun(res, opts, nil)
		return res, nil
	}

	liveBase, err := LiveRemoteHead(ctx, opts.RepoDir, opts.Remote, opts.IntegrationRef)
	if err != nil {
		return RunResult{}, err
	}
	baseSHA, err := FetchRef(ctx, opts.RepoDir, opts.Remote, opts.IntegrationRef)
	if err != nil {
		return RunResult{}, err
	}
	if baseSHA != liveBase {
		res.Notes = append(res.Notes, "integration head moved during precheck: ls-remote="+liveBase+" fetched="+baseSHA)
	}
	res.BaseSHA = baseSHA

	queued, err := store.List(ctx, opts.RepoKey, StateQueued, 0)
	if err != nil {
		return RunResult{}, err
	}
	if len(queued) == 0 {
		res.Conclusion = "UNKNOWN"
		res.Outcome = "empty"
		res.FinishedAtMS = opts.now().UnixMilli()
		res.DurationMS = res.FinishedAtMS - start.UnixMilli()
		res.CheckRun = buildCheckRun(res, opts, nil)
		return res, ErrEmptyQueue
	}
	batchSize, policy, err := store.EffectiveBatchSize(ctx, opts.RepoKey, opts.MaxBatch)
	if err != nil {
		return RunResult{}, err
	}
	res.BatchSize = batchSize
	res.BatchSizePolicy = policy
	res.BatchID = NewID("batch")
	if len(queued) < batchSize {
		batchSize = len(queued)
	}
	batch := queued[:batchSize]

	// Precheck each source against the broker and pin it to the recorded head.
	// Reuses branchcleanup.Precheck (ls-remote, read-only, no fetch).
	var specs []BranchSpec
	var ids []int64
	for _, e := range batch {
		pc, perr := branchcleanup.Precheck(ctx, branchcleanup.PrecheckOptions{
			Dir: opts.RepoDir, Remote: opts.Remote, SourceBranches: []string{e.Branch},
		})
		head := ""
		if perr == nil && len(pc.Sources) == 1 && pc.Sources[0].Exists {
			head = strings.ToLower(strings.TrimSpace(pc.Sources[0].Head))
		}
		br := BranchResult{Branch: e.Branch, HeadSHA: e.HeadSHA}
		switch {
		case perr != nil:
			br.State, br.Class, br.Reason = StateBlocked, ClassEnvironment, "precheck error: "+perr.Error()
		case pc.Status == branchcleanup.StatusPrecheckError:
			// An unreadable remote is not proof that the branch is absent.
			br.State, br.Class, br.Reason = StateBlocked, ClassEnvironment, "precheck could not read "+opts.Remote
		case head == "":
			br.State, br.Class, br.Reason = StateBlocked, "source-missing", "branch not advertised by "+opts.Remote
		case !strings.HasPrefix(head, strings.ToLower(e.HeadSHA)) && !strings.HasPrefix(strings.ToLower(e.HeadSHA), head):
			br.State, br.Class, br.Reason = StateBlocked, "head-moved", "queued head "+e.HeadSHA+" != live head "+head
		default:
			fetched, ferr := FetchBranch(ctx, opts.RepoDir, opts.Remote, e.Branch)
			switch {
			case ferr != nil:
				br.State, br.Class, br.Reason = StateBlocked, ClassEnvironment, "fetch error: "+ferr.Error()
			case !sameHead(fetched, head):
				br.State, br.Class, br.Reason = StateBlocked, "head-moved", "live head changed during fetch: "+head+" -> "+fetched
			default:
				br.State = StateRunning
				specs = append(specs, BranchSpec{Entry: e, Head: fetched})
				ids = append(ids, e.ID)
			}
		}
		if br.State == StateBlocked {
			_ = store.SetState(ctx, e.ID, StateBlocked, br.Class, br.Reason, mustJSON(br), opts.now())
			res.Blocked = append(res.Blocked, e.Branch)
			res.Branches = append(res.Branches, br)
		}
	}
	if len(specs) == 0 {
		res.Conclusion = "UNKNOWN"
		res.Outcome = "no-runnable-entries"
		res.FinishedAtMS = opts.now().UnixMilli()
		res.DurationMS = res.FinishedAtMS - start.UnixMilli()
		res.CheckRun = buildCheckRun(res, opts, nil)
		return res, nil
	}
	_ = store.SetBatch(ctx, ids, res.BatchID, opts.now())
	for _, id := range ids {
		_ = store.SetState(ctx, id, StateRunning, "", "", "{}", opts.now())
	}

	cacheDir := filepath.Join(opts.TmpDir, "cache")
	workParent := filepath.Join(opts.TmpDir, "work")

	// Baseline: a red beta stops the queue instead of merging onto a red base.
	if opts.BaselineGate {
		baseTree, err := AddWorktree(ctx, opts.RepoDir, workParent, baseSHA)
		if err != nil {
			return RunResult{}, err
		}
		bg := RunGate(ctx, GateOptions{Dir: baseTree, BaseRef: baseSHA, CacheDir: cacheDir, Timeout: opts.GateTimeout})
		res.BaselineGate = &bg
		_, _, _ = git(ctx, opts.RepoDir, "worktree", "remove", "--force", baseTree)
		if bg.Status != GatePass {
			for _, sp := range specs {
				reason := "beta baseline " + bg.Status
				if bg.Status == GateRed {
					reason = "beta baseline RED: " + strings.Join(bg.RedPackets, ",")
				}
				_ = store.SetState(ctx, sp.Entry.ID, StateBlocked, bg.Class, reason, mustJSON(BranchResult{
					Branch: sp.Entry.Branch, HeadSHA: sp.Entry.HeadSHA, State: StateBlocked, Class: bg.Class, Reason: reason,
				}), opts.now())
				res.Blocked = append(res.Blocked, sp.Entry.Branch)
			}
			_ = store.SetPaused(ctx, opts.RepoKey, "beta-baseline-"+strings.ToLower(bg.Status), true)
			res.Gate = bg
			res.Conclusion = "FAIL"
			if bg.Status == GateUnknown {
				res.Conclusion = "UNKNOWN"
			}
			res.Outcome = "beta-baseline-red"
			res.FinishedAtMS = opts.now().UnixMilli()
			res.DurationMS = res.FinishedAtMS - start.UnixMilli()
			res.CheckRun = buildCheckRun(res, opts, nil)
			_ = store.RecordRun(ctx, res.RunID, opts.RepoKey, mode, baseSHA, mustJSON(specs), mustJSON(res),
				bg.Source, start, opts.now(), res.CheckRun.Conclusion)
			return res, nil
		}
	}

	ev := evaluate(ctx, opts, baseSHA, specs, cacheDir, workParent)
	cand := ev.Candidate
	gate := ev.Gate
	res.Gate = gate
	res.CandidateSHA = candidateTip(ctx, cand)
	if cand != nil {
		res.AlreadyMerged = append(res.AlreadyMerged, cand.AlreadyMerged...)
	}
	defer func() {
		if cand != nil {
			cand.Cleanup(context.Background())
		}
	}()

	// Record merge conflicts as ejections before attribution.
	conflicted := map[string]Conflict{}
	if cand != nil {
		for _, c := range cand.Conflicts {
			conflicted[c.Branch] = c
			_ = store.SetState(ctx, entryID(specs, c.Branch), StateEjected, c.Class,
				"conflict: "+c.Output, mustJSON(c), opts.now())
			res.Ejected = append(res.Ejected, c.Branch)
			res.Branches = append(res.Branches, BranchResult{Branch: c.Branch, HeadSHA: c.HeadSHA,
				State: StateEjected, Class: c.Class, Reason: "merge conflict"})
		}
	}
	active := withoutBranches(specs, keys(conflicted))

	// Transient/environment retry once on an UNKNOWN gate.
	if gate.Status == GateUnknown && len(active) > 0 {
		retry := evaluate(ctx, opts, baseSHA, active, cacheDir, workParent)
		if retry.Gate.Status == GatePass {
			gate = retry.Gate
			cand.Cleanup(ctx)
			cand = retry.Candidate
			res.Gate = gate
			res.Notes = append(res.Notes, "gate UNKNOWN retried once as transient and passed")
		} else {
			if retry.Candidate != nil {
				retry.Candidate.Cleanup(ctx)
			}
		}
	}

	if gate.Status != GatePass && len(active) > 0 {
		culprits := attribute(ctx, opts, baseSHA, active, cacheDir, workParent)
		for _, cu := range culprits {
			if cu.Class == ClassEnvironment {
				_ = store.SetState(ctx, entryID(active, cu.Branch), StateBlocked, cu.Class, cu.Reason,
					mustJSON(BranchResult{Branch: cu.Branch, State: StateBlocked, Class: cu.Class, Reason: cu.Reason}), opts.now())
				res.Blocked = append(res.Blocked, cu.Branch)
				continue
			}
			_ = store.SetState(ctx, entryID(active, cu.Branch), StateEjected, cu.Class, cu.Reason,
				mustJSON(BranchResult{Branch: cu.Branch, State: StateEjected, Class: cu.Class, Reason: cu.Reason}), opts.now())
			res.Ejected = append(res.Ejected, cu.Branch)
			res.Branches = append(res.Branches, BranchResult{Branch: cu.Branch, State: StateEjected,
				Class: cu.Class, Reason: cu.Reason})
		}
		active = withoutBranches(active, culpritNames(culprits))
		if len(active) > 0 {
			re := evaluate(ctx, opts, baseSHA, active, cacheDir, workParent)
			if cand != nil {
				cand.Cleanup(ctx)
			}
			cand = re.Candidate
			gate = re.Gate
			res.Gate = gate
			res.CandidateSHA = candidateTip(ctx, cand)
		} else {
			gate = GateResult{Status: GateRed, Class: ClassCode, Output: "all branches ejected"}
			res.Gate = gate
		}
	}

	finalGreen := gate.Status == GatePass && len(active) > 0
	for _, sp := range active {
		state, class, reason := StatePassed, "", "combined tree green"
		if !finalGreen {
			state = StateBlocked
			class = gate.Class
			if class == "" {
				class = "unattributed-red"
			}
			reason = "no attribution: " + gate.Status
			res.Blocked = append(res.Blocked, sp.Entry.Branch)
		}
		br := BranchResult{Branch: sp.Entry.Branch, HeadSHA: sp.Entry.HeadSHA, State: state, Class: class, Reason: reason}
		if cand != nil {
			for _, m := range cand.Merged {
				if m.Branch == sp.Entry.Branch {
					br.ChangedFiles = m.ChangedFiles
				}
			}
		}
		_ = store.SetState(ctx, sp.Entry.ID, state, class, reason, mustJSON(br), opts.now())
		res.Branches = append(res.Branches, br)
	}
	for _, b := range res.AlreadyMerged {
		for _, sp := range specs {
			if sp.Entry.Branch == b {
				_ = store.SetState(ctx, sp.Entry.ID, StateMerged, "", "already ancestor of base", "{}", opts.now())
			}
		}
	}

	res.Conclusion = "PASS"
	if !finalGreen {
		res.Conclusion = "FAIL"
		if gate.Status == GateUnknown {
			res.Conclusion = "UNKNOWN"
		}
	} else if len(res.Ejected) > 0 {
		res.Outcome = "partial"
	}
	if finalGreen {
		res.DeleteBranches = append(res.DeleteBranches, activeBranchNames(active)...)
		res.DeleteBranches = append(res.DeleteBranches, res.AlreadyMerged...)
		plan := WouldPush{From: baseSHA, To: res.CandidateSHA, Ref: res.BaseRef,
			FastForward: isAncestorSHA(ctx, cand, baseSHA, res.CandidateSHA), Executed: false}
		res.WouldPush = &plan
		if opts.PushBeta && !opts.Shadow {
			if !plan.FastForward {
				res.Notes = append(res.Notes, "refused push: candidate is not a fast-forward of base")
			} else {
				out, errb, code := git(ctx, opts.RepoDir, "push", opts.Remote,
					res.CandidateSHA+":"+res.BaseRef)
				res.BetaPush.Executed = code == 0
				res.BetaPush.Ref = res.BaseRef
				res.BetaPush.From = baseSHA
				res.BetaPush.To = res.CandidateSHA
				res.BetaPush.Output = tail(strings.TrimSpace(out+"\n"+errb), 2000)
				plan.Executed = res.BetaPush.Executed
				if code != 0 {
					res.Conclusion = "FAIL"
					res.Notes = append(res.Notes, "beta push failed rc="+fmt.Sprint(code))
				}
			}
		}
	}
	_, _ = store.RecordBatchOutcome(ctx, opts.RepoKey, finalGreen, opts.MaxBatch)
	if finalGreen {
		_ = store.SetPaused(ctx, opts.RepoKey, "", false)
	}

	res.FinishedAtMS = opts.now().UnixMilli()
	res.DurationMS = res.FinishedAtMS - start.UnixMilli()
	res.CheckRun = buildCheckRun(res, opts, cand)
	_ = store.RecordRun(ctx, res.RunID, opts.RepoKey, mode, baseSHA, mustJSON(specs), mustJSON(res),
		gate.Source, start, opts.now(), res.CheckRun.Conclusion)
	return res, nil
}

func evaluate(ctx context.Context, opts RunOptions, baseSHA string, specs []BranchSpec, cacheDir, workParent string) evalResult {
	cand, err := BuildCandidate(ctx, opts.RepoDir, workParent, baseSHA, specs)
	if err != nil {
		return evalResult{Gate: GateResult{Source: "inline", Status: GateUnknown, Class: ClassEnvironment, Output: err.Error()}}
	}
	affected := affectedPackages(cand)
	g := RunGate(ctx, GateOptions{Dir: cand.Dir, BaseRef: baseSHA, CacheDir: cacheDir,
		Timeout: opts.GateTimeout, AffectedPackages: affected})
	return evalResult{Candidate: cand, Gate: g}
}

// attribute finds the branch(es) responsible for a red combined tree:
//  1. a branch red alone is a code-red culprit;
//  2. a branch whose removal turns the tree green is an interaction culprit;
//  3. otherwise recurse into the red half;
//  4. environment/transient red is reported as such, never ejected.
func attribute(ctx context.Context, opts RunOptions, baseSHA string, specs []BranchSpec, cacheDir, workParent string) []culprit {
	if len(specs) == 0 {
		return nil
	}
	all := evaluate(ctx, opts, baseSHA, specs, cacheDir, workParent)
	if all.Candidate != nil {
		all.Candidate.Cleanup(ctx)
	}
	if all.Gate.Status == GatePass {
		return nil
	}
	var alone []culprit
	for _, sp := range specs {
		ev := evaluate(ctx, opts, baseSHA, []BranchSpec{sp}, cacheDir, workParent)
		if ev.Candidate != nil {
			ev.Candidate.Cleanup(ctx)
		}
		if ev.Gate.Status == GateRed {
			alone = append(alone, culprit{Branch: sp.Entry.Branch, Class: ClassCode,
				Reason: "branch alone is red: " + strings.Join(ev.Gate.RedPackets, ",")})
		} else if ev.Gate.Status == GateUnknown && ev.Gate.Class == ClassEnvironment {
			alone = append(alone, culprit{Branch: sp.Entry.Branch, Class: ClassEnvironment,
				Reason: "branch alone is UNKNOWN/environment"})
		}
	}
	if len(alone) > 0 {
		return alone
	}
	var removal []culprit
	for i, sp := range specs {
		rest := append(append([]BranchSpec{}, specs[:i]...), specs[i+1:]...)
		if len(rest) == 0 {
			continue
		}
		ev := evaluate(ctx, opts, baseSHA, rest, cacheDir, workParent)
		if ev.Candidate != nil {
			ev.Candidate.Cleanup(ctx)
		}
		if ev.Gate.Status == GatePass {
			removal = append(removal, culprit{Branch: sp.Entry.Branch, Class: "interaction",
				Reason: "removing branch makes the combined tree green (package-mix interaction)"})
		}
	}
	if len(removal) > 0 {
		return removal
	}
	if len(specs) > 1 {
		mid := len(specs) / 2
		for _, half := range [][]BranchSpec{specs[:mid], specs[mid:]} {
			ev := evaluate(ctx, opts, baseSHA, half, cacheDir, workParent)
			if ev.Candidate != nil {
				ev.Candidate.Cleanup(ctx)
			}
			if ev.Gate.Status == GateRed {
				if got := attribute(ctx, opts, baseSHA, half, cacheDir, workParent); len(got) > 0 {
					return got
				}
			}
		}
	}
	class := all.Gate.Class
	if class == "" {
		class = "unattributed-red"
	}
	return []culprit{{Branch: specs[0].Entry.Branch, Class: class,
		Reason: "no branch-level attribution; gate=" + all.Gate.Status + " class=" + class}}
}

func affectedPackages(c *Candidate) []string {
	if c == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range c.Merged {
		for _, f := range m.ChangedFiles {
			if !strings.HasSuffix(f, ".go") {
				continue
			}
			dir := filepath.Dir(f)
			if dir == "." || dir == "" || seen[dir] {
				continue
			}
			seen[dir] = true
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

func candidateTip(ctx context.Context, c *Candidate) string {
	if c == nil || c.Dir == "" {
		return ""
	}
	out, _, code := git(ctx, c.Dir, "rev-parse", "HEAD")
	if code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

func isAncestorSHA(ctx context.Context, c *Candidate, a, b string) bool {
	if c == nil || a == "" || b == "" {
		return false
	}
	ok, _ := isAncestor(ctx, c.Dir, a, b)
	return ok
}

func sameHead(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func withoutBranches(specs []BranchSpec, names map[string]bool) []BranchSpec {
	var out []BranchSpec
	for _, sp := range specs {
		if !names[sp.Entry.Branch] {
			out = append(out, sp)
		}
	}
	return out
}

func keys(m map[string]Conflict) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

func culpritNames(cs []culprit) map[string]bool {
	out := map[string]bool{}
	for _, c := range cs {
		if c.Class != ClassEnvironment {
			out[c.Branch] = true
		}
	}
	return out
}

func entryID(specs []BranchSpec, branch string) int64 {
	for _, sp := range specs {
		if sp.Entry.Branch == branch {
			return sp.Entry.ID
		}
	}
	return 0
}

func activeBranchNames(specs []BranchSpec) []string {
	var out []string
	for _, sp := range specs {
		out = append(out, sp.Entry.Branch)
	}
	sort.Strings(out)
	return out
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func fingerprint(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func buildCheckRun(res RunResult, opts RunOptions, cand *Candidate) CheckRun {
	conclusion := res.Conclusion
	switch conclusion {
	case "PASS", "FAIL", "UNKNOWN":
	default:
		conclusion = "UNKNOWN"
	}
	headSHA := res.CandidateSHA
	if headSHA == "" {
		headSHA = res.BaseSHA
	}
	if headSHA == "" {
		headSHA = "unknown"
	}
	cr := CheckRun{
		RunID: res.RunID, StartedAtMS: res.StartedAtMS, FinishedAtMS: res.FinishedAtMS,
		Repo: res.Repo, HeadSHA: headSHA, Suite: "merge", TriggerSource: "merge",
		LaneID: opts.LaneID, DurationMS: res.DurationMS, Conclusion: conclusion,
		InputFormat: res.Schema, SourceRef: res.BaseRef + "@" + res.BaseSHA,
	}
	if cr.StartedAtMS == 0 {
		cr.StartedAtMS = res.StartedAtMS
	}
	if cr.FinishedAtMS == 0 {
		cr.FinishedAtMS = res.FinishedAtMS
	}
	if cand != nil {
		for _, m := range cand.Merged {
			cr.Cases = append(cr.Cases, CheckCase{Name: "merge:" + m.Branch, Module: strings.Join(affectedPackages(&Candidate{Merged: []MergedBranch{m}}), ","),
				Attempt: 1, Conclusion: conclusion, SourceRef: m.HeadSHA})
		}
	}
	for _, b := range res.Branches {
		if b.State == StateEjected || b.State == StateBlocked {
			cr.Cases = append(cr.Cases, CheckCase{Name: "merge:" + b.Branch, Module: b.Branch, Attempt: 1,
				Conclusion: "FAIL", FailureFingerprint: fingerprint(b.Class + ":" + b.Reason), SourceRef: b.HeadSHA})
		}
	}
	if len(cr.Cases) == 0 {
		cr.Cases = append(cr.Cases, CheckCase{Name: "merge:batch", Module: "merge", Attempt: 1,
			Conclusion: conclusion, FailureFingerprint: fingerprint(res.Gate.Status + ":" + res.Outcome)})
	}
	// Populated from this lane's own records; the check DB tables themselves
	// are on the in-flight 7465/7476 branches and are not written here.
	cr.MissingFields = []string{"ingested_at_ms (owned by check-DB ingest branch 7476)"}
	return cr
}
