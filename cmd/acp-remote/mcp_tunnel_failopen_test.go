package main

// MCP-TUNNEL-FAILOPEN-2128 回归测试：隧道首派发 fail-open 整链。
//
// 5268 实测：迁移租约上 /usr/local/bin/codeg-mcp 不存在、
// /tmp/.bridge-mcp.* 缺失，ensureMCPTunnel 失败只记「会话继续」日志并
// 置空 eff，mcpReadyGate 又跳过 bridge-wrapper 不探活，会话无声降级为
// 仅原生工具（lane_notify 全丢）。修复后必须证明：
//  1. wrapper 缺失/装不上 → 回退装到 /work/.bridge/bin/codeg-mcp 并
//     生效（调用方据此改写 mcpServers command）；
//  2. 首选已有非 bridge 客户端 → 不覆盖、同样回退；
//  3. 装成功却验不到可执行文件 → 按失败回退，不当成功；
//  4. 回退也失败 → 显式可诊断错误（含两头路径与原因），且 runTargets
//     经 mcpTunnelStep 换租约/终局给 session/new 回错误帧，绝不静默继续；
//  5. mcpReadyGate 对 wrapper 做存在性/可执行探活：缺失即拒绝，非 wrapper
//     原生 server 探活不回归；
//  6. 正常路径（首选装成功）与未配置密钥的旧行为不回归。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

const (
	failPrimaryWrapper  = "/usr/local/bin/codeg-mcp"
	failFallbackWrapper = mcpWrapperFallbackPath
)

// fakeTunnelExec 按远端 sh 脚本形态分发：chmod / 非bridge检查 / 安装 / test -x。
type fakeTunnelExec struct {
	installFail map[string]bool
	verifyFail  map[string]bool
	nonBridge   map[string]bool
	installOK   map[string]int
	verifyOK    map[string]int
}

func (f *fakeTunnelExec) findPath(joined string) string {
	for _, p := range []string{failPrimaryWrapper, failFallbackWrapper} {
		if strings.Contains(joined, p) {
			return p
		}
	}
	return ""
}

func (f *fakeTunnelExec) run(_ context.Context, req client.ExecReq, _ func(client.Event)) (int, error) {
	joined := strings.Join(req.Argv, " ")
	if len(req.Argv) > 0 && req.Argv[0] == "/bin/chmod" {
		return 0, nil
	}
	if strings.Contains(joined, "grep -q bridge-ws-mcp-client") {
		if p := f.findPath(joined); p != "" && f.nonBridge[p] {
			return 3, nil
		}
		return 0, nil
	}
	if strings.Contains(joined, "base64 -d >") {
		p := f.findPath(joined)
		if p != "" && f.installFail[p] {
			return 1, nil
		}
		if f.installOK == nil {
			f.installOK = map[string]int{}
		}
		f.installOK[p]++
		return 0, nil
	}
	if strings.Contains(joined, "test -x") {
		p := f.findPath(joined)
		if p != "" && f.verifyFail[p] {
			return 1, nil
		}
		if f.verifyOK == nil {
			f.verifyOK = map[string]int{}
		}
		f.verifyOK[p]++
		return 0, nil
	}
	return 0, nil
}

type fakeTunnel struct {
	exec     *fakeTunnelExec
	putErr   error
	putNames []string
}

func newFakeTunnel() *fakeTunnel {
	return &fakeTunnel{exec: &fakeTunnelExec{
		installFail: map[string]bool{},
		verifyFail:  map[string]bool{},
		nonBridge:   map[string]bool{},
		installOK:   map[string]int{},
		verifyOK:    map[string]int{},
	}}
}

func (f *fakeTunnel) ops() mcpTunnelOps {
	return mcpTunnelOps{
		putFile: func(_ context.Context, _, name string, _ []byte, _ int64) error {
			f.putNames = append(f.putNames, name)
			return f.putErr
		},
		exec: f.exec.run,
	}
}

