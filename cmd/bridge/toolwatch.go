package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/sessionlog"
	"github.com/stickland1101/bridge/internal/toolwatch"
)

// cmdToolWatchdog implements the unclosed-tool watchdog and dead auto-reclaim.
// Default is shadow: outcomes/checkpoints/tickets are generated, queue untouched.
type toolWatchReport struct {
	LaneID       string                   `json:"lane_id"`
	Decision     toolwatch.Decision       `json:"decision"`
	Evidence     toolwatch.Evidence       `json:"evidence"`
	Reclaim      *toolwatch.ReclaimResult `json:"reclaim,omitempty"`
	ReclaimError string                   `json:"reclaim_error,omitempty"`
}

type toolWatchSummary struct {
	Mode        string            `json:"mode"`
	Shadow      bool              `json:"shadow"`
	Scanned     int               `json:"scanned"`
	Alive       int               `json:"alive"`
	Suspect     int               `json:"suspect"`
	Dead        int               `json:"dead"`
	Reclaimed   int               `json:"reclaimed"`
	ShadowGate  string            `json:"shadow_exit_conditions"`
	GeneratedAt string            `json:"generated_at"`
	Lanes       []toolWatchReport `json:"lanes,omitempty"`
	Errors      []string          `json:"errors,omitempty"`
}

