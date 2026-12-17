package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

const fakeInitOK = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"fake","version":"1"}}}` + "\n"

// fakeMCPExec 模拟执行端 stdio server（不依赖真实 MCP server）。
type fakeMCPExec struct {
	calls        int
	failCount    int
	failCode     int
	failErr      error
	out          string
	waitOnCancel bool
	canceled     bool
	requests     []client.ExecReq
}

func (f *fakeMCPExec) run(ctx context.Context, req client.ExecReq, onEvent func(client.Event)) (int, error) {
	f.calls++
	f.requests = append(f.requests, req)
	if f.failCount > 0 {
		f.failCount--
		return f.failCode, f.failErr
	}
	if f.out != "" {
		onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.out))})
	}
	if f.waitOnCancel {
		<-ctx.Done()
		f.canceled = true
		return -1, ctx.Err()
	}
	return f.failCode, f.failErr
}

func testProbeCfg(run mcpExecFunc) mcpProbeConfig {
	return mcpProbeConfig{exec: run, cwd: "/work", timeout: 100 * time.Millisecond}
}

// 验收用例：initialize 第三次才就绪仍通过（2s、4s 节拍）。
func TestWaitMCPReadyThirdAttempt(t *testing.T) {
	fe := &fakeMCPExec{failCount: 2, failCode: 1, failErr: errors.New("not ready"), out: fakeInitOK, waitOnCancel: true}
	var sleeps []time.Duration
	cfg := testProbeCfg(fe.run)
	cfg.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	logf, logs := collectLogf()
	cfg.logf = logf

	servers := []mcpServerConfig{{Name: "linuxdo", Command: "/work/bin/linuxdo-mcp"}}
	if err := waitMCPReady(context.Background(), servers, cfg); err != nil {
		t.Fatalf("第三次应就绪：%v", err)
	}
	if fe.calls != 3 {
		t.Fatalf("应探活 3 次，实际 %d", fe.calls)
	}
	if len(sleeps) != 2 || sleeps[0] != 2*time.Second || sleeps[1] != 4*time.Second {
		t.Fatalf("重试节拍应为 2s、4s：%v", sleeps)
	}
	if !strings.Contains(strings.Join(*logs, "\n"), `MCP-READY-OK server="linuxdo"`) {
		t.Fatalf("应记就绪日志：%v", *logs)
	}
}

// 验收用例：6 秒内未就绪报明确错（含 server 名与失败步骤）。
func TestWaitMCPReadyTimeoutError(t *testing.T) {
	fe := &fakeMCPExec{failCount: 100, failCode: 124}
	var sleeps []time.Duration
	cfg := testProbeCfg(fe.run)
	cfg.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	servers := []mcpServerConfig{{Name: "linuxdo", Command: "/work/bin/linuxdo-mcp"}}

	err := waitMCPReady(context.Background(), servers, cfg)
	if err == nil {
		t.Fatal("应报错")
	}
	msg := err.Error()
	if !strings.Contains(msg, "linuxdo") || !strings.Contains(msg, "step=initialize") {
		t.Fatalf("错误应含 server 名与步骤：%v", err)
	}
	if fe.calls != 3 {
		t.Fatalf("应探活 3 次，实际 %d", fe.calls)
	}
	var total time.Duration
	for _, d := range sleeps {
		total += d
	}
	if len(sleeps) != 2 || total != 6*time.Second {
		t.Fatalf("重试等待应共 6s：%v", sleeps)
	}
}

func TestProbeInitializeHandshake(t *testing.T) {
	// 先来一条无关通知，再来 initialize result。
	fe := &fakeMCPExec{
		out:          `{"jsonrpc":"2.0","method":"notifications/progress"}` + "\n" + fakeInitOK,
		waitOnCancel: true,
	}
	srv := mcpServerConfig{Name: "linuxdo", Command: "/work/bin/linuxdo-mcp", Args: []string{"--root", "/work"}, Env: map[string]string{"A": "b"}, Cwd: "/work/proj"}
	if err := probeMCPInitialize(context.Background(), fe.run, srv, "/work", time.Second); err != nil {
		t.Fatalf("握手应成功：%v", err)
	}
	req := fe.requests[0]
	if req.Argv[0] != "/work/bin/linuxdo-mcp" || req.Argv[1] != "--root" {
		t.Fatalf("argv 不对：%v", req.Argv)
	}
	if req.Cwd != "/work/proj" || req.Env["A"] != "b" {
		t.Fatalf("cwd/env 未透传：%+v", req)
	}
	if !strings.Contains(req.Stdin, `"method":"initialize"`) {
		t.Fatalf("stdin 应为 initialize：%q", req.Stdin)
	}
	if !fe.canceled {
		t.Fatal("握手成功后应取消 exec（不留进程）")
	}
}

func TestProbeInitializeCwdFallback(t *testing.T) {
	fe := &fakeMCPExec{out: fakeInitOK, waitOnCancel: true}
	srv := mcpServerConfig{Name: "x", Command: "/work/bin/x"}
	if err := probeMCPInitialize(context.Background(), fe.run, srv, "/work/session", time.Second); err != nil {
		t.Fatalf("应成功：%v", err)
	}
	if fe.requests[0].Cwd != "/work/session" {
		t.Fatalf("空 cwd 应回退会话目录：%q", fe.requests[0].Cwd)
	}
}

func TestProbeInitializeErrorResponse(t *testing.T) {
	fe := &fakeMCPExec{
		out:          `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"boom"}}` + "\n",
		waitOnCancel: true,
	}
	srv := mcpServerConfig{Name: "bad", Command: "/work/bin/bad"}
	err := probeMCPInitialize(context.Background(), fe.run, srv, "/work", time.Second)
	if err == nil {
		t.Fatal("error 响应应报错")
	}
	if !strings.Contains(err.Error(), `"bad"`) || !strings.Contains(err.Error(), "step=response") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("错误应含 server/步骤/原因：%v", err)
	}
}

func TestProbeInitializeNoResponse(t *testing.T) {
	fe := &fakeMCPExec{failCount: 1, failCode: 124}
	srv := mcpServerConfig{Name: "slow", Command: "/work/bin/slow"}
	err := probeMCPInitialize(context.Background(), fe.run, srv, "/work", 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "step=initialize") || !strings.Contains(err.Error(), "slow") {
		t.Fatalf("超时应报 step=initialize：%v", err)
	}
}

func TestProbeInitializeStartError(t *testing.T) {
	fe := &fakeMCPExec{failCount: 1, failCode: -1, failErr: errors.New("dial fail")}
	srv := mcpServerConfig{Name: "dead", Command: "/work/bin/dead"}
	err := probeMCPInitialize(context.Background(), fe.run, srv, "/work", 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "step=start") || !strings.Contains(err.Error(), "dial fail") {
		t.Fatalf("启动失败应报 step=start：%v", err)
	}
}

func TestProbeEmptyCommand(t *testing.T) {
	err := probeMCPInitialize(context.Background(), (&fakeMCPExec{}).run, mcpServerConfig{Name: "cfg"}, "/work", time.Second)
	if err == nil || !strings.Contains(err.Error(), "step=config") {
		t.Fatalf("空 command 应报 step=config：%v", err)
	}
}

func TestProbeableMCPServersSkipsBridgeWrapper(t *testing.T) {
	servers := []mcpServerConfig{
		{Name: "codeg-mcp", Command: "/work/.bridge/bin/codeg-mcp"},
		{Name: "linuxdo", Command: "/work/.local/bin/linuxdo-mcp"},
		{Name: "canonical", Command: "/custom/wrapper"},
	}
	probe, skipped := probeableMCPServers(servers, "/custom/wrapper")
	if len(probe) != 1 || probe[0].Name != "linuxdo" {
		t.Fatalf("只应探原生 server：%+v", probe)
	}
	if len(skipped) != 2 {
		t.Fatalf("应跳过两个 bridge wrapper：%+v", skipped)
	}
	if !isBridgeWrapper("codeg-mcp") || !isBridgeWrapper("/usr/local/bin/codeg-mcp") {
		t.Fatal("basename codeg-mcp 应识别为 wrapper")
	}
	if isBridgeWrapper("/work/.local/bin/linuxdo-mcp") {
		t.Fatal("原生 server 不应识别为 wrapper")
	}
}

func TestWaitMCPReadyNoServers(t *testing.T) {
	if err := waitMCPReady(context.Background(), nil, mcpProbeConfig{}); err != nil {
		t.Fatalf("无 server 应直接通过：%v", err)
	}
}

func TestMCPReadyGateDisabledAndNoClient(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"x","command":"/work/bin/x"}]}}`)
	logf, logs := collectLogf()
	r := &acpRunner{cfg: &acpConfig{remoteCwd: "/work"}, logf: logf}

	t.Setenv(mcpReadyGateEnv, "off")
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("关闭门后应放行：%v", err)
	}

	t.Setenv(mcpReadyGateEnv, "")
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("无活动执行端应放行：%v", err)
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "MCP-READY-SKIP") {
		t.Fatalf("应记跳过日志：%v", *logs)
	}
	if err := r.mcpReadyGate([]byte(`{"method":"session/new","params":{}}`)); err != nil {
		t.Fatalf("无 mcpServers 应放行：%v", err)
	}
}