func writeTunnelSecret(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp-secret")
	if err := os.WriteFile(p, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnsureMCPTunnelPrimaryOKNoFallback(t *testing.T) {
	ft := newFakeTunnel()
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err != nil {
		t.Fatalf("首选路径正常应成功：%v", err)
	}
	if eff != failPrimaryWrapper {
		t.Fatalf("eff = %q, want 首选 %q", eff, failPrimaryWrapper)
	}
	if ft.exec.installOK[failPrimaryWrapper] != 1 || ft.exec.installOK[failFallbackWrapper] != 0 {
		t.Fatalf("正常路径不应碰回退路径：install=%v", ft.exec.installOK)
	}
	if ft.exec.verifyOK[failPrimaryWrapper] != 1 {
		t.Fatalf("装后必须验可执行：verify=%v", ft.exec.verifyOK)
	}
}

func TestEnsureMCPTunnelWrapperMissingFallsBackAndRewrites(t *testing.T) {
	ft := newFakeTunnel()
	// 迁移租约场景：/usr/local/bin 不可写（uid 10001），首选装失败。
	ft.exec.installFail[failPrimaryWrapper] = true
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err != nil {
		t.Fatalf("回退成功应无错误：%v", err)
	}
	if eff != failFallbackWrapper {
		t.Fatalf("eff = %q, want 回退 %q", eff, failFallbackWrapper)
	}
	if ft.exec.installOK[failFallbackWrapper] != 1 {
		t.Fatalf("回退路径必须真的装：install=%v", ft.exec.installOK)
	}
	// 调用方拿 eff 改写 mcpServers command（Transform 的实际路径）。
	line := []byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/work/proj","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345"]}]}}`)
	out := rewriteMCPCommand(line, failPrimaryWrapper, eff)
	if !strings.Contains(string(out), `"command":"`+failFallbackWrapper+`"`) {
		t.Fatalf("mcpServers command 应指向回退路径：%s", out)
	}
}

func TestEnsureMCPTunnelInstallOKButWrapperMissingFallsBack(t *testing.T) {
	ft := newFakeTunnel()
	// 安装 exec 报成功、远端却没有可执行文件（5268「装完仍缺」形态）。
	ft.exec.verifyFail[failPrimaryWrapper] = true
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err != nil {
		t.Fatalf("验不到首选后回退成功应无错误：%v", err)
	}
	if eff != failFallbackWrapper {
		t.Fatalf("eff = %q, want 回退 %q（install 成功不等于 wrapper 存在）", eff, failFallbackWrapper)
	}
}

func TestEnsureMCPTunnelNonBridgePrimaryFallsBackWithoutOverwrite(t *testing.T) {
	ft := newFakeTunnel()
	ft.exec.nonBridge[failPrimaryWrapper] = true
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err != nil {
		t.Fatalf("非 bridge 首选应回退而非直接失败：%v", err)
	}
	if eff != failFallbackWrapper {
		t.Fatalf("eff = %q, want 回退 %q", eff, failFallbackWrapper)
	}
	if ft.exec.installOK[failPrimaryWrapper] != 0 {
		t.Fatalf("非 bridge 客户端绝不能覆盖：install=%v", ft.exec.installOK)
	}
}

func TestEnsureMCPTunnelFallbackFailureExplicitError(t *testing.T) {
	ft := newFakeTunnel()
	ft.exec.installFail[failPrimaryWrapper] = true
	ft.exec.installFail[failFallbackWrapper] = true
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err == nil {
		t.Fatal("两头都装不上必须显式报错，绝不静默放行")
	}
	if eff != "" {
		t.Fatalf("失败时 eff 必须为空（调用方据此终局）：%q", eff)
	}
	msg := err.Error()
	for _, want := range []string{"MCP tunnel wrapper unavailable", failPrimaryWrapper, failFallbackWrapper, "refusing silent degrade"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误应可诊断（含 %q）：%v", want, err)
		}
	}
}

func TestEnsureMCPTunnelSecretUploadFailureExplicitError(t *testing.T) {
	ft := newFakeTunnel()
	ft.putErr = errors.New("fs/put dial refused")
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", writeTunnelSecret(t), failPrimaryWrapper, false)
	if err == nil || eff != "" {
		t.Fatalf("secret 上传失败必须显式报错（eff=%q err=%v）", eff, err)
	}
	if !strings.Contains(err.Error(), "上传 secret") || !strings.Contains(err.Error(), "fs/put dial refused") {
		t.Fatalf("错误应带步骤与底层原因：%v", err)
	}
	if len(ft.exec.installOK) != 0 {
		t.Fatalf("secret 没上去就不该装 wrapper（必缺 /tmp/.bridge-mcp.secret）：%v", ft.exec.installOK)
	}
}

func TestEnsureMCPTunnelNoSecretConfiguredKeepsLegacyNil(t *testing.T) {
	ft := newFakeTunnel()
	missing := filepath.Join(t.TempDir(), "no-such-secret")
	eff, err := ensureMCPTunnelWithOps(context.Background(), ft.ops(), "wss://example.test/v1/mcp", missing, failPrimaryWrapper, false)
	if err != nil || eff != "" {
		t.Fatalf("未配置隧道应保持旧行为 (\"\", nil)，得 eff=%q err=%v", eff, err)
	}
	if len(ft.putNames) != 0 {
		t.Fatalf("未配置时不应上传任何文件：%v", ft.putNames)
	}
}

// --- mcpReadyGate wrapper 探活 ---

type fakeGateExec struct {
	wrapperExit int
	calls       []client.ExecReq
}

func (f *fakeGateExec) run(_ context.Context, req client.ExecReq, onEvent func(client.Event)) (int, error) {
	f.calls = append(f.calls, req)
	joined := strings.Join(req.Argv, " ")
	if strings.Contains(joined, "test -x") || strings.Contains(joined, "command -v") {
		return f.wrapperExit, nil
	}
	// 原生 server initialize 探活：回一条 id=1 result。
	if onEvent != nil {
		onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(fakeInitOK))})
	}
	return 0, nil
}

