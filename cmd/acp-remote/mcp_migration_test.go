package main

// 迁移/恢复后 lane_notify 不可用（5242/5244）的回归测试。
//
// lane_notify 由 codeg-mcp 聚合器提供（deploy/codeg-mcp-workspace.py 的
// WORKSPACE_TOOLS）；只要 session/load 下发里 codeg-mcp 这一条在、且 command
// 指向目标租约上真正装好的 bridge wrapper，远端 adapter 就能完成 MCP
// initialize、工具清单里就有 lane_notify，调用落控制面 inbox（落盘本身由
// deploy/test_lane_notify_inbox.py 覆盖）。反之 command 是控制面拼写、或
// 新租约根本没装 wrapper，MCP 起不来，工具清单缺 lane_notify、模型落回 bash。
//
// 这里锁三条路径：
//   (1) codeg 的 session/load（恢复）经 rewriteMCPServers 改写后 codeg-mcp
//       条目指向生效 wrapper、原生 server 路径已映射；
//   (2) 迁移/延迟绑定接管时 takeoverMCP 按目标租约当前的 eff 重写捕到的
//       mcpServers，最终 session/load 参数里 codeg-mcp 条目在位、command 正确；
//   (3) 恢复带的空 mcpServers 不覆盖 session/new 捕到的配置（否则接管时
//       工具清单整表丢失）；对象形态在接管时归一化为数组而不是被丢成 []。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// decodeServerList 解一份裸 mcpServers 数组参数。
func decodeServerList(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("mcpServers 不是数组: %v\n%s", err, raw)
	}
	return list
}

func findServer(list []map[string]any, name string) map[string]any {
	for _, e := range list {
		if e["name"] == name {
			return e
		}
	}
	return nil
}

// (1) 恢复路径：session/load 与 session/new 同等改写。
func TestRewriteSessionLoadKeepsLaneNotifyProvider(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	swapTo := "/work/.bridge/bin/codeg-mcp"
	line := `{"jsonrpc":"2.0","id":9,"method":"session/load","params":{"sessionId":"sid-1","cwd":"/home/collin/proj","mcpServers":[` +
		`{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--parent-connection-id","cid","--socket-path","/tmp/codeg-delegation-8.sock","--token","tok12345","--parent-pid","8","--root","/home/collin/proj"],"env":{"CFG":"/home/collin/conf"}},` +
		`{"name":"native","command":"/home/collin/bin/native-mcp","cwd":"/home/collin/proj"}]}}` + "\n"

	out, n := rewriteMCPServers([]byte(line), rules, "/usr/local/bin/codeg-mcp", swapTo, nil)
	if n == 0 {
		t.Fatalf("session/load 应改写，实得原样返回: %s", line)
	}
	msg := decodeLine(t, out)
	params := msg["params"].(map[string]any)
	rawServers, _ := json.Marshal(params["mcpServers"])
	list := decodeServerList(t, rawServers)

	// lane_notify 的提供方在位且指向本租约装好的 wrapper。
	cg := findServer(list, "codeg-mcp")
	if cg == nil {
		t.Fatalf("恢复后工具清单缺少 codeg-mcp（lane_notify 提供方）: %s", out)
	}
	if cg["command"] != swapTo {
		t.Fatalf("codeg-mcp command = %v, want %v", cg["command"], swapTo)
	}
	args, _ := cg["args"].([]any)
	joined := strings.Join(func() []string {
		s := make([]string, len(args))
		for i, a := range args {
			s[i], _ = a.(string)
		}
		return s
	}(), " ")
	for _, want := range []string{"/tmp/codeg-delegation-8.sock", "tok12345", "--root /work/proj"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args 应保留控制面连接参数并映射路径，缺 %q: %s", want, joined)
		}
	}
	env, _ := cg["env"].(map[string]any)
	if env["CFG"] != "/work/conf" {
		t.Errorf("env.CFG = %v, want /work/conf", env["CFG"])
	}
	// 原生 server 同样映射（就绪门与 adapter 都要能找到它）。
	if nat := findServer(list, "native"); nat == nil || nat["command"] != "/work/bin/native-mcp" {
		t.Errorf("native server 改写不对: %v", nat)
	}
	// params.sessionId 不动。
	if params["sessionId"] != "sid-1" {
		t.Errorf("sessionId 被改: %v", params["sessionId"])
	}

	// 就绪门解析也要认 session/load（否则恢复时原生 MCP 未就绪会静默降级）。
	got := parseMCPServers(out)
	found := false
	for _, s := range got {
		if s.Name == "codeg-mcp" && s.Command == swapTo {
			found = true
		}
	}
	if !found {
		t.Fatalf("parseMCPServers(session/load) 缺 codeg-mcp@%s: %+v", swapTo, got)
	}
}

