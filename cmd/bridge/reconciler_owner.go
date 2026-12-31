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
	db                string
	transcriptRoot    string
	inboxRoot         string
	dispatchLedger    string
	tasks             string
	codegDB           string
	legacyDB          string
	plan              string
	interval          time.Duration
	once              bool
	jsonOut           bool
	maxAge            time.Duration
	materialize       bool
	materializePipe   bool
	materializeTasks  bool
	materializeCanary bool
	materializeGuard  bool
	materializeStreak bool
	streakEpochMS     int64
	materializeSupply bool
	spawnGuardAgents  int

	scheduleMode         string
	scheduleProject      string
	scheduleReadyMin     int
	scheduleLease        time.Duration
	scheduleBackoff      time.Duration
	scheduleBackoffMax   time.Duration
	scheduleBatch        int
	scheduleShadowLedger string
	scheduleAdopt        bool
	scheduleKill         bool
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
	// train_changes/pipeline_events. BRIDGE_OWNER_PIPELINE=0 is the explicit
	// escape hatch.
	fs.BoolVar(&f.materializePipe, "materialize-pipeline", envBool("BRIDGE_OWNER_PIPELINE", true), "materialize changes/trains/train_changes/pipeline_events real rows (env BRIDGE_OWNER_PIPELINE)")
	// Default ON: the owner also materializes the DB task state machine
	// (tasks/task_events) from reconciled lane truth. BRIDGE_OWNER_TASKS=0 is
	// the explicit escape hatch.
	fs.BoolVar(&f.materializeTasks, "materialize-tasks", envBool("BRIDGE_OWNER_TASKS", true), "materialize tasks/task_events real rows (env BRIDGE_OWNER_TASKS)")
	// Default ON: the owner is the single spawn-canary writer.
	// BRIDGE_OWNER_SPAWN_CANARY=0 is the explicit escape hatch; CLI
	// reconcile-lanes/--watch never opts in (no竞写).
	fs.BoolVar(&f.materializeCanary, "materialize-spawn-canary", envBool("BRIDGE_OWNER_SPAWN_CANARY", true), "materialize spawn canary probe rows (env BRIDGE_OWNER_SPAWN_CANARY)")
	// Default ON: owner is the single spawn-guard writer.
	fs.BoolVar(&f.materializeGuard, "materialize-spawn-guard", envBool("BRIDGE_OWNER_SPAWN_GUARD", true), "materialize spawn true-row guard rows (env BRIDGE_OWNER_SPAWN_GUARD)")
	// Default ON: owner is the single spawn-streak writer; epoch is
	// injected by the deploy/enable claim (flag or env), unset=UNKNOWN.
	fs.BoolVar(&f.materializeStreak, "materialize-spawn-streak", envBool("BRIDGE_OWNER_SPAWN_STREAK", true), "materialize spawn streak rows (env BRIDGE_OWNER_SPAWN_STREAK)")
	fs.BoolVar(&f.materializeSupply, "materialize-spawn-supply", envBool("BRIDGE_OWNER_SPAWN_SUPPLY", true), "materialize spawn supply probe rows (env BRIDGE_OWNER_SPAWN_SUPPLY; agents/frames via BRIDGE_SPAWN_SUPPLY_AGENTS/FRAMES)")
	fs.Int64Var(&f.streakEpochMS, "spawn-streak-epoch-ms", envInt64("BRIDGE_SPAWN_STREAK_EPOCH_MS", 0), "streak epoch ms from deploy/enable claim (env BRIDGE_SPAWN_STREAK_EPOCH_MS or BRIDGE_SPAWN_STREAK_EPOCH RFC3339)")
	fs.IntVar(&f.spawnGuardAgents, "spawn-guard-agents", -1, "live executor agents for fake true-row intercept; -1 unknown/env BRIDGE_SPAWN_GUARD_AGENTS")
	// lane_queue scheduling is default-off: off -> shadow -> single -> full.
	// The kill switch forces off regardless of the mode flag.
	fs.StringVar(&f.scheduleMode, "schedule-mode", envString("BRIDGE_OWNER_SCHEDULE", "off"), "lane_queue schedule stage: off|shadow|single|full (env BRIDGE_OWNER_SCHEDULE)")
	fs.StringVar(&f.scheduleProject, "schedule-project", strings.TrimSpace(os.Getenv("BRIDGE_OWNER_SCHEDULE_PROJECT")), "single stage: project name (env BRIDGE_OWNER_SCHEDULE_PROJECT)")
	fs.IntVar(&f.scheduleReadyMin, "schedule-ready-min", int(envInt64("BRIDGE_OWNER_SCHEDULE_READY_MIN", 6)), "cutover gate: minimum ready tickets (env BRIDGE_OWNER_SCHEDULE_READY_MIN)")
	fs.DurationVar(&f.scheduleLease, "schedule-lease", envDuration("BRIDGE_OWNER_SCHEDULE_LEASE", lanequeue.DefaultGrantLease), "claim lease TTL")
	fs.DurationVar(&f.scheduleBackoff, "schedule-backoff", envDuration("BRIDGE_OWNER_SCHEDULE_BACKOFF", lanequeue.DefaultRetryBackoff), "retry backoff base")
	fs.DurationVar(&f.scheduleBackoffMax, "schedule-backoff-max", envDuration("BRIDGE_OWNER_SCHEDULE_BACKOFF_MAX", 5*time.Minute), "retry backoff cap")
	fs.IntVar(&f.scheduleBatch, "schedule-batch", int(envInt64("BRIDGE_OWNER_SCHEDULE_BATCH", 0)), "max adopts/claims per tick (0=unlimited)")
	fs.StringVar(&f.scheduleShadowLedger, "schedule-shadow-ledger", strings.TrimSpace(os.Getenv("BRIDGE_OWNER_SCHEDULE_SHADOW_LEDGER")), "shadow would-* JSONL path (default beside bridge.db)")
	fs.BoolVar(&f.scheduleAdopt, "schedule-adopt-mirrors", envBool("BRIDGE_OWNER_SCHEDULE_ADOPT", true), "promote eligible legacy_mirror queued rows to native authority")
	fs.BoolVar(&f.scheduleKill, "schedule-kill", envBool("BRIDGE_OWNER_SCHEDULE_KILL", false), "kill switch: force schedule off")
	return fs, f
}