func TestRejectSessionNewErrorResponse(t *testing.T) {
	var buf bytes.Buffer
	r := &acpRunner{cfg: &acpConfig{trace: "t1"}, rawOutWriter: &buf}
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[]}}`)
	cause := &mcpProbeError{Server: "linuxdo", Step: "initialize", Err: errors.New("boom")}
	r.rejectSessionNew(line, cause)

	var resp struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("错误响应不是合法 JSON：%v\n%s", err, buf.String())
	}
	if resp.JSONRPC != "2.0" || resp.ID != 7 {
		t.Fatalf("id/版本不对：%+v", resp)
	}
	if !strings.Contains(resp.Error.Message, "linuxdo") || !strings.Contains(resp.Error.Message, "step=initialize") {
		t.Fatalf("错误消息应含 server 与步骤：%q", resp.Error.Message)
	}
}

func TestMergeProbeEnv(t *testing.T) {
	cases := []struct {
		name       string
		serverEnv  map[string]string
		sessionEnv []string
		wantEnv    map[string]string
		wantAdded  []string
		wantOver   []string
	}{
		{
			name:       "会话键补进空 server Env",
			serverEnv:  nil,
			sessionEnv: []string{"GPTLOAD_AUTH_KEY=k", "LINUXDO_TOKEN=t"},
			wantEnv:    map[string]string{"GPTLOAD_AUTH_KEY": "k", "LINUXDO_TOKEN": "t"},
			wantAdded:  []string{"GPTLOAD_AUTH_KEY", "LINUXDO_TOKEN"},
		},
		{
			name:       "同名键 server 优先",
			serverEnv:  map[string]string{"SHARED": "server"},
			sessionEnv: []string{"SHARED=session", "EXTRA=x"},
			wantEnv:    map[string]string{"SHARED": "server", "EXTRA": "x"},
			wantAdded:  []string{"EXTRA"},
			wantOver:   []string{"SHARED"},
		},
		{
			name:       "会话内部重复以后者为准",
			serverEnv:  nil,
			sessionEnv: []string{"K=first", "K=second"},
			wantEnv:    map[string]string{"K": "second"},
			wantAdded:  []string{"K"},
		},
		{
			name:       "值里含等号只切第一个",
			serverEnv:  nil,
			sessionEnv: []string{"JSON={\"a\":\"b=c\"}"},
			wantEnv:    map[string]string{"JSON": "{\"a\":\"b=c\"}"},
			wantAdded:  []string{"JSON"},
		},
		{
			name:       "格式错误条目跳过",
			serverEnv:  nil,
			sessionEnv: []string{"NOEQUALS", "=empty-key", "", "OK=v"},
			wantEnv:    map[string]string{"OK": "v"},
			wantAdded:  []string{"OK"},
		},
		{
			name:       "两者都空",
			serverEnv:  nil,
			sessionEnv: nil,
			wantEnv:    map[string]string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, added, over := mergeProbeEnv(tc.serverEnv, tc.sessionEnv)
			if len(got) != len(tc.wantEnv) {
				t.Fatalf("合并后 Env = %v，想要 %v", got, tc.wantEnv)
			}
			for k, v := range tc.wantEnv {
				if got[k] != v {
					t.Fatalf("合并后 Env[%q] = %q，想要 %q", k, got[k], v)
				}
			}
			if strings.Join(added, ",") != strings.Join(tc.wantAdded, ",") {
				t.Fatalf("added = %v，想要 %v", added, tc.wantAdded)
			}
			if strings.Join(over, ",") != strings.Join(tc.wantOver, ",") {
				t.Fatalf("overridden = %v，想要 %v", over, tc.wantOver)
			}
		})
	}
}

func TestWaitMCPReadyMergesSessionEnv(t *testing.T) {
	fe := &fakeMCPExec{out: fakeInitOK, waitOnCancel: true}
	cfg := testProbeCfg(fe.run)
	cfg.sessionEnv = []string{
		"GPTLOAD_AUTH_KEY=sk-secret-value",
		"LINUXDO_TOKEN=tok-secret-value",
		"SHARED=session-value",
		"BRIDGE_TRACE_ID=trace-1",
	}
	logf, logs := collectLogf()
	cfg.logf = logf
	servers := []mcpServerConfig{{
		Name:    "linuxdo",
		Command: "/work/bin/linuxdo-mcp",
		Env:     map[string]string{"SHARED": "server-value"},
	}}
	if err := waitMCPReady(context.Background(), servers, cfg); err != nil {
		t.Fatalf("应就绪：%v", err)
	}
	if len(fe.requests) != 1 {
		t.Fatalf("应探活 1 次，实际 %d", len(fe.requests))
	}
	env := fe.requests[0].Env
	if env["GPTLOAD_AUTH_KEY"] != "sk-secret-value" || env["LINUXDO_TOKEN"] != "tok-secret-value" {
		t.Fatalf("会话 -env 未进探活 Env：%v", env)
	}
	if env["SHARED"] != "server-value" {
		t.Fatalf("同名键应以 server Env 为准：SHARED=%q", env["SHARED"])
	}
	if env["BRIDGE_TRACE_ID"] != "trace-1" {
		t.Fatalf("trace ID 也应随会话 -env 进探活：%v", env)
	}
	// 调用方的 servers 不应被原地改写。
	if len(servers[0].Env) != 1 || servers[0].Env["SHARED"] != "server-value" {
		t.Fatalf("调用方 servers 被改写：%v", servers[0].Env)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-READY-ENV server="linuxdo"`) {
		t.Fatalf("应记合并日志：%v", *logs)
	}
	for _, name := range []string{"GPTLOAD_AUTH_KEY", "LINUXDO_TOKEN", "SHARED"} {
		if !strings.Contains(joined, name) {
			t.Fatalf("合并日志应含键名 %s：%v", name, *logs)
		}
	}
	for _, secret := range []string{"sk-secret-value", "tok-secret-value"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("日志绝不能含密钥值 %q：%v", secret, *logs)
		}
	}
}

