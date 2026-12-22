package main

// bridge trunk gate - minimal trunk combination gate.
//
//	build a candidate tree from main + ordered short branches
//	run the whole-tree gate (scripts/merge-gate.sh) for real
//	persist gate_runs evidence and evaluate the shadow land decision
//
// It never pushes main: real landing requires both TRUNK_LAND_ENABLED and
// TRUNK_LAND_REAL, and this command wires no push capability.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/trunk"
)

type trunkMultiFlag []string

func (m *trunkMultiFlag) String() string { return strings.Join(*m, ",") }
func (m *trunkMultiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func cmdTrunk(args []string) {
	if len(args) == 0 {
		trunkUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "gate":
		os.Exit(cmdTrunkGate(args[1:]))
	case "form":
		os.Exit(cmdTrunkForm(args[1:]))
	case "-h", "--help", "help":
		trunkUsage()
	default:
		fmt.Fprintf(os.Stderr, "trunk: unknown subcommand %q\n", args[0])
		trunkUsage()
		os.Exit(2)
	}
}

func trunkUsage() {
	fmt.Fprint(os.Stderr, `bridge trunk - 组合检查门（shadow）
用法:
  bridge trunk gate -repo DIR -main-ref REF -change ID=BRANCH [-change ...] [flags]
  bridge trunk form -change ID=BRANCH[:STATE] [...] [-batch N] [-oldest DUR] [-cap N]
flags (gate):
  -name REPO        logical repo (default stickland1101/bridge)
  -gate PATH        gate command, relative to the candidate tree (default scripts/merge-gate.sh)
  -gate-arg ARG     extra gate argument (repeatable)
  -gate-timeout D   per-run timeout (default 30m)
  -db PATH          bridgedb path (default $BRIDGE_DB or standard path)
  -train-id ID      train id (default derived from change ids)
  -shadow           evaluate the shadow land decision (default true)
  -json             JSON output
退出码: 0 GREEN, 1 RED, 2 UNKNOWN, 3 配置/用法错误
`)
}

func parseTrunkChanges(specs []string) ([]trunk.Change, error) {
	var out []trunk.Change
	for _, spec := range specs {
		id, ref, state := spec, "", trunk.ChangeQueued
		if i := strings.Index(spec, "="); i >= 0 {
			id, ref = spec[:i], spec[i+1:]
		}
		if j := strings.Index(ref, ":"); j >= 0 && j > 0 {
			// optional :STATE suffix on the branch spec
			switch ref[j+1:] {
			case trunk.ChangeQueued, trunk.ChangeInTrain, trunk.ChangeLanded, trunk.ChangeGateRed:
				state, ref = ref[j+1:], ref[:j]
			}
		}
		id, ref = strings.TrimSpace(id), strings.TrimSpace(ref)
		if id == "" || ref == "" {
			return nil, fmt.Errorf("change %q must be ID=BRANCH", spec)
		}
		out = append(out, trunk.Change{ChangeID: id, Branch: ref, State: state})
	}
	return out, nil
}

func cmdTrunkForm(args []string) int {
	fs := flag.NewFlagSet("trunk form", flag.ContinueOnError)
	var specs trunkMultiFlag
	fs.Var(&specs, "change", "ID=BRANCH[:STATE] (repeatable)")
	batch := fs.Int("batch", 3, "batch threshold B (minimum 3)")
	oldest := fs.Duration("oldest", 15*time.Minute, "oldest ready change age trigger")
	capN := fs.Int("cap", 0, "train cap (0=unlimited)")
	jsonOut := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 3
	}
	changes, err := parseTrunkChanges(specs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "trunk form:", err)
		return 3
	}
	train, ok, err := trunk.FormTrain("bridge", changes, trunk.FormOptions{Batch: *batch, OldestAge: *oldest, TrainCap: *capN})
	if err != nil {
		fmt.Fprintln(os.Stderr, "trunk form:", err)
		return 3
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(map[string]any{"formed": ok, "train": train})
	} else if ok {
		fmt.Printf("TRUNK_TRAIN=%s\nTRUNK_TRAIN_REASON=%s\nTRUNK_TRAIN_CHANGES=%s\n",
			train.TrainID, train.Reason, strings.Join(train.ChangeIDs(), ","))
	} else {
		fmt.Println("TRUNK_TRAIN=none")
	}
	return 0
}

