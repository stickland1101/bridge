package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

// cmdLaneLedger implements the realtime lane ledger CLI/JSON surface:
//
//	bridge lane-ledger register -lane-id ID [-state queued] ...
//	bridge lane-ledger show <lane_id> [-json]
//	bridge lane-ledger list [-state STATE] [-model M] [-task-class C] [-json]
//	bridge lane-ledger scan [-json] [-transcript-root DIR] [-inbox-root DIR]
//	bridge lane-ledger settle <lane_id> [-json] [-verify-remote]
//	bridge lane-ledger eval <lane_id> [-json]
//	bridge lane-ledger snapshot [-json]
//	bridge lane-ledger sync-queue [-json]
//	bridge lane-ledger backfill [-json] [-codeg-db PATH] [-since 168h]
//	bridge lane-ledger reconcile [-plan FILE] [-json]
func cmdLaneLedger(args []string) {
	fs := flag.NewFlagSet("lane-ledger", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件（lanes/lane_evaluations/lane_inbox）")
	jsonOut := fs.Bool("json", false, "输出 JSON")

	laneID := fs.String("lane-id", "", "register: lane 标识")
	state := fs.String("state", "", "register/list: 状态（queued/dispatching/running/stalled/blocked/settled/merged/deployed/abandoned）")
	externalID := fs.String("external-id", "", "register: 外部/会话标识")
	source := fs.String("source", "", "register: source（bridge/colab-lab/kaggle/modelscope/external）")
	branch := fs.String("branch", "", "register: 分支")
	marker := fs.String("marker", "", "register/settle: 结算 marker")
	repo := fs.String("repo", "", "register: git remote/repo")
	folder := fs.String("folder", "", "register: 工作目录")
	fs.StringVar(folder, "dir", "", "register: 工作目录（-folder 别名）")
	model := fs.String("model", "", "register: 模型")
	taskClass := fs.String("task-class", "", "register: 任务类别")
	ticketID := fs.String("ticket-id", "", "register: ticket_id")
	dispatchID := fs.String("dispatch-id", "", "register: dispatch_id")
	sessionID := fs.String("session-id", "", "register: session_id")
	transcript := fs.String("transcript", "", "register: 转录路径")
	head := fs.String("head", "", "register/settle: head commit")
	failureClass := fs.String("failure-class", "", "register: 失败分型")
	lastError := fs.String("last-error", "", "register: 最近错误")
	contextPeak := fs.Int("context-peak", 0, "register: 上下文 token 峰值")
	checkpoints := fs.Int("checkpoints", 0, "register: checkpoint 计数")

	limit := fs.Int("limit", 50, "list/evals: 条数上限")
	transcriptRoot := fs.String("transcript-root", lanelledger.DefaultTranscriptRoot(), "scan/backfill: 转录目录")
	inboxRoot := fs.String("inbox-root", lanelledger.DefaultInboxRoot(), "scan/backfill: lane-inbox 目录")
	stallAfter := fs.Duration("stall-after", lanelledger.DefaultStallAfter, "scan: 停滞阈值")
	zombieAfter := fs.Duration("zombie-after", 0, "reconcile-lanes: 僵尸阈值（0=复用 90m 默认）")
	spawnAfter := fs.Duration("spawn-after", 0, "reconcile-lanes: 无 external 的 spawn 宽限（0=15m）")
	mergeAfter := fs.Duration("merge-after", 0, "reconcile-lanes: 已结算未合超龄（0=2h）")
	mergeP0After := fs.Duration("merge-p0-after", 0, "reconcile-lanes: 已结算未合 P0（0=6h）")
	verifyRemote := fs.Bool("verify-remote", false, "settle/scan: 用 git ls-remote 校验分支头")
	allowNoMarker := fs.Bool("allow-no-marker", false, "settle/scan: 允许无 marker 证据")
	allowUnpushed := fs.Bool("allow-unpushed", false, "settle: 显式允许分支未推送远端也结算（默认拒绝）")
	noInbox := fs.Bool("no-inbox", false, "scan: 跳过 inbox 入账")
	noSettle := fs.Bool("no-settle", false, "scan: 跳过自动结算")
	noEval := fs.Bool("no-eval", false, "scan: 跳过自动评估")
	interval := fs.Duration("interval", 0, "scan: 周期秒数（0=只跑一次；>0 周期运行直到信号）")
	maxTicks := fs.Int("max-ticks", 0, "scan: 周期运行最多 tick 数（0=不限）")
	watchLanes := fs.Bool("watch", false, "reconcile-lanes: 按 -interval 周期运行（默认 60s）直到信号")
	legacyDB := fs.String("legacy-db", lanequeue.DefaultPath(), "sync-queue: legacy lanequeue SQLite（只读，缺失忽略）")
	skipUnified := fs.Bool("skip-unified-queue", false, "sync-queue: 不镜像统一 DB lane_queue")
	codegDB := fs.String("codeg-db", lanelledger.DefaultCodegDBPath(), "backfill: codeg DB（只读）")
	since := fs.Duration("since", 7*24*time.Hour, "backfill: 回填时间窗口")
	skipInboxBF := fs.Bool("skip-inbox", false, "backfill: 跳过 inbox 入账")
	planPath := fs.String("plan", defaultPlanPath(), "reconcile: PLAN 文件路径（缺失为空态）")
	gitTimeout := fs.Duration("git-timeout", 5*time.Second, "settle/scan: ls-remote 超时")
	evalForce := fs.Bool("force", false, "eval: 强制重算并覆盖评估")
	exportView := fs.String("view", "all", "export: running|abnormal|all")
	exportOut := fs.String("out", "", "export: 输出文件（空=stdout）")
	outcomeMode := fs.String("mode", lanelledger.OutcomeModeShadow, "outcome: shadow（只记账，默认）| active（保留，需书面出口条件）")
	cacheTTL := fs.Duration("cache-ttl", 10*time.Minute, "outcome: 远端头缓存时长（避免每轮全量 ls-remote）")
	reportExempt := fs.Bool("report-exempt", false, "outcome: 显式报告豁免（只对报告型分支生效，必须记入证据）")
	skipRemote := fs.Bool("skip-remote", false, "outcome: 跳过远端探测（仅本地分类）")
	outcomeClass := fs.String("outcome", "", "outcomes/quality-audits: 只看某个终局分类")
	qualityGate := fs.String("machine-gate", "UNKNOWN", "quality-audit: 机器门 PASS|SHADOW|RED|UNKNOWN")
	qualityGateMode := fs.String("gate-mode", "shadow", "quality-audit: gate shadow|strict")
	qualityGateExpires := fs.String("gate-expires", "", "quality-audit: shadow 到期时间（RFC3339 / 毫秒 / 时长如 72h）")
	qualitySamplingChecked := fs.Bool("sampling-checked", false, "quality-audit: 是否已抽核")
	qualitySamplingVerdict := fs.String("sampling-verdict", "", "quality-audit: 抽核结论 pass|fail|unknown")
	qualitySamplingNote := fs.String("sampling-note", "", "quality-audit: 抽核备注")
	qualityRating := fs.String("rating", "", "quality-audit: 评级 A|B|C|D（空=按评估推导）")
	qualityFakeDone := fs.Bool("fake-done", false, "quality-audit: 显式标记 false-DONE（默认按 outcome/门/抽核推导）")
	qualityFakeReason := fs.String("fake-done-reason", "", "quality-audit: false-DONE 原因")
	qualityReturned := fs.Bool("returned", false, "quality-audit: 显式标记退回")
	qualityReturnReason := fs.String("return-reason", "", "quality-audit: 退回原因")
	qualityLanded := fs.Bool("landed", false, "quality-audit: 显式标记已落地（需 landed-evidence 或可推导证据）")
	qualityLandedEvidence := fs.String("landed-evidence", "", "quality-audit: 落地证据")
	qualityReportNow := fs.String("report-now", "", "quality-report: 统计时点 RFC3339（空=当前时间）")

	flagArgs, rest := splitFlags(args, "json", "verify-remote", "allow-no-marker", "allow-unpushed", "no-inbox", "no-settle", "no-eval", "skip-inbox", "skip-unified-queue", "force", "report-exempt", "skip-remote", "sampling-checked", "fake-done", "returned", "landed")
	fs.Parse(flagArgs)
	sub := "help"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	open := func(write bool) *lanelledger.Ledger {
		l, err := lanelledger.Open(ctx, lanelledger.Options{Path: *dbPath, Role: "lane-ledger"})
		if err != nil {
			fmt.Fprintf(os.Stderr, "lane-ledger: open %s: %v\n", *dbPath, err)
			os.Exit(1)
		}
		return l
	}
	positionalID := func() string {
		if len(rest) > 0 && strings.TrimSpace(rest[0]) != "" {
			return strings.TrimSpace(rest[0])
		}
		return strings.TrimSpace(*laneID)
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "lane-ledger %s: %v\n", sub, err)
		os.Exit(1)
	}

	switch sub {
	case "register", "reg":
		id := *laneID
		if id == "" && len(rest) > 0 {
			id = rest[0]
		}
		l := open(true)
		defer l.Close()
		if b := strings.TrimSpace(*branch); b != "" {
			// Legacy lanes keep their historical branch on enrichment; only a
			// new lane identity is gated at registration/dispatch time.
			if _, gerr := l.Get(ctx, id); errors.Is(gerr, lanelledger.ErrNotFound) {
				if err := credbroker.ValidateLaneBranchName(b); err != nil {
					fail(err)
				}
			}
		}
		lane, err := l.Register(ctx, lanelledger.RegisterInput{
			LaneID: id, State: *state, ExternalID: *externalID, Source: *source,
			Branch: *branch, Marker: *marker, Repo: *repo, Folder: *folder,
			Model: *model, TaskClass: *taskClass, TicketID: *ticketID,
			DispatchID: *dispatchID, SessionID: *sessionID, TranscriptPath: *transcript,
			Head: *head, FailureClass: *failureClass, LastError: *lastError,
			ContextPeak: *contextPeak, CheckpointCount: *checkpoints,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(lane)
		} else {
			fmt.Printf("%s %s %s\n", lane.LaneID, lane.State, lane.StateLabel)
		}
	case "show", "get":
		id := positionalID()
		if id == "" {
			fail(fmt.Errorf("需要 lane_id"))
		}
		l := open(false)
		defer l.Close()
		lane, err := l.Get(ctx, id)
		if err != nil {
			fail(err)
		}
		ev, hasEval, _ := l.GetEvaluation(ctx, lane.LaneID)
		if *jsonOut {
			if hasEval {
				ledgerPrintJSON(struct {
					lanelledger.Lane `json:"lane"`
					Evaluation       *lanelledger.Evaluation `json:"evaluation,omitempty"`
				}{lane, &ev})
			} else {
				ledgerPrintJSON(lane)
			}
		} else {
			fmt.Printf("lane=%s state=%s(%s) branch=%s marker=%s model=%s task_class=%s\n",
				lane.LaneID, lane.State, lane.StateLabel, lane.Branch, lane.Marker, lane.Model, lane.TaskClass)
			fmt.Printf("  head=%s transcript=%s heartbeat_bytes=%d live=%v checkpoints=%d context_peak=%d\n",
				lane.Head, lane.TranscriptPath, lane.HeartbeatBytes, lane.HeartbeatLive, lane.CheckpointCount, lane.ContextPeak)
			if lane.FailureClass != "" || lane.LastError != "" {
				fmt.Printf("  failure_class=%s last_error=%s\n", lane.FailureClass, clipCLI(lane.LastError, 160))
			}
			if hasEval {
				fmt.Printf("  eval: verdict=%s score=%d failure=%s conclusion=%s\n", ev.Verdict, ev.Score, ev.FailureClass, ev.Conclusion)
			}
		}
	case "outcome":
		id := positionalID()
		if id == "" {
			fail(fmt.Errorf("需要 lane_id"))
		}
		l := open(true)
		defer l.Close()
		o, err := l.RecordOutcome(ctx, id, lanelledger.OutcomeOptions{
			Now: time.Now(), CacheTTL: *cacheTTL, GitTimeout: *gitTimeout,
			ReportExempt: *reportExempt, Mode: *outcomeMode, SkipRemote: *skipRemote,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(o)
		} else {
			fmt.Printf("lane=%s outcome=%s model=%s branch=%s remote=%s head=%s mode=%s\n",
				o.LaneID, o.Outcome, o.Model, o.Branch, o.RemoteState, o.RemoteHead, o.Mode)
			if reason, _ := o.Evidence["reason"].(string); reason != "" {
				fmt.Printf("  reason=%s evidence=%s\n", reason, clipCLI(fmt.Sprintf("%v", o.Evidence), 220))
			}
		}
	case "outcomes":
		l := open(false)
		defer l.Close()
		rows, err := l.ListOutcomes(ctx, *outcomeClass, *limit)
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(rows)
		} else {
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "LANE\tOUTCOME\tMODEL\tREMOTE\tHEAD\tMODE\tUPDATED")
			for _, o := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n", o.LaneID, o.Outcome, o.Model, o.RemoteState, o.RemoteHead, o.Mode, o.UpdatedAt)
			}
			_ = tw.Flush()
		}
	case "quality-audit", "quality-write":
		id := positionalID()
		if id == "" {
			fail(fmt.Errorf("需要 lane_id"))
		}
		var expires int64
		if raw := strings.TrimSpace(*qualityGateExpires); raw != "" {
			expires = parseQualityExpires(raw, time.Now())
			if expires <= 0 {
				fail(fmt.Errorf("无效 -gate-expires: %q", raw))
			}
		}
		l := open(true)
		defer l.Close()
		q, err := l.RecordQualityAudit(ctx, id, lanelledger.QualityAuditOptions{
			Now: time.Now(), MachineGate: *qualityGate, GateMode: *qualityGateMode,
			GateExpiresAt: expires, SamplingChecked: *qualitySamplingChecked,
			SamplingVerdict: *qualitySamplingVerdict, SamplingNote: *qualitySamplingNote,
			Rating: *qualityRating, FakeDone: *qualityFakeDone, FakeDoneReason: *qualityFakeReason,
			Returned: *qualityReturned, ReturnReason: *qualityReturnReason,
			Landed: *qualityLanded, LandedEvidence: *qualityLandedEvidence,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(q)
		} else {
			fmt.Printf("quality-audit: lane=%s model=%s class=%s gate=%s/%s sampling=%v/%s rating=%s fake_done=%v returned=%v landed=%v\n",
				q.LaneID, q.Model, q.TaskClass, q.MachineGate, q.GateMode,
				q.SamplingChecked, q.SamplingVerdict, q.Rating, q.FakeDone, q.Returned, q.Landed)
		}
	case "quality-audits", "quality-list":
		l := open(false)
		defer l.Close()
		rows, err := l.ListQualityAudits(ctx, lanelledger.QualityAuditFilter{
			Outcome: *outcomeClass, MachineGate: *qualityGate, Model: *model,
			TaskClass: *taskClass, Limit: *limit,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(rows)
		} else {
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "LANE\tSTATE\tMODEL\tCLASS\tGATE\tSAMPLING\tRATING\tFAKE\tRETURNED\tLANDED\tOUTCOME")
			for _, q := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s/%s\t%v/%s\t%s\t%v\t%v\t%v\t%s\n",
					q.LaneID, q.LaneState, q.Model, q.TaskClass, q.MachineGate, q.GateMode,
					q.SamplingChecked, q.SamplingVerdict, q.Rating, q.FakeDone, q.Returned, q.Landed, q.Outcome)
			}
			_ = tw.Flush()
		}
	case "quality-report", "quality-weekly":
		now := time.Now()
		if raw := strings.TrimSpace(*qualityReportNow); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				fail(fmt.Errorf("无效 -report-now: %v", err))
			}
			now = t
		}
		l := open(false)
		defer l.Close()
		rep, err := l.WeeklyQualityReport(ctx, lanelledger.QualityReportOptions{Now: now, Since: *since})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(rep)
		} else {
			fmt.Printf("quality-report: terminal=%d false_done=%d rate=%.2f%% returned=%d rate=%.2f%% shadow=%d overdue=%d rate=%.2f%% landed=%d rate=%.2f%%\n",
				rep.TotalTerminal, rep.FalseDone, rep.FalseDoneRate*100,
				rep.Returned, rep.ReturnRate*100, rep.ShadowTotal, rep.ShadowOverdue,
				rep.ShadowOverdueRate*100, rep.Landed, rep.LandedRate*100)
			for _, g := range rep.Groups {
				fmt.Printf("  model=%s task_class=%s total=%d false_done=%.2f%% return=%.2f%% landing=%.2f%%\n",
					g.Model, g.TaskClass, g.Total, g.FalseDoneRate*100, g.ReturnRate*100, g.LandedRate*100)
			}
		}
	case "quality-reconcile", "quality-reconcile-lanes":
		l := open(true)
		defer l.Close()
		res, err := l.ReconcileQualityAudits(ctx, lanelledger.QualityReconcileOptions{Now: time.Now()})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(res)
		} else {
			fmt.Printf("quality-reconcile: scanned=%d written=%d unchanged=%d errors=%d\n",
				res.Scanned, res.Written, res.Unchanged, len(res.Errors))
		}
	case "list", "ls":
		l := open(false)
		defer l.Close()
		lanes, err := l.List(ctx, lanelledger.LaneFilter{State: *state, Model: *model, TaskClass: *taskClass, Limit: *limit})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(lanes)
		} else {
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "LANE\tSTATE\tMODEL\tCLASS\tLIVE\tCP\tFAIL\tBRANCH")
			for _, x := range lanes {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%d\t%s\t%s\n", x.LaneID, x.State, x.Model, x.TaskClass, x.HeartbeatLive, x.CheckpointCount, x.FailureClass, x.Branch)
			}
			_ = tw.Flush()
		}
	case "scan":
		l := open(true)
		defer l.Close()
		runOnce := func() lanelledger.ScanResult {
			res, err := l.Scan(ctx, lanelledger.ScanOptions{
				TranscriptRoot: *transcriptRoot, InboxRoot: *inboxRoot,
				StallAfter: *stallAfter, VerifyRemote: *verifyRemote,
				AllowNoMarker: *allowNoMarker, GitTimeout: *gitTimeout,
				DisableInbox: *noInbox, DisableSettle: *noSettle, DisableEvaluate: *noEval,
			})
			if err != nil {
				fail(err)
			}
			if *jsonOut {
				ledgerPrintJSON(res)
			} else {
				fmt.Printf("scan: inbox_new=%d transcripts(live=%d grown=%d stalled=%d exists=%d) settled=%d evaluated=%d\n",
					res.Inbox.New, res.Transcripts.Live, res.Transcripts.Grown, res.Transcripts.Stalled,
					res.Transcripts.Exists, res.SettledN, res.Evaluated)
				if len(res.Errors) > 0 {
					fmt.Printf("  errors=%d: %s\n", len(res.Errors), clipCLI(strings.Join(res.Errors, "; "), 200))
				}
			}
			return res
		}
		if *interval <= 0 {
			runOnce()
			return
		}
		ticker := time.NewTicker(*interval)
		defer ticker.Stop()
		ticks := 0
		for {
			runOnce()
			ticks++
			if *maxTicks > 0 && ticks >= *maxTicks {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	case "settle":
		id := positionalID()
		if id == "" {
			fail(fmt.Errorf("需要 lane_id"))
		}
		l := open(true)
		defer l.Close()
		res, err := l.SettleLane(ctx, id, lanelledger.SettleOptions{
			TranscriptRoot: *transcriptRoot, HeadOverride: *head, Marker: *marker,
			VerifyRemote: *verifyRemote, AllowNoMarker: *allowNoMarker,
			AllowUnpushed: *allowUnpushed,
			GitTimeout:    *gitTimeout, SkipEvaluate: *noEval,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(res)
		} else {
			fmt.Printf("settle: lane=%s settled=%v reason=%s\n", res.Lane.LaneID, res.Settled, res.Reason)
			if res.Evaluation != nil {
				fmt.Printf("  eval: verdict=%s score=%d failure=%s conclusion=%s\n",
					res.Evaluation.Verdict, res.Evaluation.Score, res.Evaluation.FailureClass, res.Evaluation.Conclusion)
			}
		}
	case "eval":
		id := positionalID()
		l := open(true)
		defer l.Close()
		if id == "" {
			n, err := l.EvaluateSettled(ctx, lanelledger.EvalOptions{
				TranscriptRoot: *transcriptRoot, Force: *evalForce,
			})
			if err != nil {
				fail(err)
			}
			if *jsonOut {
				ledgerPrintJSON(map[string]any{"evaluated": n})
			} else {
				fmt.Printf("evaluated=%d\n", n)
			}
			return
		}
		ev, err := l.EvaluateLane(ctx, id, lanelledger.EvalOptions{
			TranscriptRoot: *transcriptRoot, Force: *evalForce,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(ev)
		} else {
			fmt.Printf("eval: lane=%s verdict=%s score=%d failure=%s\n  %s\n", ev.LaneID, ev.Verdict, ev.Score, ev.FailureClass, ev.Conclusion)
		}
	case "evals", "evaluations":
		l := open(false)
		defer l.Close()
		evs, err := l.ListEvaluations(ctx, *limit)
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(evs)
		} else {
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "LANE\tVERDICT\tSCORE\tFAILURE\tMODEL\tCLASS\tCONCLUSION")
			for _, e := range evs {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", e.LaneID, e.Verdict, e.Score, e.FailureClass, e.Model, e.TaskClass, e.Conclusion)
			}
			_ = tw.Flush()
		}
	case "snapshot", "snap":
		l := open(false)
		defer l.Close()
		snap, err := l.Snapshot(ctx)
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(snap)
		} else if snap.Empty {
			fmt.Println("lane ledger: empty")
		} else {
			fmt.Printf("lane ledger: lanes=%d evaluations=%d empty=%v\n", len(snap.Lanes), len(snap.Evaluations), snap.Empty)
			for _, r := range snap.ByModel {
				fmt.Printf("  model=%s count=%d pass=%d warn=%d fail=%d avg_score=%.1f\n", r.Group, r.Count, r.Pass, r.Warn, r.Fail, r.AvgScore)
			}
			for _, r := range snap.ByTaskClass {
				fmt.Printf("  task_class=%s count=%d avg_score=%.1f\n", r.Group, r.Count, r.AvgScore)
			}
		}
	case "sync-queue", "sync":
		l := open(true)
		defer l.Close()
		var unified, legacy lanelledger.SyncResult
		var errs []string
		if !*skipUnified {
			r, err := l.SyncQueueFromUnified(ctx)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				unified = r
			}
		}
		if strings.TrimSpace(*legacyDB) != "" {
			r, err := l.SyncQueueFromLegacyStore(ctx, *legacyDB)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				legacy = r
			}
		}
		out := map[string]any{"unified": unified, "legacy": legacy}
		if len(errs) > 0 {
			out["errors"] = errs
		}
		if *jsonOut {
			ledgerPrintJSON(out)
		} else {
			fmt.Printf("sync-queue: unified(created=%d updated=%d unchanged=%d) legacy(created=%d updated=%d unchanged=%d)\n",
				unified.Created, unified.Updated, unified.Unchanged, legacy.Created, legacy.Updated, legacy.Unchanged)
			for _, e := range errs {
				fmt.Printf("  error: %s\n", e)
			}
		}
	case "backfill":
		l := open(true)
		defer l.Close()
		res, err := l.Backfill(ctx, lanelledger.BackfillOptions{
			CodegDB: *codegDB, Since: time.Now().Add(-*since),
			TranscriptRoot: *transcriptRoot, InboxRoot: *inboxRoot,
			StallAfter: *stallAfter, SkipInbox: *skipInboxBF, GitTimeout: *gitTimeout,
		})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(res)
		} else {
			fmt.Printf("backfill: available=%v scanned=%d imported=%d updated=%d unchanged=%d evaluated=%d inbox_new=%d errors=%d\n",
				res.Available, res.Scanned, res.Imported, res.Updated, res.Unchanged, res.Evaluated, res.Inbox.New, res.Errors)
			if res.Reason != "" {
				fmt.Printf("  reason=%s\n", res.Reason)
			}
		}
	case "reconcile-lanes", "lanes-reconcile":
		l := open(true)
		defer l.Close()
		opts := lanelledger.ReconcileOptions{
			TranscriptRoot: *transcriptRoot, InboxRoot: *inboxRoot,
			LegacyQueueDB: *legacyDB, StallAfter: *stallAfter, ZombieAfter: *zombieAfter,
			SpawnAfter: *spawnAfter, MergeAfter: *mergeAfter, MergeP0After: *mergeP0After,
			VerifyRemote: *verifyRemote, DisableSettle: *noSettle, DisableEvaluate: *noEval,
			GitTimeout: *gitTimeout,
		}
		printReconcile := func(res lanelledger.LaneReconcileResult) {
			if *jsonOut {
				ledgerPrintJSON(res)
				return
			}
			fmt.Printf("reconcile-lanes: rows=%d queue=%d legacy=%d errors=%d\n", len(res.Rows), res.Queue.Scanned, res.LegacyQueue.Scanned, len(res.Errors))
			for k, v := range res.Counts {
				if strings.HasPrefix(k, "class.") || k == "running_live" || k == "abnormal" || k == "overdue" || k == "candidate_strict_growth" {
					fmt.Printf("  %-28s %d\n", k, v)
				}
			}
			for _, src := range res.Sources {
				fmt.Printf("  source %-18s available=%-5v rows=%-5d %s\n", src.Name, src.Available, src.Rows, src.Reason)
			}
		}
		if *watchLanes {
			i := *interval
			if i <= 0 {
				i = lanelledger.DefaultReconcileInterval
			}
			for res := range l.WatchReconcile(ctx, i, opts) {
				printReconcile(res)
			}
			return
		}
		res, err := l.ReconcileLanes(ctx, opts)
		if err != nil {
			fail(err)
		}
		printReconcile(res)
	case "export", "export-md":
		l := open(false)
		defer l.Close()
		var w io.Writer = os.Stdout
		if strings.TrimSpace(*exportOut) != "" {
			f, err := os.Create(*exportOut)
			if err != nil {
				fail(err)
			}
			defer f.Close()
			w = f
		}
		n, err := l.ExportMarkdown(ctx, w, lanelledger.MarkdownOptions{View: *exportView, Limit: *limit})
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(map[string]any{"rows": n, "view": *exportView, "out": *exportOut})
		}
	case "reconcile", "reconcile-plan":
		l := open(true)
		defer l.Close()
		rec, err := l.ReconcilePlan(ctx, *planPath)
		if err != nil {
			fail(err)
		}
		if *jsonOut {
			ledgerPrintJSON(rec)
		} else {
			fmt.Printf("reconcile: plan=%s available=%v plan_items=%d queue_pending=%d in_plan_not_queued=%d in_queue_not_in_plan=%d\n",
				rec.PlanPath, rec.PlanAvailable, len(rec.PlanItems), rec.QueuePendingCount,
				len(rec.InPlanNotQueued), len(rec.InQueueNotInPlan))
			for _, x := range rec.InPlanNotQueued {
				fmt.Printf("  PLAN未入队: %s\n", x)
			}
			for _, x := range rec.InQueueNotInPlan {
				fmt.Printf("  队列未在PLAN: %s\n", x)
			}
		}
	case "help", "-h", "--help":
		laneLedgerUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "未知 lane-ledger 子命令 %q\n", sub)
		laneLedgerUsage(os.Stderr)
		os.Exit(2)
	}
}