func TestWaitMCPReadyNoSessionEnv(t *testing.T) {
	fe := &fakeMCPExec{out: fakeInitOK, waitOnCancel: true}
	cfg := testProbeCfg(fe.run)
	servers := []mcpServerConfig{{
		Name:    "linuxdo",
		Command: "/work/bin/linuxdo-mcp",
		Env:     map[string]string{"A": "b"},
	}}
	if err := waitMCPReady(context.Background(), servers, cfg); err != nil {
		t.Fatalf("应就绪：%v", err)
	}
	env := fe.requests[0].Env
	if len(env) != 1 || env["A"] != "b" {
		t.Fatalf("无会话 -env 时探活 Env 应与原来一致：%v", env)
	}
}

// wrapper 不再静默跳过：门开启且没拿到有效 wrapper 路径时记
// MCP-WRAPPER-SKIP（no-effective-wrapper），无活动执行端时仍记
// MCP-READY-SKIP；绝不会把 wrapper 当作原生 server 用一次性 stdin 探活。
func TestMCPReadyGateSkipsWrapperLogsSkip(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"},{"name":"linuxdo","command":"/work/.local/bin/linuxdo-mcp"}]}}`)
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", trace: "trace-skip"},
		f:    &acpFlags{mcpTunnel: true},
		logf: logf,
	}
	t.Setenv(mcpReadyGateEnv, "")
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("无活动执行端应放行：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-READY-SKIP server="codeg-mcp" reason=bridge-wrapper`) {
		t.Fatalf("应记 wrapper 跳过日志：%v", *logs)
	}
	if !strings.Contains(joined, `MCP-WRAPPER-SKIP server="codeg-mcp" reason=no-effective-wrapper`) {
		t.Fatalf("应记 wrapper 无有效路径日志：%v", *logs)
	}
	if strings.Contains(joined, `MCP-READY-OK server="codeg-mcp"`) || strings.Contains(joined, `MCP-READY-FAIL server="codeg-mcp"`) {
		t.Fatalf("wrapper 不应走原生探活：%v", *logs)
	}
	if !strings.Contains(joined, "MCP-READY-SKIP servers=1 reason=no active client") {
		t.Fatalf("原生 server 无执行端时应记跳过（只剩 1 个待探）：%v", *logs)
	}
}

