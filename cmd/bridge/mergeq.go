package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/mergequeue"
)

// cmdMergeQ is the serial merge queue + combined-tree gate CLI:
//
//	bridge mergeq enqueue -repo R -entry branch@head -lane L [-priority P0] -smoke FILE
//	bridge mergeq list    [-repo R] [-state queued] [-json]
//	bridge mergeq run     -repo R -dir ISOLATED_CHECKOUT [-shadow] [-json]
//	bridge mergeq lease   status|acquire|release [-repo R] [-owner O] [-ttl 10m]
//	bridge mergeq status  [-repo R] [-json]
//
// run is shadow by default: it computes the candidate tree and reports, but
// never pushes beta. A real beta push needs -push-beta -allow-beta-push
// -escape-reason; this lane never uses it. Source-branch deletion is only a
// list (delete_capability=false).
func cmdMergeQ(args []string) {
	os.Exit(mergeqMain(args, os.Stdout, os.Stderr))
}

func mergeqMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		mergeqUsage(stderr)
		return 2
	}
	switch args[0] {
	case "enqueue":
		return mergeqEnqueue(args[1:], stdout, stderr)
	case "list":
		return mergeqList(args[1:], stdout, stderr)
	case "run":
		return mergeqRun(args[1:], stdout, stderr)
	case "lease":
		return mergeqLease(args[1:], stdout, stderr)
	case "status":
		return mergeqStatus(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		mergeqUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown mergeq subcommand %q\n", args[0])
		mergeqUsage(stderr)
		return 2
	}
}

func mergeqUsage(w io.Writer) {
	fmt.Fprint(w, `usage: bridge mergeq <enqueue|list|run|lease|status> [flags]

enqueue -repo R -entry branch@head -lane L [-priority P0|P1|P2] -smoke FILE_OR_JSON
        validates branch@head/lane/priority/smoke registration; missing smoke is
        refused and the branch is named. State lives in the unified bridge.db (additive merge_* tables
        applied by a timestamped bridgedb migration; lane-queue.db is refused).
list    [-repo R] [-state S] [-limit N] [-json]
run     -repo R -dir ISOLATED_CHECKOUT [-remote origin] [-integration beta]
        [-shadow=true] [-max-batch 5] [-lease-ttl 10m] [-baseline-gate=true] [-json]
        single-writer lease, P0-then-age batch, per-branch ancestry+merge,
        combined-tree gate (check.sh -> merge-gate.sh -> inline build/vet+tests),
        attribution/ejection, retest. Shadow never pushes beta.
        Real push (not used by this lane): -push-beta -allow-beta-push -escape-reason R
lease   status|acquire|release [-repo R] [-owner O] [-ttl 10m] [-json]
        acquire takes over an expired lease and records the previous owner.
status  [-repo R] [-json]

Delete capability: false (source-branch deletion is emitted as a list only).
`)
}

func openMergeStore(dbPath string) (*mergequeue.Store, error) {
	return mergequeue.Open(dbPath)
}

func mergeqEnqueue(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mergeq enqueue", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", mergequeue.DefaultPath(), "unified bridge.db path (legacy lane-queue.db is refused)")
	repo := fs.String("repo", "", "repository key")
	entry := fs.String("entry", "", "branch@head (head required, 7-40 hex)")
	lane := fs.String("lane", "", "lane id")
	priority := fs.String("priority", mergequeue.PriorityP1, "P0|P1|P2")
	smoke := fs.String("smoke", "", "smoke registration JSON file (branch/head/command/result=pass)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	st, err := openMergeStore(*db)
	if err != nil {
		fmt.Fprintf(stderr, "bridge mergeq enqueue: %v\n", err)
		return 1
	}
	defer st.Close()
	e, err := st.Enqueue(context.Background(), mergequeue.EnqueueRequest{
		Repo: *repo, Entry: *entry, LaneID: *lane, Priority: *priority, Smoke: *smoke,
	})
	if err != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge mergeq enqueue: %v\n", err)
		}
		return 2
	}
	if *jsonOut {
		writeJSON(stdout, e)
	} else {
		fmt.Fprintf(stdout, "queued %s@%s priority=%s state=%s id=%d\n", e.Branch, e.HeadSHA, e.Priority, e.State, e.ID)
	}
	return 0
}

