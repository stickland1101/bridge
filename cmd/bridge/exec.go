package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/agentenv"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/procsample"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

func cmdExec(args []string) {
	f := parseExecFlags(args)
	s := newExecSession(f)
	defer s.cancel()

	s.preflight()
	s.waitForTargets()

	if f.why {
		s.printWhy()
		return
	}
	if len(f.argv) == 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge exec [flags] -- <cmd> [args...]")
		os.Exit(2)
	}

	s.startRecord()
	if len(s.targets) == 0 {
		reason := s.chosen.RejectedText()
		if reason == "" {
			reason = "没有候选后端"
		}
		s.endTask(1, reason, remoteStats{}, time.Since(s.submitAt))
		fmt.Fprintf(os.Stderr, "bridge exec: 无可用后端：%s (trace=%s)\n", reason, s.traceID)
		os.Exit(1)
	}
	if f.verbose {
		fmt.Fprintf(os.Stderr, "[bridge] preflight trace=%s backend=%s reason=%s est_mb=%d\n",
			s.traceID, s.targets[0].Backend.Name, s.targets[0].Reason, s.estMB)
	}
	s.dispatch()
}

// execFlags 是 bridge exec 的命令行参数。
type execFlags struct {
	cwd, cfg, backend, agent, trace, tasks string
	timeout                                int
	estMB                                  int64
	remoteOnly, fallback, why, verbose     bool
	routerLog                              bool
	waitMax, queueDeadline                 time.Duration
	queuePriority                          int
	argv                                   []string
}

func parseExecFlags(args []string) execFlags {
	fs := flag.NewFlagSet("exec", flag.ExitOnError)
	cwd := fs.String("cwd", "", "远端工作目录（默认取本地当前目录）")
	timeout := fs.Int("timeout", 0, "超时秒数，0 表示用服务端默认")
	cfg := fs.String("config", "", "后端配置文件")
	backend := fs.String("backend", "", "指定后端名；auto 或空=合并候选按 resident>colab>kaggle 选择")
	agent := fs.String("agent", "", "按 agent 能力选端并估算内存（pi/claude）")
	estMB := fs.Int64("est-mb", 0, "远端进程预估常驻内存 MB（0=按 -agent 策略值）")
	remoteOnly := fs.Bool("remote", false, "只选远端后端（排除 local）")
	fallback := fs.Bool("fallback", false, "显式 -backend 不可用或 503 时改选其它后端")
	why := fs.Bool("why", false, "只打印预检结论，不执行")
	waitMax := fs.Duration("wait", 0, "无可用后端时最多排队等待多久（0=不等待）")
	queuePriority := fs.Int("queue-priority", 0, "排队优先级（越大越先；同优先级先到先得）")
	queueDeadline := fs.Duration("queue-deadline", 0, "排队截止时间（从提交起算；0=只用 -wait）")
	verbose := fs.Bool("v", false, "打印预检/回退过程")
	routerLog := fs.Bool("router-log", envBool("BRIDGE_EXEC_ROUTER_LOG", true), "把 router 告警打到 stderr（env BRIDGE_EXEC_ROUTER_LOG；false=逃生静默）")
	trace := fs.String("trace", "", "trace id（默认随机生成，用于把控制面与远端日志对上）")
	tasks := fs.String("tasks", tasklog.DefaultPath(), "任务历史 JSONL（off=关闭）")
	fs.Parse(args)

	f := execFlags{
		cwd: *cwd, cfg: *cfg, backend: *backend, agent: *agent,
		trace: *trace, tasks: *tasks, timeout: *timeout, estMB: *estMB,
		remoteOnly: *remoteOnly, fallback: *fallback, why: *why, verbose: *verbose,
		routerLog: *routerLog,
		waitMax:   *waitMax, queueDeadline: *queueDeadline, queuePriority: *queuePriority,
		argv: fs.Args(),
	}
	if f.cwd == "" {
		c, err := os.Getwd()
		if err != nil {
			// 取不到 cwd 时不静默用空串：filepath.Clean("") 会变成 "."，
			// 但调用方看到的仍是“用户没传 -cwd”，排障会走错方向。
			fmt.Fprintf(os.Stderr, "[bridge] 取当前目录失败：%v（cwd 降级为 .）\n", err)
			c = "."
		}
		f.cwd = c
	}
	f.cwd = filepath.Clean(f.cwd)
	return f
}

// execSession 是 cmdExec 一次执行的共享状态：预检、排队、-why、派发
// 各阶段按顺序读它、往 rec 里写任务记录。
type execSession struct {
	f        execFlags
	rt       *router.Router
	localCwd string // 映射前的本地 cwd（本地执行用）
	cwd      string // 映射后的远端 cwd
	ctx      context.Context
	cancel   context.CancelFunc
	submitAt time.Time
	tlPath   string
	traceID  string
	estMB    int64
	lane     string
	policy   sched.Policy
	mgr      *sched.Manager
	opts     preflight.Options
	targets  []preflight.Target
	chosen   preflight.Plan
	rec      tasklog.Record
}