// 验收：请求了隧道 wrapper、但 ensureMCPTunnel 没给出有效路径时，门必须
// fail-closed（返回错误 + MCP-WRAPPER-FAIL），不能静默退回原生工具。
func TestMCPReadyGateFailsClosedWhenWrapperNotEffective(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"}]}}`)
	logf, logs := collectLogf()
	c := client.New(client.Backend{Name: "fake", URL: "http://127.0.0.1:1"})
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", trace: "trace-fail"},
		f:    &acpFlags{mcpTunnel: true},
		logf: logf,
	}
	r.activeClient.Store(c)
	t.Setenv(mcpReadyGateEnv, "strict")
	err := r.mcpReadyGate(line)
	if err == nil || !strings.Contains(err.Error(), "not effective") {
		t.Fatalf("wrapper 未生效应 fail-closed：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "MCP-WRAPPER-FAIL") || !strings.Contains(joined, "trace-fail") {
		t.Fatalf("应记显式失败日志：%v", *logs)
	}
}

// -mcp-tunnel=false 是显式选择不通隧道：记录 MCP-WRAPPER-SKIP 后放行，
// 不伪装成隧道可用，也不触发 fail-closed。
func TestMCPReadyGateWrapperDisabledIsExplicit(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"}]}}`)
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", trace: "trace-off"},
		f:    &acpFlags{mcpTunnel: false},
		logf: logf,
	}
	t.Setenv(mcpReadyGateEnv, "")
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("显式关闭隧道应放行：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-WRAPPER-SKIP server="codeg-mcp" reason=tunnel-disabled`) {
		t.Fatalf("应记显式跳过日志：%v", *logs)
	}
}

