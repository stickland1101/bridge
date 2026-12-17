package main

// mcp_ready.go 是 session/new、session/load 之前的 MCP initialize 就绪门。
//
// 背景：MCP server 启动 + initialize 需 1.6–2.2s；Pi 头两次连不上、第三次
// 才接上，而 bridge 层没有就绪门，第一批会话直接退回 bash（17 次调用 0 次
// MCP）。这里在放行 session/new 之前，对每个 MCP server 做一次 stdio
// initialize 握手探活：
//
//   - 在**执行端**用一次性 exec 起 server，stdin 喂 initialize 请求，
//     收到 id 匹配的 result 即视为就绪；看到 error 响应则按失败处理；
//   - 握手成功立刻取消 exec（执行端按请求断开杀进程组），失败/超时由
//     exec 的 TimeoutS 兜底杀进程组，绝不留僵尸进程；
//   - 不假设 MCP server 有 HTTP 健康端点。
//
// codeg-mcp 隧道 wrapper 也在这里探活：它不能在 stdin 关闭后存活（client.py
// 看到 EOF 0.2s 后主动关 WS，而 initialize 要 1.6–2.2s），所以 wrapper 探活用
// 一条 shell 管道先喂 initialize、再用 sleep 压住上游，保证 stdin 一直开着；
// 握手完成即取消 exec。wrapper 的安装/secret 下发仍由 ensureMCPTunnel 负责，
// 但“装上”不等于“能用”：这里必须实际握手；失败时默认降级记告警继续跑
// lane，只有显式 strict 才 fail-closed 拒绝会话，不能静默伪装成就绪。
//
// 重试节拍照既往核实：首次失败后等 2s、再等 4s（共 6s 重试周期）；cwd
// 门（preBind）放行前还会为晚落位的 ensureMCPTunnel/wrapper 有界等待
// 2s+4s+8s=14s（mcpGatePrepareRetryDelays），让 session/new 的 mcpServers
// 与远端实际下发的 server 清单对齐。
//
// BRIDGE_MCP_READY_GATE 取值语义：
//   - 未设 / 空 / degrade / warn / warn-only：默认降级模式。门仍做探活与
//     lane_notify provider 检查；真缺失时先有界等待/重试（wrapper 准备预算
//     14s、initialize 探活预算 6s），仍缺失只记结构化 MCP-READY-WARN
//     （trace、servers 数、reason、err）后继续跑 lane，绝不秒杀；
//   - strict / on / 1 / true / yes / fail-closed：严格模式。MCP 缺失/未就绪
//     时回 JSON-RPC 错误并拒绝 session/new 或 session/load（旧 fail-closed 行为）；
//   - off / 0 / false / no / disable / disabled：运维逃生口，整门跳过（不等待、
//     不探活、不改写拒绝逻辑）。
// 未识别的值按降级模式处理，避免拼写错误导致 lane 被秒杀；需要 fail-closed
// 必须显式配置 strict/on。
// -mcp-tunnel=false 则明确跳过 wrapper 探活（显式选择不通隧道）。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