func newExecSession(f execFlags) *execSession {
	s := &execSession{f: f}
	// 先接 router 日志再加载配置：BACKEND-NAME-CONFLICT 等告警发生在 Load 内。
	installExecRouterLog(f.routerLog, os.Stderr)
	s.rt = mustRouter(f.cfg)
	// 与 shim 保持一致：本地路径先映射成远端路径再提交。
	s.localCwd = f.cwd
	s.cwd = pathmap.Map(s.localCwd, s.rt.Config().PathMap)
	s.ctx, s.cancel = context.WithTimeout(context.Background(), 2*time.Hour)

	s.submitAt = time.Now()
	s.tlPath = strings.TrimSpace(f.tasks)
	if s.tlPath == "off" || s.tlPath == "0" {
		s.tlPath = ""
	}
	s.traceID = f.trace
	if s.traceID == "" {
		s.traceID = preflight.NewTraceID()
	}
	if s.f.agent == "" {
		s.f.agent = agentFromArgv(f.argv)
	}
	s.policy = loadExecPolicy()
	s.estMB = f.estMB
	// MEM-1 声明通道：BRIDGE_EST_MB 声明 est_mb（低于显式 -est-mb，高于策略默认）。
	if s.estMB <= 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("BRIDGE_EST_MB")), 10, 64); err == nil && v > 0 {
			s.estMB = v
		}
	}
	if s.estMB <= 0 && s.f.agent != "" {
		s.estMB = s.policy.RemoteCost(s.f.agent)
	}
	s.lane = strings.TrimSpace(os.Getenv("BRIDGE_LANE"))
	s.mgr = sched.NewManager(s.policy, sched.OpenStore(""))
	s.opts = preflight.Options{
		Want: s.f.backend, NeedSession: false, Agent: s.f.agent,
		EstMB: s.estMB, Lane: s.lane, RemoteOnly: s.f.remoteOnly,
		Routing: &s.policy.Routing,
	}
	return s
}

// appendTask 追加一条任务记录（tasks=off 时不写）。
func (s *execSession) appendTask(rec tasklog.Record) {
	if s.tlPath != "" {
		_ = tasklog.Append(s.tlPath, rec)
	}
}

// endTask 把 rec 写成结束态并追加。
//
// 失败任务必须带稳定 error_code，且保留脱敏限长后的 stderr 尾部：本地/远端
// 命令只往 stderr 报错（如 model 503 / PATH 缺二进制）而退出码为 0 或错误
// 文本只有 "exit status 1" 时，控制面与 bridge tasks 仍能定位原因。
func (s *execSession) endTask(code int, errText string, st remoteStats, dur time.Duration) {
	if strings.TrimSpace(errText) == "" && st.StartErr != "" {
		errText = st.StartErr
	}
	errCode := strings.TrimSpace(st.ErrorCode)
	if errCode == "" && code != 0 {
		detail := strings.TrimSpace(st.StderrTail + "\n" + errText)
		errCode = sessionclient.ClassifyExitError(code, detail)
	}
	s.rec.Phase = "end"
	s.rec.EndedAt = tasklog.NowMS()
	s.rec.DurMS = dur.Milliseconds()
	s.rec.ExitCode = code
	s.rec.Error = errText
	s.rec.ErrorCode = errCode
	s.rec.StderrTail = st.StderrTail
	s.rec.RemotePID = st.PID
	s.rec.PeakRSSMB = st.PeakRSSMB
	s.rec.Truncated = st.Truncated
	s.appendTask(s.rec)
	if code != 0 || errCode != "" {
		fmt.Fprintf(os.Stderr, "[bridge] EXEC-END trace=%s error_code=%s exit=%d stderr=%s\n",
			s.traceID, valueOr(errCode, "-"), code,
			strings.TrimSpace(tasklog.RedactSecrets(st.StderrTail)))
	}
}

// startAttempt 在换端时清掉上一跳的错误/进程字段，避免 Read 合并后
// 把“上一个后端的失败”挂到最终成功的记录上。
func (s *execSession) startAttempt(t preflight.Target, fallbackFrom string) {
	s.rec.Phase = "start"
	s.rec.FallbackFrom = fallbackFrom
	setTaskTarget(&s.rec, t)
	s.rec.ExitCode = 0
	s.rec.Error = ""
	s.rec.ErrorCode = ""
	s.rec.StderrTail = ""
	s.rec.RemotePID = 0
	s.rec.PeakRSSMB = 0
	s.rec.Truncated = false
	s.rec.EndedAt = 0
	s.rec.DurMS = 0
	s.appendTask(s.rec)
}

