// claude wrapper：让 codeg 的 claude-agent-acp 在启动 claude CLI 之前先问
// 一次调度器。只支持完全本地：本地名额未满 → 本地跑（保留 codeg host tools
// 的 MCP 配置）；本地满 → 排队等名额，不再把 CLI 放到执行端。
//
// 半远程（adapter 在本地、CLI 在执行端）已于 2026-11-23 弃用：需要执行端算力
// 请用 custom:claude-remote（adapter + CLI 都在执行端，完全远端）。
//
// 它是 CLAUDE_CODE_EXECUTABLE 的落点。任何调度器/配置错误都 fail-open：
// 直接本地执行原始参数，绝不因为“调度失败”让 claude 会话起不来。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/procutil"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

func cmdAgentWrap(args []string) {
	w := newWrapState(args)
	w.loadPolicy()
	w.applyResumeRules()
	w.run()
}

// wrapState 是 cmdAgentWrap 一次调用的共享状态：恢复规则、决策、
// 等待、回落各阶段按顺序读它、改它。
type wrapState struct {
	logf *logger
	real string
	args []string
	cwd  string

	policy sched.Policy
	mgr    *sched.Manager
	sid    string
	key    string
	pl     *placement.Store
	pin    string
	rt     *router.Router

	resumed, continued bool
	canRemote          bool
	remoteOK           bool
	ignoreAffinity     bool
	affinityMode       bool
	remoteOnly         bool
	aff                sched.Affinity
	hasAff             bool
	estRemote          int64
}

// newWrapState 做启动前置：日志、cwd、"--" 剥离、本地 claude 二进制、
// codeg 预检（auth/version 不是会话，不占名额，直接本地）。
func newWrapState(args []string) *wrapState {
	w := &wrapState{logf: newLogger()}
	cwd, err := os.Getwd()
	if err != nil {
		// 与 shim 一致：取不到 cwd 时不静默用空串（空 cwd 会让会话键
		// 和亲和查找全部错位），记一笔后降级为 "/"。
		w.logf.Printf("WRAP-CWD-ERR %v（fail-open：cwd 降级为 /）", err)
		cwd = "/"
	}
	w.cwd = cwd
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	w.args = args
	w.real = claudeLocalBin()
	w.logf.Printf("WRAP-IN cwd=%s argv_len=%d real=%s", cwd, len(args), w.real)

	// codeg 的 auth/version 预检不是会话：不占名额，直接本地。
	if isClaudePreflight(args) {
		code := runClaudeLocal(w.logf, w.real, args, nil)
		os.Exit(code)
	}
	return w
}

// loadPolicy 读调度策略、会话 id、放置 pin 与后端配置。
// 配置坏了也绝不拦会话（与 shim 一致，fail-open 本地）。
func (w *wrapState) loadPolicy() {
	w.policy, w.mgr = loadSchedPolicy(w.logf)
	w.sid = sessionIDFromArgs(w.args)
	w.key = schedSessionKey("", w.args, w.cwd)
	pl, perr := placement.Load(placement.DefaultPath())
	if perr != nil {
		// placement 读失败不是致命错：按“无 pin”继续，但必须记一笔，
		// 否则 pin 丢了会在日志里表现为“调度器没听 pin 的话”。
		w.logf.Printf("WRAP-PLACEMENT-ERR %v（fail-open：忽略 placement）", perr)
	}
	w.pl = pl
	if _, p, ok := pl.Lookup(w.sid, w.cwd); ok {
		w.pin = p.Backend
	}
	rt, rerr := router.Load(defaultConfigPath())
	if rerr != nil {
		// 与 shim 一致：配置坏了也绝不拦会话。
		w.logf.Printf("WRAP-CONFIG-ERR %v（fail-open 本地）", rerr)
		os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))
	}
	w.rt = rt
	w.resumed = isResumeInvocation(w.args)
	w.continued = isContinueInvocation(w.args)
	if w.continued && w.sid != "" {
		w.resumed = true
	}
	w.canRemote = remoteCapable(context.Background(), rt, "claude")
	w.remoteOK = w.canRemote
	// remoteOnly：本地没有这条会话的 transcript，上下文只存在于某个执行端。
	// 这类会话只能在执行端恢复，任何"本地兜底"都是必然失败。
	w.remoteOnly = w.resumed && w.sid != "" && !claudeTranscriptLocal(w.sid)
	w.aff, w.hasAff = w.mgr.AffinityFor(w.key)
	if w.continued && !w.resumed {
		// -c/--continue 解析不出稳定 sid，执行端不可能有对应 transcript。
		// 本地恢复；且按普通会话的名额规则，不走 resume 的内存豁免。
		w.remoteOK = false
		w.ignoreAffinity = w.hasAff
	}
}