func mergeqList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mergeq list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", mergequeue.DefaultPath(), "unified bridge.db path (legacy lane-queue.db is refused)")
	repo := fs.String("repo", "", "repository key")
	state := fs.String("state", "", "state filter")
	limit := fs.Int("limit", 30, "max rows (<=0 all)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	st, err := openMergeStore(*db)
	if err != nil {
		fmt.Fprintf(stderr, "bridge mergeq list: %v\n", err)
		return 1
	}
	defer st.Close()
	entries, err := st.List(context.Background(), *repo, *state, *limit)
	if err != nil {
		fmt.Fprintf(stderr, "bridge mergeq list: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, entries)
		return 0
	}
	for _, e := range entries {
		fmt.Fprintf(stdout, "%d\t%s@%s\tprio=%s\tstate=%s\tlane=%s\tage=%s\n", e.ID, e.Branch, e.HeadSHA,
			e.Priority, e.State, e.LaneID, time.Since(time.UnixMilli(e.EnqueuedAtMS)).Round(time.Second))
	}
	return 0
}

func mergeqRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mergeq run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", mergequeue.DefaultPath(), "unified bridge.db path (legacy lane-queue.db is refused)")
	repo := fs.String("repo", "", "repository key")
	dir := fs.String("dir", ".", "isolated git checkout (never a shared checkout)")
	remote := fs.String("remote", "origin", "git remote")
	integration := fs.String("integration", "beta", "integration ref")
	owner := fs.String("owner", mergequeue.DefaultOwner(), "lease owner")
	lane := fs.String("lane", os.Getenv("BRIDGE_LANE_ID"), "lane id recorded in the check run")
	tmpDir := fs.String("tmpdir", "", "candidate tree parent (default under the DB dir)")
	leaseTTL := fs.Duration("lease-ttl", 10*time.Minute, "merge lease TTL")
	maxBatch := fs.Int("max-batch", mergequeue.DefaultBatchMax, "max batch size (hard <=5)")
	gateTimeout := fs.Duration("gate-timeout", 30*time.Minute, "whole-tree gate timeout")
	shadow := fs.Bool("shadow", true, "shadow: compute candidate tree + report, never push beta")
	pushBeta := fs.Bool("push-beta", false, "request a real beta push (requires -allow-beta-push)")
	allowPush := fs.Bool("allow-beta-push", false, "explicit beta push switch")
	escape := fs.String("escape-reason", "", "required reason for a real beta push")
	baselineGate := fs.Bool("baseline-gate", true, "gate the beta baseline first; red stops the queue")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	res, err := mergequeue.Run(ctx, mergequeue.RunOptions{
		RepoDir: *dir, RepoKey: *repo, Remote: *remote, IntegrationRef: *integration,
		DBPath: *db, Owner: *owner, LaneID: *lane, TmpDir: *tmpDir,
		LeaseTTL: *leaseTTL, MaxBatch: *maxBatch, GateTimeout: *gateTimeout,
		Shadow: *shadow, PushBeta: *pushBeta, AllowBetaPush: *allowPush,
		EscapeReason: *escape, BaselineGate: *baselineGate,
	})
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printMergeRun(stdout, res)
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, mergequeue.ErrEmptyQueue):
		return 0
	case errors.Is(err, mergequeue.ErrLeaseHeld):
		return 3
	default:
		fmt.Fprintf(stderr, "bridge mergeq run: %v\n", err)
		return 1
	}
}