// trunkDBStore adapts bridgedb gate_runs rows to the trunk gate store.
type trunkDBStore struct{ st *bridgedb.Store }

func (d trunkDBStore) LookupTree(ctx context.Context, repo, treeHash string) (trunk.GateRecord, bool, error) {
	row, err := d.st.LatestTrunkGateRunByTree(ctx, repo, treeHash)
	if errors.Is(err, bridgedb.ErrNotFound) {
		return trunk.GateRecord{}, false, nil
	}
	if err != nil {
		return trunk.GateRecord{}, false, err
	}
	return trunkRecordFromDB(row), true, nil
}

func (d trunkDBStore) RecordRun(ctx context.Context, in trunk.GateRecord) (trunk.GateRecord, error) {
	row, err := d.st.RecordTrunkGateRun(ctx, bridgedb.TrunkGateRun{
		RunID: in.RunID, Repo: in.Repo, TrainID: in.TrainID,
		CandidateParentSHA: in.CandidateParentSHA, CandidateHeadSHA: in.CandidateHeadSHA,
		TreeHash: in.TreeHash, Runner: in.Runner, Verdict: string(in.Verdict),
		AffectedJSON: in.AffectedJSON, Command: in.Command, DurationMS: in.DurationMS,
		OutputExcerpt: in.OutputExcerpt, CreatedAtMS: in.CreatedAtMS, UpdatedAtMS: in.UpdatedAtMS,
		MetadataJSON: in.MetadataJSON,
	})
	if err != nil {
		return trunk.GateRecord{}, err
	}
	return trunkRecordFromDB(row), nil
}

func trunkRecordFromDB(row bridgedb.TrunkGateRun) trunk.GateRecord {
	return trunk.GateRecord{
		RunID: row.RunID, Repo: row.Repo, TrainID: row.TrainID,
		CandidateParentSHA: row.CandidateParentSHA, CandidateHeadSHA: row.CandidateHeadSHA,
		TreeHash: row.TreeHash, Runner: row.Runner, Verdict: trunk.Verdict(row.Verdict),
		AffectedJSON: row.AffectedJSON, Command: row.Command, DurationMS: row.DurationMS,
		OutputExcerpt: row.OutputExcerpt, CreatedAtMS: row.CreatedAtMS,
		UpdatedAtMS: row.UpdatedAtMS, MetadataJSON: row.MetadataJSON,
	}
}