// preflight 做首次预检。显式 -backend 先钉住它；-fallback 才允许换端。
func (s *execSession) preflight() {
	targets, chosen, err := execTargets(s.ctx, s.rt, s.mgr, s.opts, s.f.backend, s.f.fallback)
	s.targets, s.chosen = targets, chosen
	if err != nil {
		s.appendTask(tasklog.Record{
			Phase: "end", Trace: s.traceID, Kind: "exec", Agent: s.f.agent,
			Cwd: s.cwd, EstMB: s.estMB, StartedAt: s.submitAt.UnixMilli(),
			EndedAt: tasklog.NowMS(), ExitCode: 1, Error: err.Error(),
			ErrorCode: sessionclient.ClassifyExitError(1, err.Error()),
		})
		fmt.Fprintf(os.Stderr, "bridge exec: %v (trace=%s)\n", err, s.traceID)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "[bridge] %s\n", s.chosen.DecisionLine(s.traceID))
	for _, line := range s.chosen.DynamicLines() {
		fmt.Fprintf(os.Stderr, "[bridge] %s\n", line)
	}
	if s.f.backend != "" && !chosen.OK() && len(targets) > 0 && !s.f.why {
		fmt.Fprintf(os.Stderr, "[bridge] %s 不可用：%s；回退 %s (trace=%s)\n",
			s.f.backend, chosen.Rejected[s.f.backend], targets[0].Backend.Name, s.traceID)
	}
}

// waitForTargets 实现 -wait：没有可用目标时进入跨进程 FIFO 队列。
// 只有队首可以跑预检，避免多个等待者每 2s 一起抢刚释放的槽位。
func (s *execSession) waitForTargets() {
	if len(s.targets) != 0 || s.f.waitMax <= 0 || s.f.why {
		return
	}
	reason := s.chosen.RejectedText()
	if reason == "" {
		reason = "没有候选后端"
	}
	queue := taskqueue.Open("")
	waitFor := s.f.waitMax
	if s.f.queueDeadline > 0 && s.f.queueDeadline < waitFor {
		waitFor = s.f.queueDeadline
	}
	ticket := taskqueue.Ticket{
		ID: s.traceID, PID: os.Getpid(), StartTicks: taskqueue.SelfStartTicks(),
		EstMB: s.estMB, Want: s.f.backend, Agent: s.f.agent,
		Priority: s.f.queuePriority,
	}
	if s.f.queueDeadline > 0 {
		ticket.DeadlineMS = time.Now().Add(s.f.queueDeadline).UnixMilli()
	}
	queued := false
	if _, qerr := queue.Enqueue(ticket); qerr != nil {
		fmt.Fprintf(os.Stderr, "[bridge] 排队 trace=%s：队列不可用（%v），退化为独立轮询；%s；最多等 %s\n",
			s.traceID, qerr, reason, waitFor.String())
	} else {
		queued = true
		fmt.Fprintf(os.Stderr, "[bridge] 排队 trace=%s：%s；最多等 %s（priority=%d）\n",
			s.traceID, reason, waitFor.String(), s.f.queuePriority)
	}
	deadline := time.Now().Add(waitFor)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	lastPos := -2
	for len(s.targets) == 0 && time.Now().Before(deadline) {
		select {
		case <-s.ctx.Done():
		case <-tick.C:
		}
		if s.ctx.Err() != nil {
			break
		}
		if queued {
			head, pos, total, herr := queue.Head(s.traceID)
			if herr != nil {
				// 票据被回收（损坏重建/PID 判定抖动）：重新入队，保持 ID。
				if _, e := queue.Enqueue(ticket); e != nil {
					queued = false
				}
				continue
			}
			if !head {
				if pos != lastPos {
					lastPos = pos
					fmt.Fprintf(os.Stderr, "[bridge] 排队 trace=%s：前面还有 %d 个（共 %d）\n",
						s.traceID, pos, total)
				}
				continue
			}
			lastPos = -1
		}
		targets, chosen, err := execTargets(s.ctx, s.rt, s.mgr, s.opts, s.f.backend, s.f.fallback)
		if err != nil {
			continue
		}
		s.targets, s.chosen = targets, chosen
		if len(targets) > 0 && queued {
			_ = queue.Leave(s.traceID)
		}
	}
	if queued && len(s.targets) == 0 {
		_ = queue.Leave(s.traceID)
	}
	if len(s.targets) > 0 {
		fmt.Fprintf(os.Stderr, "[bridge] %s\n", s.chosen.DecisionLine(s.traceID))
		for _, line := range s.chosen.DynamicLines() {
			fmt.Fprintf(os.Stderr, "[bridge] %s\n", line)
		}
		fmt.Fprintf(os.Stderr, "[bridge] 排队结束 trace=%s：backend=%s reason=%s\n",
			s.traceID, s.targets[0].Backend.Name, s.targets[0].Reason)
	}
}