type ownerTickSummary struct {
	AtMS           int64  `json:"at_ms"`
	Mode           string `json:"mode"`
	DB             string `json:"db"`
	Lanes          int    `json:"lanes"`
	LaneEvents     int    `json:"lane_events"`
	Changes        int    `json:"changes"`
	Trains         int    `json:"trains"`
	TrainChanges   int    `json:"train_changes"`
	PipelineEvents int    `json:"pipeline_events"`
	Tasks          int    `json:"tasks"`
	TaskEvents     int    `json:"task_events"`
	TickID         string `json:"tick_id"`
	Desired        int    `json:"desired"`
	Clamped        int    `json:"clamped"`
	Errors         int    `json:"errors"`

	ScheduleMode     string `json:"schedule_mode,omitempty"`
	ScheduleReady    int    `json:"schedule_ready,omitempty"`
	ScheduleCutover  bool   `json:"schedule_cutover,omitempty"`
	ScheduleAdopted  int    `json:"schedule_adopted,omitempty"`
	ScheduleClaimed  int    `json:"schedule_claimed,omitempty"`
	ScheduleReclaim  int    `json:"schedule_reclaimed,omitempty"`
	ScheduleDispatch int    `json:"schedule_dispatched,omitempty"`
	ScheduleComplete int    `json:"schedule_completed,omitempty"`
	ScheduleFailed   int    `json:"schedule_failed,omitempty"`

	GateChecked     int `json:"gate_checked"`
	GateExceptioned int `json:"gate_exceptioned"`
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
	// Same-path backup retention hook: production runs this owner as the
	// long-lived control-plane writer. Deploy scripts create bridge.db.bak-pre*
	// beside the DB; verify newest + prune older on every owner start.
	if pr, perr := bridgedb.RunStartupBackupRetention(ctx, f.db); perr != nil {
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: backup retention failed (%s): %v\n", pr.FailureClass, perr)
	}

	runOnce := func() error {
		sum, err := runReconcilerOwnerTick(ctx, *f)
		if err != nil {
			return err
		}
		if f.jsonOut {
			writeJSON(os.Stdout, sum)
		} else {
			fmt.Printf("reconciler-owner shadow tick: db=%s lanes=%d lane_events=%d changes=%d trains=%d train_changes=%d pipeline_events=%d tasks=%d task_events=%d tick=%s desired=%d clamped=%d errors=%d mode=shadow schedule=%s ready=%d cutover=%t adopted=%d claimed=%d reclaimed=%d dispatched=%d completed=%d failed=%d\n",
				sum.DB, sum.Lanes, sum.LaneEvents, sum.Changes, sum.Trains, sum.TrainChanges, sum.PipelineEvents, sum.Tasks, sum.TaskEvents, sum.TickID, sum.Desired, sum.Clamped, sum.Errors,
				sum.ScheduleMode, sum.ScheduleReady, sum.ScheduleCutover, sum.ScheduleAdopted, sum.ScheduleClaimed, sum.ScheduleReclaim, sum.ScheduleDispatch, sum.ScheduleComplete, sum.ScheduleFailed)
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
	if reconcile.Schedule != nil {
		sum.ScheduleMode = reconcile.Schedule.Mode
		sum.ScheduleReady = reconcile.Schedule.Ready
		sum.ScheduleCutover = reconcile.Schedule.CutoverReady
		sum.ScheduleAdopted = reconcile.Schedule.Adopted
		sum.ScheduleClaimed = reconcile.Schedule.Claimed
		sum.ScheduleReclaim = reconcile.Schedule.Reclaimed + reconcile.Schedule.ReclaimFailed
		sum.ScheduleDispatch = reconcile.Schedule.Dispatched
		sum.ScheduleComplete = reconcile.Schedule.Completed
		sum.ScheduleFailed = reconcile.Schedule.Failed
	}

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
	runGateReachabilityTick(ctx, db, &sum)
	for table, dst := range map[string]*int{
		"lane_events": &sum.LaneEvents, "changes": &sum.Changes,
		"trains": &sum.Trains, "train_changes": &sum.TrainChanges,
		"pipeline_events": &sum.PipelineEvents,
		"tasks":           &sum.Tasks, "task_events": &sum.TaskEvents,
	} {
		if err := db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(dst); err != nil {
			return sum, fmt.Errorf("count %s: %w", table, err)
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
	opts := lanelledger.ReconcileOptions{
		TranscriptRoot: f.transcriptRoot, InboxRoot: f.inboxRoot,
		LegacyQueueDB: f.legacyDB, DispatchLedger: f.dispatchLedger,
		TasksPath: f.tasks, CodegDB: f.codegDB,
		MaterializeQueueBindings: f.materialize,
		MaterializePipeline:      f.materializePipe,
		MaterializeTasks:         f.materializeTasks,
		MaterializeSpawnCanary:   f.materializeCanary,
		MaterializeSpawnGuard:    f.materializeGuard,
		MaterializeSpawnStreak:   f.materializeStreak,
		MaterializeSpawnSupply:   f.materializeSupply,
		SpawnStreakEpochMS:       f.streakEpochMS,
		SpawnGuardAgents:         spawnGuardAgentsPtr(f.spawnGuardAgents),
	}
	if mode, merr := lanelledger.NormalizeScheduleMode(f.scheduleMode); merr == nil && mode != lanelledger.ScheduleOff {
		shadowLedger := f.scheduleShadowLedger
		if shadowLedger == "" && mode == lanelledger.ScheduleShadow {
			shadowLedger = filepath.Join(filepath.Dir(f.db), "lane-schedule-shadow.jsonl")
		}
		opts.Schedule = &lanelledger.ScheduleOptions{
			Mode: f.scheduleMode, Project: f.scheduleProject,
			ReadyMin: f.scheduleReadyMin, LeaseTTL: f.scheduleLease,
			BackoffBase: f.scheduleBackoff, BackoffMax: f.scheduleBackoffMax,
			Batch: f.scheduleBatch, ShadowLedger: shadowLedger,
			AdoptMirrors: f.scheduleAdopt, KillSwitch: f.scheduleKill,
		}
	} else if merr != nil {
		return lanelledger.LaneReconcileResult{}, merr
	}
	res, err := l.ReconcileLanes(ctx, opts)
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
	for _, table := range []string{"lanes", "lane_events", "lane_queue", "lane_bindings", "dynconc_ticks", "dynconc_state", "dynconc_metrics", "changes", "trains", "train_changes", "pipeline_events", "tasks", "task_events"} {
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
	fmt.Printf("reconciler-owner status: mode=shadow path=%s status=%v lanes=%d lane_events=%d lane_queue=%d lane_bindings=%d dynconc_ticks=%d dynconc_state=%d dynconc_metrics=%d changes=%d trains=%d train_changes=%d pipeline_events=%d tasks=%d task_events=%d latest_tick=%v fresh=%v age=%v max_age=%s\n",
		f.db, out["status"], counts["lanes"], counts["lane_events"], counts["lane_queue"], counts["lane_bindings"],
		counts["dynconc_ticks"], counts["dynconc_state"], counts["dynconc_metrics"], counts["changes"], counts["trains"], counts["train_changes"], counts["pipeline_events"], counts["tasks"], counts["task_events"],
		out["latest_tick"], out["fresh"], out["age"], f.maxAge)
}

func spawnGuardAgentsPtr(n int) *int {
	if n < 0 {
		return nil
	}
	return &n
}