func defaultPlanPath() string {
	for _, k := range []string{"BRIDGE_PLAN_PATH", "PLAN_PATH"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func parseQualityExpires(raw string, now time.Time) int64 {
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return n
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UnixMilli()
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return now.Add(d).UnixMilli()
	}
	return 0
}

func ledgerPrintJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "lane-ledger json: %v\n", err)
	}
}

func clipCLI(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func laneLedgerUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge lane-ledger <register|show|list|scan|settle|outcome|outcomes|quality-audit|quality-audits|quality-report|quality-reconcile|eval|evals|snapshot|sync-queue|backfill|reconcile|reconcile-lanes> [flags]

register -lane-id ID [-state STATE] [-branch B] [-marker M] [-model M] [-task-class C]
         [-repo R] [-folder DIR] [-ticket-id ID] [-dispatch-id ID] [-session-id ID]
         [-transcript PATH] [-head SHA] [-external-id ID] [-source bridge|external|...]
         [-failure-class CLASS] [-last-error TEXT] [-context-peak N] [-checkpoints N]
show     <lane_id> [-json]                 lane 状态/心跳/评估（只读）
list     [-state STATE] [-model M] [-task-class C] [-limit 50] [-json]
scan     [-transcript-root DIR] [-inbox-root DIR] [-stall-after 10m]
         [-verify-remote] [-allow-no-marker] [-no-inbox] [-no-settle] [-no-eval]
         [-interval 3s] [-max-ticks N] [-json]
settle   <lane_id> [-marker M] [-head SHA] [-verify-remote] [-allow-no-marker] [-allow-unpushed] [-no-eval] [-json]
outcome  <lane_id> [-mode shadow|active] [-cache-ttl 10m] [-report-exempt] [-skip-remote] [-json]
outcomes [-outcome CLASS] [-limit N] [-json]   终局核验账本（只读）
quality-audit <lane_id> [-machine-gate PASS|SHADOW|RED|UNKNOWN] [-gate-mode shadow|strict]
         [-gate-expires TIME] [-sampling-checked] [-sampling-verdict pass|fail|unknown]
         [-sampling-note TEXT] [-rating A|B|C|D] [-fake-done] [-returned]
         [-landed -landed-evidence TEXT] [-json]   写入单 lane 终局质量审计行（bridge.db）
quality-audits [-outcome CLASS] [-machine-gate G] [-model M] [-task-class C] [-limit N] [-json]
quality-report [-since 168h] [-report-now RFC3339] [-json]  周报：假DONE率/退回率/shadow超期/落地率（真 SQL）
quality-reconcile [-json]                   对账所有终局 lane 写入/刷新质量审计行
eval     [<lane_id>] [-force] [-json]       无 lane_id 时评估所有已结算/失败 lane
evals    [-limit N] [-json]
snapshot [-json]                             keeper/API 读模型（含按模型/任务类聚合）
sync-queue [-legacy-db PATH] [-skip-unified-queue] [-json]
backfill [-codeg-db PATH] [-since 168h] [-transcript-root DIR] [-inbox-root DIR]
         [-skip-inbox] [-json]              近 7 天 codeg DB + 转录 + inbox 幂等回填并评估
reconcile [-plan FILE] [-json]              未派队列与 PLAN 对账（缺失 PLAN 为空态）
reconcile-lanes [-json] [-no-settle] [-verify-remote] [-watch -interval 60s]  单写者对账 lanes（queue/dispatch/tasks/codeg/转录）
export [-view running|abnormal|all] [-out FILE]  LANE-LEDGER markdown 导出

默认 DB: `+bridgedb.DefaultPath()+`
`)
}