// printWhy 实现 -why：只打印预检结论，不执行。
func (s *execSession) printWhy() {
	disp, reason := s.chosen.Target, s.chosen.Target.Reason
	if disp.Backend.Name == "" && len(s.targets) > 0 {
		// 显式后端不可用但 -fallback 找到了替代：展示真正会被执行的目标，
		// 而不是 "backend=- reason=-"。
		disp = s.targets[0]
		reason = "fallback: " + disp.Reason
	}
	fmt.Printf("trace=%s backend=%s tier=%s reason=%s\n", s.traceID, valueOr(disp.Backend.Name, "-"), valueOr(disp.RuntimeTier, "-"), valueOr(reason, "-"))
	if disp.Backend.Name != "" && disp.RemainingS >= 0 {
		fmt.Printf("lease_remaining_s=%d\n", disp.RemainingS)
	} else if disp.Lease.ID != "" {
		fmt.Printf("lease=%s status=%s\n", disp.Lease.ID, disp.Lease.Status)
	}
	names := make([]string, 0, len(s.targets))
	for _, t := range s.targets {
		names = append(names, t.Backend.Name)
	}
	fmt.Printf("order=%s\n", strings.Join(names, ","))
	if rej := s.chosen.RejectedTextWithCodes(); rej != "" {
		fmt.Printf("rejected=%s\n", rej)
	}
}

// startRecord 从提交开始记一条任务生命周期记录（只记 basename，不记完整 argv）。
func (s *execSession) startRecord() {
	s.rec = tasklog.Record{
		Phase: "start", Trace: s.traceID, Kind: "exec", Agent: s.f.agent,
		Cwd: s.cwd, EstMB: s.estMB, StartedAt: tasklog.NowMS(),
		QueuedMS: time.Since(s.submitAt).Milliseconds(),
	}
	if len(s.f.argv) > 0 {
		s.rec.Argv0 = filepath.Base(s.f.argv[0])
	}
	if len(s.targets) > 0 {
		setTaskTarget(&s.rec, s.targets[0])
	}
	if len(s.chosen.RejectedCode) > 0 {
		s.rec.RejectedCode = s.chosen.RejectedCode
	}
	s.appendTask(s.rec)
}

// dispatch 按预检顺序逐个尝试后端：本地直接跑，远端走 client.Exec；
// 只有“还没产生任何输出、且错误是连接/503 类”才能换端，已经跑了一半
// 再重试会重复副作用。
func (s *execSession) dispatch() {
	prevBackend := ""
	for i, tgt := range s.targets {
		b := tgt.Backend
		if i > 0 {
			s.startAttempt(tgt, prevBackend)
		}
		prevBackend = b.Name
		if b.Local {
			// 本地执行原本无 cwd 限制（runLocalExec 直接 chdir）。按
			// backends.json 的 allowed_roots[<local 后端>] 白名单收紧：
			// 未配置时 fail-open（保持旧行为），配置后白名单外一律拒绝。
			if !s.rt.CwdFits(b, s.localCwd) {
				msg := fmt.Sprintf("本地 cwd %q 不在后端 %q 的 allowed_roots 白名单内，拒绝执行",
					s.localCwd, b.Name)
				s.endTask(1, msg, remoteStats{}, 0)
				fmt.Fprintf(os.Stderr, "bridge exec: %s (trace=%s)\n", msg, s.traceID)
				os.Exit(1)
			}
			t0 := time.Now()
			code, st := runLocalExecObserved(s.ctx, s.f.argv, s.localCwd, s.f.timeout, s.traceID)
			s.endTask(code, "", st, time.Since(t0))
			os.Exit(code)
		}
		c := client.New(b)
		t0 := time.Now()
		// 暂时性启动失败（执行端 workspace 属主抖动 → chdir EACCES、fd 用光……）
		// 在这里也值得等一会儿：一次抖动就让任务失败、再由上层重投，比等
		// 一分钟（属主自愈 cron 周期）代价更高。只在"远端还没产生任何输出"
		// 时重试，避免重复副作用。
		code, werr, wrote, st := execRemoteWithStartRetry(s.ctx, c, client.ExecReq{
			Argv:     s.f.argv,
			Cwd:      s.cwd,
			Env:      traceEnv(s.traceID),
			TimeoutS: s.f.timeout,
			Trace:    s.traceID,
		}, s.f.verbose, s.traceID, b.Name)
		if werr == nil {
			if code != 0 && sched.IsOverflowFailure("", code, "", "") {
				s.mgr.NoteRemoteFailureFor(b.Name, bridgeTargetInstanceID(tgt),
					fmt.Sprintf("exit_code=%d memory_overflow", code))
			} else if isColabTarget(b, tgt.Health) {
				s.mgr.NoteRemoteSuccess(b.Name)
			}
			dur := time.Duration(st.DurMS) * time.Millisecond
			if dur <= 0 {
				dur = time.Since(t0)
			}
			s.endTask(code, "", st, dur)
			os.Exit(code)
		}
		if isColabTarget(b, tgt.Health) || sched.IsOverflowFailure(werr.Error(), code, "", "") {
			reason := werr.Error()
			if sched.IsOverflowFailure(werr.Error(), code, "", "") && !strings.Contains(reason, "137") {
				reason = fmt.Sprintf("exit_code=%d %s", code, reason)
			}
			s.mgr.NoteRemoteFailureFor(b.Name, bridgeTargetInstanceID(tgt), reason)
		}
		if !wrote && preflight.Retryable(werr) && i < len(s.targets)-1 {
			s.endTask(codeOr1(code), werr.Error(), st, time.Since(t0))
			fmt.Fprintf(os.Stderr, "[bridge] %s 不可用（%v）；换下一个后端 (trace=%s)\n",
				b.Name, werr, s.traceID)
			continue
		}
		s.endTask(codeOr1(code), werr.Error(), st, time.Since(t0))
		fmt.Fprintf(os.Stderr, "bridge exec: %v (trace=%s backend=%s)\n", werr, s.traceID, b.Name)
		os.Exit(1)
	}
	s.endTask(1, "所有后端均不可用", remoteStats{}, time.Since(s.submitAt))
	fmt.Fprintf(os.Stderr, "bridge exec: 所有后端均不可用 (trace=%s)\n", s.traceID)
	os.Exit(1)
}