func printMergeRun(w io.Writer, r mergequeue.RunResult) {
	fmt.Fprintf(w, "run=%s repo=%s mode=%s conclusion=%s outcome=%s\n", r.RunID, r.Repo, r.Mode, r.Conclusion, r.Outcome)
	fmt.Fprintf(w, "base=%s@%s candidate=%s batch=%s size=%d gate=%s/%s\n",
		r.BaseRef, r.BaseSHA, r.CandidateSHA, r.BatchID, r.BatchSize, r.Gate.Status, r.Gate.Source)
	for _, b := range r.Branches {
		fmt.Fprintf(w, "  branch %s@%s state=%s class=%s reason=%s\n", b.Branch, b.HeadSHA, b.State, b.Class, b.Reason)
	}
	if len(r.Ejected) > 0 {
		fmt.Fprintf(w, "ejected: %s\n", strings.Join(r.Ejected, ","))
	}
	if len(r.DeleteBranches) > 0 {
		fmt.Fprintf(w, "delete-list (capability=false): %s\n", strings.Join(r.DeleteBranches, ","))
	}
	if r.WouldPush != nil {
		fmt.Fprintf(w, "would-push (not executed): %s %s -> %s ff=%v\n",
			r.WouldPush.Ref, r.WouldPush.From, r.WouldPush.To, r.WouldPush.FastForward)
	}
	fmt.Fprintf(w, "lease owner=%s expires_at_ms=%d taken_over=%v\n", r.Lease.Owner, r.Lease.ExpiresAt, r.Lease.TakenOver)
}

func mergeqLease(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "mergeq lease requires status|acquire|release")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("mergeq lease "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", mergequeue.DefaultPath(), "unified bridge.db path (legacy lane-queue.db is refused)")
	repo := fs.String("repo", "", "repository key")
	owner := fs.String("owner", mergequeue.DefaultOwner(), "lease owner")
	ttl := fs.Duration("ttl", 10*time.Minute, "lease TTL")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	st, err := openMergeStore(*db)
	if err != nil {
		fmt.Fprintf(stderr, "bridge mergeq lease: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	switch sub {
	case "status":
		l, err := st.Lease(ctx, *repo)
		if err != nil {
			if *jsonOut {
				writeJSON(stdout, map[string]any{"repo": *repo, "held": false})
			} else {
				fmt.Fprintln(stdout, "no lease")
			}
			return 0
		}
		if *jsonOut {
			writeJSON(stdout, l)
		} else {
			fmt.Fprintf(stdout, "owner=%s acquired_at_ms=%d expires_at_ms=%d expired=%v\n",
				l.Owner, l.AcquiredAt, l.ExpiresAt, l.Expired(time.Now()))
		}
		return 0
	case "acquire":
		l, err := st.AcquireLease(ctx, *repo, *owner, *ttl, time.Now())
		if err != nil {
			if *jsonOut {
				writeJSON(stdout, map[string]any{"ok": false, "error": err.Error(), "lease": l})
			} else {
				fmt.Fprintf(stderr, "bridge mergeq lease acquire: %v\n", err)
			}
			if errors.Is(err, mergequeue.ErrLeaseHeld) {
				return 3
			}
			return 1
		}
		if *jsonOut {
			writeJSON(stdout, l)
		} else {
			fmt.Fprintf(stdout, "acquired owner=%s expires_at_ms=%d taken_over=%v prev_owner=%s\n",
				l.Owner, l.ExpiresAt, l.TakenOver, l.PrevOwner)
		}
		return 0
	case "release":
		if err := st.ReleaseLease(ctx, *repo, *owner, time.Now()); err != nil {
			fmt.Fprintf(stderr, "bridge mergeq lease release: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "released")
		return 0
	default:
		fmt.Fprintf(stderr, "unknown mergeq lease subcommand %q\n", sub)
		return 2
	}
}

func mergeqStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mergeq status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", mergequeue.DefaultPath(), "unified bridge.db path (legacy lane-queue.db is refused)")
	repo := fs.String("repo", "", "repository key")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	st, err := openMergeStore(*db)
	if err != nil {
		fmt.Fprintf(stderr, "bridge mergeq status: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	out := map[string]any{"repo": *repo, "db": st.Path()}
	for _, state := range []string{"queued", "running", "passed", "ejected", "blocked", "merged"} {
		es, err := st.List(ctx, *repo, state, 0)
		if err != nil {
			fmt.Fprintf(stderr, "bridge mergeq status: %v\n", err)
			return 1
		}
		out[state] = len(es)
	}
	if l, err := st.Lease(ctx, *repo); err == nil {
		out["lease"] = l
	} else {
		out["lease"] = nil
	}
	if paused, _ := st.Paused(ctx, *repo); paused != "" {
		out["paused"] = paused
	}
	if *jsonOut {
		writeJSON(stdout, out)
		return 0
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Fprintln(stdout, string(b))
	return 0
}