func newMCPRunner(t *testing.T, eff string) *acpRunner {
	t.Helper()
	f := &acpFlags{adapter: "pi", mcpWrapper: "/usr/local/bin/codeg-mcp"}
	cfg := &acpConfig{trace: "mcp-migration-test", remoteCwd: "/work/proj"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	logf, _ := collectLogf()
	r.logf = logf
	r.mcpPathMap = map[string]string{"/home/collin": "/work"}
	r.mcpWrapperEffective.Store(eff)
	return r
}

// (2) 接管路径：捕到的旧拼写按新租约 eff 重写，session/load 参数里清单在位。
func TestTakeoverMCPRewritesCapturedServers(t *testing.T) {
	// 新租约上 wrapper 装在回退路径（首选 /usr/local/bin 装不上时）。
	r := newMCPRunner(t, "/work/.bridge/bin/codeg-mcp")
	// 原租约上捕到的：command 还是控制面/首选路径，args/env 带控制面路径。
	captured := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--socket-path","/tmp/codeg-delegation-8.sock","--token","tok12345","--config=/home/collin/mcp.json"],"env":{"CFG":"/home/collin/conf"}}]`)

	out := r.takeoverMCP(captured)
	list := decodeServerList(t, out)
	cg := findServer(list, "codeg-mcp")
	if cg == nil {
		t.Fatalf("接管后缺少 codeg-mcp（lane_notify 提供方）: %s", out)
	}
	if cg["command"] != "/work/.bridge/bin/codeg-mcp" {
		t.Fatalf("command = %v, want 新租约生效 wrapper /work/.bridge/bin/codeg-mcp", cg["command"])
	}
	args, _ := cg["args"].([]any)
	joined := strings.Join(func() []string {
		s := make([]string, len(args))
		for i, a := range args {
			s[i], _ = a.(string)
		}
		return s
	}(), " ")
	if !strings.Contains(joined, "--config=/work/mcp.json") || !strings.Contains(joined, "/tmp/codeg-delegation-8.sock") {
		t.Fatalf("args 改写不对: %s", joined)
	}
	if env, _ := cg["env"].(map[string]any); env["CFG"] != "/work/conf" {
		t.Fatalf("env.CFG = %v", env["CFG"])
	}

	// 最终下发的 session/load 参数：mcpServers 非空且带 lane_notify 提供方。
	body, err := buildSessionLoadParams("sid-1", "/work/proj", out)
	if err != nil {
		t.Fatalf("buildSessionLoadParams: %v", err)
	}
	var msg struct {
		Params struct {
			McpServers []map[string]any `json:"mcpServers"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("session/load 报文不合法: %v\n%s", err, body)
	}
	if findServer(msg.Params.McpServers, "codeg-mcp") == nil {
		t.Fatalf("session/load 参数缺少 codeg-mcp 条目: %s", body)
	}
}

// (2b) 接管时 eff 还没生效（隧道没配好）：不替换 command，但条目不能丢。
func TestTakeoverMCPWithoutEffKeepsEntries(t *testing.T) {
	r := newMCPRunner(t, "")
	captured := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345"]}]`)
	out := r.takeoverMCP(captured)
	list := decodeServerList(t, out)
	if findServer(list, "codeg-mcp") == nil {
		t.Fatalf("无 eff 时条目也不应丢: %s", out)
	}
}

// (2c) 回归：目标租约 wrapper 缺失/不可执行时，迁移接管必须在写 initialize
// 之前 fail-closed，而不是先建出一个没有 lane_notify 的会话（5268/5461 类）。
func TestRunTakeoverFailsClosedWhenTunnelWrapperMissing(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	r := newMCPRunner(t, "/usr/local/bin/codeg-mcp")
	r.f.mcpTunnel = true
	r.cfg.agent = "pi"
	r.cfg.remoteCwd = "/work/proj"
	fe := &fakeGateExec{wrapperExit: 1}
	r.mcpExecOverride = fe.run
	init := []byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","method":"initialize","params":{"protocolVersion":1}}`)
	mcp := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp"}]`)
	f := &fakeTakeover{}
	err := r.runTakeover(f, init, mcp, "sid-1", "", 30*time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "missing or not executable") {
		t.Fatalf("wrapper 缺失应显式失败，err=%v", err)
	}
	if len(f.written()) != 0 {
		t.Fatalf("就绪门失败前不得写 initialize/session/load，实得 %v", f.written())
	}
}

// (2c2) 回归：ensureMCPTunnel 没给出有效 wrapper（例如 secret 缺失时旧
// 行为返回空路径），迁移接管必须显式失败，不能把控制面拼写的 command
// 原样发给没有 wrapper 的新租约。
func TestRunTakeoverFailsClosedWhenTunnelNotEffective(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	r := newMCPRunner(t, "")
	r.f.mcpTunnel = true
	r.cfg.agent = "pi"
	r.cfg.remoteCwd = "/work/proj"
	fe := &fakeGateExec{}
	r.mcpExecOverride = fe.run
	mcp := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp"}]`)
	f := &fakeTakeover{}
	err := r.runTakeover(f, nil, mcp, "sid-1", "", 30*time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "not effective") {
		t.Fatalf("无有效 wrapper 路径应显式失败，err=%v", err)
	}
	if len(f.written()) != 0 {
		t.Fatalf("门失败前不得写报文，实得 %v", f.written())
	}
}

// (2d) 回归：接管清单里没有 codeg-mcp（lane_notify 提供方）时，空清单和
// 只有原生 server 两种形态都必须显式失败，不能靠 mcpReadyGate 的「无
// wrapper 可探」放行成静默降级会话。
func TestRunTakeoverFailsClosedWhenLaneNotifyProviderMissing(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "strict")
	for _, tc := range []struct {
		name string
		mcp  string
	}{
		{"empty", `[]`},
		{"native-only", `[{"name":"native","command":"/work/bin/native-mcp"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMCPRunner(t, "/usr/local/bin/codeg-mcp")
			r.f.mcpTunnel = true
			r.cfg.agent = "pi"
			r.cfg.remoteCwd = "/work/proj"
			fe := &fakeGateExec{}
			r.mcpExecOverride = fe.run
			f := &fakeTakeover{}
			err := r.runTakeover(f, nil, json.RawMessage(tc.mcp), "sid-1", "", 30*time.Second, nil)
			if err == nil || !strings.Contains(err.Error(), "lane_notify") {
				t.Fatalf("缺 codeg-mcp 应显式失败并说明 lane_notify，err=%v", err)
			}
			if len(f.written()) != 0 {
				t.Fatalf("门失败前不得写报文，实得 %v", f.written())
			}
			if len(fe.calls) != 0 {
				t.Fatalf("缺提供方时不应再探活其它 server：%+v", fe.calls)
			}
		})
	}
}

// (2e) 正向回归：迁移接管把捕到的 codeg-mcp 改写到目标租约 wrapper 后，
// 先探活再下发 session/load；清单里保留 codeg-mcp 且 command 指向新租约。
func TestRunTakeoverProbesRewrittenWrapperBeforeLoad(t *testing.T) {
	t.Setenv(mcpReadyGateEnv, "")
	r := newMCPRunner(t, "/work/.bridge/bin/codeg-mcp")
	r.f.mcpTunnel = true
	r.cfg.agent = "pi"
	r.cfg.remoteCwd = "/work/proj"
	fe := &fakeGateExec{}
	r.mcpExecOverride = fe.run
	init := []byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","method":"initialize","params":{"protocolVersion":1}}`)
	mcp := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345"]}]`)
	f := &fakeTakeover{replies: [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","result":{"protocolVersion":1}}`),
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-load","result":{}}`),
	}}
	if err := r.runTakeover(f, init, mcp, "sid-1", "", 30*time.Second, nil); err != nil {
		t.Fatalf("wrapper 就绪时接管应成功：%v", err)
	}
	w := f.written()
	if len(w) != 3 {
		t.Fatalf("应写 initialize/initialized/load 三行，实得 %d: %v", len(w), w)
	}
	var load struct {
		Params struct {
			McpServers []map[string]any `json:"mcpServers"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(w[2]), &load); err != nil {
		t.Fatalf("session/load 报文不合法：%v\n%s", err, w[2])
	}
	cg := findServer(load.Params.McpServers, "codeg-mcp")
	if cg == nil || cg["command"] != "/work/.bridge/bin/codeg-mcp" {
		t.Fatalf("session/load 的 codeg-mcp 应指向目标租约 wrapper：%v", cg)
	}
	foundProbe := false
	for _, c := range fe.calls {
		joined := strings.Join(c.Argv, " ")
		if strings.Contains(joined, "/work/.bridge/bin/codeg-mcp") && strings.Contains(joined, "base64 -d") {
			foundProbe = true
		}
	}
	if !foundProbe {
		t.Fatalf("应在下发 session/load 前探活改写后的 wrapper：%+v", fe.calls)
	}
}

// (2c) 对象形态 mcpServers 在接管时归一化为数组，而不是被丢成 []。
func TestRewriteMCPServerListObjectShapeNormalizes(t *testing.T) {
	raw := json.RawMessage(`{"codeg-mcp":{"command":"/home/collin/bin/codeg-mcp","args":["--config=/home/collin/x"]}}`)
	out := rewriteMCPServerList(raw, map[string]string{"/home/collin": "/work"},
		"/usr/local/bin/codeg-mcp", "/usr/local/bin/codeg-mcp", nil)
	list := decodeServerList(t, out)
	cg := findServer(list, "codeg-mcp")
	if cg == nil {
		t.Fatalf("对象形态归一化后缺 codeg-mcp: %s", out)
	}
	if cg["command"] != "/usr/local/bin/codeg-mcp" {
		t.Fatalf("command = %v", cg["command"])
	}
	body, err := buildSessionLoadParams("sid-1", "/work/proj", out)
	if err != nil {
		t.Fatalf("buildSessionLoadParams: %v", err)
	}
	if !strings.Contains(string(body), `"codeg-mcp"`) {
		t.Fatalf("session/load 应带 codeg-mcp 条目: %s", body)
	}
}

// (3) 空配置不覆盖好配置：恢复的 session/load 带 [] 时，迁移接管仍用新建时的那份。
func TestRememberMigrationRequestEmptyLoadDoesNotClobber(t *testing.T) {
	r := newMCPRunner(t, "/usr/local/bin/codeg-mcp")
	r.rememberMigrationRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/work/proj","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","tok12345"]}]}}`))
	r.rememberMigrationRequest([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"sid-1","cwd":"/work/proj","mcpServers":[]}}`))

	got := r.captureSessionLoadParams()
	if !mcpServersHasEntries(got) {
		t.Fatalf("空 session/load 把好配置冲掉了: %s", got)
	}
	list := decodeServerList(t, got)
	if findServer(list, "codeg-mcp") == nil {
		t.Fatalf("捕到的配置应含 codeg-mcp: %s", got)
	}

	// 对象形态同样算配置、空形态不算。
	if !mcpServersHasEntries(json.RawMessage(`{"codeg-mcp":{"command":"x"}}`)) {
		t.Fatal("对象形态应算有条目")
	}
	for _, empty := range []string{"", "[]", "null", "{}"} {
		if mcpServersHasEntries(json.RawMessage(empty)) {
			t.Fatalf("%q 应算无条目", empty)
		}
	}
}