// setTaskTarget 把预检目标写进任务记录（回退时会覆盖成新目标）。
func setTaskTarget(rec *tasklog.Record, t preflight.Target) {
	rec.Backend = t.Backend.Name
	rec.Mode = "remote"
	if t.Backend.Local {
		rec.Mode = "local"
	}
	rec.Reason = t.Reason
	if t.RemainingS >= 0 {
		rec.LeaseRemainingS = t.RemainingS
	}
}

func codeOr1(code int) int {
	if code > 0 {
		return code
	}
	return 1
}

// remoteStats 是 exec 结束时能拿到的远端观测值。
type remoteStats struct {
	PID       int
	PeakRSSMB int64
	DurMS     int64
	Truncated bool
	// StartErr 是执行端"进程压根没起来"时 exit 帧带的原因（chdir EACCES、
	// 二进制缺失……）。client.Exec 不把它变成 error，只能从事件里捞。
	StartErr string
	// ErrorCode 允许调用方显式提供稳定分类；为空时 endTask 从 stderr/错误
	// 文本按 sessionclient 同一规则推断。
	ErrorCode string
	// StderrTail 是本次执行最近一段 stderr（未脱敏原文，写任务记录时由
	// tasklog.Append 统一脱敏并截到 4096 字节）。
	StderrTail string
}

// execTargets 把“显式后端/回退/默认排序”收敛成一个可重复调用的函数，
// 供首次预检和 -wait 排队复用。返回的首个候选就是即将执行的后端。
func execTargets(ctx context.Context, rt *router.Router, mgr *sched.Manager,
	opts preflight.Options, backend string, fallback bool) ([]preflight.Target, preflight.Plan, error) {
	auto := isAutoBackend(backend)
	if auto {
		// -backend auto：合并全部候选（resident > colab > kaggle），控制平面
		// 在 Choose 内硬排除；不能走下面的显式后端分支。
		if strings.EqualFold(strings.TrimSpace(backend), "auto") {
			opts.Want = ""
		}
		backend = ""
	}
	chosen, err := preflight.Choose(ctx, rt, mgr, opts)
	if err != nil {
		return nil, chosen, err
	}
	if backend == "" {
		return chosen.Ordered, chosen, nil
	}
	var targets []preflight.Target
	if chosen.OK() {
		targets = append(targets, chosen.Target)
	}
	if fallback {
		opts.Want = ""
		alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
		if aerr == nil {
			for _, t := range alt.Ordered {
				if t.Backend.Name != backend {
					targets = append(targets, t)
				}
			}
		}
	}
	return targets, chosen, nil
}