func cmdTrunkGate(args []string) int {
	fs := flag.NewFlagSet("trunk gate", flag.ContinueOnError)
	repo := fs.String("repo", ".", "git repository")
	mainRef := fs.String("main-ref", "refs/heads/main", "main ref")
	name := fs.String("name", "stickland1101/bridge", "logical repo name")
	gate := fs.String("gate", "scripts/merge-gate.sh", "gate command (relative to candidate tree)")
	gateName := fs.String("gate-name", "merge-gate", "runner name")
	timeout := fs.Duration("gate-timeout", 30*time.Minute, "per-run timeout")
	dbPath := fs.String("db", bridgedb.DefaultPath(), "bridgedb path")
	trainID := fs.String("train-id", "", "train id")
	shadow := fs.Bool("shadow", true, "evaluate the shadow land decision")
	jsonOut := fs.Bool("json", false, "JSON output")
	var specs, gateArgs trunkMultiFlag
	fs.Var(&specs, "change", "ID=BRANCH (repeatable)")
	fs.Var(&gateArgs, "gate-arg", "extra gate argument (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 3
	}
	changes, err := parseTrunkChanges(specs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "trunk gate:", err)
		return 3
	}
	if len(changes) == 0 {
		fmt.Fprintln(os.Stderr, "trunk gate: at least one -change ID=BRANCH is required")
		return 3
	}
	ids := make([]string, 0, len(changes))
	for _, c := range changes {
		ids = append(ids, c.ChangeID)
	}
	tid := strings.TrimSpace(*trainID)
	if tid == "" {
		tid = "train:" + *name + ":" + strings.Join(ids, "+")
		if len(tid) > 200 {
			tid = tid[:200]
		}
	}

	ctx := context.Background()
	cand, err := trunk.BuildCandidate(ctx, trunk.ExecGit{}, trunk.CandidateOptions{
		RepoDir: *repo, MainRef: *mainRef, Changes: changes,
	})
	if err != nil {
		fmt.Println("TRUNK_GATE=UNKNOWN")
		fmt.Printf("TRUNK_ERROR=%v\n", err)
		return 3
	}
	defer cand.Cleanup()

	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: *dbPath, Role: "trunk-gate"})
	if err != nil {
		fmt.Println("TRUNK_GATE=UNKNOWN")
		fmt.Printf("TRUNK_ERROR=open db: %v\n", err)
		return 2
	}
	defer st.Close()
	nowMS := time.Now().UTC().UnixMilli()
	lock, err := st.AcquireTrunkBranchLock(ctx, *name, *mainRef, tid, nowMS)
	if err != nil {
		fmt.Println("TRUNK_GATE=UNKNOWN")
		fmt.Printf("TRUNK_LOCK=denied\nTRUNK_ERROR=%v\n", err)
		return 3
	}
	defer func() {
		if _, err := st.ReleaseTrunkBranchLock(context.Background(), *name, *mainRef, tid, time.Now().UTC().UnixMilli()); err != nil {
			fmt.Fprintf(os.Stderr, "trunk gate: release lock: %v\n", err)
		}
	}()
	mainTree, err := trunk.ExecGit{}.Run(ctx, *repo, nil, "", "rev-parse", *mainRef+"^{tree}")
	if err == nil {
		if _, err := st.UpsertTrunkBranchRef(ctx, bridgedb.TrunkBranchRef{
			Repo: *name, Ref: *mainRef, HeadSHA: cand.ParentSHA, TreeSHA: mainTree,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "trunk gate: observe branch ref: %v\n", err)
		}
	} else if lock.LockedTrainID != tid {
		fmt.Fprintf(os.Stderr, "trunk gate: main tree: %v\n", err)
	}

	store := trunkDBStore{st: st}
	dec, err := trunk.Evaluate(ctx, trunk.EvaluateRequest{
		Repo: *name, TrainID: tid, Candidate: cand,
		Runners: []trunk.GateRunner{trunk.CommandRunner{
			Label: *gateName, Path: *gate, Args: gateArgs,
			Timeout: *timeout,
		}},
	}, store, time.Now)
	if err != nil {
		fmt.Println("TRUNK_GATE=UNKNOWN")
		fmt.Printf("TRUNK_ERROR=evaluate: %v\n", err)
		return 2
	}

	type trunkBisectInfo struct {
		State    string         `json:"state"`
		Kicked   []trunk.Change `json:"kicked,omitempty"`
		Requeued []string       `json:"requeued,omitempty"`
		Error    string         `json:"error,omitempty"`
		Changes  []trunk.Change `json:"changes,omitempty"`
	}
	var bisect *trunkBisectInfo
	if dec.Verdict == trunk.VerdictRed {
		bisect = &trunkBisectInfo{State: "unknown"}
		sameChanges := func(subset []trunk.Change) bool {
			if len(subset) != len(changes) {
				return false
			}
			for i := range subset {
				if subset[i].ChangeID != changes[i].ChangeID || subset[i].Branch != changes[i].Branch {
					return false
				}
			}
			return true
		}
		runner := trunk.CommandRunner{Label: *gateName, Path: *gate, Args: []string(gateArgs), Timeout: *timeout}
		kicked, berr := trunk.BisectRed(ctx, changes, func(ctx context.Context, subset []trunk.Change) (trunk.Verdict, error) {
			if sameChanges(subset) {
				return dec.Verdict, nil
			}
			subCand, err := trunk.BuildCandidate(ctx, trunk.ExecGit{}, trunk.CandidateOptions{
				RepoDir: *repo, MainRef: *mainRef, Changes: subset,
			})
			if err != nil {
				return "", fmt.Errorf("bisect candidate: %w", err)
			}
			defer subCand.Cleanup()
			d, err := trunk.Evaluate(ctx, trunk.EvaluateRequest{
				Repo: *name, TrainID: tid, Candidate: subCand,
				Runners: []trunk.GateRunner{runner},
			}, store, time.Now)
			if err != nil {
				return "", err
			}
			if d.Verdict == trunk.VerdictUnknown {
				return "", fmt.Errorf("bisect subset gate returned UNKNOWN")
			}
			return d.Verdict, nil
		})
		if berr != nil {
			bisect.Error = berr.Error()
		} else if len(kicked) == 0 {
			bisect.State = "none"
		} else {
			bisect.State = "kicked"
			bisect.Kicked = kicked
			applied := trunk.ApplyBisectResult(changes, kicked)
			bisect.Changes = applied
			for _, c := range applied {
				if c.State == trunk.ChangeQueued {
					bisect.Requeued = append(bisect.Requeued, c.ChangeID)
				}
			}
		}
	}

	land := trunk.LandResult{}
	if *shadow && dec.Verdict == trunk.VerdictGreen {
		land, err = trunk.DecideLand(ctx, trunk.LandRequest{
			Repo: *name, TrainID: tid, Candidate: cand,
			TestedTreeHash: dec.TreeHash, Verdict: dec.Verdict,
			LiveMainHead: cand.ParentSHA, ExpectedMainHead: cand.ParentSHA,
			Whitelist: map[string]string{*name: "git/github"},
		}, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "trunk gate: land decision: %v\n", err)
		}
	}

	if *jsonOut {
		out := map[string]any{
			"gate": dec, "land": land,
			"candidate": map[string]string{
				"parent": cand.ParentSHA, "head": cand.HeadSHA, "tree": cand.TreeHash,
			},
		}
		if bisect != nil {
			out["bisect"] = bisect
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
	} else {
		fmt.Printf("TRUNK_GATE=%s\n", dec.Verdict)
		fmt.Printf("TRUNK_RUNNER=%s\nTRUNK_RUN_ID=%s\n", dec.Runner, dec.RunID)
		fmt.Printf("TRUNK_TREE=%s\nTRUNK_PARENT=%s\nTRUNK_HEAD=%s\n", cand.TreeHash, cand.ParentSHA, cand.HeadSHA)
		if *shadow && dec.Verdict == trunk.VerdictGreen {
			fmt.Printf("TRUNK_DECISION=%s\nTRUNK_DECISION_MODE=%s\nTRUNK_DECISION_CODE=%s\nTRUNK_PUSHED=%t\n",
				land.Action, land.Mode, land.Code, land.Pushed)
		}
		if bisect != nil {
			fmt.Printf("TRUNK_BISECT=%s\n", bisect.State)
			if bisect.State == "kicked" && len(bisect.Kicked) > 0 {
				ids := make([]string, 0, len(bisect.Kicked))
				branches := make([]string, 0, len(bisect.Kicked))
				for _, k := range bisect.Kicked {
					ids = append(ids, k.ChangeID)
					branches = append(branches, k.Branch)
				}
				fmt.Printf("TRUNK_KICKED=%s\nTRUNK_KICKED_CHANGE=%s\nTRUNK_KICKED_BRANCH=%s\n",
					strings.Join(ids, ","), strings.Join(ids, ","), strings.Join(branches, ","))
				fmt.Printf("TRUNK_REQUEUED=%s\n", strings.Join(bisect.Requeued, ","))
			} else if bisect.Error != "" {
				fmt.Printf("TRUNK_BISECT_ERROR=%s\n", bisect.Error)
			}
		}
	}
	switch dec.Verdict {
	case trunk.VerdictGreen:
		return 0
	case trunk.VerdictRed:
		return 1
	default:
		return 2
	}
}