// keepLocal 把一次恢复锁在本地，并记下原因。
// 必须打日志：这条分支决定"这个会话能不能上执行端"，静默关闭会让人
// 在日志里只看到 remote_capable=false，误以为是后端挂了。
func (w *wrapState) keepLocal(reason string) {
	w.logf.Printf("WRAP-RESUME-LOCAL reason=%q sid=%s", reason, w.sid)
	w.remoteOK = false
	w.ignoreAffinity = w.hasAff
	// transcript 没就绪时，远端 pin 只会让 claude 上去 code=1 退出；
	// 改为本地恢复，并明确记录这次 pin 被临时压过。
	if w.pin != "" && w.pin != placement.BackendLocal {
		w.logf.Printf("WRAP-AFFINITY-PIN-OVERRIDE pin=%s -> local（%s）", w.pin, reason)
		w.pin = placement.BackendLocal
	}
}

// applyResumeRules 按恢复模式决定 remoteOK / ignoreAffinity /
// affinityMode / pin：affinity 模式只在“这条会话确实在远端跑过、且本地
// transcript 能推到执行端时”才远端恢复；其它情况一律本地。
func (w *wrapState) applyResumeRules() {
	if !w.resumed {
		return
	}
	// 恢复 claude 需要执行端有同一份 transcript。默认（affinity 模式）只在
	// 这条会话确实在远端跑过、且本地 transcript 能推到执行端时才远端恢复；
	// BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE=1 显式放开，=0 强制本地。
	// off/observe/显式 pin local 时绝不碰执行端（observe 是只读预测）。
	if w.policy.Mode != sched.ModeEnforce || w.pin == placement.BackendLocal {
		w.keepLocal("off/observe 或 pin local")
		return
	}
	switch strings.ToLower(strings.TrimSpace(envOr("BRIDGE_CLAUDE_ALLOW_RESUME_REMOTE", "affinity"))) {
	case "1", "true", "yes":
		// 保留原有显式放开语义。
	case "0", "false", "no":
		w.keepLocal("ALLOW_RESUME_REMOTE=0")
	default:
		w.affinityMode = true
		if !w.canRemote || w.sid == "" {
			w.keepLocal("没有可用的执行端")
		} else if w.remoteOnly {
			w.applyRemoteOnlyAffinity()
		} else if !w.hasAff || w.aff.Backend == placement.BackendLocal {
			w.keepLocal("没有可用的远端 affinity")
		} else if len(configuredBackends(w.rt)) > 1 {
			// transcript 同步脚本只有一个目标 host；多执行端时无法确认
			// affinity 指向的那台拿到了 transcript。
			w.keepLocal("多执行端下 transcript 无法定向推送")
		} else if claudeTranscriptReady(w.sid, w.cwd, w.logf) {
			w.remoteOK = true
			// transcript 只推到了 affinity 后端；用硬 pin 把决策锁在它上面，
			// 避免用户 pin/排序把 resume 送到没有 transcript 的机器。
			if w.pin != "" && w.pin != w.aff.Backend {
				w.logf.Printf("WRAP-AFFINITY-PIN-OVERRIDE pin=%s -> %s（transcript 在该后端）", w.pin, w.aff.Backend)
			}
			w.pin = w.aff.Backend
			w.logf.Printf("WRAP-AFFINITY backend=%s sid=%s transcript=ready", w.aff.Backend, w.sid)
		} else {
			w.keepLocal("transcript 不可用")
			w.ignoreAffinity = true
			w.logf.Printf("WRAP-AFFINITY backend=%s sid=%s transcript=unavailable（本地恢复）", w.aff.Backend, w.sid)
		}
	}
}