// execRemoteWithStartRetry 在远端"暂时起不来"时按独立预算重试同一个后端。
//
// 与会话路径（internal/sessionclient）同一套判断：只有从未产生输出、
// 且原因像属主/资源抖动时才重试；已经跑了一半再重试会重复副作用。
func execRemoteWithStartRetry(ctx context.Context, c *client.Client, req client.ExecReq,
	verbose bool, trace, backend string) (code int, err error, wrote bool, st remoteStats) {
	attempts := atoiOr(envOr("BRIDGE_START_RETRY_ATTEMPTS", "10"), 10)
	for attempt := 0; ; attempt++ {
		code, err, wrote, st = execRemote(ctx, c, req, verbose, trace)
		// 执行端起不来时 client.Exec 返回 code=-1 + nil error，真实原因只在
		// exit 事件的 Err 里（见 internal/client/client.go）。两者都要看。
		reason := st.StartErr
		if err != nil {
			reason = err.Error()
		}
		if reason == "" || wrote || attempt >= attempts || !transientExecFailure(reason) {
			return code, err, wrote, st
		}
		d := startRetryDelay(attempt)
		fmt.Fprintf(os.Stderr, "[bridge] %s 暂时起不来（%s）；%s 后重试 %d/%d (trace=%s)\n",
			backend, reason, d, attempt+1, attempts, trace)
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
		if ctx.Err() != nil {
			return code, err, wrote, st
		}
	}
}

// transientExecFailure 判断执行端返回的失败是否属于"过一会儿可能就好"。
//
// 执行端 EACCES 的真实原因常常是 cwd 目录不可进入（属主不对），os/exec 会把它
// 报成 `fork/exec <argv0>: permission denied` —— argv0 会误导人，但归类仍然准确。
func transientExecFailure(reason string) bool {
	r := strings.ToLower(reason)
	if r == "" {
		return false
	}
	for _, mark := range []string{
		"permission denied",
		"operation not permitted",
		"resource temporarily unavailable",
		"too many open files",
		"text file busy",
		"no space left",
		"device or resource busy",
	} {
		if strings.Contains(r, mark) {
			return true
		}
	}
	return false
}

// startRetryDelay 是启动重试的退避：0.5s 起翻倍，封顶 15s。
func startRetryDelay(attempt int) time.Duration {
	if attempt > 5 { // 先夹住位移，避免 Duration 溢出成任意值
		attempt = 5
	}
	d := 500 * time.Millisecond << uint(attempt)
	if d > 15*time.Second {
		d = 15 * time.Second
	}
	return d
}

// execRemote 提交一次远端任务；wrote 表示远端已经产生过输出。
func execRemote(ctx context.Context, c *client.Client, req client.ExecReq,
	verbose bool, trace string) (code int, err error, wrote bool, st remoteStats) {
	b := c.B
	pidCh := make(chan int, 1)
	stop := make(chan struct{})
	var peak atomic.Int64
	tail := tasklog.NewTail(4096)
	defer close(stop)
	// 采样与 -v 解耦：任务日志需要峰值 RSS，只有打印才受 -v 控制。
	go procsample.Sample(ctx, c, pidCh, stop, 10*time.Second, verbose,
		func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[bridge] "+format+" trace="+trace+"\n", args...)
		}, &peak)
	code, err = c.Exec(ctx, req, func(ev client.Event) {
		switch ev.T {
		case "meta":
			st.PID = ev.PID
			// PID 总要交给采样器；日志只在 -v 时输出，避免污染任务 stderr。
			select {
			case pidCh <- ev.PID:
			default:
			}
			if verbose {
				fmt.Fprintf(os.Stderr, "[bridge] remote meta pid=%d cwd=%s backend=%s trace=%s\n",
					ev.PID, ev.Cwd, b.Name, trace)
			}
		case "out":
			if len(ev.Bytes()) > 0 {
				wrote = true
			}
			os.Stdout.Write(ev.Bytes())
		case "err":
			data := ev.Bytes()
			if len(data) > 0 {
				wrote = true
				_, _ = tail.Write(data)
			}
			os.Stderr.Write(data)
		case "exit":
			st.DurMS = ev.DurMS
			st.Truncated = ev.Truncated
			// 执行端起不来进程时只发一条 code=-1 + Err 的 exit 帧。不打印 Err
			// 的话控制面只看得到“exit code=-1、零输出”，真实原因（chdir EACCES、
			// 二进制缺失）完全丢失——和会话的 start_failed 是同一类坑。
			if ev.Err != "" {
				st.StartErr = ev.Err
				fmt.Fprintf(os.Stderr, "[bridge] remote exec 失败: %s (backend=%s trace=%s)\n", ev.Err, b.Name, trace)
			}
			if verbose {
				fmt.Fprintf(os.Stderr, "[bridge] remote exit code=%d dur=%dms truncated=%v backend=%s trace=%s\n",
					ev.Code, ev.DurMS, ev.Truncated, b.Name, trace)
			}
			if ev.Truncated {
				fmt.Fprintf(os.Stderr, "\n[bridge] 输出被截断\n")
			}
		}
	})
	st.PeakRSSMB = peak.Load()
	st.StderrTail = tail.String()
	return code, err, wrote, st
}

