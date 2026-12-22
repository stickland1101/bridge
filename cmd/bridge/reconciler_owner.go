package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/branchmetrics"
	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/dynconc"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// cmdReconcilerOwner is the single resident owner loop for lane reconciliation
// and the dynconc shadow controller. It is the only writer of lanes/lane_events
// and dynconc_* tables in bridge.db.
//
//	bridge reconciler-owner serve  [-once] [-interval 60s] [-db PATH] [sources...]
//	bridge reconciler-owner status [-db PATH] [-max-age 5m] [-json]
//
// Shadow mode is the only mode: the owner never dispatches, kills or resumes a
// lane. Exiting shadow requires the separate laneq real-sink cutover
// (BRIDGE_LANE_SINK_MODE=real + BRIDGE_LANE_ALLOW_REAL=1 + CODEG_TOKEN); that
// switch does not turn this owner into a dispatcher.
func cmdReconcilerOwner(args []string) {
	if len(args) == 0 {
		reconcilerOwnerUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "serve":
		reconcilerOwnerServe(args[1:])
	case "status":
		reconcilerOwnerStatus(args[1:])
	case "help", "-h", "--help":
		reconcilerOwnerUsage()
	default:
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner: unknown subcommand %q\n", args[0])
		reconcilerOwnerUsage()
		os.Exit(2)
	}
}

func reconcilerOwnerUsage() {
	fmt.Fprint(os.Stderr, `用法:
  bridge reconciler-owner serve  [-once] [-interval 60s] [-db PATH] [-transcript-root DIR] [-inbox-root DIR] [-dispatch-ledger FILE] [-tasks FILE] [-codeg-db FILE] [-legacy-db FILE] [-plan FILE] [-json]
  bridge reconciler-owner status [-db PATH] [-max-age 5m] [-json]

单写者：先读 lane-inbox 再扫转录，登记/对账 lanes 与 lane_events，并跑 dynconc shadow tick。
只读 dry-run 以外的真实派发由 laneq sink 控制；shadow 出口需显式
BRIDGE_LANE_SINK_MODE=real + BRIDGE_LANE_ALLOW_REAL=1 + CODEG_TOKEN。
`)
}

type reconcilerOwnerFlags struct {
	db              string
	transcriptRoot  string
	inboxRoot       string
	dispatchLedger  string
	tasks           string
	codegDB         string
	legacyDB        string
	plan            string
	interval        time.Duration
	once            bool
	jsonOut         bool
	maxAge          time.Duration
	materialize     bool
	materializePipe bool

	branchMetrics            bool
	branchMetricsRepos       string
	branchMetricsRoot        string
	branchMetricsEvery       time.Duration
	branchMetricsRef         string
	branchMetricsMaxAncestry int
	branchMetricsTimeout     time.Duration
}