// applyRemoteOnlyAffinity 处理“本地没有 transcript，它只可能在执行端”
// 的恢复：必须在执行端恢复，本地恢复是必死路径。
func (w *wrapState) applyRemoteOnlyAffinity() {
	w.remoteOK = true
	if w.hasAff && w.aff.Backend != placement.BackendLocal {
		if w.pin != "" && w.pin != w.aff.Backend {
			w.logf.Printf("WRAP-AFFINITY-PIN-OVERRIDE pin=%s -> %s（transcript 只在执行端）", w.pin, w.aff.Backend)
		}
		w.pin = w.aff.Backend
	}
	w.logf.Printf("WRAP-AFFINITY backend=%s sid=%s transcript=remote-only（只能在执行端恢复）",
		affLabel(w.aff, w.hasAff), w.sid)
	if w.pin == "" {
		// 首次就跑在远端的新会话按 cwd 记亲和；取它当恢复目标。
		// 用 placement.Lookup 拿键（它做了 Abs/Clean 归一化），
		// 不自己拼 "cwd:" 前缀，避免格式不一致导致查不到亲和。
		if ca, ok := w.mgr.RecordedBackend(cwdRuleKey(w.pl, w.cwd)); ok && ca.Backend != "" &&
			ca.Backend != placement.BackendLocal {
			w.pin, w.aff, w.hasAff = ca.Backend, ca, true
			w.logf.Printf("WRAP-AFFINITY-FROM-CWD backend=%s（sid 无亲和，按 cwd 亲和恢复）", ca.Backend)
		} else if bs := configuredBackends(w.rt); len(bs) == 1 {
			w.pin = bs[0]
			w.logf.Printf("WRAP-AFFINITY-SOLE-BACKEND backend=%s（只有一个执行端）", w.pin)
		} else {
			// 多执行端且无亲和：推不出 transcript 在哪台，只能让调度器挑。
			w.logf.Printf("WRAP-AFFINITY-UNKNOWN 多执行端且无亲和，按调度结果恢复（可能落到没有 transcript 的机器）")
		}
	}
}

// decide 问一次调度器。每次决策单独取 ctx：transcript push 与排队重试
// 都不能把健康探测的 context 耗到失效（否则健康的后端会被误判为离线）。
func (w *wrapState) decide(ignore bool) (sched.Decision, error) {
	dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dcancel()
	return w.mgr.Decide(sched.Request{
		Key:                w.key,
		Agent:              "claude",
		Cwd:                w.cwd,
		LaneID:             sched.LaneIDFromEnv(os.LookupEnv),
		Pin:                w.pin,
		RemoteCapable:      w.remoteOK,
		Resume:             w.resumed,
		IgnoreAffinity:     ignore || w.ignoreAffinity,
		Candidates:         buildSchedCandidates(dctx, w.rt, "claude", w.mgr),
		ConfiguredBackends: configuredBackends(w.rt),
		EstRemoteMB:        w.estRemote,
	})
}

// failOpenLocal 是调度器出错时的兜底：绝不因为调度失败让会话起不来。
func (w *wrapState) failOpenLocal(err error) {
	w.logf.Printf("WRAP-SCHED-ERR %v（fail-open 本地）", err)
	os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))
}