// traceEnv 把控制面的 trace id 下发到远端任务环境，便于远端脚本/日志
// 与提交记录对上。覆盖用户同名变量是故意的：它属于基础设施元数据。
func traceEnv(trace string) map[string]string {
	if trace == "" {
		return nil
	}
	return map[string]string{"BRIDGE_TRACE_ID": trace, "BRIDGE_TASK_ID": trace}
}

// runLocalExec 在本机执行，退出码语义与远端 /v1/exec 对齐。
func runLocalExec(ctx context.Context, argv []string, dir string, timeoutS int, trace string) int {
	code, _ := runLocalExecObserved(ctx, argv, dir, timeoutS, trace)
	return code
}

// runLocalExecObserved 与 runLocalExec 相同，但同时保留脱敏限长前的 stderr
// 尾部供任务记录/结构化结束日志使用；stderr 仍原样透传到控制面日志。
func runLocalExecObserved(ctx context.Context, argv []string, dir string, timeoutS int, trace string) (int, remoteStats) {
	lctx, lcancel := ctx, func() {}
	if timeoutS > 0 {
		lctx, lcancel = context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	}
	defer lcancel()
	tail := tasklog.NewTail(4096)
	cmd := exec.CommandContext(lctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "BRIDGE_TRACE_ID="+trace, "BRIDGE_TASK_ID="+trace)
	if ca := agentenv.LocalCABundle(); ca != "" {
		cmd.Env = agentenv.WithCABundleEnv(cmd.Env, ca)
	}
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	err := cmd.Run()
	st := remoteStats{StderrTail: tail.String()}
	if err == nil {
		return 0, st
	}
	if lctx.Err() == context.DeadlineExceeded {
		return 124, st
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), st
	}
	fmt.Fprintf(os.Stderr, "bridge exec(local): %v\n", err)
	return 1, st
}

func loadExecPolicy() sched.Policy {
	p, err := sched.LoadPolicy(sched.DefaultPath())
	if err != nil {
		return sched.DefaultPolicy()
	}
	return p
}

// agentFromArgv 从要执行的命令推断 agent 类型，仅用于能力和内存估算。
func agentFromArgv(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	base := filepath.Base(argv[0])
	switch {
	case strings.Contains(base, "claude"):
		return "claude"
	case strings.Contains(base, "pi"):
		return "pi"
	}
	return ""
}

// isColabTarget 判断后端是否带租约 TTL（colab/kaggle/modelscope）：这类后端
// 的连接失败要记进租约健康冷却，常驻执行端不记。
func bridgeTargetInstanceID(t preflight.Target) string {
	if strings.TrimSpace(t.Lease.ID) != "" {
		return t.Lease.ID
	}
	return strings.TrimSpace(t.Health.RuntimeID)
}

func isColabTarget(b client.Backend, h client.Health) bool {
	for _, k := range []string{b.Kind, h.RuntimeKind} {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "colab", "kaggle", "modelscope":
			return true
		}
	}
	return false
}

func valueOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func cmdStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfg := fs.String("config", "", "后端配置文件")
	verbose := fs.Bool("v", false, "附加各后端主机画像（内存/Swap/负载/磁盘）")
	fs.Parse(args)

	rt, used, err := loadRouterConfig(*cfg)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// status is a read-only health view; a missing backends.json
			// (e.g. HOME=/tmp on an executor with no config) is an empty
			// state, not a fatal error. Keep the exit code 0 and explain
			// where we looked / how to point at a config.
			fmt.Printf("no backend config found: %s\n", used)
			fmt.Println("status: no backends configured (missing backends.json; set BRIDGE_CONFIG or pass -config)")
			return
		}
		fmt.Fprintf(os.Stderr, "加载配置 %s 失败: %v\n", used, err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rows := rt.All(ctx)
	for _, row := range rows {
		printStatusRow(row)
	}
	if *verbose {
		fmt.Println()
		printSysRows(ctx, rt)
	}
}