// wrapper 探活必须保持 stdin 打开（管道喂 initialize 后 sleep 压住写端），
// 不能把 initialize 塞进一次性 ExecReq.Stdin（EOF 0.2s 即关 WS）。
func TestProbeMCPWrapperInitializeKeepsStdinOpen(t *testing.T) {
	fe := &fakeMCPExec{out: fakeInitOK, waitOnCancel: true}
	srv := mcpServerConfig{
		Name:    "codeg-mcp",
		Command: "/work/.bridge/bin/codeg-mcp",
		Args:    []string{"--url", "wss://example.invalid/v1/mcp"},
		Env:     map[string]string{"A": "b"},
		Cwd:     "/work/proj",
	}
	if err := probeMCPWrapperInitialize(context.Background(), fe.run, srv, "/work", time.Second); err != nil {
		t.Fatalf("wrapper 握手应成功：%v", err)
	}
	req := fe.requests[0]
	if len(req.Argv) != 3 || req.Argv[0] != "/bin/sh" || req.Argv[1] != "-c" {
		t.Fatalf("wrapper 探活应走 /bin/sh -c：%v", req.Argv)
	}
	if req.Stdin != "" {
		t.Fatalf("不能走一次性 stdin（会立刻 EOF）：%q", req.Stdin)
	}
	if req.Cwd != "/work/proj" || req.Env["A"] != "b" {
		t.Fatalf("cwd/env 未透传：%+v", req)
	}
	script := req.Argv[2]
	for _, want := range []string{"base64 -d", "sleep ", shQuote(srv.Command), shQuote(srv.Args[1]), shQuote(base64.StdEncoding.EncodeToString([]byte(mcpInitializeRequest)))} {
		if !strings.Contains(script, want) {
			t.Errorf("脚本缺 %q：%s", want, script)
		}
	}
	if !fe.canceled {
		t.Fatal("握手成功后应取消 exec（不留进程）")
	}
}

// wrapper 重试走 2s/4s 节拍，并打 MCP-WRAPPER-RETRY/OK 日志。
func TestWaitMCPWrapperReadyRetriesAndLogs(t *testing.T) {
	fe := &fakeMCPExec{failCount: 2, failCode: 1, out: fakeInitOK, waitOnCancel: true}
	var sleeps []time.Duration
	cfg := testProbeCfg(fe.run)
	cfg.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	logf, logs := collectLogf()
	cfg.logf = logf
	servers := []mcpServerConfig{{Name: "codeg-mcp", Command: "/work/.bridge/bin/codeg-mcp"}}
	if err := waitMCPWrapperReady(context.Background(), servers, cfg); err != nil {
		t.Fatalf("第三次应就绪：%v", err)
	}
	if fe.calls != 3 {
		t.Fatalf("应探活 3 次，实际 %d", fe.calls)
	}
	if len(sleeps) != 2 || sleeps[0] != 2*time.Second || sleeps[1] != 4*time.Second {
		t.Fatalf("重试节拍应为 2s、4s：%v", sleeps)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-WRAPPER-OK server="codeg-mcp"`) {
		t.Fatalf("应记 wrapper 就绪日志：%v", *logs)
	}
	if !strings.Contains(joined, "MCP-WRAPPER-RETRY attempt=2") {
		t.Fatalf("应记重试日志：%v", *logs)
	}
}

// wrapper 失败必须显式（含 server 名、步骤、退出码），不能静默。
func TestWaitMCPWrapperReadyErrorIsExplicit(t *testing.T) {
	fe := &fakeMCPExec{failCount: 100, failCode: 127}
	cfg := testProbeCfg(fe.run)
	cfg.delays = []time.Duration{}
	servers := []mcpServerConfig{{Name: "codeg-mcp", Command: "/work/.bridge/bin/codeg-mcp"}}
	err := waitMCPWrapperReady(context.Background(), servers, cfg)
	if err == nil {
		t.Fatal("应报错")
	}
	msg := err.Error()
	for _, want := range []string{"codeg-mcp", "step=initialize", "code=127"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误缺 %q：%v", want, err)
		}
	}
}

// 新租约 bootstrap 回归：wrapper 已生效但 session/new 丢了 codeg-mcp
// （lane_notify 的唯一提供方）时必须 fail-closed，而不是静默放行成
// 一个只剩原生工具的会话（5591/5592）。
func TestMCPReadyGateFailsClosedWhenLaneNotifyProviderMissing(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	for _, tc := range []struct {
		name string
		mcp  string
	}{
		{"empty", `[]`},
		{"native-only", `[{"name":"native","command":"/work/bin/native-mcp"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logf, logs := collectLogf()
			r := &acpRunner{
				cfg:  &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-provider"},
				f:    &acpFlags{mcpTunnel: true},
				logf: logf,
			}
			r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
			line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":` + tc.mcp + `}}`)
			err := r.mcpReadyGate(line)
			if err == nil || !strings.Contains(err.Error(), "lane_notify") {
				t.Fatalf("缺 codeg-mcp 应 fail-closed 并说明 lane_notify：%v", err)
			}
			joined := strings.Join(*logs, "\n")
			if !strings.Contains(joined, "MCP-LANE-PROVIDER-FAIL") || !strings.Contains(joined, "trace-provider") {
				t.Fatalf("应记显式失败日志：%v", *logs)
			}
		})
	}
}

