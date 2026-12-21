package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/envsep"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/laneqsink"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/sched"
)

// dependsOnFlag accepts repeatable comma-separated dependency references.
type dependsOnFlag []string

func (f *dependsOnFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(*f, ",")
}

func (f *dependsOnFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*f = append(*f, part)
		}
	}
	return nil
}

// cmdLaneq 是控制面的 lane 持久队列：
//
//	bridge laneq enqueue -dispatch-id ID -agent TYPE -dir DIR -prompt TEXT
//	bridge laneq list [-state queued] [-limit 30] [-json]
//	bridge laneq cancel <ticket|dispatch_id> [-reason TEXT]
//	bridge laneq complete <ticket|dispatch_id> [-detail TEXT]
//	bridge laneq serve [-once] [-interval 3s] [-dispatch-url URL]
//	bridge laneq inbox-wake [-poll] [-json]  # lane inbox 唤醒状态（只读 Peek / 一次 Poll）
//
// 队列只保存任务规格；会话由 Dispatcher 在派发时创建。serve 默认
// fail-closed：没配置 -dispatch-url/token 时拒绝启动，不会静默改成别的派发方式。
func cmdLaneq(args []string) {
	if len(args) > 0 && args[0] == "ledger" {
		cmdLaneLedger(args[1:])
		return
	}
	fs := flag.NewFlagSet("laneq", flag.ExitOnError)
	dbPath := fs.String("db", lanequeue.DefaultPath(), "SQLite 队列文件")
	unifiedDB := fs.String("unified-db", bridgedb.ConfiguredPath("laneq"), "统一 DB（phase 1 可选；写入需 BRIDGE_DB_WRITE/DUAL_WRITE，读取需 BRIDGE_DB_READ=lane_queue；空表示关闭，legacy SQLite 仍是权威）")
	ledgerPath := fs.String("ledger", dispatch.DefaultLedgerPath(), "dispatch 幂等账本 JSONL")
	maxDepth := fs.Int("max-depth", lanequeue.DefaultMaxDepth, "排队深度上限（0=不限，不再按目标并发×2自设）")
	maxBacktestDepth := fs.Int("max-backtest-depth", lanequeue.DefaultMaxBacktestDepth, "回测队列独立深度上限（0=不限，不占普通 lane 槽位）")
	maxAttempts := fs.Int("max-attempts", lanequeue.DefaultMaxAttempts, "单票最大派发尝试次数")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	quiet := fs.Bool("quiet", false, "serve 时只输出错误")

	agentType := fs.String("agent", "", "enqueue: agent 类型（如 pi / claude_code）")
	envTier := fs.String("env-tier", strings.TrimSpace(os.Getenv("BRIDGE_ENV_TIER")), "enqueue: 环境分级 prod|staging|backtest（默认 prod）")
	laneID := fs.String("lane-id", strings.TrimSpace(os.Getenv("BRIDGE_LANE_ID")), "enqueue: lane 标识（backtest 必填，用于工作区与 /tmp 隔离）")
	workingDir := fs.String("dir", "", "enqueue: 工作目录")
	prompt := fs.String("prompt", "", "enqueue: 任务文本（<=1MiB；大任务请用 -prompt-file/-prompt-ref）")
	promptFile := fs.String("prompt-file", "", "enqueue: 从文件读取任务文本")
	promptRef := fs.String("prompt-ref", "", "enqueue: 任务书/票据引用（不内联正文）")
	dispatchID := fs.String("dispatch-id", "", "enqueue: 幂等键（必填）")
	var dependsOn dependsOnFlag
	fs.Var(&dependsOn, "depends-on", "enqueue: 依赖的 ticket_id/dispatch_id（逗号分隔，可重复；全部 completed 后才 ready）")
	model := fs.String("model", "", "enqueue: 模型名（可选）")
	priority := fs.Int("priority", 0, "enqueue: 优先级（越大越先）")
	estMB := fs.Int64("est-mb", 0, "enqueue: 预计内存 MB（可选）")
	requestedBackend := fs.String("backend", "", "enqueue: 指定后端（可选）")
	ttl := fs.Duration("ttl", lanequeue.DefaultTTL, "enqueue: 票据存活时间")
	deadline := fs.String("deadline", "", "enqueue: 绝对截止时间 RFC3339（优先于 -ttl）")
	taskClass := fs.String("task-class", "", "enqueue: 任务类别（如 backtest.check/gate/post；一期透传元数据）")
	var mergeSources csvFlag
	fs.Var(&mergeSources, "merge-source", "enqueue: merge 源支（可重复/逗号分隔）；派发前 ls-remote 核存在，不存在则不派发并记账（本地存在则判定 unpushed）")
	mergeSourceRemote := fs.String("merge-source-remote", branchcleanup.DefaultRemote, "enqueue: merge 源支核查的 git remote")
	mergeSourceRecord := fs.String("merge-source-record", "", "enqueue: 源支被拦时的 JSONL 记账路径")
	headRef := fs.String("head-ref", "", "enqueue: 候选 head 分支/提交；启用 enqueue-head 机器门（相对基线零独有提交拒绝入队）")
	baseRef := fs.String("base-ref", "origin/main", "enqueue: enqueue-head 基线分支/提交")
	state := fs.String("state", "", "list: 只看某个状态")
	limit := fs.Int("limit", 30, "list: 最多显示多少条（<=0 不限）")
	reason := fs.String("reason", "operator cancelled", "cancel: 取消原因")
	completeDetail := fs.String("detail", "operator completed", "complete: 完成说明")
	pauseReason := fs.String("pause-reason", "operator paused", "pause: 暂停原因（保留队列与待补位触发）")
	resumeReason := fs.String("resume-reason", "operator resume (pause rollback)", "resume: 恢复/回滚暂停原因")
	slotTarget := fs.Int("slot-target", -1, "slots: 目标槽位（默认 13）")
	slotHardMax := fs.Int("slot-hard-max", -1, "slots: 显式实测硬限（0=不限；不再注入 18）")
	slotMin := fs.Int("slot-min", -1, "slots: 低水位告警（不是地板）")
	slotDesired := fs.Int("slot-desired", -1, "slots: 期望槽位（Effective 的唯一来源，除非显式 HardMax 截断）")

	interval := fs.Duration("interval", 3*time.Second, "serve: 派发 tick 间隔")
	once := fs.Bool("once", false, "serve: 只跑一个 tick 后退出")
	healthListen := fs.String("health-listen", strings.TrimSpace(envOr("BRIDGE_LANE_HEALTH_LISTEN", "")), "serve: 常驻 /healthz 监听地址（必须 loopback；空=关闭；-once 不监听）")
	dispatchURL := fs.String("dispatch-url", strings.TrimSpace(os.Getenv("BRIDGE_LANE_DISPATCH_URL")), "serve: HTTP 派发端点（默认读 BRIDGE_LANE_DISPATCH_URL）")
	tokenEnv := fs.String("dispatch-token-env", "BRIDGE_LANE_DISPATCH_TOKEN", "serve: 存放 Bearer token 的环境变量名")
	dispatchTimeout := fs.Duration("dispatch-timeout", 15*time.Second, "serve: 单次派发 HTTP 超时")
	grantLease := fs.Duration("grant-lease", lanequeue.DefaultGrantLease, "serve: granted 票据租约")
	retryBackoff := fs.Duration("retry-backoff", lanequeue.DefaultRetryBackoff, "serve: 失败后的默认退避")
	maxBatch := fs.Int("max-batch", 0, "serve: 单 tick 最多派发多少票（0=不限）")
	dispatchedTTL := fs.Duration("dispatched-ttl", lanequeue.DefaultDispatchedTTL, "serve: dispatched 无回执超时后转 unknown")
	configPath := fs.String("config", defaultConfigPath(), "serve: backends.json 路径（router 健康探测）")
	inboxRoot := fs.String("inbox-root", laneinbox.DefaultRoot(), "serve/inbox-wake: lane inbox 目录（空=关闭 serve 的 inbox 唤醒轮询）")
	inboxWatermark := fs.String("inbox-watermark", "", "serve/inbox-wake: 水位文件（空=<inbox 同级>/lane-inbox-wake.json）")
	inboxDebounce := fs.Duration("inbox-debounce", laneinbox.DefaultDebounce, "serve/inbox-wake: done/blocked 唤醒防抖 quiet 窗口")
	inboxPoll := fs.Bool("poll", false, "inbox-wake: 执行一次 Poll 并落盘水位（默认只读 Peek，不消费唤醒）")

	sinkListen := fs.String("sink-listen", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_LISTEN", "127.0.0.1:8791")), "sink: 监听地址（必须 loopback）")
	sinkMode := fs.String("sink-mode", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_MODE", "shadow")), "sink: shadow（默认，安全验证）或 real")
	sinkPaused := fs.Bool("sink-paused", envBool("BRIDGE_LANE_SINK_PAUSED", false), "sink: 逃生暂停（返回 429+Retry-After，不派发）")
	sinkLedger := fs.String("sink-ledger", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_LEDGER", "")), "sink/sink-log: 记账 JSONL 路径")
	sinkModels := fs.String("sink-models", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_MODELS", "")), "sink: 模型占位符绑定 JSON 路径")
	sinkTokenEnv := fs.String("sink-token-env", "BRIDGE_LANE_DISPATCH_TOKEN", "sink: 入站 Bearer token 环境变量名")
	sinkCodegBase := fs.String("sink-codeg-base-url", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_CODEG_BASE_URL", "")), "sink: codeg API base URL（默认 loopback :3080/api）")
	sinkCodegTokenEnv := fs.String("sink-codeg-token-env", "CODEG_TOKEN", "sink: codeg Bearer token 环境变量名")
	sinkCodegTimeout := fs.Duration("sink-codeg-timeout", 120*time.Second, "sink: 单次 codeg HTTP 超时")
	sinkSetModeSettle := fs.Duration("sink-set-mode-settle", 2*time.Second, "sink: acp_set_mode 后复核 mode 的等待")
	sinkSpawnTimeout := fs.Duration("sink-spawn-timeout", 30*time.Second, "sink: 新会话/转录 spawn 证明超时")
	sinkSpawnPoll := fs.Duration("sink-spawn-poll", 500*time.Millisecond, "sink: spawn 证明轮询间隔")
	sinkSettings := fs.String("sink-settings", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_SETTINGS", "")), "sink: 逗号分隔的 Pi settings 文件（默认 ~/.pi/agent/settings.json 与 ~/.config/bridge/pi-sync/settings.json）")
	sinkPromptRoot := fs.String("sink-prompt-root", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_PROMPT_ROOT", "")), "sink: prompt_ref 根目录")
	sinkLockRoot := fs.String("sink-lock-root", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_LOCK_ROOT", laneqsink.DefaultLockRoot())), "sink: 既有 dispatch-lock-<project> 根目录")
	sinkLockTTL := fs.Duration("sink-lock-ttl", 20*time.Minute, "sink: per-project lock stale 阈值")
	sinkModelLock := fs.String("sink-model-lock", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_MODEL_LOCK", "")), "sink: 全局模型锁文件路径")
	sinkCodegDB := fs.String("sink-codeg-db", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_CODEG_DB", "")), "sink: codeg SQLite DB 路径")
	sinkTranscriptDir := fs.String("sink-transcript-dir", strings.TrimSpace(envOr("BRIDGE_LANE_SINK_TRANSCRIPT_DIR", "")), "sink: codeg 转录目录（pi-remote）")
	sinkLogLimit := fs.Int("sink-log-limit", 30, "sink-log: 显示最近多少条记录（<=0 全部）")

	settleEnabled := fs.Bool("settle", envBool("BRIDGE_LANE_SETTLE", true), "serve: dispatched 票据自动结算（inbox+转录证据；pause 时仍结算）")
	settleTranscripts := fs.String("settle-transcripts", envString("BRIDGE_LANE_SETTLE_TRANSCRIPTS", defaultSettleTranscriptsDir()), "serve: codeg acp-transcripts 根目录（递归找 <external_id>.jsonl）")
	settleAfter := fs.Duration("settle-after", envDuration("BRIDGE_LANE_SETTLE_AFTER", lanequeue.DefaultSettleAfter), "serve: 正常 turn_end 无 done 时静默多久后 completed")
	settleZombie := fs.Duration("settle-zombie-after", envDuration("BRIDGE_LANE_SETTLE_ZOMBIE_AFTER", lanequeue.DefaultSettleZombieAfter), "serve: 转录停长无 turn_end 多久后 unknown（迁移挂起宽容）")
	settleSpawn := fs.Duration("settle-spawn-after", envDuration("BRIDGE_LANE_SETTLE_SPAWN_AFTER", lanequeue.DefaultSettleSpawnAfter), "serve: 空壳（无 external/转录/inbox）多久后 failed spawn")
	settleBlockedGrace := fs.Duration("settle-blocked-grace", envDuration("BRIDGE_LANE_SETTLE_BLOCKED_GRACE", lanequeue.DefaultSettleBlockedGrace), "serve: blocked inbox 宽限期，超期转 unknown")
	settleTailBytes := fs.Int64("settle-tail-bytes", envInt64("BRIDGE_LANE_SETTLE_TAIL_BYTES", lanequeue.DefaultSettleTailBytes), "serve: 单次转录尾部读取上限")
	settleMaxTickets := fs.Int("settle-max-tickets", int(envInt64("BRIDGE_LANE_SETTLE_MAX_TICKETS", int64(lanequeue.DefaultSettleMaxTickets))), "serve: 每 tick 最多结算多少 dispatched 票（0=不限）")

	flagArgs, rest := splitFlags(args, "json", "quiet", "once", "poll", "sink-paused")
	fs.Parse(flagArgs)
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	sub := "help"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "enqueue":
		laneqEnqueue(rest, *dbPath, *ledgerPath, *maxDepth, *maxBacktestDepth, *unifiedDB, *agentType, *envTier, *laneID, *workingDir,
			*prompt, *promptFile, *promptRef, *dispatchID, *model, *priority, *estMB,
			*requestedBackend, *ttl, *deadline, *taskClass, dependsOn, mergeSources, *mergeSourceRemote, *mergeSourceRecord,
			*headRef, *baseRef, *jsonOut)
	case "list":
		laneqList(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB, *state, *limit, *jsonOut)
	case "cancel":
		laneqCancel(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB, *reason, *jsonOut)
	case "complete":
		laneqComplete(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB, *completeDetail, *jsonOut)
	case "pause":
		laneqPause(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB, *pauseReason, true, *jsonOut)
	case "resume":
		laneqPause(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB, *resumeReason, false, *jsonOut)
	case "status":
		laneqStatus(rest, *dbPath, *ledgerPath, *sinkLedger, *jsonOut)
	case "slots":
		laneqSlots(rest, *dbPath, *ledgerPath, *maxDepth, *unifiedDB,
			*slotTarget, *slotHardMax, *slotMin, *slotDesired, *jsonOut)
	case "serve":
		if err := lanequeue.ValidateShadowQueueIsolation(lanequeue.ShadowIsolation{
			Mode:            lanequeue.ShadowModeFromEnv(),
			QueuePath:       *dbPath,
			QueueExplicit:   setFlags["db"] || strings.TrimSpace(os.Getenv("BRIDGE_LANE_QUEUE")) != "",
			LedgerPath:      *ledgerPath,
			LedgerExplicit:  setFlags["ledger"] || strings.TrimSpace(os.Getenv("BRIDGE_DISPATCH_LEDGER")) != "",
			UnifiedPath:     laneqUnifiedWritePath(*unifiedDB),
			UnifiedExplicit: strings.TrimSpace(os.Getenv("BRIDGE_DB")) != "",
		}); err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq serve: 拒绝启动（%v）\n", err)
			os.Exit(2)
		}
		laneqServe(*dbPath, *ledgerPath, *maxDepth, *maxBacktestDepth, *maxAttempts, *unifiedDB, *interval, *once, *healthListen,
			*dispatchURL, *tokenEnv, *dispatchTimeout, *grantLease, *dispatchedTTL,
			*retryBackoff, *maxBatch, *configPath, *jsonOut, *quiet,
			*inboxRoot, *inboxWatermark, *inboxDebounce,
			*settleEnabled, lanequeue.SettleConfig{
				TranscriptsDir: *settleTranscripts,
				InboxRoot:      *inboxRoot,
				SettleAfter:    *settleAfter,
				ZombieAfter:    *settleZombie,
				SpawnAfter:     *settleSpawn,
				BlockedGrace:   *settleBlockedGrace,
				TailBytes:      *settleTailBytes,
				MaxTickets:     *settleMaxTickets,
			})
	case "inbox-wake":
		laneqInboxWake(rest, *inboxRoot, *inboxWatermark, *inboxDebounce, *inboxPoll, *jsonOut)
	case "sink":
		if err := lanequeue.ValidateShadowSinkIsolation(*sinkMode, *sinkLedger, setFlags["sink-ledger"] || strings.TrimSpace(os.Getenv("BRIDGE_LANE_SINK_LEDGER")) != ""); err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq sink: 拒绝启动（%v）\n", err)
			os.Exit(2)
		}
		laneqSink(*sinkListen, *sinkMode, *sinkPaused, *sinkLedger, *sinkModels, *sinkTokenEnv,
			*sinkCodegBase, *sinkCodegTokenEnv, *sinkCodegTimeout, *sinkSetModeSettle,
			*sinkSpawnTimeout, *sinkSpawnPoll, *sinkSettings, *sinkPromptRoot,
			*sinkLockRoot, *sinkLockTTL, *sinkModelLock, *sinkCodegDB, *sinkTranscriptDir, *quiet)
	case "sink-log":
		laneqSinkLog(rest, *sinkLedger, *sinkLogLimit, *jsonOut)
	case "help", "-h", "--help":
		laneqUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "未知 laneq 子命令 %q\n", sub)
		laneqUsage(os.Stderr)
		os.Exit(2)
	}
}

func laneqSlots(rest []string, dbPath, ledgerPath string, maxDepth int, unifiedDB string,
	target, hardMax, min, desired int, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq slots [-db FILE] [-slot-target N] [-slot-hard-max N] [-slot-min N] [-slot-desired N] [-json]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: laneqLogf(false),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq slots: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	ctx := context.Background()
	pol, err := store.SlotPolicy(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq slots: %v\n", err)
		os.Exit(1)
	}
	if target >= 0 || hardMax >= 0 || min >= 0 || desired >= 0 {
		if target >= 0 {
			pol.Target = target
		}
		if hardMax >= 0 {
			pol.HardMax = hardMax
		}
		if min >= 0 {
			pol.Min = min
		}
		if desired >= 0 {
			pol.Desired = desired
		}
		pol, err = store.SetSlotPolicy(ctx, pol)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq slots: %v\n", err)
			os.Exit(1)
		}
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "policy": pol, "effective": pol.Effective(),
			"watermark": pol.Watermark(), "watermark_low": pol.BelowWatermark(),
		})
		return
	}
	fmt.Printf("slots: target=%d hard_max=%d min=%d desired=%d effective=%d watermark=%d watermark_low=%t\n",
		pol.Target, pol.HardMax, pol.Min, pol.Desired, pol.Effective(), pol.Watermark(), pol.BelowWatermark())
}

func laneqUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge laneq <enqueue|list|cancel|complete|pause|resume|status|serve|inbox-wake|sink|sink-log> [flags]

enqueue  -dispatch-id ID -agent TYPE -dir DIR [-prompt TEXT|-prompt-file F|-prompt-ref REF]
         [-env-tier prod|staging|backtest] [-lane-id ID]
         [-model M] [-priority N] [-est-mb N] [-backend NAME] [-ttl 45m] [-deadline RFC3339]
		 [-task-class CLASS] [-depends-on ID[,ID...]]
		 [-merge-source BRANCH[,BRANCH...]] [-merge-source-remote origin] [-merge-source-record FILE]
list     [-state STATE] [-limit 30] [-json]
cancel   <ticket_id|dispatch_id> [-reason TEXT] [-json]
complete <ticket_id|dispatch_id> [-detail TEXT] [-json]
pause    [-pause-reason TEXT] [-json]
resume   [-resume-reason TEXT] [-json]
status   [-db FILE] [-ledger FILE] [-sink-ledger FILE] [-json]
         只读汇总队列/暂停/补位/dispatch账本/sink shadow证据；缺失数据报 no_data 并非零退出
slots    [-db FILE] [-slot-target N] [-slot-hard-max N] [-slot-min N] [-slot-desired N] [-json]
         查看/设置槽位策略；hard_max=0 表示不限，min 只是低水位告警
serve    [-once] [-interval 3s] [-dispatch-url URL] [-dispatch-token-env ENV]
         [-config backends.json] [-max-depth 0] [-max-backtest-depth 0]
         [-max-batch 0] [-dispatched-ttl 45m] [-json] [-quiet]
         [-inbox-root DIR] [-inbox-watermark FILE] [-inbox-debounce 60s]
         [-settle=true] [-settle-transcripts DIR]
         [-settle-after 10m] [-settle-zombie-after 90m]
         [-settle-spawn-after 15m] [-settle-blocked-grace 60m]
         [-settle-tail-bytes 262144] [-settle-max-tickets 0]
inbox-wake [-poll] [-json] [-inbox-root DIR] [-inbox-watermark FILE] [-inbox-debounce 60s]
         只读查看 lane inbox 唤醒状态（水位/最近事件/待唤醒）；-poll 执行一次轮询并落盘水位
serve 的 -settle 在每次 tick 用 inbox+转录证据自动终结 dispatched 票据；pause 只停派发不停结算。
sink     [-sink-listen 127.0.0.1:8791] [-sink-mode shadow|real] [-sink-paused]
         [-sink-ledger FILE] [-sink-models FILE] [-sink-token-env ENV]
         [-sink-codeg-base-url URL] [-sink-codeg-token-env ENV]
         [-sink-settings P1,P2] [-sink-prompt-root DIR] [-sink-lock-root DIR]
         内嵌 lane 派发接收端；默认 shadow 不碰设置/不调 codeg；real 必须显式 -sink-mode real
sink-log [-sink-ledger FILE] [-sink-log-limit 30] [-json]
         查询 sink 记账（不打印 token/任务全文，只显示 dispatch_id/前 80 字/字节数）

默认文件: `+lanequeue.DefaultPath()+`
派发 token 只从环境变量读取，不落盘、不打印。serve 默认 fail-closed：
没有端点或 token 时拒绝启动。队列满时 enqueue 以退出码 3 表示 429 语义。
`)
}

func laneqEnqueue(rest []string, dbPath, ledgerPath string, maxDepth, maxBacktestDepth int, unifiedDB, agentType, envTier, laneID, workingDir,
	prompt, promptFile, promptRef, dispatchID, model string, priority int, estMB int64,
	requestedBackend string, ttl time.Duration, deadlineRaw, taskClass string, dependsOn []string,
	mergeSources []string, mergeSourceRemote, mergeSourceRecord, headRef, baseRef string, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq enqueue -dispatch-id ID -agent TYPE -dir DIR [-prompt TEXT]")
		os.Exit(2)
	}
	dispatchID = strings.TrimSpace(dispatchID)
	agentType = strings.TrimSpace(agentType)
	workingDir = strings.TrimSpace(workingDir)
	if dispatchID == "" || agentType == "" || workingDir == "" {
		fmt.Fprintln(os.Stderr, "enqueue 需要 -dispatch-id、-agent、-dir")
		os.Exit(2)
	}
	if prompt != "" && promptFile != "" {
		fmt.Fprintln(os.Stderr, "-prompt 与 -prompt-file 不能同时使用")
		os.Exit(2)
	}
	if promptFile != "" {
		b, err := os.ReadFile(promptFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取 -prompt-file: %v\n", err)
			os.Exit(1)
		}
		prompt = string(b)
	}
	var deadlineMS int64
	if deadlineRaw != "" {
		t, err := time.Parse(time.RFC3339, deadlineRaw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "解析 -deadline: %v\n", err)
			os.Exit(2)
		}
		deadlineMS = t.UnixMilli()
	}
	if requestedBackend != "" && strings.ContainsAny(requestedBackend, " \t\r\n") {
		fmt.Fprintln(os.Stderr, "-backend 不能包含空白")
		os.Exit(2)
	}
	if len(mergeSources) > 0 && strings.TrimSpace(mergeSourceRecord) == "" {
		fmt.Fprintln(os.Stderr, "-merge-source 需要 -merge-source-record（被拦决策必须记账）")
		os.Exit(2)
	}
	// Dispatch-side branch policy: a merge source must be inside the current
	// lane ref policy (fix/feat/beta/crawl). report/investigate/bare names are
	// refused before the queue is touched, with a rename hint.
	for _, src := range mergeSources {
		if err := credbroker.ValidateLaneBranchName(src); err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq enqueue: merge source refused: %v\n", err)
			os.Exit(2)
		}
	}
	ctx := context.Background()
	// Pre-dispatch gate: a merge lane whose source branch is not on the
	// remote must never be enqueued. The check is read-only ls-remote and
	// runs before the queue DB is opened, so a blocked attempt leaves no
	// ticket behind; the blocked attempt is appended to the accounting
	// ledger when -merge-source-record is set.
	if len(mergeSources) > 0 {
		pc, perr := branchcleanup.Precheck(ctx, branchcleanup.PrecheckOptions{
			Dir: workingDir, Remote: mergeSourceRemote, SourceBranches: mergeSources,
		})
		if perr != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq enqueue: merge source precheck: %v\n", perr)
			os.Exit(1)
		}
		if !pc.Dispatchable {
			if rerr := branchcleanup.RecordPrecheck(mergeSourceRecord, branchcleanup.RecordsFor(pc, dispatchID, laneID)); rerr != nil {
				fmt.Fprintf(os.Stderr, "bridge laneq enqueue: %v\n", rerr)
				os.Exit(1)
			}
			if jsonOut {
				writeJSON(os.Stdout, map[string]any{
					"ok": false, "status": pc.Status, "dispatchable": false,
					"precheck": pc, "record_path": strings.TrimSpace(mergeSourceRecord),
				})
			} else {
				for _, ref := range pc.Blocked {
					fmt.Fprintf(os.Stderr, "merge source blocked (not dispatched): %s\n", ref)
				}
				if strings.TrimSpace(mergeSourceRecord) != "" {
					fmt.Fprintf(os.Stderr, "record: %s\n", mergeSourceRecord)
				}
			}
			if pc.Status == branchcleanup.StatusPrecheckError {
				os.Exit(1)
			}
			os.Exit(branchcleanup.ExitBlocked)
		}
	}
	// Machine gate: when a merge candidate head is supplied, reject branches
	// with zero unique commits over the baseline before opening the queue DB.
	if strings.TrimSpace(headRef) != "" {
		hc, herr := branchcleanup.PrecheckHead(ctx, branchcleanup.HeadPrecheckOptions{
			Dir: workingDir, BaseRef: baseRef, HeadRef: headRef,
		})
		if herr != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq enqueue: enqueue-head: %v\n", herr)
			os.Exit(1)
		}
		if !hc.OK {
			if jsonOut {
				writeJSON(os.Stdout, map[string]any{
					"ok": false, "status": hc.Status, "dispatchable": false,
					"head_check": hc,
				})
			} else {
				fmt.Fprintf(os.Stderr, "enqueue-head blocked (not dispatched): head=%s base=%s unique_commits=%d reason=%s\n",
					hc.HeadRef, hc.BaseRef, hc.UniqueCommits, hc.Reason)
			}
			os.Exit(branchcleanup.ExitBlocked)
		}
	}
	// dependsOnFlag already split/trimmed the repeatable -depends-on flag;
	// store-level normalizeDependsOn dedups and validates each reference.
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, MaxBacktestDepth: maxBacktestDepth,
		LedgerPath: ledgerPath, EnvPolicy: envsep.PolicyFromEnv(),
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: laneqLogf(false),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	res, err := store.Enqueue(ctx, lanequeue.EnqueueRequest{
		DispatchID: dispatchID, AgentType: agentType, EnvTier: envTier,
		LaneID: laneID, WorkingDir: workingDir,
		Prompt: prompt, PromptRef: strings.TrimSpace(promptRef), Model: model,
		Priority: priority, EstMB: estMB, RequestedBackend: requestedBackend,
		TTL: ttl, DeadlineMS: deadlineMS,
		TaskClass: strings.TrimSpace(taskClass), DependsOn: dependsOn,
	})
	if err != nil {
		var full *lanequeue.QueueFullError
		if errors.As(err, &full) {
			fmt.Fprintf(os.Stderr, "bridge laneq enqueue: %v\n", err)
			os.Exit(3) // 429 semantics at the CLI edge
		}
		if errors.Is(err, lanequeue.ErrDispatchConflict) {
			fmt.Fprintf(os.Stderr, "bridge laneq enqueue: %v（换一个 -dispatch-id 或先核对账本）\n", err)
			os.Exit(4)
		}
		fmt.Fprintf(os.Stderr, "bridge laneq enqueue: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "dedup": res.Dedup, "position": res.Position,
			"depth": res.Depth, "path": store.Path(), "ticket": res.Ticket,
		})
		return
	}
	dedup := ""
	if res.Dedup {
		dedup = "（已存在，返回原票）"
	}
	fmt.Printf("ticket: %s%s\n", res.Ticket.TicketID, dedup)
	fmt.Printf("dispatch_id: %s\nstate: %s\nposition: %d\ndepth: %d/%d\ndeadline: %s\n",
		res.Ticket.DispatchID, res.Ticket.State, res.Position, res.Depth, store.MaxDepth(),
		time.UnixMilli(res.Ticket.DeadlineMS).UTC().Format(time.RFC3339))
	if res.Ticket.TaskClass != "" {
		fmt.Printf("task_class: %s\n", res.Ticket.TaskClass)
	}
	if len(res.Ticket.DependsOn) > 0 {
		fmt.Printf("depends_on: %s\n", strings.Join(res.Ticket.DependsOn, ","))
	}
	fmt.Printf("db: %s\n", store.Path())
}

func laneqList(rest []string, dbPath, ledgerPath string, maxDepth int, unifiedDB, state string, limit int, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq list [-state STATE] [-limit 30] [-json]")
		os.Exit(2)
	}
	ctx := context.Background()
	if unifiedDB != "" && bridgedb.ReadEnabledFor(os.Getenv(bridgedb.ReadEnv), "lane_queue") {
		if view, uerr := lanequeue.ReadPreferredView(ctx, "", unifiedDB, limit, maxDepth); uerr == nil && !view.Missing {
			tickets := laneqFilterTickets(view.Tickets, state)
			if limit > 0 && len(tickets) > limit {
				tickets = tickets[:limit]
			}
			laneqRenderList(view.Path, view.Stats, tickets, jsonOut)
			return
		}
	}
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath, Logf: laneqLogf(false),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq list: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	tickets, err := store.List(ctx, state, limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq list: %v\n", err)
		os.Exit(1)
	}
	stats, err := store.Stats(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq list: %v\n", err)
		os.Exit(1)
	}
	laneqRenderList(store.Path(), stats, tickets, jsonOut)
}

func laneqFilterTickets(in []lanequeue.Ticket, state string) []lanequeue.Ticket {
	state = strings.TrimSpace(state)
	if state == "" {
		return in
	}
	out := make([]lanequeue.Ticket, 0, len(in))
	for _, t := range in {
		if t.State == state {
			out = append(out, t)
		}
	}
	return out
}

func laneqRenderList(path string, stats lanequeue.Stats, tickets []lanequeue.Ticket, jsonOut bool) {
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "path": path, "stats": stats, "tickets": tickets,
		})
		return
	}
	fmt.Printf("db: %s\n", path)
	fmt.Printf("depth: %d/%d  queued=%d granted=%d dispatched=%d failed=%d unknown=%d expired=%d\n",
		stats.Depth, stats.MaxDepth, stats.Queued, stats.Granted, stats.Dispatched,
		stats.Failed, stats.Unknown, stats.Expired)
	if len(tickets) == 0 {
		fmt.Println("暂无 lane 票据")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKET\tSTATE\tPRIO\tAGENT\tCLASS\tBACKEND\tATT\tDISPATCH_ID\tERROR")
	for _, t := range tickets {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\t%s\n",
			t.TicketID, t.State, t.Priority, t.AgentType, dashOr(t.TaskClass), dashOr(t.Backend),
			t.Attempts, t.DispatchID, dashOr(t.LastError))
	}
	_ = tw.Flush()
}

func laneqCancel(rest []string, dbPath, ledgerPath string, maxDepth int, unifiedDB, reason string, jsonOut bool) {
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq cancel <ticket_id|dispatch_id> [-reason TEXT]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: laneqLogf(false)})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq cancel: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	t, err := store.Cancel(context.Background(), rest[0], reason)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq cancel: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "ticket": t})
		return
	}
	fmt.Printf("cancelled: %s state=%s dispatch_id=%s\n", t.TicketID, t.State, t.DispatchID)
}

func laneqComplete(rest []string, dbPath, ledgerPath string, maxDepth int, unifiedDB, detail string, jsonOut bool) {
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq complete <ticket_id|dispatch_id> [-detail TEXT]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: laneqLogf(false)})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq complete: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	t, err := store.Complete(context.Background(), rest[0], detail)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq complete: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "ticket": t})
		return
	}
	fmt.Printf("completed: %s state=%s dispatch_id=%s\n", t.TicketID, t.State, t.DispatchID)
}

func laneqPause(rest []string, dbPath, ledgerPath string, maxDepth int, unifiedDB, reason string, pause, jsonOut bool) {
	action := "resume"
	if pause {
		action = "pause"
	}
	if len(rest) > 0 {
		fmt.Fprintf(os.Stderr, "用法: bridge laneq %s [-%s-reason TEXT] [-json]\n", action, action)
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: laneqLogf(false),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq %s: %v\n", action, err)
		os.Exit(1)
	}
	defer store.Close()
	ctx := context.Background()
	var state lanequeue.PauseState
	if pause {
		state, err = store.Pause(ctx, reason)
	} else {
		state, err = store.Resume(ctx, reason)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq %s: %v\n", action, err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "state": state})
		return
	}
	fmt.Printf("%s: paused=%v reason=%s\n", action, state.Paused, dashOr(state.Reason))
}

func laneqServe(dbPath, ledgerPath string, maxDepth, maxBacktestDepth, maxAttempts int, unifiedDB string, interval time.Duration, once bool, healthListen string,
	dispatchURL, tokenEnv string, dispatchTimeout, grantLease, dispatchedTTL, retryBackoff time.Duration,
	maxBatch int, configPath string, jsonOut, quiet bool,
	inboxRoot, inboxWatermark string, inboxDebounce time.Duration,
	settleEnabled bool, settleCfg lanequeue.SettleConfig) {
	logf := laneqLogf(quiet)
	healthListen = strings.TrimSpace(healthListen)
	if healthListen != "" {
		if err := validateLaneqHealthListen(healthListen); err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq serve: %v\n", err)
			os.Exit(2)
		}
	}
	// Fail closed before touching SQLite: a rejected dispatch endpoint must
	// not create the DB/WAL/lock files as a side effect.
	disp := lanequeue.NewHTTPDispatcher(lanequeue.HTTPConfig{
		URL: dispatchURL, TokenEnv: tokenEnv, Timeout: dispatchTimeout,
	})
	if err := disp.Check(); err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq serve: 拒绝启动（fail-closed）: %v\n", err)
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, MaxBacktestDepth: maxBacktestDepth,
		LedgerPath: ledgerPath, EnvPolicy: envsep.PolicyFromEnv(),
		UnifiedPath: laneqUnifiedWritePath(unifiedDB), Logf: logf,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq serve: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()

	// One serve process per queue: the local remaining budget is per-process,
	// and even with the persisted inflight reservations two tick loops could
	// otherwise probe the same free slot before either writes its reservation.
	lockPath := store.Path() + ".serve.lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq serve: 打开单实例锁 %s: %v\n", lockPath, err)
		os.Exit(1)
	}
	defer lockFile.Close()
	if ok, err := fslock.TryLock(lockFile, true); err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq serve: 获取单实例锁 %s: %v\n", lockPath, err)
		os.Exit(1)
	} else if !ok {
		fmt.Fprintf(os.Stderr, "bridge laneq serve: 已有进程持有单实例锁 %s\n", lockPath)
		os.Exit(2)
	}
	defer fslock.Unlock(lockFile)

	rt, used, err := loadRouterConfig(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载 router 配置 %s 失败: %v\n", used, err)
		os.Exit(1)
	}
	engine := &lanequeue.Engine{
		Store: store, Dispatcher: disp,
		Capacity: &lanequeue.RouterCapacity{Router: rt, Inflight: sched.LoadColabRuntimeState()},
		LeaseTTL: grantLease, DispatchedTTL: dispatchedTTL, RetryBackoff: retryBackoff,
		MaxAttempts: maxAttempts, MaxBatch: maxBatch,
		// Fail-open lane-inbox wake: done/blocked lane events mark a refill
		// trigger in Tick; a missing inbox dir only surfaces in tick errors.
		InboxWake: laneqInboxWatcher(inboxRoot, inboxWatermark, inboxDebounce),
	}
	if settleEnabled {
		// Settlement runs before the dispatched-TTL fallback and before the
		// pause switch: pause stops new dispatch, not evidence collection.
		engine.Settler = lanequeue.NewSettler(store, settleCfg)
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, "%s laneq: db=%s config=%s dispatch=%s interval=%s\n",
			time.Now().UTC().Format(time.RFC3339), store.Path(), used, disp.Endpoint(), interval)
	}
	if once {
		res, err := engine.Tick(context.Background())
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq serve: %v\n", err)
			os.Exit(1)
		}
		if jsonOut {
			writeJSON(os.Stdout, res)
		} else {
			fmt.Printf("tick: dispatched=%d requeued=%d failed=%d expired=%d reclaimed=%d recovered=%d free_slots=%d\n",
				len(res.Dispatched), res.Requeued, res.Failed, res.Expired, res.Reclaimed, res.Recovered, res.FreeSlots)
			if st := res.Settle; st != nil {
				fmt.Printf("settle: scanned=%d completed=%d failed=%d unknown=%d baseline=%d live=%d annotated=%d\n",
					st.Scanned, st.Completed, st.Failed, st.Unknown, st.Baseline, st.Live, st.Annotated)
				for _, d := range st.Details {
					fmt.Printf("  settle: %s %s %s tail=%s bytes=%d %s\n",
						d.TicketID, d.Outcome, d.Kind, dashOr(d.Tail), d.Bytes, d.Detail)
				}
			}
		}
		for _, msg := range res.Errors {
			logf("%s", msg)
		}
		if len(res.Errors) > 0 {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var healthStop func()
	if healthListen != "" {
		var err error
		healthStop, err = attachLaneqHealth(healthListen, interval, store, engine, quiet, logf)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge laneq serve: health listener %s: %v\n", healthListen, err)
			os.Exit(1)
		}
	}
	if u := laneqUnifiedWritePath(unifiedDB); u != "" {
		go runLedgerScanLoop(ctx, u, inboxRoot, interval, logf)
	}
	engine.Run(ctx, interval, logf)
	if healthStop != nil {
		healthStop()
	}
	laneqShutdownMarker("laneq serve")
}

// runLedgerScanLoop periodically ingests inbox events, refreshes transcript
// heartbeats, auto-settles completed turns and evaluates settled lanes.
// Fail-open: a broken/missing ledger only logs, never stops lane dispatch.
func runLedgerScanLoop(ctx context.Context, dbPath, inboxRoot string, interval time.Duration, logf func(string, ...any)) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	l, err := lanelledger.Open(ctx, lanelledger.Options{Path: dbPath, Role: "laneq-serve"})
	if err != nil {
		logf("lane-ledger scan disabled: %v", err)
		return
	}
	defer l.Close()
	scan := func() {
		res, err := l.Scan(ctx, lanelledger.ScanOptions{InboxRoot: inboxRoot})
		if err != nil {
			if ctx.Err() == nil {
				logf("lane-ledger scan error: %v", err)
			}
			return
		}
		if res.Transcripts.Stalled > 0 || res.SettledN > 0 || res.Evaluated > 0 || len(res.Errors) > 0 {
			logf("lane-ledger scan: live=%d stalled=%d settled=%d evaluated=%d errors=%d",
				res.Transcripts.Live, res.Transcripts.Stalled, res.SettledN, res.Evaluated, len(res.Errors))
		}
	}
	scan()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			scan()
		}
	}
}

// laneqInboxWatcher builds the serve-loop inbox watcher, or nil when the
// inbox root is explicitly empty (opt-out).
func laneqInboxWatcher(root, watermark string, debounce time.Duration) *laneinbox.Watcher {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	return laneinbox.New(laneinbox.Config{Root: root, WatermarkPath: watermark, Debounce: debounce})
}

// laneqInboxWake is the keeper-facing inbox-wake status query. The default
// (no -poll) is a read-only Peek: it never advances the persisted watermark,
// so polling status cannot consume a wake the serve loop has not emitted.
// Directory missing / watermark corrupt are reported in status.errors with
// exit code 0 (fail-open), mirroring bridge snapshot's degraded-sources rule.
// With -poll it runs one Poll (persisting watermark + pending debounce
// state), so repeated one-shot invocations still emit the wake once the
// quiet window measured from first discovery has elapsed.
func laneqInboxWake(rest []string, root, watermark string, debounce time.Duration, poll, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq inbox-wake [-poll] [-json] [-inbox-root DIR]")
		os.Exit(2)
	}
	w := laneinbox.New(laneinbox.Config{Root: root, WatermarkPath: watermark, Debounce: debounce})
	if poll {
		batch, st := w.Poll()
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "poll": true, "batch": batch, "status": st})
			return
		}
		fmt.Printf("woken=%v events=%d lanes=%s\n", batch.Woken, len(batch.Events), dashOr(strings.Join(batch.Lanes, ",")))
		for _, ev := range batch.Events {
			fmt.Printf("  wake: %s seq=%d kind=%s summary=%s\n", ev.LaneID, ev.Seq, ev.Kind, dashOr(ev.Summary))
		}
		laneqPrintInboxWakeStatus(st)
		return
	}
	st := w.Peek()
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "poll": false, "status": st})
		return
	}
	laneqPrintInboxWakeStatus(st)
}

func laneqPrintInboxWakeStatus(st laneinbox.Status) {
	fmt.Printf("inbox_root: %s available=%v baseline=%v debounce_ms=%d\n", st.Root, st.Available, st.Baseline, st.DebounceMS)
	fmt.Printf("watermark_path: %s last_poll_at_ms=%d last_wake_at_ms=%d\n", st.WatermarkPath, st.LastPollAtMS, st.LastWakeAtMS)
	for _, lane := range st.Lanes {
		fmt.Printf("lane %-24s max_seq=%d watermark=%d pending_wakes=%d\n", lane.LaneID, lane.MaxSeq, lane.Watermark, lane.PendingWakes)
	}
	if len(st.Lanes) == 0 {
		fmt.Println("lanes: (none)")
	}
	for _, ev := range st.Pending {
		fmt.Printf("pending: %s seq=%d kind=%s summary=%s\n", ev.LaneID, ev.Seq, ev.Kind, dashOr(ev.Summary))
	}
	for _, ev := range st.Recent {
		fmt.Printf("recent:  %s seq=%d kind=%s summary=%s\n", ev.LaneID, ev.Seq, ev.Kind, dashOr(ev.Summary))
	}
	for _, msg := range st.Errors {
		fmt.Printf("error: %s\n", msg)
	}
}

func laneqUnifiedWritePath(path string) string {
	if path == "" || !bridgedb.WriteEnabledFor("lane_queue") {
		return ""
	}
	return path
}

// laneqShutdownMarker is the single structured shutdown boundary marker for
// resident laneq roles; it is always emitted even with -quiet so supervisors
// and smoke logs can distinguish graceful shutdown from a crash.
func laneqShutdownMarker(role string) {
	fmt.Fprintf(os.Stderr, "%s %s: shutdown reason=shutdown\n", time.Now().UTC().Format(time.RFC3339), role)
}

func laneqLogf(quiet bool) func(format string, args ...any) {
	return func(format string, args ...any) {
		if quiet {
			return
		}
		fmt.Fprintf(os.Stderr, "%s laneq: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
}

// writeJSON is defined in tasks.go; laneq uses its indented output.

func dashOr(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// laneqDeadline is kept for table rendering tests and future JSON output.
func laneqDeadline(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func laneqDefaultCodegBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_LANE_SINK_CODEG_BASE_URL")); v != "" {
		return v
	}
	port := strings.TrimSpace(os.Getenv("CODEG_PORT"))
	if port == "" {
		port = "3080"
	}
	return "http://127.0.0.1:" + port + "/api"
}

func laneqSinkDefaultLedgerPath() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_LANE_SINK_LEDGER")); v != "" {
		return v
	}
	return laneqsink.DefaultLedgerPath("")
}

func laneqSink(listen, mode string, paused bool, ledger, models, tokenEnv, codegBase, codegTokenEnv string,
	codegTimeout, settle time.Duration, spawnTimeout, spawnPoll time.Duration,
	settingsCSV, promptRoot, lockRoot string, lockTTL time.Duration, modelLock, codegDB, transcriptDir string, quiet bool) {
	host, _, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		fmt.Fprintf(os.Stderr, "sink: invalid -sink-listen %q: %v\n", listen, err)
		os.Exit(2)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if strings.ToLower(host) != "localhost" && (ip == nil || !ip.IsLoopback()) {
		fmt.Fprintf(os.Stderr, "sink: -sink-listen must be loopback (127.0.0.1/[::1]/localhost), got %q\n", host)
		os.Exit(2)
	}
	var settings []string
	if strings.TrimSpace(settingsCSV) != "" {
		for _, p := range strings.Split(settingsCSV, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				settings = append(settings, p)
			}
		}
	}
	cfg := laneqsink.Config{
		Mode:               mode,
		TokenEnv:           tokenEnv,
		Paused:             paused,
		LedgerPath:         ledger,
		ModelsPath:         models,
		CodegBaseURL:       codegBase,
		CodegTokenEnv:      codegTokenEnv,
		CodegTimeout:       codegTimeout,
		SetModeSettle:      settle,
		SpawnVerifyTimeout: spawnTimeout,
		SpawnPollInterval:  spawnPoll,
		SettingsPaths:      settings,
		PromptRoot:         promptRoot,
		LockRoot:           lockRoot,
		ProjectLockTTL:     lockTTL,
		ModelLockPath:      modelLock,
		CodegDBPath:        codegDB,
		TranscriptDir:      transcriptDir,
	}
	if cfg.CodegBaseURL == "" {
		cfg.CodegBaseURL = laneqDefaultCodegBaseURL()
	}
	if cfg.LedgerPath == "" {
		cfg.LedgerPath = laneqSinkDefaultLedgerPath()
	}
	if cfg.LockRoot == "" {
		cfg.LockRoot = laneqsink.DefaultLockRoot()
	}
	if cfg.ModelLockPath == "" {
		cfg.ModelLockPath = filepath.Join(cfg.LockRoot, "bridge-laneq-model-settings.lock")
	}
	svc, err := laneqsink.New(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sink: %v\n", err)
		os.Exit(2)
	}
	srv := &http.Server{
		Addr:              listen,
		Handler:           svc,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sink: listen %s: %v\n", listen, err)
		os.Exit(1)
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, "laneq sink listening=%s mode=%s paused=%t ledger=%s\n", ln.Addr().String(), strings.ToLower(strings.TrimSpace(mode)), paused, cfg.LedgerPath)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "sink: serve: %v\n", err)
			os.Exit(1)
		}
		laneqShutdownMarker("laneq sink")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "sink: serve: %v\n", err)
			os.Exit(1)
		}
	}
}

func laneqSinkLog(rest []string, ledgerPath string, limit int, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq -sink-log-limit N [-json] sink-log")
		os.Exit(2)
	}
	path := ledgerPath
	if strings.TrimSpace(path) == "" {
		path = laneqSinkDefaultLedgerPath()
	}
	recs, err := laneqsink.ReadRecords(path, limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sink-log: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, recs)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tTIME\tDISPATCH\tMODE\tOUTCOME\tHTTP\tEXTERNAL\tPROJECT\tFOLDER\tMODEL\tLOCK\tSPAWN\tPROMPT_BYTES\tPROMPT_HEAD")
	for _, r := range recs {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%d\t%s/%s\t%s\t%t\t%d\t%s\n",
			r.Seq, r.Time, r.DispatchID, r.Mode, r.Outcome, r.HTTPStatus, dashOr(r.ExternalID),
			dashOr(r.Project), r.FolderID, r.Model.Provider, r.Model.Model, dashOr(r.LockResult),
			r.SpawnVerified, r.PromptBytes, sanitizeSinkCell(r.PromptHead))
	}
	_ = tw.Flush()
}

func sanitizeSinkCell(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	if len([]rune(s)) > 80 {
		s = string([]rune(s)[:80])
	}
	if s == "" {
		return "-"
	}
	return s
}

// envString reads a non-empty string environment override.
func envString(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// defaultSettleTranscriptsDir mirrors the dash/keepersnap transcript root:
// explicit CODEG_ACP_TRANSCRIPTS > ~/.local/share/codeg/acp-transcripts.
func defaultSettleTranscriptsDir() string {
	if v := strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS")); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
	}
	return "/tmp/acp-transcripts"
}
