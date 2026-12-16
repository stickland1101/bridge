package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/sched"
)

// cmdLaneq 是控制面的 lane 持久队列：
//
//	bridge laneq enqueue -dispatch-id ID -agent TYPE -dir DIR -prompt TEXT
//	bridge laneq list [-state queued] [-limit 30] [-json]
//	bridge laneq cancel <ticket|dispatch_id> [-reason TEXT]
//	bridge laneq complete <ticket|dispatch_id> [-detail TEXT]
//	bridge laneq pause [-pause-reason TEXT]
//	bridge laneq resume [-resume-reason TEXT]
//	bridge laneq serve [-once] [-interval 3s] [-dispatch-url URL]
//
// 队列只保存任务规格；会话由 Dispatcher 在派发时创建。serve 默认
// fail-closed：没配置 -dispatch-url/token 时拒绝启动，不会静默改成别的派发方式。
func cmdLaneq(args []string) {
	fs := flag.NewFlagSet("laneq", flag.ExitOnError)
	dbPath := fs.String("db", lanequeue.DefaultPath(), "SQLite 队列文件")
	ledgerPath := fs.String("ledger", dispatch.DefaultLedgerPath(), "dispatch 幂等账本 JSONL")
	maxDepth := fs.Int("max-depth", lanequeue.DefaultMaxDepth, "排队深度上限（默认 2×目标并发）")
	maxAttempts := fs.Int("max-attempts", lanequeue.DefaultMaxAttempts, "单票最大派发尝试次数")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	quiet := fs.Bool("quiet", false, "serve 时只输出错误")

	agentType := fs.String("agent", "", "enqueue: agent 类型（如 pi / claude_code）")
	workingDir := fs.String("dir", "", "enqueue: 工作目录")
	prompt := fs.String("prompt", "", "enqueue: 任务文本（<=1MiB；大任务请用 -prompt-file/-prompt-ref）")
	promptFile := fs.String("prompt-file", "", "enqueue: 从文件读取任务文本")
	promptRef := fs.String("prompt-ref", "", "enqueue: 任务书/票据引用（不内联正文）")
	dispatchID := fs.String("dispatch-id", "", "enqueue: 幂等键（必填）")
	model := fs.String("model", "", "enqueue: 模型名（可选）")
	priority := fs.Int("priority", 0, "enqueue: 优先级（越大越先）")
	estMB := fs.Int64("est-mb", 0, "enqueue: 预计内存 MB（可选）")
	requestedBackend := fs.String("backend", "", "enqueue: 指定后端（可选）")
	ttl := fs.Duration("ttl", lanequeue.DefaultTTL, "enqueue: 票据存活时间")
	deadline := fs.String("deadline", "", "enqueue: 绝对截止时间 RFC3339（优先于 -ttl）")
	state := fs.String("state", "", "list: 只看某个状态")
	limit := fs.Int("limit", 30, "list: 最多显示多少条（<=0 不限）")
	reason := fs.String("reason", "operator cancelled", "cancel: 取消原因")
	completeDetail := fs.String("detail", "operator completed", "complete: 完成说明")
	pauseReason := fs.String("pause-reason", "operator paused", "pause: 暂停原因")
	resumeReason := fs.String("resume-reason", "operator resumed", "resume: 恢复原因")

	interval := fs.Duration("interval", 3*time.Second, "serve: 派发 tick 间隔")
	once := fs.Bool("once", false, "serve: 只跑一个 tick 后退出")
	dispatchURL := fs.String("dispatch-url", strings.TrimSpace(os.Getenv("BRIDGE_LANE_DISPATCH_URL")), "serve: HTTP 派发端点（默认读 BRIDGE_LANE_DISPATCH_URL）")
	tokenEnv := fs.String("dispatch-token-env", "BRIDGE_LANE_DISPATCH_TOKEN", "serve: 存放 Bearer token 的环境变量名")
	dispatchTimeout := fs.Duration("dispatch-timeout", 15*time.Second, "serve: 单次派发 HTTP 超时")
	grantLease := fs.Duration("grant-lease", lanequeue.DefaultGrantLease, "serve: granted 票据租约")
	retryBackoff := fs.Duration("retry-backoff", lanequeue.DefaultRetryBackoff, "serve: 失败后的默认退避")
	maxBatch := fs.Int("max-batch", 64, "serve: 单 tick 最多派发多少票")
	dispatchedTTL := fs.Duration("dispatched-ttl", lanequeue.DefaultDispatchedTTL, "serve: dispatched 无回执超时后转 unknown")
	configPath := fs.String("config", defaultConfigPath(), "serve: backends.json 路径（router 健康探测）")

	flagArgs, rest := splitFlags(args, "json", "quiet", "once")
	fs.Parse(flagArgs)
	sub := "help"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "enqueue":
		laneqEnqueue(rest, *dbPath, *ledgerPath, *maxDepth, *agentType, *workingDir,
			*prompt, *promptFile, *promptRef, *dispatchID, *model, *priority, *estMB,
			*requestedBackend, *ttl, *deadline, *jsonOut)
	case "list":
		laneqList(rest, *dbPath, *ledgerPath, *maxDepth, *state, *limit, *jsonOut)
	case "cancel":
		laneqCancel(rest, *dbPath, *ledgerPath, *maxDepth, *reason, *jsonOut)
	case "complete":
		laneqComplete(rest, *dbPath, *ledgerPath, *maxDepth, *completeDetail, *jsonOut)
	case "pause":
		laneqPause(rest, *dbPath, *ledgerPath, *maxDepth, *pauseReason, *jsonOut)
	case "resume":
		laneqResume(rest, *dbPath, *ledgerPath, *maxDepth, *resumeReason, *jsonOut)
	case "serve":
		laneqServe(*dbPath, *ledgerPath, *maxDepth, *maxAttempts, *interval, *once,
			*dispatchURL, *tokenEnv, *dispatchTimeout, *grantLease, *dispatchedTTL,
			*retryBackoff, *maxBatch, *configPath, *jsonOut, *quiet)
	case "help", "-h", "--help":
		laneqUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "未知 laneq 子命令 %q\n", sub)
		laneqUsage(os.Stderr)
		os.Exit(2)
	}
}

func laneqUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge laneq <enqueue|list|cancel|complete|pause|resume|serve> [flags]

enqueue  -dispatch-id ID -agent TYPE -dir DIR [-prompt TEXT|-prompt-file F|-prompt-ref REF]
         [-model M] [-priority N] [-est-mb N] [-backend NAME] [-ttl 45m] [-deadline RFC3339]
list     [-state STATE] [-limit 30] [-json]
cancel   <ticket_id|dispatch_id> [-reason TEXT] [-json]
complete <ticket_id|dispatch_id> [-detail TEXT] [-json]
pause    [-pause-reason TEXT] [-json]   # 停止新派发（仍会过期/回收）
resume   [-resume-reason TEXT] [-json]  # 回滚暂停，下一 tick 恢复派发
serve    [-once] [-interval 3s] [-dispatch-url URL] [-dispatch-token-env ENV]
         [-config backends.json] [-max-depth 26] [-max-batch 64] [-dispatched-ttl 45m] [-json] [-quiet]

默认文件: `+lanequeue.DefaultPath()+`
派发 token 只从环境变量读取，不落盘、不打印。serve 默认 fail-closed：
没有端点或 token 时拒绝启动。队列满时 enqueue 以退出码 3 表示 429 语义。
`)
}

func laneqEnqueue(rest []string, dbPath, ledgerPath string, maxDepth int, agentType, workingDir,
	prompt, promptFile, promptRef, dispatchID, model string, priority int, estMB int64,
	requestedBackend string, ttl time.Duration, deadlineRaw string, jsonOut bool) {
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
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	ctx := context.Background()
	res, err := store.Enqueue(ctx, lanequeue.EnqueueRequest{
		DispatchID: dispatchID, AgentType: agentType, WorkingDir: workingDir,
		Prompt: prompt, PromptRef: strings.TrimSpace(promptRef), Model: model,
		Priority: priority, EstMB: estMB, RequestedBackend: requestedBackend,
		TTL: ttl, DeadlineMS: deadlineMS,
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
	fmt.Printf("db: %s\n", store.Path())
}

func laneqList(rest []string, dbPath, ledgerPath string, maxDepth int, state string, limit int, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq list [-state STATE] [-limit 30] [-json]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq list: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	ctx := context.Background()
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
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "path": store.Path(), "stats": stats, "tickets": tickets,
		})
		return
	}
	fmt.Printf("db: %s\n", store.Path())
	fmt.Printf("depth: %d/%d  queued=%d granted=%d dispatched=%d failed=%d unknown=%d expired=%d\n",
		stats.Depth, stats.MaxDepth, stats.Queued, stats.Granted, stats.Dispatched,
		stats.Failed, stats.Unknown, stats.Expired)
	if stats.Paused {
		fmt.Printf("paused: true reason=%s updated=%s\n", dashOr(stats.PauseReason), laneqDeadline(stats.PauseUpdatedMS))
	} else {
		fmt.Println("paused: false")
	}
	if len(tickets) == 0 {
		fmt.Println("暂无 lane 票据")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKET\tSTATE\tPRIO\tAGENT\tBACKEND\tATT\tDISPATCH_ID\tERROR")
	for _, t := range tickets {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%d\t%s\t%s\n",
			t.TicketID, t.State, t.Priority, t.AgentType, dashOr(t.Backend),
			t.Attempts, t.DispatchID, dashOr(t.LastError))
	}
	_ = tw.Flush()
}

func laneqCancel(rest []string, dbPath, ledgerPath string, maxDepth int, reason string, jsonOut bool) {
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq cancel <ticket_id|dispatch_id> [-reason TEXT]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath})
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

func laneqComplete(rest []string, dbPath, ledgerPath string, maxDepth int, detail string, jsonOut bool) {
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq complete <ticket_id|dispatch_id> [-detail TEXT]")
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath})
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

func laneqPause(rest []string, dbPath, ledgerPath string, maxDepth int, reason string, jsonOut bool) {
	laneqSetPaused(rest, dbPath, ledgerPath, maxDepth, true, reason, jsonOut)
}

func laneqResume(rest []string, dbPath, ledgerPath string, maxDepth int, reason string, jsonOut bool) {
	laneqSetPaused(rest, dbPath, ledgerPath, maxDepth, false, reason, jsonOut)
}

func laneqSetPaused(rest []string, dbPath, ledgerPath string, maxDepth int, paused bool, reason string, jsonOut bool) {
	cmd := "pause"
	if !paused {
		cmd = "resume"
	}
	if len(rest) > 0 {
		fmt.Fprintf(os.Stderr, "用法: bridge laneq %s [-%s-reason TEXT] [-json]\n", cmd, cmd)
		os.Exit(2)
	}
	store, err := lanequeue.Open(lanequeue.Options{Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq %s: %v\n", cmd, err)
		os.Exit(1)
	}
	defer store.Close()
	ctx := context.Background()
	var st lanequeue.PauseStatus
	if paused {
		st, err = store.Pause(ctx, reason)
	} else {
		st, err = store.Resume(ctx, reason)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge laneq %s: %v\n", cmd, err)
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "pause": st})
		return
	}
	fmt.Printf("%s: paused=%v", cmd, st.Paused)
	if st.Reason != "" {
		fmt.Printf(" reason=%s", st.Reason)
	}
	fmt.Println()
}

func laneqServe(dbPath, ledgerPath string, maxDepth, maxAttempts int, interval time.Duration, once bool,
	dispatchURL, tokenEnv string, dispatchTimeout, grantLease, dispatchedTTL, retryBackoff time.Duration,
	maxBatch int, configPath string, jsonOut, quiet bool) {
	store, err := lanequeue.Open(lanequeue.Options{
		Path: dbPath, MaxDepth: maxDepth, LedgerPath: ledgerPath,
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

	disp := lanequeue.NewHTTPDispatcher(lanequeue.HTTPConfig{
		URL: dispatchURL, TokenEnv: tokenEnv, Timeout: dispatchTimeout,
	})
	if err := disp.Check(); err != nil {
		// Fail closed before any ticket is claimed.
		fmt.Fprintf(os.Stderr, "bridge laneq serve: 拒绝启动（fail-closed）: %v\n", err)
		os.Exit(2)
	}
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
	}
	logf := func(format string, args ...any) {
		if quiet {
			return
		}
		fmt.Fprintf(os.Stderr, "%s laneq: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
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
			fmt.Printf("tick: paused=%v dispatched=%d requeued=%d failed=%d expired=%d reclaimed=%d recovered=%d free_slots=%d\n",
				res.Paused, len(res.Dispatched), res.Requeued, res.Failed, res.Expired, res.Reclaimed, res.Recovered, res.FreeSlots)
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
	engine.Run(ctx, interval, logf)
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
