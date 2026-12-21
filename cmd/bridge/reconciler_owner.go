package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/dynconc"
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
	db             string
	transcriptRoot string
	inboxRoot      string
	dispatchLedger string
	tasks          string
	codegDB        string
	legacyDB       string
	plan           string
	interval       time.Duration
	once           bool
	jsonOut        bool
	maxAge         time.Duration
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
	return fs, f
}

type ownerTickSummary struct {
	AtMS       int64  `json:"at_ms"`
	Mode       string `json:"mode"`
	DB         string `json:"db"`
	Lanes      int    `json:"lanes"`
	LaneEvents int    `json:"lane_events"`
	TickID     string `json:"tick_id"`
	Desired    int    `json:"desired"`
	Clamped    int    `json:"clamped"`
	Errors     int    `json:"errors"`
}

func reconcilerOwnerServe(args []string) {
	fs, f := newReconcilerOwnerFlags("reconciler-owner serve")
	_ = fs.Parse(args)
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
			fmt.Printf("reconciler-owner shadow tick: db=%s lanes=%d lane_events=%d tick=%s desired=%d clamped=%d errors=%d mode=shadow\n",
				sum.DB, sum.Lanes, sum.LaneEvents, sum.TickID, sum.Desired, sum.Clamped, sum.Errors)
		}
		return nil
	}
	if f.interval <= 0 {
		f.interval = lanelledger.DefaultReconcileInterval
	}
	// 与 dash 内嵌 owner 共用同一把 leader 锁，避免 CLI 与内嵌同时双写。
	// -once 也不例外：leader 被占时直接失败而不是短暂双写。
	lock, err := waitReconcilerOwnerLeader(ctx, f)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: %v\n", err)
		os.Exit(1)
	}
	defer lock.Close()
	if f.once {
		if err := runOnce(); err != nil {
			fmt.Fprintf(os.Stderr, "bridge reconciler-owner serve: %v\n", err)
			os.Exit(1)
		}
		return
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

func waitReconcilerOwnerLeader(ctx context.Context, f *reconcilerOwnerFlags) (*ownerLeaderLock, error) {
	lock, err := tryAcquireOwnerLeader(f.db, "reconciler-owner-cli")
	if err == nil {
		return lock, nil
	}
	if !errors.Is(err, errOwnerLeaderBusy) {
		return nil, err
	}
	if f.once {
		return nil, fmt.Errorf("leader lock busy: another owner is active: %w", err)
	}
	fmt.Fprintf(os.Stderr, "reconciler-owner: follower: %v; waiting for leader lock\n", err)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			lock, err = tryAcquireOwnerLeader(f.db, "reconciler-owner-cli")
			if err == nil {
				fmt.Fprintf(os.Stderr, "reconciler-owner: leader acquired; starting owner loop\n")
				return lock, nil
			}
			if !errors.Is(err, errOwnerLeaderBusy) {
				return nil, err
			}
		}
	}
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
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM lane_events`).Scan(&sum.LaneEvents); err != nil {
		return sum, fmt.Errorf("count lane_events: %w", err)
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
	for _, table := range []string{"lanes", "lane_events", "dynconc_ticks", "dynconc_state"} {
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
	fmt.Printf("reconciler-owner status: mode=shadow path=%s status=%v lanes=%d lane_events=%d dynconc_ticks=%d dynconc_state=%d latest_tick=%v fresh=%v age=%v max_age=%s\n",
		f.db, out["status"], counts["lanes"], counts["lane_events"], counts["dynconc_ticks"], counts["dynconc_state"],
		out["latest_tick"], out["fresh"], out["age"], f.maxAge)
}