// mcpInitializeRequest 是探活用的最小 initialize 请求；协议版本取广泛
// 兼容的 2024-11-05，server 会在 result 里回报它支持的版本。
const mcpInitializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"acp-remote-mcp-ready","version":"1.0"}}}` + "\n"

// mcpReadyRetryDelays 是首次失败后的重试等待（共 6s 重试周期）。
var mcpReadyRetryDelays = []time.Duration{2 * time.Second, 4 * time.Second}

// mcpGatePrepareRetryDelays 是 cwd 门放行 session/new 前等待 ensureMCPTunnel
// 落定有效 wrapper 的有界预算（2+4+8=14s）。只在 preBind != nil 的派发路径
// 且请求了 MCP 隧道时生效，用来覆盖「wrapper 晚落位」而不是无界挂起。
var mcpGatePrepareRetryDelays = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

const (
	mcpProbeTimeout   = 3 * time.Second
	mcpReadyGateEnv   = "BRIDGE_MCP_READY_GATE"
	mcpProbeStderrMax = 240
)

// mcpExecFunc 与 (*client.Client).Exec 同签名，便于单测注入 fake server。
type mcpExecFunc func(context.Context, client.ExecReq, func(client.Event)) (int, error)

type mcpProbeConfig struct {
	exec    mcpExecFunc
	cwd     string
	timeout time.Duration
	delays  []time.Duration
	sleep   func(time.Duration)
	logf    func(string, ...any)
	// sessionEnv 是会话 -env 解析出的 KEY=VALUE（collectAcpEnv：白名单
	// 收集 + -set + trace ID）。探活时合并进 server 自身的 Env，让只靠
	// 会话 -env 才能启动的 server（如网关/认证 key）不再被误判未就绪。
	sessionEnv []string
}

// mcpProbeError 带上 server 名与失败步骤，供最终错误文案直接定位。
type mcpProbeError struct {
	Server string
	Step   string
	Err    error
}

func (e *mcpProbeError) Error() string {
	if e.Step == "wrapper" {
		return fmt.Sprintf("MCP server %q wrapper probe failed at step=%s: %v", e.Server, e.Step, e.Err)
	}
	return fmt.Sprintf("MCP server %q initialize failed at step=%s: %v", e.Server, e.Step, e.Err)
}

func (e *mcpProbeError) Unwrap() error { return e.Err }

func mcpProbeStep(err error) string {
	var pe *mcpProbeError
	if errors.As(err, &pe) {
		return pe.Step
	}
	return "unknown"
}

// mergeProbeEnv 把会话 -env（KEY=VALUE 串）合并进 server 自身的 Env。
//
// 冲突规则：同名键以 server 自身的 Env 为准。server 的 Env 写在 mcp.json
// 里，是给这个 server 的专属配置；会话 -env 是会话级转发（本为 adapter
// 准备的白名单 + -set），范围更宽。探活要复现 server 真实启动环境，
// 专属配置优先；会话 -env 只补 server 没写的键。会话 -env 内部重复时
// 后出现的为准（与 -set 覆盖 -env 的语义一致）。
//
// 返回合并后的 Env，以及补进的会话键名（added）与被 server 覆盖掉的
// 会话键名（overridden）：只记键名，绝不记值（会话 -env 里常有密钥）。
// 格式错误的条目（无 "="、空键名）直接跳过。
func mergeProbeEnv(serverEnv map[string]string, sessionEnv []string) (merged map[string]string, added, overridden []string) {
	merged = make(map[string]string, len(serverEnv)+len(sessionEnv))
	for k, v := range serverEnv {
		merged[k] = v
	}
	seenAdded := make(map[string]struct{})
	seenOverridden := make(map[string]struct{})
	for _, kv := range sessionEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if _, exists := serverEnv[k]; exists {
			if _, seen := seenOverridden[k]; !seen {
				seenOverridden[k] = struct{}{}
				overridden = append(overridden, k)
			}
			continue
		}
		if _, seen := seenAdded[k]; !seen {
			seenAdded[k] = struct{}{}
			added = append(added, k)
		}
		merged[k] = v
	}
	return merged, added, overridden
}

// waitMCPReady 按 2s/4s 节拍重试，直到全部原生 server 就绪或第三次仍失败。
// 返回最后一次失败（含 server 名与步骤）。
func waitMCPReady(ctx context.Context, servers []mcpServerConfig, cfg mcpProbeConfig) error {
	return waitMCPReadyWith(ctx, servers, cfg, probeMCPInitialize, "MCP-READY")
}

// waitMCPWrapperReady 是隧道 wrapper 的同一套重试逻辑。wrapper 必须用
// probeMCPWrapperInitialize（保持 stdin 打开），不能复用原生 server 的
// 一次性 stdin 探活。
func waitMCPWrapperReady(ctx context.Context, servers []mcpServerConfig, cfg mcpProbeConfig) error {
	return waitMCPReadyWith(ctx, servers, cfg, probeMCPWrapperInitialize, "MCP-WRAPPER")
}

type mcpProbeFunc func(context.Context, mcpExecFunc, mcpServerConfig, string, time.Duration) error

func waitMCPReadyWith(ctx context.Context, servers []mcpServerConfig, cfg mcpProbeConfig, probe mcpProbeFunc, tag string) error {
	if len(servers) == 0 {
		return nil
	}
	if cfg.exec == nil {
		return fmt.Errorf("mcp ready: no exec runner")
	}
	timeout := cfg.timeout
	if timeout <= 0 {
		timeout = mcpProbeTimeout
	}
	delays := cfg.delays
	if delays == nil {
		delays = mcpReadyRetryDelays
	}
	sleep := cfg.sleep
	if sleep == nil {
		sleep = time.Sleep
	}

	// 会话 -env 只合并一次（重试复用同一份），且不改调用方的 servers：
	// 每次重试都重新合并会重复记日志，且原地改写会污染上层持有的配置。
	if len(cfg.sessionEnv) > 0 {
		mergedServers := make([]mcpServerConfig, len(servers))
		for i, srv := range servers {
			mergedServers[i] = srv
			env, added, overridden := mergeProbeEnv(srv.Env, cfg.sessionEnv)
			mergedServers[i].Env = env
			if cfg.logf != nil && (len(added) > 0 || len(overridden) > 0) {
				cfg.logf(tag+"-ENV server=%q session_keys=%q overridden=%q", srv.Name, added, overridden)
			}
		}
		servers = mergedServers
	}

	var lastErr error
	for attempt := 0; attempt <= len(delays); attempt++ {
		if attempt > 0 {
			if cfg.logf != nil {
				cfg.logf(tag+"-RETRY attempt=%d wait=%s", attempt+1, delays[attempt-1])
			}
			sleep(delays[attempt-1])
		}
		lastErr = nil
		for _, srv := range servers {
			if err := probe(ctx, cfg.exec, srv, cfg.cwd, timeout); err != nil {
				lastErr = err
				if cfg.logf != nil {
					cfg.logf(tag+"-FAIL server=%q step=%s err=%v", srv.Name, mcpProbeStep(err), err)
				}
				break
			}
			if cfg.logf != nil {
				cfg.logf(tag+"-OK server=%q", srv.Name)
			}
		}
		if lastErr == nil {
			return nil
		}
	}
	return lastErr
}

func mcpProbeServerName(srv mcpServerConfig) string {
	if srv.Name != "" {
		return srv.Name
	}
	return srv.Command
}

func mcpProbeExecReq(srv mcpServerConfig, defaultCwd string, timeout time.Duration) (client.ExecReq, error) {
	name := mcpProbeServerName(srv)
	if strings.TrimSpace(srv.Command) == "" {
		return client.ExecReq{}, &mcpProbeError{Server: name, Step: "config", Err: errors.New("empty command")}
	}
	if timeout <= 0 {
		timeout = mcpProbeTimeout
	}
	req := client.ExecReq{
		Argv:     append([]string{srv.Command}, srv.Args...),
		Cwd:      srv.Cwd,
		Env:      srv.Env,
		Stdin:    mcpInitializeRequest,
		TimeoutS: int(timeout / time.Second),
	}
	if req.Cwd == "" {
		req.Cwd = defaultCwd
	}
	if req.TimeoutS < 1 {
		req.TimeoutS = 1
	}
	return req, nil
}

// mcpWrapperProbeExecReq 构造“保持 stdin 打开”的 wrapper 探活命令。
//
// client.py 在 stdin EOF 后 0.2s 就关 WS，而 initialize 要 1.6–2.2s；
// 所以不能把 initialize 作为 stdlib ExecReq.Stdin（exec 写完就关 stdin）。
// 这里让 shell 先 printf initialize（base64 避免 JSON 引号问题），随后
// sleep 压住管道写端，wrapper 便始终看到 stdin 开着。收到 result 后
// probe runner 会取消 exec，执行端杀整个进程组；失败/超时由 TimeoutS 兜底。
//
// 安全：wrapper 路径与每个参数都经 shQuote，base64 字母表不含 shell
// 元字符；不要把未转义的会话内容拼进脚本。
func mcpWrapperProbeExecReq(srv mcpServerConfig, defaultCwd string, timeout time.Duration) (client.ExecReq, error) {
	name := mcpProbeServerName(srv)
	if strings.TrimSpace(srv.Command) == "" {
		return client.ExecReq{}, &mcpProbeError{Server: name, Step: "config", Err: errors.New("empty command")}
	}
	if timeout <= 0 {
		timeout = mcpProbeTimeout
	}
	// 上游至少压住 timeout+2s，和 runMCPProbe 的 context 截止时间一致。
	hold := timeout + 2*time.Second
	holdSeconds := int(hold / time.Second)
	if hold%time.Second != 0 {
		holdSeconds++
	}
	if holdSeconds < 1 {
		holdSeconds = 1
	}
	initB64 := base64.StdEncoding.EncodeToString([]byte(mcpInitializeRequest))
	script := `{ printf %s ` + shQuote(initB64) + ` | base64 -d; sleep ` + strconv.Itoa(holdSeconds) + `; } | ` + shQuote(srv.Command)
	for _, a := range srv.Args {
		script += ` ` + shQuote(a)
	}
	req := client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", script},
		Cwd:      srv.Cwd,
		Env:      srv.Env,
		TimeoutS: holdSeconds + 2,
	}
	if req.Cwd == "" {
		req.Cwd = defaultCwd
	}
	return req, nil
}

// probeMCPInitialize 对单个原生 server 做一次 stdio initialize 握手。
func probeMCPInitialize(ctx context.Context, run mcpExecFunc, srv mcpServerConfig, defaultCwd string, timeout time.Duration) error {
	req, err := mcpProbeExecReq(srv, defaultCwd, timeout)
	if err != nil {
		return err
	}
	return runMCPProbe(ctx, run, srv, req, timeout)
}

// probeMCPWrapperInitialize 对隧道 wrapper 做一次保持 stdin 打开的握手。
func probeMCPWrapperInitialize(ctx context.Context, run mcpExecFunc, srv mcpServerConfig, defaultCwd string, timeout time.Duration) error {
	req, err := mcpWrapperProbeExecReq(srv, defaultCwd, timeout)
	if err != nil {
		return err
	}
	return runMCPProbe(ctx, run, srv, req, timeout)
}

func runMCPProbe(ctx context.Context, run mcpExecFunc, srv mcpServerConfig, req client.ExecReq, timeout time.Duration) error {
	name := mcpProbeServerName(srv)
	if timeout <= 0 {
		timeout = mcpProbeTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()

	var mu sync.Mutex
	var stdout, stderr bytes.Buffer
	ready := false
	var rpcErr error
	onEvent := func(ev client.Event) {
		switch ev.T {
		case "out":
			mu.Lock()
			_, _ = stdout.Write(ev.Bytes())
			if !ready && rpcErr == nil {
				if ok, err := scanInitializeResponse(stdout.Bytes()); ok {
					ready = true
				} else if err != nil {
					rpcErr = err
				}
			}
			done := ready || rpcErr != nil
			mu.Unlock()
			if done {
				cancel() // 握手完成即关；执行端按请求断开杀进程组
			}
		case "err":
			mu.Lock()
			if stderr.Len() < mcpProbeStderrMax {
				n := mcpProbeStderrMax - stderr.Len()
				b := ev.Bytes()
				if len(b) > n {
					b = b[:n]
				}
				_, _ = stderr.Write(b)
			}
			mu.Unlock()
		}
	}

	code, execErr := run(pctx, req, onEvent)

	mu.Lock()
	ok, scanErr := scanInitializeResponse(stdout.Bytes())
	if ready || ok {
		mu.Unlock()
		return nil
	}
	if rpcErr != nil {
		mu.Unlock()
		return &mcpProbeError{Server: name, Step: "response", Err: rpcErr}
	}
	if scanErr != nil {
		mu.Unlock()
		return &mcpProbeError{Server: name, Step: "response", Err: scanErr}
	}
	se := strings.TrimSpace(stderr.String())
	mu.Unlock()

	suffix := ""
	if se != "" {
		suffix = ": " + se
	}
	if execErr != nil && !errors.Is(execErr, context.Canceled) && !errors.Is(execErr, context.DeadlineExceeded) && pctx.Err() == nil {
		return &mcpProbeError{Server: name, Step: "start", Err: execErr}
	}
	if code == 124 || errors.Is(execErr, context.DeadlineExceeded) {
		return &mcpProbeError{Server: name, Step: "initialize",
			Err: fmt.Errorf("no initialize response within %s%s", timeout, suffix)}
	}
	return &mcpProbeError{Server: name, Step: "initialize",
		Err: fmt.Errorf("process exited code=%d before initialize response%s", code, suffix)}
}

// scanInitializeResponse 在已收到的 stdout 里找 id==1 的 JSON-RPC 响应。
// result 存在 → 就绪；error 存在 → 返回该错误。
func scanInitializeResponse(buf []byte) (bool, error) {
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, '\n')
		var line []byte
		if i < 0 {
			line, buf = buf, nil
		} else {
			line, buf = buf[:i], buf[i+1:]
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		if string(bytes.TrimSpace(msg.ID)) != "1" {
			continue
		}
		if msg.Error != nil {
			return false, fmt.Errorf("initialize error %d: %s", msg.Error.Code, msg.Error.Message)
		}
		if len(msg.Result) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// mcpReadyGateMode 是 BRIDGE_MCP_READY_GATE 的三态语义：默认降级、显式严格、
// 运维关闭。取值语义见文件头注释。
type mcpReadyGateMode int

const (
	mcpReadyGateDegrade mcpReadyGateMode = iota
	mcpReadyGateStrict
	mcpReadyGateOff
)

func mcpReadyGateModeFromEnv() mcpReadyGateMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(mcpReadyGateEnv))) {
	case "off", "0", "false", "no", "disable", "disabled":
		return mcpReadyGateOff
	case "strict", "on", "1", "true", "yes", "fail-closed":
		return mcpReadyGateStrict
	default:
		return mcpReadyGateDegrade
	}
}

// mcpReadyGateDisabled 读运维逃生口。
func mcpReadyGateDisabled() bool {
	return mcpReadyGateModeFromEnv() == mcpReadyGateOff
}

// mcpReadyGateTarget 只接受真正的 session/new / session/load RPC；
// prompt 文本或其它方法里出现 "session/new" 字样绝不能触发就绪门
// （2026-12-17 生产误杀根因：Transform 用子串匹配，门又把 0 servers 当缺
// lane_notify provider，导致正常 session/prompt 被拒）。
func mcpReadyGateTarget(raw []byte) (string, bool) {
	method, _ := parseDeferTarget(raw)
	return method, isSessionStartMethod(method)
}

// mcpGateFailure 统一处理门的失败：strict 保留旧的显式 fail-closed 日志与
// 错误；默认降级模式改记结构化警告并放行（继续跑 lane）。
func (r *acpRunner) mcpGateFailure(mode mcpReadyGateMode, servers []mcpServerConfig, reason, failTag string, err error) error {
	trace := ""
	if r != nil && r.cfg != nil {
		trace = r.cfg.trace
	}
	if mode == mcpReadyGateStrict {
		if failTag != "" {
			if r != nil && r.logf != nil {
				r.logf("%s trace=%s %v", failTag, trace, err)
			}
			fmt.Fprintf(os.Stderr, "[acp-remote] %s trace=%s %v\n", failTag, trace, err)
		}
		return err
	}
	msg := fmt.Sprintf("MCP-READY-WARN trace=%s servers=%d reason=%s err=%v mode=degrade", trace, len(servers), reason, err)
	if r != nil && r.logf != nil {
		r.logf("%s", msg)
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] %s\n", msg)
	return nil
}

// waitMCPGatePrepared 在 cwd 门路径上等待 ensureMCPTunnel 落定有效 wrapper。
// runTargets 要在拿到 session/new 的真实 cwd 后才签发 capability 并准备隧道，
// 而 Feed/Transform 可能先看到 session/new；这里按 2s/4s/8s 有界等待
// effective wrapper 出现，避免同一条 session/new 在 wrapper 晚落位时被误判。
func (r *acpRunner) waitMCPGatePrepared() {
	if mcpReadyGateDisabled() || r == nil || r.preBind == nil || r.f == nil || !r.f.mcpTunnel {
		return
	}
	if eff, _ := r.mcpWrapperEffective.Load().(string); eff != "" {
		return
	}
	for _, d := range mcpGatePrepareRetryDelays {
		if !r.migrationSleep(d) {
			return
		}
		if eff, _ := r.mcpWrapperEffective.Load().(string); eff != "" {
			return
		}
	}
}

// isBridgeWrapper 判断 command 是否 bridge 自己的 codeg-mcp 隧道客户端。
func isBridgeWrapper(command string, wrappers ...string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	if filepath.Base(command) == "codeg-mcp" {
		return true
	}
	for _, w := range wrappers {
		if w != "" && command == w {
			return true
		}
	}
	return false
}

// probeableMCPServers 拆出可探活的 server 与被跳过的 bridge wrapper。
func probeableMCPServers(servers []mcpServerConfig, wrappers ...string) (probe, skipped []mcpServerConfig) {
	for _, s := range servers {
		if isBridgeWrapper(s.Command, wrappers...) {
			skipped = append(skipped, s)
			continue
		}
		probe = append(probe, s)
	}
	return probe, skipped
}

// probeBridgeWrapper 对 bridge wrapper 类 server 做第一步存在性/可执行探活
// （远端 test -x）。wrapper 的 stdin 语义与一次性 exec 不兼容（见文件头），
// 所以这里先验「文件在且能执行」，随后由 mcpReadyGate 用保持 stdin 打开的
// 脚本做 initialize 握手。验不到则返回 step=wrapper 的可诊断错误，调用方
// 回显式 JSON-RPC 错误。command 含 "/" 按路径验，相对名按执行端 PATH 用
// command -v 解析后验。
func probeBridgeWrapper(ctx context.Context, run mcpExecFunc, srv mcpServerConfig, defaultCwd string, timeout time.Duration) error {
	name := srv.Name
	if name == "" {
		name = srv.Command
	}
	if run == nil {
		return &mcpProbeError{Server: name, Step: "wrapper", Err: errors.New("no exec runner")}
	}
	cmd := strings.TrimSpace(srv.Command)
	if cmd == "" {
		return &mcpProbeError{Server: name, Step: "wrapper", Err: errors.New("empty command")}
	}
	if timeout <= 0 {
		timeout = mcpProbeTimeout
	}
	var script string
	if strings.Contains(cmd, "/") {
		script = "test -x " + shQuote(cmd)
	} else {
		script = "p=$(command -v -- " + shQuote(cmd) + ") && test -n \"$p\" && test -x \"$p\""
	}
	cwd := srv.Cwd
	if cwd == "" {
		cwd = defaultCwd
	}
	timeoutS := int(timeout / time.Second)
	if timeoutS < 1 {
		timeoutS = 1
	}
	pctx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()
	code, err := run(pctx, client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", script},
		Cwd:      cwd,
		Env:      srv.Env,
		TimeoutS: timeoutS,
	}, nil)
	if err != nil && pctx.Err() == nil {
		return &mcpProbeError{Server: name, Step: "wrapper", Err: fmt.Errorf("probe %s: %w", cmd, err)}
	}
	if pctx.Err() != nil && ctx.Err() == nil {
		return &mcpProbeError{Server: name, Step: "wrapper", Err: fmt.Errorf("probe %s timed out after %s", cmd, timeout)}
	}
	if code != 0 {
		return &mcpProbeError{Server: name, Step: "wrapper", Err: fmt.Errorf("wrapper %s missing or not executable on executor (exit=%d); MCP tunnel install did not prepare it on this lease (check primary/fallback wrapper path under /work/.bridge/bin and /tmp/.bridge-mcp.secret)", cmd, code)}
	}
	return nil
}

// mcpTakeoverGate 是迁移/延迟绑定接管 session/load 前的最后一道门。
//
// 为什么不能只复用 mcpReadyGate：那一层对「mcpServers 为空」或「清单里
// 没有 codeg-mcp 条目」直接放行（没有可探的 wrapper），于是迁移时即使
// 目标租约没装 wrapper、或捕到的清单丢了 codeg-mcp，也会静默 session/load
// 成功，恢复后的工具集只剩原生 server，lane_notify 消失、模型落回 bash。
// 对声明了隧道（默认 -mcp-tunnel=true）的 Pi 会话，codeg-mcp 是 lane_notify
// 的唯一提供方，必须在下发前确认条目仍在；条目在时再交给 mcpReadyGate 做
// 目标租约上的存在性/可执行/initialize 探活。
func (r *acpRunner) mcpTakeoverGate(raw []byte) error {
	mode := mcpReadyGateModeFromEnv()
	if mode == mcpReadyGateOff {
		return nil
	}
	if r == nil {
		return nil
	}
	if r.f == nil || !r.f.mcpTunnel || r.cfg == nil || sched.Class(r.cfg.agent) != "pi" {
		return r.mcpReadyGate(raw)
	}
	servers := parseMCPServers(raw)
	eff, _ := r.mcpWrapperEffective.Load().(string)
	_, skipped := probeableMCPServers(servers, r.mcpCanonical, eff)
	if len(skipped) == 0 {
		err := fmt.Errorf("MCP tunnel wrapper (codeg-mcp) missing from takeover mcpServers (%d servers); refusing session/load without lane_notify provider", len(servers))
		if mode == mcpReadyGateStrict {
			if r.logf != nil {
				r.logf("MIGRATE-TAKEOVER-MCP-FAIL trace=%s %v", r.cfg.trace, err)
			}
			fmt.Fprintf(os.Stderr, "[acp-remote] MIGRATE-TAKEOVER-MCP-FAIL trace=%s %v\n", r.cfg.trace, err)
			return err
		}
		return r.mcpGateFailure(mode, servers, "lane_notify_provider_missing", "MIGRATE-TAKEOVER-MCP-FAIL", err)
	}
	return r.mcpReadyGate(raw)
}

// laneNotifyProviderProblem 检查「已装好 MCP 隧道 wrapper 的 Pi 会话」
// 是否还带着 codeg-mcp（lane_notify 的唯一提供方）。
//
// 迁移路径已有 mcpTakeoverGate；这里补的是新租约 bootstrap：wrapper 已生效
// 但 session/new 的 mcpServers 为空/只有原生 server 时，之前会静默放行成
// 一个没有 lane_notify 的会话（5591/5592 的工具集只剩 file/bash/edit/write）。
// 只有 eff != "" 时才判失败：wrapper 没装时既有 MCP-WRAPPER 分支会按需
// fail-closed，且不把「本来就没配 MCP」的 Pi 会话一刀切拒绝。
func (r *acpRunner) laneNotifyProviderProblem(servers []mcpServerConfig) error {
	if r == nil || r.f == nil || !r.f.mcpTunnel || r.cfg == nil ||
		sched.Class(r.cfg.agent) != "pi" {
		return nil
	}
	eff, _ := r.mcpWrapperEffective.Load().(string)
	if eff == "" {
		return nil
	}
	_, skipped := probeableMCPServers(servers, r.mcpCanonical, eff)
	if len(skipped) > 0 {
		return nil
	}
	return fmt.Errorf("MCP tunnel wrapper (codeg-mcp) missing from session mcpServers (%d servers); refusing to start without the lane_notify provider", len(servers))
}

// mcpReadyGate 在放行一行真正的 session/new（新建）或 session/load（恢复）
// 之前做就绪探活；非 session/* 方法（例如带 "session/new" 字样的 prompt）、
// 已关闭门、或无 MCP server 时放行（本地回退没有远端可探）。
//
// 隧道 wrapper 也在这里探活：先验存在性/可执行（probeBridgeWrapper，保持
// 既有 stdin 语义不兼容约束），再用保持 stdin 打开的脚本做 initialize
// 握手（见 mcpWrapperProbeExecReq）。降级模式失败记结构化 MCP-READY-WARN
// 并继续跑 lane；strict 模式 fail-closed：返回错误，调用方回 JSON-RPC 错误
// 并丢弃该行，不再静默退回只有原生工具的会话。
//   - BRIDGE_MCP_READY_GATE 取值语义见文件头（off=关闭；默认降级；strict=拒绝）；
//   - -mcp-tunnel=false 是显式选择不通隧道：记录 MCP-WRAPPER-SKIP 后放行；
//   - cwd 门路径先有界等待 wrapper 晚落位（2s/4s/8s=14s）；
//   - 请求了 wrapper 但 ensureMCPTunnel 没给出有效路径：降级告警放行/strict 报错；
//   - wrapper 缺失/不可执行或握手失败（含 2s/4s 重试）：降级告警放行/strict 报错；
//   - 原生 server 照旧探活（降级告警放行/strict 报错）。
func (r *acpRunner) mcpReadyGate(raw []byte) error {
	return r.mcpReadyGateWithWait(raw, true)
}

// mcpReadyGateWithWait 的 wait 参数让 setupIO 在已走完 waitMCPGatePrepared
// 并按落定 eff 改写完 session/new 后复用同一套判定，避免 cwd 门等待预算
// 被重复计一次（最坏 28s）。
func (r *acpRunner) mcpReadyGateWithWait(raw []byte, wait bool) error {
	mode := mcpReadyGateModeFromEnv()
	if mode == mcpReadyGateOff || r == nil {
		return nil
	}
	if _, ok := mcpReadyGateTarget(raw); !ok {
		return nil
	}
	servers := parseMCPServers(raw)
	// cwd 门（preBind）路径：Feed 可能早于 runTargets/ensureMCPTunnel 收到
	// session/new；有界等待 wrapper 落定后再判断 provider/探活。
	if wait {
		r.waitMCPGatePrepared()
	}
	if r.preBind != nil && r.f != nil && r.f.mcpTunnel {
		if eff, _ := r.mcpWrapperEffective.Load().(string); eff == "" {
			err := errors.New("MCP tunnel wrapper is configured but not effective after bounded prepare wait (ensureMCPTunnel returned empty)")
			return r.mcpGateFailure(mode, servers, "wrapper_not_effective", "MCP-WRAPPER-FAIL", err)
		}
	}
	if err := r.laneNotifyProviderProblem(servers); err != nil {
		return r.mcpGateFailure(mode, servers, "lane_notify_provider_missing", "MCP-LANE-PROVIDER-FAIL", err)
	}
	if len(servers) == 0 {
		return nil
	}
	logf := r.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	eff, _ := r.mcpWrapperEffective.Load().(string)
	probe, skipped := probeableMCPServers(servers, r.mcpCanonical, eff)
	tunnelDisabled := r.f != nil && !r.f.mcpTunnel
	tunnelRequested := r.f != nil && r.f.mcpTunnel
	for _, s := range skipped {
		logf("MCP-READY-SKIP server=%q reason=bridge-wrapper command=%s", s.Name, s.Command)
	}
	if tunnelDisabled {
		for _, s := range skipped {
			logf("MCP-WRAPPER-SKIP server=%q reason=tunnel-disabled command=%s", s.Name, s.Command)
		}
	} else if eff == "" && len(skipped) > 0 {
		for _, s := range skipped {
			logf("MCP-WRAPPER-SKIP server=%q reason=no-effective-wrapper command=%s", s.Name, s.Command)
		}
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	remoteCwd := ""
	if r.cfg != nil {
		remoteCwd = r.cfg.remoteCwd
	}
	var execFn mcpExecFunc
	if r.mcpExecOverride != nil {
		execFn = r.mcpExecOverride
	} else if c := r.activeClient.Load(); c != nil {
		execFn = c.Exec
	}
	if execFn == nil {
		for _, s := range skipped {
			logf("MCP-READY-SKIP server=%q reason=bridge-wrapper probe=skipped-no-exec command=%s", s.Name, s.Command)
		}
		if len(probe) == 0 {
			return nil
		}
		logf("MCP-READY-SKIP servers=%d reason=no active client", len(probe))
		return nil
	}
	if !tunnelDisabled && tunnelRequested && eff == "" && len(skipped) > 0 {
		err := errors.New("MCP tunnel wrapper is configured but not effective (ensureMCPTunnel returned empty)")
		return r.mcpGateFailure(mode, servers, "wrapper_not_effective", "MCP-WRAPPER-FAIL", err)
	}
	cfg := mcpProbeConfig{
		exec:       execFn,
		cwd:        remoteCwd,
		timeout:    mcpProbeTimeout,
		sessionEnv: r.envPairs,
		logf:       logf,
	}
	if !tunnelDisabled && len(skipped) > 0 {
		for _, s := range skipped {
			if err := probeBridgeWrapper(ctx, execFn, s, remoteCwd, mcpProbeTimeout); err != nil {
				logf("MCP-READY-FAIL server=%q step=%s err=%v", s.Name, mcpProbeStep(err), err)
				return r.mcpGateFailure(mode, servers, "wrapper_probe_failed", "MCP-READY-FAIL", err)
			}
			logf("MCP-READY-WRAPPER-OK server=%q command=%s", s.Name, s.Command)
		}
		var wrapperProbe []mcpServerConfig
		for _, s := range skipped {
			ws := s
			if eff != "" {
				ws.Command = eff
			}
			wrapperProbe = append(wrapperProbe, ws)
		}
		if len(wrapperProbe) > 0 {
			if err := waitMCPWrapperReady(ctx, wrapperProbe, cfg); err != nil {
				return r.mcpGateFailure(mode, servers, "wrapper_initialize_failed", "MCP-WRAPPER-FAIL", err)
			}
		}
	}
	if len(probe) == 0 {
		return nil
	}
	if err := waitMCPReady(ctx, probe, cfg); err != nil {
		return r.mcpGateFailure(mode, servers, "native_mcp_probe_failed", "MCP-READY-FAIL", err)
	}
	return nil
}

// rejectSessionNew 把 session/new 或 session/load 的 id 原样带回一条 JSON-RPC 错误响应，
// 明确告诉客户端 MCP initialize 未就绪；调用方随后丢弃原始行（不转发）。
func (r *acpRunner) rejectSessionNew(raw []byte, cause error) {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(raw), &msg)
	id := msg.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	resp := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{JSONRPC: "2.0", ID: id}
	resp.Error.Code = -32603
	resp.Error.Message = "MCP initialize not ready: " + cause.Error()
	out, err := json.Marshal(resp)
	if err != nil {
		return
	}
	out = append(out, '\n')
	w := r.rawOutWriter
	if w == nil {
		w = r.outWriter
	}
	if w != nil {
		_, _ = w.Write(out)
	}
	if r.logf != nil {
		r.logf("ACP-MCP-READY-REJECT trace=%s err=%v", r.cfg.trace, cause)
	}
}