func newReconcilerOwnerFlags(name string) (*flag.FlagSet, *reconcilerOwnerFlags) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	f := &reconcilerOwnerFlags{}
	fs.StringVar(&f.db, "db", bridgedb.DefaultPath(), "统一 DB 文件（lanes/lane_events/dynconc_*）")
	fs.StringVar(&f.transcriptRoot, "transcript-root", lanelledger.DefaultTranscriptRoot(), "ACP 转录根目录")
	fs.StringVar(&f.inboxRoot, "inbox-root", lanelledger.DefaultInboxRoot(), "lane-inbox 根目录")
	fs.StringVar(&f.dispatchLedger, "dispatch-ledger", dispatch.DefaultLedgerPath(), "派发账本 JSONL")
	fs.StringVar(&f.tasks, "tasks", tasklog.DefaultPath(), "tasks.jsonl 路径")
	fs.StringVar(&f.codegDB, "codeg-db", lanelledger.DefaultCodegDBPath(), "codeg DB（只读线索）")
	fs.StringVar(&f.legacyDB, "legacy-db", lanequeue.DefaultPath(), "legacy lane-queue.db（只读兼容；空=跳过）")
	fs.StringVar(&f.plan, "plan", defaultPlanPath(), "PLAN 文件（dynconc demand 备选源；空=未配置）")
	fs.DurationVar(&f.interval, "interval", lanelledger.DefaultReconcileInterval, "serve 周期")
	fs.BoolVar(&f.once, "once", false, "serve 只跑一个 tick")
	fs.BoolVar(&f.jsonOut, "json", false, "输出 JSON")
	fs.DurationVar(&f.maxAge, "max-age", 5*time.Minute, "status 最新 tick 新鲜度阈值")
	// Default ON: the owner is the production writer for lane_queue and
	// lane_bindings as well as lanes/lane_events. BRIDGE_OWNER_MATERIALIZE=0
	// is the explicit escape hatch; shadow-only gating is forbidden here.
	fs.BoolVar(&f.materialize, "materialize-queue-bindings", envBool("BRIDGE_OWNER_MATERIALIZE", true), "materialize lane_queue/lane_bindings real rows (env BRIDGE_OWNER_MATERIALIZE)")
	// Default ON: the owner is also the production writer for changes/trains/
	// pipeline_events. BRIDGE_OWNER_PIPELINE=0 is the explicit escape hatch.
	fs.BoolVar(&f.materializePipe, "materialize-pipeline", envBool("BRIDGE_OWNER_PIPELINE", true), "materialize changes/trains/pipeline_events real rows (env BRIDGE_OWNER_PIPELINE)")
	// Branch metrics run in the same owner tick and the same single-writer DB
	// handle. The deploy unit sets BRIDGE_BRANCH_METRICS=1; default off keeps
	// unit tests and read-only diagnostics free of network probes.
	fs.BoolVar(&f.branchMetrics, "branch-metrics", envBool("BRIDGE_BRANCH_METRICS", false), "reconcile branch metrics with ls-remote (env BRIDGE_BRANCH_METRICS)")
	fs.StringVar(&f.branchMetricsRepos, "branch-metrics-repos", envString("BRIDGE_BRANCH_METRICS_REPOS", ""), "comma list name or name=dir (default five repos)")
	fs.StringVar(&f.branchMetricsRoot, "branch-metrics-root", envString("BRIDGE_BRANCH_METRICS_ROOT", branchmetrics.DefaultRepoRoot), "checkout root for bare repo names")
	fs.DurationVar(&f.branchMetricsEvery, "branch-metrics-every", envDuration("BRIDGE_BRANCH_METRICS_EVERY", branchmetrics.DefaultEvery), "branch metrics throttle (0 = every tick)")
	fs.StringVar(&f.branchMetricsRef, "branch-metrics-integration-ref", envString("BRIDGE_BRANCH_METRICS_INTEGRATION_REF", "refs/heads/beta"), "merge target ref")
	fs.IntVar(&f.branchMetricsMaxAncestry, "branch-metrics-max-ancestry", 200, "max merge-base checks per repo (0 = unlimited)")
	fs.DurationVar(&f.branchMetricsTimeout, "branch-metrics-timeout", 2*time.Minute, "branch metrics git timeout per tick")
	return fs, f
}

type ownerTickSummary struct {
	AtMS                   int64    `json:"at_ms"`
	Mode                   string   `json:"mode"`
	DB                     string   `json:"db"`
	Lanes                  int      `json:"lanes"`
	LaneEvents             int      `json:"lane_events"`
	Changes                int      `json:"changes"`
	Trains                 int      `json:"trains"`
	PipelineEvents         int      `json:"pipeline_events"`
	TickID                 string   `json:"tick_id"`
	Desired                int      `json:"desired"`
	Clamped                int      `json:"clamped"`
	Errors                 int      `json:"errors"`
	BranchMetrics          int      `json:"branch_metrics"`
	BranchMetricsSkipped   int      `json:"branch_metrics_skipped"`
	BranchMetricsErrors    int      `json:"branch_metrics_errors"`
	BranchMetricsErrorText []string `json:"branch_metrics_error_text,omitempty"`
}