// run 做决策、等待、回落、派发。
func (w *wrapState) run() {
	defer w.logf.Close()
	// 半远程（adapter 在本地、CLI 在执行端）已弃用：内置 agent 只支持完全本地；
	// 需要执行端算力请用 custom:claude-remote（完全远端）。这里强制关闭远端选路，
	// 调度器只在本地/排队/失败之间选。已有远端租约的恢复仍可能拿到 DecisionRemote，
	// 由下面的分支明确拒绝，避免静默丢上下文。
	if w.remoteOK {
		w.logf.Printf("WRAP-REMOTE-DEPRECATED 半远程已弃用：adapter 本地 + CLI 远端不再支持，强制本地选路；远端请用 custom:claude-remote")
		w.remoteOK = false
	}
	w.estRemote = w.policy.RemoteCost("claude")
	w.logf.Printf("WRAP-CAPS resumed=%v continued=%v remote_ok=%v affinity=%v", w.resumed, w.continued, w.remoteOK, w.hasAff)

	dec, err := w.decide(false)
	if err != nil {
		w.failOpenLocal(err)
	}
	w.logf.Printf("WRAP-DECISION mode=%s backend=%s reason=%q predicted=%s/%s headroom=%dMB cli=%d adapters=%d wait_reason=%q wait_s=%d",
		dec.Mode, dec.Backend, dec.Reason, dec.PredictedMode, dec.PredictedBackend,
		dec.LocalHeadroomMB, dec.LocalCLICount, dec.LocalAdapters, dec.WaitReason, dec.WaitSeconds)

	if w.policy.Mode != sched.ModeEnforce {
		// observe/off：不改行为，本地执行（与接入前一致）。
		os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))
	}
	if dec.Mode == sched.DecisionRemote && dec.Backend != "" {
		// 记住这个目录上次跑在哪台：claude 新会话启动前拿不到 sid，
		// 没有这条记录，日后 --resume 就无从知道 transcript 在哪。
		if k := cwdRuleKey(w.pl, w.cwd); k != "" {
			if err := w.mgr.RememberBackend(k, dec.Backend); err != nil {
				w.logf.Printf("WRAP-AFFINITY-WRITE-ERR key=%s backend=%s err=%v", k, dec.Backend, err)
			} else {
				w.logf.Printf("WRAP-AFFINITY-WRITE key=%s backend=%s", k, dec.Backend)
			}
		}
	}
	if w.affinityMode && w.hasAff && dec.Mode == sched.DecisionRemote && dec.Backend != w.aff.Backend {
		// 理论不可达（pin 已锁住）；万一发生，绝不把 resume 送到没有 transcript 的机器。
		w.logf.Printf("WRAP-AFFINITY-MISMATCH want=%s got=%s（本地恢复）", w.aff.Backend, dec.Backend)
		_ = w.mgr.RememberBackend(w.key, w.aff.Backend)
		os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))
	}
	// remoteOnly 会话一旦"改本地恢复"，claude 只会报 No conversation found——
	// 用户看到的是"上下文丢了"，实际只是执行端此刻不可用（内存/离线）。
	if w.affinityMode && dec.Mode == sched.DecisionFail && strings.Contains(dec.Reason, "pin backend") && w.remoteOnly {
		dec, err = w.waitRemoteOnlyFail(dec)
	}
	if w.affinityMode && dec.Mode == sched.DecisionFail && strings.Contains(dec.Reason, "pin backend") {
		dec, err = w.retryAffinityLocal(dec)
	}

	dec, err = w.waitQueue(dec, err)
	dec, err = w.softFallback(dec, err)
	w.dispatch(dec)
}

// waitRemoteOnlyFail 在 remoteOnly 会话被 pin 到的执行端拒绝时等一会儿：
// 给队列同样的等待窗口，而不是立刻换地方（本地恢复等于放弃这条会话）。
func (w *wrapState) waitRemoteOnlyFail(dec sched.Decision) (sched.Decision, error) {
	var err error
	deadline := time.Now().Add(w.mgr.WaitFor(sched.Decision{Mode: sched.DecisionQueue}))
	for dec.Mode == sched.DecisionFail && time.Now().Before(deadline) {
		time.Sleep(time.Second)
		if dec, err = w.decide(false); err != nil {
			break
		}
	}
	if err != nil || dec.Mode == sched.DecisionFail {
		w.logf.Printf("WRAP-RESUME-REMOTE-ONLY backend=%s sid=%s（%s，本地无 transcript）", w.aff.Backend, w.sid, dec.Reason)
		fmt.Fprintf(os.Stderr, "会话 %s 的上下文只存在于执行端 %s，它当前不可用（%s）。\n"+
			"请稍后重试，或恢复该执行端；如需放弃上下文，用 bridge sched forget %s 后新开一个会话。\n",
			w.sid, affLabel(w.aff, w.hasAff), dec.Reason, w.key)
		os.Exit(1)
	}
	return dec, err
}

// retryAffinityLocal 在硬 pin 到 affinity 后端但它离线/满了时改本地恢复，
// 不换机器（那里没有这份 transcript）。
func (w *wrapState) retryAffinityLocal(dec sched.Decision) (sched.Decision, error) {
	w.logf.Printf("WRAP-AFFINITY-UNAVAILABLE backend=%s（%s）-> 本地恢复", w.aff.Backend, dec.Reason)
	w.pin = placement.BackendLocal
	dec, err := w.decide(false)
	if err != nil {
		w.failOpenLocal(err)
	}
	return dec, err
}

