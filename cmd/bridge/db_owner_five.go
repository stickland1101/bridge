package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// dbOwnerFive is the trunk-gate-9 probe feeder caller: it reads the
// five owner tables from the production DB and prints the judged
// owner_five_ok line. rc0 only when every table is present and fresh.
func dbOwnerFive(dbPath string, jsonOut bool) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: dbPath, Role: "db-cli", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db owner-five: %v\n", err)
		return 1
	}
	defer store.Close()
	rep, err := store.OwnerFiveReport(ctx, time.Now().Unix())
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db owner-five: %v\n", err)
		return 1
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"owner_five_ok": rep.OK, "failures": rep.Failures, "tables": rep.Tables,
		})
	} else {
		for _, tb := range rep.Tables {
			fmt.Printf("%s owner=%s count=%d updated_unix=%d\n", tb.Table, tb.Owner, tb.Count, tb.UpdatedUnix)
		}
		fmt.Printf("owner_five_ok=%v failures=%s\n", rep.OK, strings.Join(rep.Failures, ","))
	}
	if !rep.OK {
		return 1
	}
	return 0
}

// dbGateRunRecord is the gate_runs writer caller: the trunk
// combination gate (keeper/CI) records each run as immutable evidence.
func dbGateRunRecord(dbPath string, args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("gate-run-record", flag.ContinueOnError)
	runID := fs.String("run-id", "", "gate run id (required)")
	repo := fs.String("repo", "bridge", "repo")
	trainID := fs.String("train-id", "", "train id")
	parent := fs.String("parent", "", "candidate parent sha (required)")
	head := fs.String("head", "", "candidate head sha (required)")
	tree := fs.String("tree", "", "tree hash (required)")
	runner := fs.String("runner", "trunk-gate", "runner name")
	verdict := fs.String("verdict", "", "GREEN|RED|UNKNOWN (required)")
	duration := fs.Int64("duration-ms", 0, "duration ms")
	excerpt := fs.String("excerpt", "", "output excerpt")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "bridge db gate-run-record: unexpected args %v\n", fs.Args())
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db gate-run-record: %v\n", err)
		return 1
	}
	defer store.Close()
	saved, err := store.RecordTrunkGateRun(ctx, bridgedb.TrunkGateRun{
		RunID: *runID, Repo: *repo, TrainID: *trainID,
		CandidateParentSHA: *parent, CandidateHeadSHA: *head, TreeHash: *tree,
		Runner: *runner, Verdict: *verdict, DurationMS: *duration,
		OutputExcerpt: *excerpt,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge db gate-run-record: %v\n", err)
		return 1
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "run_id": saved.RunID, "verdict": saved.Verdict})
	} else {
		fmt.Printf("gate_run_recorded run_id=%s verdict=%s\n", saved.RunID, saved.Verdict)
	}
	return 0
}