func reconcilerOwnerServe(args []string) {
	fs, f := newReconcilerOwnerFlags("reconciler-owner serve")
	_ = fs.Parse(args)
	// Single-writer guard: hold a process-wide exclusive lock beside bridge.db
	// for the lifetime of serve (including -once). A second owner process must
	// fail closed instead of double-ticking lanes/dynconc_* tables. The lock is
	// separate from the SQLite writer lock so collectors/readers keep their
	// existing shared access and the kernel releases it automatically on exit.
	lock, err := acquireReconcilerOwnerLock(f.db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		_ = fslock.Unlock(lock)
		_ = lock.Close()
	}()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	runOnce := func() error {
		sum, err := runReconcilerOwnerTick(ctx, *f)
		if err != nil {
			return err
		}
		if f.jsonOut {
			writeJSON(os.Stdout, sum)
		} else {
			fmt.Printf("reconciler-owner shadow tick: db=%s lanes=%d lane_events=%d changes=%d trains=%d pipeline_events=%d branch_metrics=%d branch_metrics_skipped=%d branch_metrics_errors=%d tick=%s desired=%d clamped=%d errors=%d mode=shadow\n",
				sum.DB, sum.Lanes, sum.LaneEvents, sum.Changes, sum.Trains, sum.PipelineEvents,
				sum.BranchMetrics, sum.BranchMetricsSkipped, sum.BranchMetricsErrors,
				sum.TickID, sum.Desired, sum.Clamped, sum.Errors)
		}
		return nil
	}
	if f.once {
		if err := runOnce(); err != nil {
			fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if f.interval <= 0 {
		f.interval = lanelledger.DefaultReconcileInterval
	}
	if err := runOnce(); err != nil {
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: %v\n", err)
		os.Exit(1)
	}
	t := time.NewTicker(f.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := runOnce(); err != nil {
				fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: tick error: %v\n", err)
			}
		}
	}
}

// acquireReconcilerOwnerLock takes a non-blocking exclusive flock next to the
// unified DB. fslock.TryLock/Unlock use the same flock primitive as
// SQLiteWriter, so bind mounts and symlinked state dirs resolve consistently.
func acquireReconcilerOwnerLock(dbPath string) (*os.File, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve owner lock path %s: %w", dbPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("create owner lock dir for %s: %w", dbPath, err)
	}
	canonical := abs
	if resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		canonical = filepath.Join(resolvedDir, filepath.Base(abs))
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		canonical = resolved
	}
	lockPath := canonical + ".reconciler-owner.lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open owner lock %s: %w", lockPath, err)
	}
	ok, err := fslock.TryLock(f, true)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock owner single-writer %s: %w", lockPath, err)
	}
	if !ok {
		_ = f.Close()
		return nil, fmt.Errorf("single-writer lock busy: another reconciler-owner is already running for %s (%s)", dbPath, lockPath)
	}
	return f, nil
}

func runReconcilerOwnerTick(ctx context.Context, f reconcilerOwnerFlags) (ownerTickSummary, error) {
	sum := ownerTickSummary{AtMS: time.Now().UnixMilli(), Mode: "shadow", DB: f.db}
	reconcile, err := runOwnerReconcile(ctx, f)
	if err != nil {
		return sum, err
	}
	sum.Lanes = len(reconcile.Rows)
	sum.Errors = len(reconcile.Errors)

	db, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: f.db, Role: "reconciler-owner", WriterLockTimeout: 5 * time.Second,
	})
	if err != nil {
		return sum, fmt.Errorf("open %s: %w", f.db, err)
	}
	defer db.Close()
	col := &dynconc.Collector{DB: db, PlanPath: f.plan, LedgerPath: f.dispatchLedger}
	dec, _, _, err := dynconc.RunTick(ctx, db, col)
	if err != nil {
		return sum, fmt.Errorf("dynconc tick: %w", err)
	}
	sum.TickID = dec.TickID
	sum.Desired = dec.Desired
	sum.Clamped = dec.Clamped
	for table, dst := range map[string]*int{
		"lane_events": &sum.LaneEvents, "changes": &sum.Changes,
		"trains": &sum.Trains, "pipeline_events": &sum.PipelineEvents,
	} {
		if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(dst); err != nil {
			return sum, fmt.Errorf("count %s: %w", table, err)
		}
	}
	if f.branchMetrics {
		specs, err := branchmetrics.ParseRepoSpecs(f.branchMetricsRepos, f.branchMetricsRoot)
		if err != nil {
			sum.BranchMetricsErrorText = append(sum.BranchMetricsErrorText, err.Error())
		} else {
			bmCtx, cancel := context.WithTimeout(ctx, f.branchMetricsTimeout)
			res, bmErr := branchmetrics.Reconcile(bmCtx, db, branchmetrics.Options{
				Repos: specs,
				Observer: branchmetrics.GitObserver{
					IntegrationRef: f.branchMetricsRef, MaxAncestryChecks: f.branchMetricsMaxAncestry,
					FetchIntegration: true,
				},
				Every: f.branchMetricsEvery,
				Logf: func(format string, a ...any) {
					fmt.Fprintf(os.Stderr, format+"\n", a...)
				},
			})
			cancel()
			if bmErr != nil {
				sum.BranchMetricsErrorText = append(sum.BranchMetricsErrorText, bmErr.Error())
			} else {
				sum.BranchMetrics = res.Written
				sum.BranchMetricsSkipped = res.Skipped
				sum.BranchMetricsErrors = len(res.Errors)
				sum.BranchMetricsErrorText = append(sum.BranchMetricsErrorText, res.Errors...)
			}
		}
	}
	return sum, nil
}