// waitQueue 在本地满时排队等一下，给“另一个会话刚结束”留窗口。
func (w *wrapState) waitQueue(dec sched.Decision, err error) (sched.Decision, error) {
	deadline := time.Now().Add(w.mgr.WaitFor(dec))
	for dec.Mode == sched.DecisionQueue && time.Now().Before(deadline) {
		time.Sleep(time.Second)
		dec, err = w.decide(false)
		if err != nil {
			break
		}
	}
	return dec, err
}

// softFallback 在软 affinity 下等不到执行端时回本地，不把会话卡死；
// strict=true 时保持“明确失败也不悄悄换地方”。affinity 模式下绝不换到
// 另一个执行端——那里没有这份 transcript。
func (w *wrapState) softFallback(dec sched.Decision, err error) (sched.Decision, error) {
	if err != nil || dec.Mode != sched.DecisionQueue || w.policy.Affinity.IsStrict() {
		return dec, err
	}
	if w.affinityMode && w.remoteOnly {
		// 本地没有 transcript，回落本地等于放弃这条会话（claude 会报
		// No conversation found）。宁可明确失败，也不要给出"数据没了"的假象。
		w.logf.Printf("WRAP-RESUME-REMOTE-ONLY backend=%s sid=%s 本地无 transcript，拒绝本地恢复", w.aff.Backend, w.sid)
		fmt.Fprintf(os.Stderr, "会话 %s 的上下文只存在于执行端 %s，它当前不可用（%s）。\n"+
			"请恢复该执行端后重试；如需放弃上下文，用 bridge sched forget %s 后新开会话。\n",
			w.sid, w.aff.Backend, dec.Reason, w.key)
		os.Exit(1)
	}
	if w.affinityMode && w.resumed && w.hasAff {
		w.logf.Printf("WRAP-AFFINITY-FALLBACK local（只有 %s 有 transcript）", w.aff.Backend)
		w.pin = placement.BackendLocal
		dec, err = w.decide(false)
		if err != nil {
			w.failOpenLocal(err)
		}
	} else if alt, aerr := w.decide(true); aerr == nil && alt.Mode != sched.DecisionQueue {
		w.logf.Printf("WRAP-AFFINITY-FALLBACK reason=%q -> %s/%s", dec.Reason, alt.Mode, alt.Backend)
		dec = alt
	}
	return dec, err
}

// dispatch 按最终决策派发：本地执行、远端明确拒绝、排队超时、
// 放置失败；其它情况 fail-open 本地。
func (w *wrapState) dispatch(dec sched.Decision) {
	switch dec.Mode {
	case sched.DecisionLocal:
		w.logf.Printf("WRAP-LOCAL reason=%q（保留 MCP/host tools）", dec.Reason)
		os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))

	case sched.DecisionRemote:
		// 半远程已弃用：调度器仍可能因活跃租约给恢复中的会话返回远端，
		// 但这里不再把 CLI 送上执行端。明确失败，不静默丢上下文。
		w.logf.Printf("WRAP-REMOTE-DEPRECATED mode=%s backend=%s reason=%q sid=%s（半远程已弃用，拒绝远端）",
			dec.Mode, dec.Backend, dec.Reason, w.sid)
		fmt.Fprintf(os.Stderr, "半远程模式（adapter 在本地、CLI 在执行端）已弃用。\n"+
			"这条会话上次跑在执行端 %s，内置 agent 不再支持恢复到那里。\n"+
			"请用 custom:claude-remote 以完全远端方式恢复，或等 transcript 同步回本地后新开本地会话。\n",
			dec.Backend)
		os.Exit(1)

	case sched.DecisionQueue:
		// dec.Reason 已经写明是哪一种"排不上"（名额 / 内存 / 执行端不可用），
		// 这里不要再自己加一句结论去覆盖它。
		//
		// 处理建议也要跟着原因走：半远程已弃用，"拖到执行端"对内置 agent 不再适用；
		// 需要执行端算力请用 custom:claude-remote 开完全远端会话。
		hint := "结束一个本地 claude 会话后重试；如需跑在执行端，请用 custom:claude-remote 开完全远端会话。"
		if strings.Contains(dec.Reason, "adapter") {
			hint = "先腾出本机内存（结束一个本地会话）后重试；内置 agent 不再支持把 CLI 送到执行端。"
		}
		msg := fmt.Sprintf("这条会话暂时没地方跑：%s。%s", dec.Reason, hint)
		if strings.HasPrefix(dec.Reason, "affinity:") {
			msg = fmt.Sprintf("会话上次运行的执行端 %s 暂不可用（%s），等待超时。可用 bridge sched forget %s 放弃亲和后重试。", dec.Backend, dec.Reason, w.key)
		}
		w.logf.Printf("WRAP-QUEUE-TIMEOUT %s", msg)
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(1)

	case sched.DecisionFail:
		msg := fmt.Sprintf("放置规则要求的目标后端不可用（%s）。", dec.Reason)
		w.logf.Printf("WRAP-FAIL %s", msg)
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(1)

	default:
		os.Exit(runClaudeLocal(w.logf, w.real, w.args, nil))
	}
}