func gateRunnerWithExec(t *testing.T, run mcpExecFunc) (*acpRunner, *[]string) {
	t.Helper()
	logf, logs := collectLogf()
	r := &acpRunner{
		cfg:             &acpConfig{trace: "t-failopen", remoteCwd: "/work"},
		ctx:             context.Background(),
		logf:            logf,
		mcpExecOverride: run,
	}
	r.mcpWrapperEffective.Store(failFallbackWrapper)
	return r, logs
}

func TestMCPReadyGateWrapperMissingFailsExplicitly(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	fe := &fakeGateExec{wrapperExit: 1}
	r, logs := gateRunnerWithExec(t, fe.run)
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/work/.bridge/bin/codeg-mcp"}]}}`)
	err := r.mcpReadyGate(line)
	if err == nil {
		t.Fatal("wrapper 缺失/不可执行必须拒绝 session/new，绝不静默放行")
	}
	msg := err.Error()
	for _, want := range []string{`"codeg-mcp"`, "step=wrapper", "missing or not executable"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误应可诊断（含 %q）：%v", want, err)
		}
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-READY-FAIL server="codeg-mcp" step=wrapper`) {
		t.Fatalf("应记 wrapper 探活失败日志：%v", *logs)
	}
	if strings.Contains(joined, "MCP-READY-WRAPPER-OK") {
		t.Fatalf("探活失败不应记 OK：%v", *logs)
	}
}

func TestMCPReadyGateWrapperRelativeMissingFails(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	fe := &fakeGateExec{wrapperExit: 1}
	r, _ := gateRunnerWithExec(t, fe.run)
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"}]}}`)
	if err := r.mcpReadyGate(line); err == nil || !strings.Contains(err.Error(), "step=wrapper") {
		t.Fatalf("相对名 wrapper 缺失必须拒绝：%v", err)
	}
	found := false
	for _, c := range fe.calls {
		if strings.Contains(strings.Join(c.Argv, " "), "command -v") {
			found = true
		}
	}
	if !found {
		t.Fatalf("相对名应走执行端 PATH 解析探活，calls=%+v", fe.calls)
	}
}