// 正向：codeg-mcp 在位时 provider 检查不误伤（无活动执行端时其余探活跳过）。
func TestMCPReadyGateKeepsLaneNotifyProvider(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-provider-ok"},
		f:    &acpFlags{mcpTunnel: true},
		logf: logf,
	}
	r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"}]}}`)
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("codeg-mcp 在位不应失败：%v", err)
	}
	if strings.Contains(strings.Join(*logs, "\n"), "MCP-LANE-PROVIDER-FAIL") {
		t.Fatalf("不应记 provider 失败：%v", *logs)
	}
}

func TestMCPReadyGateModeEnvSemantics(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want mcpReadyGateMode
	}{
		{"", mcpReadyGateDegrade},
		{"degrade", mcpReadyGateDegrade},
		{"warn", mcpReadyGateDegrade},
		{"unknown-spelling", mcpReadyGateDegrade},
		{"strict", mcpReadyGateStrict},
		{"on", mcpReadyGateStrict},
		{"1", mcpReadyGateStrict},
		{"true", mcpReadyGateStrict},
		{"yes", mcpReadyGateStrict},
		{"off", mcpReadyGateOff},
		{"0", mcpReadyGateOff},
		{"false", mcpReadyGateOff},
		{"no", mcpReadyGateOff},
		{"disable", mcpReadyGateOff},
	} {
		t.Setenv(mcpReadyGateEnv, tc.val)
		if got := mcpReadyGateModeFromEnv(); got != tc.want {
			t.Fatalf("mode(%q)=%v want %v", tc.val, got, tc.want)
		}
	}
}

// 2026-12-17 生产误杀回归：session/prompt 文本含 "session/new" 时绝不能进就绪门，
// 否则 parseMCPServers 返回 0 servers 并触发 lane_notify provider 拒绝。
func TestMCPReadyGateIgnoresPromptContainingSessionNew(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-prompt"},
		f:    &acpFlags{mcpTunnel: true},
		logf: logf,
	}
	r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
	line := []byte(`{"jsonrpc":"2.0","id":42,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"fix session/new and session/load mcpServers handling"}]}}`)
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("prompt 不应被就绪门拒绝：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if strings.Contains(joined, "MCP-READY-WARN") || strings.Contains(joined, "MCP-LANE-PROVIDER-FAIL") {
		t.Fatalf("prompt 不应触发 MCP 门告警/失败：%v", *logs)
	}
}

func newGatePipelineRunner(t *testing.T, trace string, withPreBind bool) (*acpRunner, *streamSink, *[]string, *io.PipeWriter) {
	t.Helper()
	t.Setenv(mcpReadyGateEnv, "")
	t.Setenv("BRIDGE_CRED_DISPATCH", "off")
	logf, logs := collectLogf()
	f := &acpFlags{
		adapter:     "/bin/false",
		mcpTunnel:   true,
		mcpWrapper:  "/usr/local/bin/codeg-mcp",
		syncMode:    "none",
		envFile:     true,
		fileEnv:     map[string]string{},
		pathRewrite: false,
	}
	cfg := &acpConfig{trace: trace, agent: "pi", remoteCwd: "/work", localCwd: "/work", estMB: 1}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	r.logf = logf
	if withPreBind {
		r.preBind = newDispatchCwdGate(r)
	}
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	t.Cleanup(func() {
		_ = inW.Close()
		if r.cancelRun != nil {
			r.cancelRun()
		}
	})
	return r, out, logs, inW
}