// isClaudePreflight 判断是否是 codeg 的启动预检：不占会话名额。
func isClaudePreflight(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "--version" || args[0] == "-v" || args[0] == "version" {
		return true
	}
	if len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
		return true
	}
	return false
}

// claudeLocalBin 找控制面上的真 claude。优先显式环境变量，其次安装路径。
func claudeLocalBin() string {
	for _, k := range []string{"BRIDGE_LOCAL_BIN", "BRIDGE_CLAUDE_REAL"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	candidates := []string{
		"/usr/local/bin/claude-real",
		"/opt/bridge/bin/claude-real",
		"/home/collin/.codeg/npm-global/lib/node_modules/@agentclientprotocol/claude-agent-acp/node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude",
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("claude-real"); err == nil {
		return p
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	return "claude"
}

// runClaudeLocal 本地执行并等它结束；返回退出码。
func runClaudeLocal(logf *logger, bin string, args []string, env []string) int {
	cmd := exec.Command(bin, args...)
	// wrapper 被 adapter/codeg SIGKILL 时，真 claude 不能留下继续持有管道。
	// 但前台交互（用户在终端里跑 bridge claude）不能自成进程组：那样 claude
	// 第一次读终端就会吃 SIGTTIN 停住，整个会话看起来卡死。
	interactive := procutil.IsTerminal(os.Stdin)
	cmd.SysProcAttr = procutil.ChildSysProcAttrFor(interactive)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if err := cmd.Start(); err != nil {
		logf.Printf("LOCAL-START-ERR bin=%s err=%v", bin, err)
		fmt.Fprintln(os.Stderr, "claude 启动失败:", err)
		return 127
	}
	procutil.AttachJob(cmd)
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	go func() {
		for sig := range sigCh {
			if s, ok := sig.(syscall.Signal); ok {
				_ = procutil.SignalChild(cmd.Process.Pid, !interactive, s)
			}
		}
	}()
	err := cmd.Wait()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	logf.Printf("LOCAL-WAIT-ERR %v", err)
	return 127
}

// stripRemoteLocalPaths 剥掉只在本机有意义的参数（半远程已弃用，函数仅保留供测试）：
//   - --mcp-config：里面是本地 UDS + token，远端连不上；剥掉后 claude 用自带工具。
//
// 其余参数（--session-id/--permission-mode/--setting-sources）保留。
func stripRemoteLocalPaths(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--mcp-config":
			if i+1 < len(args) {
				i++
			}
			continue
		case strings.HasPrefix(a, "--mcp-config="):
			continue
		case a == "--strict-mcp-config":
			continue
		}
		out = append(out, a)
	}
	return out
}

// rewriteMCP 把 --mcp-config 里 command 为 codeg-mcp 的 server 换成 relay 客户端。
// 只处理内联 JSON（codeg 的 adapter 就是这么传的）；路径形式原样保留。
func rewriteMCP(args []string, relay string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--mcp-config":
			out = append(out, a)
			if i+1 < len(args) {
				out = append(out, rewriteMCPJSON(args[i+1], relay))
				i++
			}
		case strings.HasPrefix(a, "--mcp-config="):
			v := strings.TrimPrefix(a, "--mcp-config=")
			out = append(out, "--mcp-config="+rewriteMCPJSON(v, relay))
		default:
			out = append(out, a)
		}
	}
	return out
}

