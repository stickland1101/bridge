package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// cmdTasks 读取 trace 级任务历史（bridge exec / acp-remote 写入），并提供
// DB 任务状态机的读写/对账/PLAN 导出入口。
//
//	bridge tasks list  [-limit 20] [-json] [-tasks PATH]
//	bridge tasks show  <trace>     [-json] [-tasks PATH]
//	bridge tasks db <list|show|events|snapshot|create|enqueue|claim|start|transition|renew|reap|demote|reconcile|plan|export> ... [-db PATH] [-json]
func cmdTasks(args []string) {
	fs := flag.NewFlagSet("tasks", flag.ExitOnError)
	path := fs.String("tasks", tasklog.DefaultPath(), "任务历史 JSONL（off 表示无）")
	limit := fs.Int("limit", 20, "list 最多显示多少条（<=0 不限）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件（tasks db 子命令）")
	lane := fs.String("lane", "", "DB task lane_id")
	title := fs.String("title", "", "DB task 标题")
	owner := fs.String("owner", "", "claim owner（默认 env BRIDGE_TASK_OWNER/USER）")
	token := fs.String("token", "", "claim token（默认 env BRIDGE_TASK_TOKEN）")
	epoch := fs.Int64("epoch", 0, "claim epoch（默认 env BRIDGE_TASK_EPOCH）")
	ttl := fs.Duration("ttl", 45*time.Minute, "claim 租约 TTL")
	sla := fs.Duration("sla", 0, "新建任务 SLA deadline 时长（0=不设置）")
	to := fs.String("to", "", "transition 目标状态 / demote 目标 background|attachment")
	reason := fs.String("reason", "", "事件/降格原因")
	state := fs.String("state", "", "list/plan 过滤状态 / create 初始状态")
	out := fs.String("out", "", "plan 输出文件（空/- 为 stdout）")
	openOnly := fs.Bool("open", false, "plan 只导出未 done 任务")
	category := fs.String("category", "", "admission 类别 cred|infrastructure|project")
	priority := fs.Int64("priority", 0, "admission 优先级（越大越先）")
	readyAt := fs.Int64("ready-at", 0, "admission 就绪时间（unix ms，0=立即）")
	dependsOn := fs.String("depends-on", "", "admission 依赖 task_id（逗号分隔，全部 done 才就绪）")
	blocked := fs.Bool("blocked", false, "admission 标记 blocked")
	metadata := fs.String("metadata", "", "create 额外 metadata JSON")
	mode := fs.String("mode", "shadow", "admission 模式 shadow|claim")
	key := fs.String("key", "", "admission round 幂等 key（claim 必填）")
	since := fs.Int64("since", 0, "admission diff 起始 unix ms（0=全部）")
	// 允许 flags 出现在子命令前后（tasks list -limit 2 与 tasks -limit 2 list）。
	flagArgs, rest := splitFlags(args, "json", "open", "blocked")
	fs.Parse(flagArgs)
	dbExplicit := false
	limitExplicit := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "db" {
			dbExplicit = true
		}
		if fl.Name == "limit" {
			limitExplicit = true
		}
	})
	sub := "list"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	dbFlags := taskDBFlags{
		db: *dbPath, lane: *lane, title: *title, owner: *owner, token: *token,
		epoch: *epoch, ttl: *ttl, sla: *sla, to: *to, reason: *reason,
		state: *state, out: *out, openOnly: *openOnly, jsonOut: *jsonOut, limit: *limit, limitExplicit: limitExplicit,
		category: *category, priority: *priority, readyAt: *readyAt, dependsOn: *dependsOn,
		blocked: *blocked, metadata: *metadata, mode: *mode, key: *key, since: *since,
	}
	dbActions := map[string]bool{
		"state": true, "events": true, "snapshot": true, "create": true, "enqueue": true,
		"claim": true, "start": true, "transition": true, "settle": true, "merge": true,
		"deploy": true, "deployed": true, "canary": true, "done": true, "renew": true,
		"reap": true, "demote": true, "reconcile": true, "plan": true, "export": true,
		"export-plan": true, "admit": true, "admission": true,
		"admit-log": true, "admission-log": true, "admit-replay": true,
		"admission-replay": true, "admit-diff": true, "admission-diff": true,
	}
	if sub == "db" || dbActions[sub] {
		if sub == "db" {
			if len(rest) == 0 {
				fmt.Fprintln(os.Stderr, "用法: bridge tasks db <list|show|events|snapshot|create|enqueue|claim|start|transition|settle|merge|deploy|canary|done|renew|reap|demote|reconcile|plan|export|admit|admit-log|admit-replay|admit-diff> ...")
				os.Exit(2)
			}
			action := rest[0]
			rest = rest[1:]
			runTasksDBSub(action, rest, dbFlags)
			return
		}
		if sub == "export-plan" {
			sub = "plan"
		}
		runTasksDBSub(sub, rest, dbFlags)
		return
	}
	if dbExplicit && (sub == "list" || sub == "show") {
		runTasksDBSub(sub, rest, dbFlags)
		return
	}
	tlPath := *path
	if tlPath == "off" || tlPath == "0" {
		fmt.Fprintln(os.Stderr, "任务历史已关闭（-tasks off）")
		return
	}
	switch sub {
	case "list":
		recs, err := tasklog.Read(tlPath, *limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge tasks: %v\n", err)
			os.Exit(1)
		}
		if *jsonOut {
			writeJSON(os.Stdout, recs)
			return
		}
		writeTasks(os.Stdout, recs)
	case "show":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "用法: bridge tasks show <trace> [-json]")
			os.Exit(2)
		}
		recs, err := tasklog.Read(tlPath, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge tasks: %v\n", err)
			os.Exit(1)
		}
		rec, ok := findTask(recs, rest[0])
		if !ok {
			fmt.Fprintf(os.Stderr, "没有 trace=%s 的任务记录\n", rest[0])
			os.Exit(1)
		}
		if *jsonOut {
			writeJSON(os.Stdout, rec)
			return
		}
		writeTaskDetail(os.Stdout, rec)
	default:
		fmt.Fprintln(os.Stderr, "用法: bridge tasks list|show <trace> [-limit N] [-json] [-tasks PATH] | bridge tasks db <list|show|events|snapshot|create|enqueue|claim|start|transition|settle|merge|deploy|canary|done|renew|reap|demote|reconcile|plan|export> ... [-db PATH]")
		os.Exit(2)
	}
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// writeTasks 打印任务列表。只输出已知字段，不打印完整 argv/环境变量。
func writeTasks(w io.Writer, recs []tasklog.Record) {
	if len(recs) == 0 {
		fmt.Fprintln(w, "暂无任务记录")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STARTED\tTRACE\tKIND\tMODE\tBACKEND\tCODE\tDUR\tPID\tPEAK_MB\tTARGET\tERROR")
	for _, r := range recs {
		target := r.Argv0
		if target == "" {
			target = r.Adapter
		}
		errText := r.ErrorCode
		if errText == "" && r.Error != "" {
			errText = trimTaskText(r.Error, 40)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			fmtTaskTime(r.StartedAt), r.Trace, r.Kind, r.Mode, r.Backend,
			optExit(r), optDur(r.DurMS), optInt(r.RemotePID),
			optInt64(r.PeakRSSMB), target, errText)
	}
	_ = tw.Flush()
}

func writeTaskDetail(w io.Writer, r tasklog.Record) {
	rows := [][2]string{
		{"trace", r.Trace}, {"kind", r.Kind}, {"phase", r.Phase},
		{"agent", r.Agent}, {"mode", r.Mode}, {"backend", r.Backend},
		{"reason", r.Reason}, {"cwd", r.Cwd}, {"argv0/adapter", firstNonEmptyStr(r.Argv0, r.Adapter)},
		{"est_mb", optInt64(r.EstMB)}, {"lease_remaining_s", optInt64(r.LeaseRemainingS)},
		{"queued_ms", optInt64(r.QueuedMS)}, {"started_at", fmtTaskTime(r.StartedAt)},
		{"ended_at", fmtTaskTime(r.EndedAt)}, {"dur_ms", optInt64(r.DurMS)},
		{"exit_code", optInt(r.ExitCode)}, {"error_code", r.ErrorCode},
		{"error", r.Error}, {"stderr_tail", r.StderrTail}, {"remote_pid", optInt(r.RemotePID)},
		{"peak_rss_mb", optInt64(r.PeakRSSMB)}, {"fallback_from", r.FallbackFrom},
		// A-v1 收据复用相位：Phase receipt-reuse 时这两行说明复用了哪份完成。
		{"dispatch_id", r.DispatchID}, {"receipt_id", r.ReceiptID},
	}
	for _, row := range rows {
		if strings.TrimSpace(row[1]) == "" || row[1] == "-" {
			continue
		}
		fmt.Fprintf(w, "%-18s %s\n", row[0], row[1])
	}
	if r.Phase == "receipt-reuse" {
		fmt.Fprintln(w, "收据复用：本次运行未启动 agent，直接复用了已有完成收据。")
	}
}

func findTask(recs []tasklog.Record, trace string) (tasklog.Record, bool) {
	for _, r := range recs {
		if r.Trace == trace {
			return r, true
		}
	}
	return tasklog.Record{}, false
}

func fmtTaskTime(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return time.UnixMilli(ms).Format("01-02 15:04:05")
}

func optExit(r tasklog.Record) string {
	if r.Phase == "end" || r.EndedAt > 0 || r.DurMS > 0 {
		return fmt.Sprint(r.ExitCode)
	}
	return "-"
}

func optInt(v int) string {
	if v == 0 {
		return "-"
	}
	return fmt.Sprint(v)
}

func optInt64(v int64) string {
	if v == 0 {
		return "-"
	}
	return fmt.Sprint(v)
}

func optDur(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}

func trimTaskText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// dispatchStatus 是 bridge dispatch show 的展示结构。
type dispatchStatus struct {
	DispatchID   string            `json:"dispatch_id"`
	ExecutionRef string            `json:"execution_ref"`
	Status       string            `json:"status"` // completed | running | abandoned | ended-no-receipt | unknown
	Receipt      *dispatch.Receipt `json:"receipt,omitempty"`
	Events       []dispatch.Event  `json:"events"`
}

// dispatchState 由 ledger 事件 + 收据判定 dispatch 状态。
// 终结认 receipt/abandoned/settled 行；started 之后出现 turn_end 且无收据
// 说明会话已结束但未完成（rejected/error），不是 running。
func dispatchState(events []dispatch.Event, rcpt *dispatch.Receipt) string {
	if rcpt != nil {
		return "completed"
	}
	for _, e := range events {
		if e.Kind == dispatch.KindAbandoned {
			return "abandoned"
		}
	}
	lastStarted := -1
	for i, e := range events {
		if e.Kind == dispatch.KindStarted {
			lastStarted = i
		}
	}
	if lastStarted < 0 {
		if len(events) > 0 {
			return "ended-no-receipt"
		}
		return "unknown"
	}
	for _, e := range events[lastStarted+1:] {
		switch e.Kind {
		case dispatch.KindSettled:
			return "settled"
		case dispatch.KindTurnEnd:
			return "ended-no-receipt"
		}
	}
	return "running"
}

// cmdDispatch 读 ledger + 收据，纯展示，不写任何东西。
//
//	bridge dispatch show <dispatch_id> [-json] [-ledger PATH] [-receipts PATH]
func cmdDispatch(args []string) {
	fs := flag.NewFlagSet("dispatch", flag.ExitOnError)
	ledgerPath := fs.String("ledger", dispatch.DefaultLedgerPath(), "派发 ledger JSONL")
	receiptsPath := fs.String("receipts", dispatch.DefaultReceiptsPath(), "收据 JSONL")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	flagArgs, rest := splitFlags(args, "json")
	fs.Parse(flagArgs)
	if len(rest) == 0 || rest[0] != "show" {
		fmt.Fprintln(os.Stderr, "用法: bridge dispatch show <dispatch_id> [-json]")
		os.Exit(2)
	}
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "用法: bridge dispatch show <dispatch_id> [-json]")
		os.Exit(2)
	}
	id := dispatch.CleanDispatchID(rest[1])
	if id == "" {
		fmt.Fprintf(os.Stderr, "dispatch_id 不合法: %q\n", rest[1])
		os.Exit(2)
	}
	events, err := dispatch.ReadEvents(*ledgerPath, id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dispatch: %v\n", err)
		os.Exit(1)
	}
	rcpt, _ := dispatch.LookupReceipt(*receiptsPath, id)
	st := dispatchStatus{
		DispatchID: id, ExecutionRef: dispatch.ExecutionRef(id),
		Status: dispatchState(events, rcpt), Receipt: rcpt, Events: events,
	}
	if *jsonOut {
		writeJSON(os.Stdout, st)
		return
	}
	if st.Status == "unknown" {
		fmt.Fprintf(os.Stderr, "没有 dispatch_id=%s 的派发记录\n", id)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stdout, "dispatch_id    %s\n", st.DispatchID)
	fmt.Fprintf(os.Stdout, "execution_ref  %s\n", st.ExecutionRef)
	fmt.Fprintf(os.Stdout, "status         %s\n", st.Status)
	if rcpt != nil {
		fmt.Fprintf(os.Stdout, "receipt_id     %s\n", rcpt.ReceiptID)
		fmt.Fprintf(os.Stdout, "receipt_turn   %d\n", rcpt.Turn)
		fmt.Fprintf(os.Stdout, "receipt_lines  %d\n", rcpt.TranscriptLines)
		fmt.Fprintf(os.Stdout, "transcript     %s\n", rcpt.TranscriptPath)
		fmt.Fprintf(os.Stdout, "completed_at   %s\n", fmtTaskTime(rcpt.CompletedAtMS))
	}
	if len(events) == 0 {
		fmt.Fprintln(os.Stdout, "暂无 ledger 事件")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tTIME\tKIND\tTRACE\tATTEMPT\tDETAIL")
	for _, e := range events {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
			e.Seq, fmtTaskTime(e.TsMS), e.Kind, e.Trace, optInt(e.Attempt), trimTaskText(e.Detail, 80))
	}
	_ = tw.Flush()
}