func TestMCPReadyGateWrapperPresentPassesAndNativeStillProbed(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	fe := &fakeGateExec{wrapperExit: 0}
	r, logs := gateRunnerWithExec(t, fe.run)
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/work/.bridge/bin/codeg-mcp"},{"name":"linuxdo","command":"/work/.local/bin/linuxdo-mcp"}]}}`)
	if err := r.mcpReadyGate(line); err != nil {
		t.Fatalf("wrapper 在且原生就绪应放行：%v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, `MCP-READY-WRAPPER-OK server="codeg-mcp"`) {
		t.Fatalf("应记 wrapper 探活通过：%v", *logs)
	}
	if !strings.Contains(joined, `MCP-READY-OK server="linuxdo"`) {
		t.Fatalf("原生 server 应照常 initialize 探活：%v", *logs)
	}
	// wrapper 现在也做 initialize 握手；必须经 shell 管道保持 stdin 打开，
	// 不能把 wrapper 直接当 argv[0]（stdin 立即关闭会误报）。
	foundWrapperShell := false
	for _, c := range fe.calls {
		joined := strings.Join(c.Argv, " ")
		if len(c.Argv) > 0 && c.Argv[0] != failFallbackWrapper && strings.Contains(joined, "base64 -d") && strings.Contains(joined, failFallbackWrapper) {
			foundWrapperShell = true
		}
	}
	if !foundWrapperShell {
		t.Fatalf("wrapper 应经保持 stdin 的 shell 管道做 initialize 探活：%+v", fe.calls)
	}
}

func TestProbeBridgeWrapperEmptyCommand(t *testing.T) {
	fe := &fakeGateExec{}
	err := probeBridgeWrapper(context.Background(), fe.run, mcpServerConfig{Name: "codeg-mcp"}, "/work", 0)
	if err == nil || !strings.Contains(err.Error(), "step=wrapper") {
		t.Fatalf("空 command 应报 wrapper 步错误：%v", err)
	}
}

// --- runTargets 处置：经 handleStepError 换租约 / 终局显式错误 ---

func TestMCPTunnelFailureStepsToNextLease(t *testing.T) {
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	err := errors.New("MCP tunnel wrapper unavailable: primary /usr/local/bin/codeg-mcp: exit=1; fallback /work/.bridge/bin/codeg-mcp: exit=1")
	s := r.handleStepError(stepTarget("colab-a"), err, "mcp_tunnel_failed", 0, 2, mcpTunnelStep)
	if s.action != stepNext {
		t.Fatalf("非最后一租约隧道失败应换租约，got %+v", s)
	}
	last := (*recs)[len(*recs)-1]
	if last.ErrorCode != "mcp_tunnel_failed" {
		t.Fatalf("任务记录应带 errCode=mcp_tunnel_failed：%+v", last)
	}
}

func TestMCPTunnelFailureTerminalExplicitNoLocalFallback(t *testing.T) {
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	// 握手前窗口：未答的 session/new 应收到显式错误帧而非静默 EOF/降级会话。
	r.cold = newColdStart(r, coldStartConfig{initBudget: time.Hour, readyBudget: 2 * time.Hour})
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/x","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp"}]}}`))

	err := errors.New("MCP tunnel wrapper unavailable: primary /usr/local/bin/codeg-mcp: exit=1; fallback /work/.bridge/bin/codeg-mcp: dial refused")
	s := r.handleStepError(stepTarget("colab-a"), err, "mcp_tunnel_failed", 0, 1, mcpTunnelStep)
	if s.action != stepFatal {
		t.Fatalf("最后一租约隧道失败应显式终局（不许本地回退/静默降级），got %+v", s)
	}
	for _, want := range []string{"MCP tunnel (codeg-mcp wrapper) prepare failed", "refusing to start session without lane_notify tools", "dial refused"} {
		if !strings.Contains(s.fatal, want) {
			t.Fatalf("终局文案应可诊断（含 %q）：%q", want, s.fatal)
		}
	}
	found := false
	for _, rec := range *recs {
		if rec.ErrorCode == "mcp_tunnel_failed" && rec.Phase == "end" {
			found = true
		}
	}
	if !found {
		t.Fatalf("终局必须写任务记录且带 errCode：%+v", *recs)
	}
	// session/new 收到一条显式错误帧（error_code=mcp_tunnel_failed），不是无声降级。
	var frame struct {
		ID    json.RawMessage `json:"id"`
		Error struct {
			Code int `json:"code"`
			Data struct {
				ErrorCode string `json:"error_code"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &frame); err != nil {
		t.Fatalf("应回一条合法错误帧：%v (%q)", err, out.String())
	}
	if string(frame.ID) != "2" || frame.Error.Data.ErrorCode != "mcp_tunnel_failed" {
		t.Fatalf("错误帧应带 session/new id 与 mcp_tunnel_failed 分类：%s", out.String())
	}
}