func runOwnerReconcile(ctx context.Context, f reconcilerOwnerFlags) (lanelledger.LaneReconcileResult, error) {
	l, err := lanelledger.Open(ctx, lanelledger.Options{Path: f.db, Role: "reconciler-owner"})
	if err != nil {
		return lanelledger.LaneReconcileResult{}, fmt.Errorf("open %s: %w", f.db, err)
	}
	defer l.Close()
	res, err := l.ReconcileLanes(ctx, lanelledger.ReconcileOptions{
		TranscriptRoot: f.transcriptRoot, InboxRoot: f.inboxRoot,
		LegacyQueueDB: f.legacyDB, DispatchLedger: f.dispatchLedger,
		TasksPath: f.tasks, CodegDB: f.codegDB,
		MaterializeQueueBindings: f.materialize,
		MaterializePipeline:      f.materializePipe,
	})
	if err != nil {
		return res, fmt.Errorf("reconcile lanes: %w", err)
	}
	// Journal the first reconciliation observation per lane so lane_events is a
	// real audit trail on cold start without writing a row every 60s forever.
	for _, row := range res.Rows {
		existing, err := l.ListLaneEvents(ctx, row.LaneID, 1)
		if err != nil {
			return res, fmt.Errorf("list lane events %s: %w", row.LaneID, err)
		}
		if len(existing) > 0 {
			continue
		}
		reason := strings.TrimSpace(row.Class + ": " + row.Reason)
		if _, err := l.AppendLaneEvent(ctx, lanelledger.LaneEvent{
			LaneID: row.LaneID, Kind: "reconcile", FromState: row.State, ToState: row.State,
			Source: "reconciler-owner", ExternalID: row.ExternalID, Reason: reason,
			Payload: map[string]any{
				"class": row.Class, "state": row.State,
				"transcript_bytes": row.TranscriptBytes, "mode": "shadow",
			},
		}); err != nil {
			return res, fmt.Errorf("append lane event %s: %w", row.LaneID, err)
		}
	}
	return res, nil
}

func reconcilerOwnerStatus(args []string) {
	fs, f := newReconcilerOwnerFlags("reconciler-owner status")
	_ = fs.Parse(args)
	ctx := context.Background()
	out := map[string]any{
		"mode": "shadow", "path": f.db, "max_age": f.maxAge.String(), "status": "no_data",
	}
	if _, err := os.Stat(f.db); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			printOwnerStatus(f, out)
			return
		}
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner status: %v\n", err)
		os.Exit(1)
	}
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: f.db, ReadOnly: true, NoRegister: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner status: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	counts := map[string]int{}
	for _, table := range []string{"lanes", "lane_events", "lane_queue", "lane_bindings", "dynconc_ticks", "dynconc_state", "dynconc_metrics", "changes", "trains", "pipeline_events"} {
		var n int
		if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err == nil {
			counts[table] = n
		}
	}
	out["counts"] = counts
	out["status"] = "ok"
	if tick, err := db.LatestDynconcTick(ctx); err == nil {
		age := time.Since(time.UnixMilli(tick.AtMS))
		out["latest_tick"] = tick.TickID
		out["latest_at_ms"] = tick.AtMS
		out["age"] = age.Truncate(time.Second).String()
		out["fresh"] = age <= f.maxAge
		out["desired"] = tick.Desired
		out["clamped"] = tick.Clamped
	} else if errors.Is(err, bridgedb.ErrNotFound) {
		out["fresh"] = false
		out["latest_tick"] = ""
	} else {
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner status: %v\n", err)
		os.Exit(1)
	}
	printOwnerStatus(f, out)
}

func printOwnerStatus(f *reconcilerOwnerFlags, out map[string]any) {
	if f.jsonOut {
		writeJSON(os.Stdout, out)
		return
	}
	counts, _ := out["counts"].(map[string]int)
	fmt.Printf("reconciler-owner status: mode=shadow path=%s status=%v lanes=%d lane_events=%d lane_queue=%d lane_bindings=%d dynconc_ticks=%d dynconc_state=%d dynconc_metrics=%d changes=%d trains=%d pipeline_events=%d latest_tick=%v fresh=%v age=%v max_age=%s\n",
		f.db, out["status"], counts["lanes"], counts["lane_events"], counts["lane_queue"], counts["lane_bindings"],
		counts["dynconc_ticks"], counts["dynconc_state"], counts["dynconc_metrics"], counts["changes"], counts["trains"], counts["pipeline_events"],
		out["latest_tick"], out["fresh"], out["age"], f.maxAge)
}