func waitRunnerInputContains(t *testing.T, r *acpRunner, want string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		if r.in != nil && r.in.End() > 0 {
			stop := make(chan struct{})
			p, _, err := r.in.Read(0, 2<<20, stop)
			close(stop)
			if err == nil {
				last = string(p)
				if strings.Contains(last, want) {
					return last
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("input did not contain %q within %s: %q", want, timeout, last)
	return ""
}

func TestSetupIOTransformIgnoresPromptContainingSessionNew(t *testing.T) {
	r, out, logs, inW := newGatePipelineRunner(t, "trace-prompt-io", false)
	r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
	r.mcpExecOverride = (&fakeGateExec{wrapperExit: 0}).run
	line := `{"jsonrpc":"2.0","id":42,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"fix session/new and session/load mcpServers handling"}]}}`
	if _, err := io.WriteString(inW, line+"\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	got := waitRunnerInputContains(t, r, `"session/prompt"`, 2*time.Second)
	if !strings.Contains(got, "fix session/new and session/load mcpServers handling") {
		t.Fatalf("prompt 内容丢失：%s", got)
	}
	if strings.Contains(out.String(), `"error"`) {
		t.Fatalf("prompt 不应收到 JSON-RPC error：%s", out.String())
	}
	joined := strings.Join(*logs, "\n")
	if strings.Contains(joined, "MCP-READY-WARN") || strings.Contains(joined, "MCP-LANE-PROVIDER-FAIL") {
		t.Fatalf("prompt 不应触发 MCP 门告警/失败：%s", joined)
	}
}

// cwd 门（preBind）路径：session/new 携带 codeg-mcp 时，字段经门重放后必须
// 完整保留（mcpServers/args/env），gate 探活通过并转发给 adapter。
func TestMCPReadyGateCwdGateSessionNewWithCodegMCPPasses(t *testing.T) {
	r, out, logs, inW := newGatePipelineRunner(t, "trace-cwd-mcp", true)
	eff := "/work/.bridge/bin/codeg-mcp"
	r.mcpWrapperEffective.Store(eff)
	r.mcpExecOverride = (&fakeGateExec{wrapperExit: 0}).run
	line := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/proj","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345","--features","feedback"],"env":{"KEEP":"V"}}]}}`
	if _, err := io.WriteString(inW, line+"\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	got := waitRunnerInputContains(t, r, `"session/new"`, 2*time.Second)
	for _, want := range []string{
		`"name":"codeg-mcp"`,
		`"command":"` + eff + `"`,
		`"tok12345"`,
		`"KEEP":"V"`,
		`lane`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("session/new 经 cwd 门后缺字段/未改写 %q：%s", want, got)
		}
	}
	if strings.Contains(out.String(), `"error"`) {
		t.Fatalf("不应回 JSON-RPC error：%s", out.String())
	}
	if joined := strings.Join(*logs, "\n"); strings.Contains(joined, "MCP-READY-WARN") {
		t.Fatalf("wrapper 就绪不应告警：%s", joined)
	}
}

// cwd 门慢启动/晚落位：Feed 先收到 session/new 时 eff 还是空，门按
// 2s/4s/8s 有界等待；wrapper 落位后必须改写生效路径并放行。
func TestMCPReadyGateCwdGateWaitsForLateWrapperPlacement(t *testing.T) {
	r, out, logs, inW := newGatePipelineRunner(t, "trace-late", true)
	eff := "/work/.bridge/bin/codeg-mcp"
	var sleeps []time.Duration
	r.sleepFn = func(d time.Duration) bool {
		sleeps = append(sleeps, d)
		if len(sleeps) == 1 {
			r.mcpWrapperEffective.Store(eff)
		}
		return true
	}
	r.mcpExecOverride = (&fakeGateExec{wrapperExit: 0}).run
	line := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/proj","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345"]}]}}`
	if _, err := io.WriteString(inW, line+"\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	got := waitRunnerInputContains(t, r, `"session/new"`, 2*time.Second)
	if !strings.Contains(got, `"command":"`+eff+`"`) {
		t.Fatalf("晚落位 wrapper 应改写 command：%s", got)
	}
	if len(sleeps) != 1 || sleeps[0] != mcpGatePrepareRetryDelays[0] {
		t.Fatalf("应只等待第一档预算 %v，实际 %v", mcpGatePrepareRetryDelays, sleeps)
	}
	if strings.Contains(out.String(), `"error"`) {
		t.Fatalf("晚落位不应回 JSON-RPC error：%s", out.String())
	}
	if joined := strings.Join(*logs, "\n"); strings.Contains(joined, "MCP-READY-WARN") {
		t.Fatalf("等待后 wrapper 就绪不应告警：%s", joined)
	}
}

// 默认降级：真缺 lane_notify provider（0 servers 或只剩原生 server）不得秒杀
// lane；结构警告含 trace/servers 数/reason 后放行。
func TestMCPReadyGateDegradesWhenLaneNotifyProviderMissing(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	for _, tc := range []struct {
		name  string
		mcp   string
		count string
	}{
		{"empty", `[]`, "servers=0"},
		{"native-only", `[{"name":"native","command":"/work/bin/native-mcp"}]`, "servers=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logf, logs := collectLogf()
			r := &acpRunner{
				cfg:  &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-degrade"},
				f:    &acpFlags{mcpTunnel: true},
				logf: logf,
			}
			r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
			line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":` + tc.mcp + `}}`)
			if err := r.mcpReadyGate(line); err != nil {
				t.Fatalf("默认降级模式不得拒绝 lane：%v", err)
			}
			joined := strings.Join(*logs, "\n")
			for _, want := range []string{
				"MCP-READY-WARN",
				"trace=trace-degrade",
				tc.count,
				"reason=lane_notify_provider_missing",
				"mode=degrade",
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("结构化告警缺 %q：%s", want, joined)
				}
			}
			if strings.Contains(joined, "MCP-LANE-PROVIDER-FAIL") {
				t.Fatalf("降级模式不应记 provider fail：%s", joined)
			}
		})
	}
}

func TestMCPReadyGateStrictRejectsLaneNotifyProviderMissing(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:  &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-strict"},
		f:    &acpFlags{mcpTunnel: true},
		logf: logf,
	}
	r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[]}}`)
	err := r.mcpReadyGate(line)
	if err == nil || !strings.Contains(err.Error(), "lane_notify") {
		t.Fatalf("strict 模式缺 provider 必须拒绝：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "MCP-LANE-PROVIDER-FAIL") || !strings.Contains(joined, "trace-strict") {
		t.Fatalf("strict 应记显式失败日志：%s", joined)
	}
}

// 默认降级：wrapper 探活失败也只告警并继续跑 lane（strict 拒绝由上面的旧测试覆盖）。
func TestMCPReadyGateDegradesWrapperProbeFailure(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	logf, logs := collectLogf()
	fe := &fakeGateExec{wrapperExit: 1}
	r := &acpRunner{
		cfg:             &acpConfig{remoteCwd: "/work", agent: "pi", trace: "trace-degrade-wrapper"},
		f:               &acpFlags{mcpTunnel: true},
		logf:            logf,
		mcpExecOverride: fe.run,
	}
	r.mcpWrapperEffective.Store("/work/.bridge/bin/codeg-mcp")
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/work/.bridge/bin/codeg-mcp"}]}}`)
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("默认降级模式 wrapper 探活失败不得拒绝 lane：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	for _, want := range []string{
		"MCP-READY-FAIL server=\"codeg-mcp\" step=wrapper",
		"MCP-READY-WARN",
		"trace=trace-degrade-wrapper",
		"servers=1",
		"reason=wrapper_probe_failed",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("降级告警缺 %q：%s", want, joined)
		}
	}
}