// printStatusRow 打印单行容量信息。
func printStatusRow(row router.Row) {
	b, h := row.Backend, row.Health
	ok := "no"
	if row.OK {
		ok = "yes"
	}
	note := h.ErrText
	if b.Local {
		note = "本机执行"
	}
	jobs := fmt.Sprintf("%d/%d", h.Active, h.MaxJobs)
	sess := "-"
	if h.MaxSessions > 0 {
		sess = fmt.Sprintf("%d/%d", h.Sessions, h.MaxSessions)
	}
	// 会话与任务分开计槽：只报一个 ACTIVE 会把「4 个空闲 pi」误读成「算力用满」。
	if !b.Local {
		switch {
		case h.MaxSessions > 0 && h.Sessions >= int64(h.MaxSessions):
			note = "会话已饱和"
		case h.MaxJobs > 0 && h.Active >= int64(h.MaxJobs):
			note = "任务已饱和"
		}
	}
	url := b.URL
	if b.Local {
		url = "(local)"
	}
	fmt.Printf("%-10s %-38s %-6s %-8s %-10s %-10s %-6v %s\n",
		b.Name, url, ok,
		fmt.Sprintf("%dms", h.LatencyM),
		jobs, sess,
		h.Session, note)
}

// printSysRows 拉取每个后端的主机画像。
//
// 为什么需要它：分流后真正吃内存的是远端容器，本机监控看不到，OOM（退出码 137）
// 只能事后从日志里发现。把远端 mem/swap/load 拉回控制面，选路前就能判断谁还能接活。
func printSysRows(ctx context.Context, rt *router.Router) {
	fmt.Printf("%-10s %-18s %-16s %-20s %-18s %s\n",
		"BACKEND", "MEM(avail/total)", "SWAP(used/total)", "LOAD(1/5/15)", "DISK(used/total)", "PROCS")
	for _, b := range rt.Config().Backends {
		var si client.SysInfo
		if b.Local {
			si = localSysInfo(b.Name)
		} else {
			si = client.New(b).SysInfo(ctx)
		}
		if si.ErrText != "" {
			fmt.Printf("%-10s %s\n", b.Name, si.ErrText)
			continue
		}
		fmt.Printf("%-10s %-18s %-16s %-20s %-18s %d\n",
			b.Name,
			fmt.Sprintf("%d/%dMB %s%%", si.MemAvailM, si.MemTotalM, pct(si.MemUsedP)),
			fmt.Sprintf("%d/%dMB", si.SwapUsedM, si.SwapTotal),
			fmt.Sprintf("%.2f/%.2f/%.2f(%d核)", si.Load1, si.Load5, si.Load15, si.CPU),
			fmt.Sprintf("%d/%dMB", si.DiskUsed, si.DiskTotal),
			si.Procs)
	}
}

func pct(v float64) string {
	return strconv.FormatFloat(v, 'f', 1, 64)
}

// installExecRouterLog 把 router 包级告警接到 exec 的诊断通道（stderr）。
// enabled=false 是逃生开关：显式置为 no-op，绝不让上一条命令的闭包残留。
func installExecRouterLog(enabled bool, w io.Writer) {
	if !enabled || w == nil {
		router.Logf = func(string, ...any) {}
		return
	}
	router.Logf = func(format string, a ...any) {
		fmt.Fprintf(w, "[bridge] router: "+format+"\n", a...)
	}
}

func mustRouter(path string) *router.Router {
	rt, used, err := loadRouterConfig(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载配置 %s 失败: %v\n", used, err)
		os.Exit(1)
	}
	return rt
}

// loadRouterConfig 是 mustRouter 的可测形式：path 为空时用 defaultConfigPath()
// 解析（D5：$HOME → /home/collin → user.Current()），返回实际使用的路径供
// 错误文案/排障回读。
func loadRouterConfig(path string) (*router.Router, string, error) {
	if path == "" {
		path = defaultConfigPath()
	}
	rt, err := router.Load(path)
	return rt, path, err
}

// isAutoBackend 识别 -backend 的自动模式（空或 "auto"）。
func isAutoBackend(backend string) bool {
	b := strings.TrimSpace(backend)
	return b == "" || strings.EqualFold(b, "auto")
}

// pickRemoteBackend 用于 sync：必须选一个真正的远端执行端。
//
// pickBackend(needSession=false) 会把 local 后端也算作候选；sync 的路径映射
// 是「本地目录 → 远端目录」，落到 local 后端会把远端路径写到本机错误位置。
// 没有远端可用时宁可报错，也不静默改成本机复制。
func pickRemoteBackend(rt *router.Router, ctx context.Context, want string) client.Backend {
	if want != "" {
		for _, b := range rt.Config().Backends {
			if b.Name == want {
				if b.Local {
					fmt.Fprintf(os.Stderr, "sync 需要远端后端，%q 是本机后端\n", want)
					os.Exit(2)
				}
				return b
			}
		}
		fmt.Fprintf(os.Stderr, "未找到后端 %q\n", want)
		os.Exit(1)
	}
	for _, b := range rt.Candidates(ctx, false) {
		if !b.Local {
			return b
		}
	}
	fmt.Fprintln(os.Stderr, "没有可用的远端后端（sync 不支持本机后端）")
	os.Exit(1)
	return client.Backend{}
}