func rewriteMCPJSON(raw, relay string) string {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return raw // 文件路径：远端读不到，保持原样由上层日志暴露
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		return raw
	}
	servers, _ := root["mcpServers"].(map[string]any)
	changed := false
	for _, v := range servers {
		s, _ := v.(map[string]any)
		cmd, _ := s["command"].(string)
		if filepath.Base(cmd) == "codeg-mcp" {
			s["command"] = relay
			changed = true
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(root)
	if err != nil {
		return raw
	}
	return string(b)
}

// isClaudeWrapperName 判断 argv[0] 是否是我们给 CLAUDE_CODE_EXECUTABLE 用的名字。
func isClaudeWrapperName(p string) bool {
	b := filepath.Base(p)
	return b == "claude-bridge" || b == "claude-wrapper" || b == "claude-sched"
}

// isResumeInvocation 判断这次 claude 启动是不是带明确会话 id 的恢复。
func isResumeInvocation(args []string) bool {
	for _, a := range args {
		if a == "--resume" || strings.HasPrefix(a, "--resume=") {
			return true
		}
	}
	return false
}

// isContinueInvocation 判断 --continue/-c。它没有稳定会话 id，不能用来
// 查持久 affinity，也不能在本地名额满时假装 resume 绕过 max_local_cli。
func isContinueInvocation(args []string) bool {
	for _, a := range args {
		if a == "--continue" || a == "-c" {
			return true
		}
	}
	return false
}

// claudeTranscriptReady 确保执行端能 --resume 到这条会话：把控制面的
// transcript 推到执行端（deploy/claude-transcript-sync.py 的 push-session）。
//
// 推不动就返回 false，调用方会留在本地恢复——本地有 codeg 读的那份 transcript，
// 至少不会把会话打断。脚本是 best-effort：没安装/执行端不可达/没有本地
// transcript 都算“未就绪”。
// cwdRuleKey 返回 cwd 级规则键（与 placement/shim 写入的键同源）。
// 用 placement.Lookup 而不是自己拼前缀：路径归一化（Abs/Clean）只应有一处实现。
func cwdRuleKey(pl *placement.Store, cwd string) string {
	if pl != nil {
		if k, _, ok := pl.Lookup("", cwd); ok && k != "" {
			return k
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	return "cwd:" + filepath.Clean(abs)
}

// affLabel 让日志里的 affinity 后端永远可读：没有亲和时写 "-"，
// 而不是留一个空的 backend= 让人以为取值为空是 bug。
func affLabel(aff sched.Affinity, has bool) string {
	if !has || aff.Backend == "" {
		return "-"
	}
	return aff.Backend
}

// claudeTranscriptLocal 判断本地是否已经有这条会话的 transcript。
//
// 不猜 claude 的目录编码（cwd 里 / . _ 的转义规则随版本变，猜错就误判成
// "本地没有"），直接按文件名扫：每个会话一个 <sid>.jsonl。
func claudeTranscriptLocal(sid string) bool {
	if sid == "" {
		return false
	}
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		root = filepath.Join(home, ".claude")
	}
	hits, err := filepath.Glob(filepath.Join(root, "projects", "*", sid+".jsonl"))
	return err == nil && len(hits) > 0
}

func claudeTranscriptReady(sid, cwd string, logf *logger) bool {
	if sid == "" || cwd == "" {
		return false
	}
	bin := envOr("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", "/home/collin/.local/bin/claude-transcript-sync")
	if st, err := os.Stat(bin); err != nil || st.IsDir() {
		logf.Printf("WRAP-TRANSCRIPT-SYNC-MISSING bin=%s err=%v", bin, err)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "push-session", sid, cwd).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		logf.Printf("WRAP-TRANSCRIPT-PUSH-ERR sid=%s err=%v out=%s", sid, err, msg)
		return false
	}
	logf.Printf("WRAP-TRANSCRIPT-PUSH-OK sid=%s", sid)
	return true
}