func cmdToolWatchdog(args []string) {
	fs := flag.NewFlagSet("tool-watchdog", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB（lanes/lane_outcomes）")
	queuePath := fs.String("queue", lanequeue.DefaultPath(), "lanequeue SQLite（active 时写入重派工单）")
	sessionLogPath := fs.String("sessions", sessionlog.DefaultPath(), "sessionlog JSONL（心跳/断连证据）")
	snapshotDir := fs.String("snapshot-dir", toolwatch.DefaultSnapshotDir(), "session-git 控制面快照目录")
	reclaimDir := fs.String("reclaim-dir", "", "checkpoint/重派清单输出目录")
	executor := fs.String("executor", "", "executor 标识（配合 execstate 死亡标记）")
	deadPath := fs.String("dead-path", "", "executor-dead.json 路径")
	state := fs.String("state", "", "只处理某个 lane 状态（空=全部）")
	laneID := fs.String("lane-id", "", "只处理某个 lane")
	limit := fs.Int("limit", 5000, "最多扫描 lane 数")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	activate := fs.Bool("activate", false, "启用 active reclaim（默认 shadow；必须同时给出 -activation-reason）")
	activationReason := fs.String("activation-reason", "", "active reclaim 的书面出口条件核对理由")
	mode := fs.String("mode", lanelledger.OutcomeModeShadow, "outcome 写入模式：shadow|active")
	skipRemote := fs.Bool("skip-remote", false, "跳过远端探测（仅本地分类）")
	gitTimeout := fs.Duration("git-timeout", 5*time.Second, "远端探测超时")
	cacheTTL := fs.Duration("cache-ttl", 10*time.Minute, "outcome 远端缓存 TTL")
	stallAfter := fs.Duration("stall-after", lanelledger.DefaultStallAfter, "outcome 停滞阈值")
	suspectAfter := fs.Duration("threshold-suspect", toolwatch.DefaultSuspectAfter, "无进展 suspect 阈值（0=unlimited）")
	toolTimeout := fs.Duration("threshold-tool", toolwatch.DefaultToolTimeout, "无心跳工具超时阈值（0=unlimited）")
	deadAfter := fs.Duration("threshold-dead", toolwatch.DefaultDeadAfter, "失联 dead 阈值（0=unlimited）")
	hbStale := fs.Duration("threshold-heartbeat-stale", toolwatch.DefaultHeartbeatStaleAfter, "心跳过期阈值（0=unlimited）")
	skipLog := fs.Bool("skip-session-log", false, "不读 sessionlog")
	skipExec := fs.Bool("skip-exec-dead", false, "不读 executor 死亡标记")
	_ = fs.Parse(args)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	sum := toolWatchSummary{
		Mode: *mode, Shadow: !*activate && *mode != lanelledger.OutcomeModeActive,
		ShadowGate: toolwatch.ShadowExitConditions(), GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if *activate {
		sum.Mode = lanelledger.OutcomeModeActive
		sum.Shadow = false
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "tool-watchdog: %v\n", err)
		os.Exit(1)
	}
	writeOut := func() {
		if *jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(sum)
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintf(tw, "MODE\t%s\tSHADOW\t%v\tGATE\t%s\n", sum.Mode, sum.Shadow, sum.ShadowGate)
		fmt.Fprintln(tw, "LANE\tSTATE\tREASON\tHEARTBEAT\tPROOF\tRECLAIM")
		for _, r := range sum.Lanes {
			hb := "missing"
			if r.Evidence.HeartbeatSeen {
				hb = r.Evidence.HeartbeatAt.UTC().Format(time.RFC3339)
			}
			rec := "-"
			if r.Reclaim != nil {
				if r.Reclaim.Redispatch != nil && r.Reclaim.Redispatch.Enqueued {
					rec = "enqueued:" + r.Reclaim.Redispatch.DispatchID
				} else if r.Reclaim.CheckpointPath != "" {
					rec = "checkpoint:" + r.Reclaim.CheckpointPath
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%s\n", r.LaneID, r.Decision.State, r.Decision.Reason, hb, r.Decision.ConnectionProof, rec)
		}
		_ = tw.Flush()
		fmt.Printf("scanned=%d alive=%d suspect=%d dead=%d reclaimed=%d errors=%d\n",
			sum.Scanned, sum.Alive, sum.Suspect, sum.Dead, sum.Reclaimed, len(sum.Errors))
	}
	if (*activate || *mode == lanelledger.OutcomeModeActive) && *activationReason == "" {
		fail(toolwatch.ErrActivationNotReviewed)
	}

	led, err := lanelledger.Open(ctx, lanelledger.Options{Path: *dbPath, Role: "tool-watchdog"})
	if err != nil {
		fail(fmt.Errorf("open ledger db %s: %w", *dbPath, err))
	}
	defer led.Close()

	var (
		q     *lanequeue.Store
		qOnce sync.Once
		qErr  error
	)
	openQueue := func() (*lanequeue.Store, error) {
		qOnce.Do(func() {
			q, qErr = lanequeue.Open(lanequeue.Options{Path: *queuePath})
		})
		return q, qErr
	}
	if !sum.Shadow {
		if _, err = openQueue(); err != nil {
			fail(fmt.Errorf("open queue %s: %w", *queuePath, err))
		}
		defer q.Close()
	} else if _, statErr := os.Stat(*queuePath); statErr == nil {
		if qq, err := openQueue(); err == nil {
			q = qq
			defer q.Close()
		}
	}

	lanes, err := led.List(ctx, lanelledger.LaneFilter{State: *state, Limit: *limit})
	if err != nil {
		fail(err)
	}
	th := toolwatch.Thresholds{
		SuspectAfter: *suspectAfter, ToolTimeout: *toolTimeout,
		DeadAfter: *deadAfter, HeartbeatStaleAfter: *hbStale,
	}
	now := time.Now()
	for _, lane := range lanes {
		if *laneID != "" && lane.LaneID != *laneID {
			continue
		}
		if lane.State == lanelledger.StateDeployed || lane.State == lanelledger.StateAbandoned {
			continue
		}
		sum.Scanned++
		ev := toolwatch.CollectEvidence(lane, toolwatch.Options{
			Now: now, SessionLogPath: *sessionLogPath, DeadPath: *deadPath,
			Executor: *executor, SkipLog: *skipLog, SkipExecDead: *skipExec,
		})
		dec := toolwatch.Evaluate(ev, th, now)
		report := toolWatchReport{LaneID: lane.LaneID, Decision: dec, Evidence: ev}
		switch dec.State {
		case toolwatch.StateDead:
			sum.Dead++
			opts := toolwatch.ReclaimOptions{
				Now: now, Mode: sum.Mode, Activate: !sum.Shadow, ActivationReason: *activationReason,
				ReclaimDir: *reclaimDir, SnapshotDir: *snapshotDir, Ledger: led, Queue: q,
				SkipRemote: *skipRemote, GitTimeout: *gitTimeout, CacheTTL: *cacheTTL, StallAfter: *stallAfter,
			}
			res, rerr := toolwatch.Reclaim(ctx, lane, ev, dec, opts)
			report.Reclaim = &res
			if rerr != nil {
				report.ReclaimError = rerr.Error()
				sum.Errors = append(sum.Errors, lane.LaneID+": "+rerr.Error())
			}
			if res.Reclaimed {
				sum.Reclaimed++
			}
		case toolwatch.StateSuspect:
			sum.Suspect++
		default:
			sum.Alive++
		}
		sum.Lanes = append(sum.Lanes, report)
	}
	writeOut()
}