// cwd 门等待预算耗尽（wrapper 始终未生效）：总预算 2+4+8=14s，随后降级
// 记 wrapper_not_effective 结构化告警并继续，不得无界挂起或秒杀。
func TestMCPReadyGateCwdGateDegradesAfterPrepareBudget(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	logf, logs := collectLogf()
	f := &acpFlags{
		adapter:     "/bin/false",
		mcpTunnel:   true,
		mcpWrapper:  "/usr/local/bin/codeg-mcp",
		syncMode:    "none",
		envFile:     true,
		fileEnv:     map[string]string{},
		pathRewrite: false,
	}
	cfg := &acpConfig{trace: "trace-budget", agent: "pi", remoteCwd: "/work", localCwd: "/work", estMB: 1}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	r.logf = logf
	r.preBind = newDispatchCwdGate(r)
	var sleeps []time.Duration
	r.sleepFn = func(d time.Duration) bool {
		sleeps = append(sleeps, d)
		return true
	}
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	t.Cleanup(func() {
		_ = inW.Close()
		if r.cancelRun != nil {
			r.cancelRun()
		}
	})
	line := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/proj","mcpServers":[]}}`
	if _, err := io.WriteString(inW, line+"\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	got := waitRunnerInputContains(t, r, `"session/new"`, 2*time.Second)
	if !strings.Contains(got, `"mcpServers":[]`) {
		t.Fatalf("降级放行不应丢 session/new 字段：%s", got)
	}
	if len(sleeps) != len(mcpGatePrepareRetryDelays) {
		t.Fatalf("应耗尽全部准备预算 %v，实际 %v", mcpGatePrepareRetryDelays, sleeps)
	}
	var total time.Duration
	for i, d := range sleeps {
		if d != mcpGatePrepareRetryDelays[i] {
			t.Fatalf("等待节拍[%d]=%v want %v", i, d, mcpGatePrepareRetryDelays[i])
		}
		total += d
	}
	if total != 14*time.Second {
		t.Fatalf("准备预算应为 14s，实际 %v", total)
	}
	if strings.Contains(out.String(), `"error"`) {
		t.Fatalf("降级模式不得回 JSON-RPC error：%s", out.String())
	}
	joined := strings.Join(*logs, "\n")
	for _, want := range []string{
		"MCP-READY-WARN",
		"trace=trace-budget",
		"servers=0",
		"reason=wrapper_not_effective",
		"mode=degrade",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("预算耗尽告警缺 %q：%s", want, joined)
		}
	}
}
