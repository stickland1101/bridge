package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeLine(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, b)
	}
	return m
}

func mcpEntries(t *testing.T, msg map[string]any) []map[string]any {
	t.Helper()
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		t.Fatalf("缺 params：%v", msg)
	}
	raw, _ := params["mcpServers"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// 验收用例：command/args/cwd/env 里的控制面绝对路径全部改写。
func TestRewriteMCPServersAllFields(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work", "/data": "/work/data/"}
	line := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/proj","mode":"create","mcpServers":[{"name":"linuxdo","command":"/home/collin/.local/bin/linuxdo-mcp","args":["--root","/home/collin/proj","--config=/home/collin/conf/mcp.json","relative","--flag"],"cwd":"/home/collin/proj","env":{"PATH":"/home/collin/.local/bin:/usr/bin","CFG":"/home/collin/conf","REL":"foo/bar","NODE_OPTIONS":"--require /home/collin/x.js"}},{"name":"other","command":"relative-cmd","args":["--x","/opt/tool"]}]}}` + "\n"

	out, n := rewriteMCPServers([]byte(line), rules, "", "", nil)
	if n == 0 {
		t.Fatal("应发生改写")
	}
	if !strings.HasSuffix(string(out), "\n") {
		t.Fatal("行尾换行应保留")
	}
	msg := decodeLine(t, out)
	entries := mcpEntries(t, msg)
	if len(entries) != 2 {
		t.Fatalf("server 数 = %d", len(entries))
	}
	e := entries[0]
	if got := e["command"]; got != "/work/.local/bin/linuxdo-mcp" {
		t.Errorf("command = %v", got)
	}
	args, _ := e["args"].([]any)
	wantArgs := []string{"--root", "/work/proj", "--config=/work/conf/mcp.json", "relative", "--flag"}
	for i, w := range wantArgs {
		if args[i] != w {
			t.Errorf("args[%d] = %v，应为 %q", i, args[i], w)
		}
	}
	if got := e["cwd"]; got != "/work/proj" {
		t.Errorf("cwd = %v", got)
	}
	env, _ := e["env"].(map[string]any)
	if env["PATH"] != "/work/.local/bin:/usr/bin" {
		t.Errorf("env.PATH = %v", env["PATH"])
	}
	if env["CFG"] != "/work/conf" {
		t.Errorf("env.CFG = %v", env["CFG"])
	}
	if env["REL"] != "foo/bar" {
		t.Errorf("env.REL 应保持相对值：%v", env["REL"])
	}
	// 嵌入文本里的路径不改（与 pathrewrite 的既有约定一致）。
	if env["NODE_OPTIONS"] != "--require /home/collin/x.js" {
		t.Errorf("env.NODE_OPTIONS 不应改：%v", env["NODE_OPTIONS"])
	}
	// server 外的字段不动。
	params := msg["params"].(map[string]any)
	if params["cwd"] != "/home/collin/proj" || params["mode"] != "create" {
		t.Errorf("server 外字段被改动：%v", params)
	}
	// 未命中映射/相对路径的 server 不动。
	other := entries[1]
	if other["command"] != "relative-cmd" || other["args"].([]any)[1] != "/opt/tool" {
		t.Errorf("other server 不应被改：%v", other)
	}
}

// mcp.json 对象形态（{"name":{...}}）也要支持。
func TestRewriteMCPServersObjectShape(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	line := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"mcpServers":{"linuxdo":{"command":"/home/collin/bin/linuxdo-mcp","args":["/home/collin/x"],"env":{"C":"/home/collin/c"}}}}}`
	out, n := rewriteMCPServers([]byte(line), rules, "", "", nil)
	if n == 0 {
		t.Fatal("对象形态应改写")
	}
	msg := decodeLine(t, out)
	srv := msg["params"].(map[string]any)["mcpServers"].(map[string]any)["linuxdo"].(map[string]any)
	if srv["command"] != "/work/bin/linuxdo-mcp" {
		t.Errorf("command = %v", srv["command"])
	}
	if srv["args"].([]any)[0] != "/work/x" {
		t.Errorf("args = %v", srv["args"])
	}
	if srv["env"].(map[string]any)["C"] != "/work/c" {
		t.Errorf("env = %v", srv["env"])
	}
}

// 验收用例：相对路径不动；无可改写项时原字节返回。
func TestRewriteMCPServersNoChangesByteIdentical(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	cases := []string{
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"mcpServers":[{"name":"x","command":"relative-mcp","args":["foo/bar","--k"],"cwd":"rel/dir","env":{"R":"foo"}}]}}` + "\n",
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"mcpServers":[{"name":"y","command":"/opt/bin/mcp","args":["/opt/x"],"cwd":"/opt","env":{"O":"/opt"}}]}}` + "\n",
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"prompt":"/home/collin/x"}}` + "\n",
		`not json` + "\n",
		``,
	}
	for _, s := range cases {
		out, n := rewriteMCPServers([]byte(s), rules, "", "", nil)
		if n != 0 || string(out) != s {
			t.Fatalf("不应改写：%q -> %q (n=%d)", s, out, n)
		}
	}
}

// 旧 rewriteMCPCommand 语义由薄 wrapper 保留：basename 替换、cwd/env 不动。
func TestRewriteMCPServersCodegSwapCompat(t *testing.T) {
	from := "/usr/local/bin/codeg-mcp"
	to := "/work/.bridge/bin/codeg-mcp"
	line := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/collin/x","mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","t"],"env":{"X":"/home/collin/x"}},{"name":"other","command":"/bin/other"}]}}`
	out := rewriteMCPCommand([]byte(line), from, to)
	if !strings.Contains(string(out), `"command":"/work/.bridge/bin/codeg-mcp"`) {
		t.Fatalf("应替换 command：%s", out)
	}
	if !strings.Contains(string(out), `"command":"/bin/other"`) {
		t.Fatalf("其它 command 不应改：%s", out)
	}
	// wrapper 不传 rules，env/cwd 不应被 path_map 改写。
	if !strings.Contains(string(out), `"X":"/home/collin/x"`) {
		t.Fatalf("env 不应改写：%s", out)
	}
	// 相对 basename 也照旧替换。
	rel := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"codeg-mcp"}]}}`
	if got := rewriteMCPCommand([]byte(rel), from, to); !strings.Contains(string(got), `"command":"/work/.bridge/bin/codeg-mcp"`) {
		t.Fatalf("相对 basename 应替换：%s", got)
	}
}

// 改写前后日志：server/字段/旧值→新值/计数；密钥类 env 值脱敏。
func TestRewriteMCPServersLogging(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	line := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"mcpServers":[{"name":"linuxdo","command":"/home/collin/bin/mcp","env":{"API_KEY":"/home/collin/secret/keyfile","CFG":"/home/collin/c"}}]}}`
	logf, logs := collectLogf()
	out, n := rewriteMCPServers([]byte(line), rules, "", "", logf)
	if n == 0 {
		t.Fatal("应改写")
	}
	_ = out
	joined := strings.Join(*logs, "\n")
	for _, want := range []string{
		"MCP-REWRITE-BEGIN", `server="linuxdo"`, "field=command",
		`old="/home/collin/bin/mcp"`, `new="/work/bin/mcp"`,
		"field=env.CFG", "MCP-REWRITE-END", "changes=3",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("日志缺 %q：\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "keyfile") {
		t.Errorf("密钥类 env 值不应进日志：\n%s", joined)
	}
	if !strings.Contains(joined, "<redacted>") {
		t.Errorf("应出现脱敏标记：\n%s", joined)
	}
}

// 5262：新 pi 会话的 codeg-mcp --features 必须含 lane，否则落盘的
// .pi/mcp.json 无 lane 标记、工具面只剩原生工具。session/new 与
// session/load 都要补；已有 lane 不重复；非 codeg-mcp 条目不动；
// 完全没有 --features 的条目不动（走默认开关，不凭空收窄）。
func TestRewriteMCPServersStampsLaneFeature(t *testing.T) {
	featuresOf := func(t *testing.T, out []byte) []string {
		t.Helper()
		msg := decodeLine(t, out)
		var found []string
		for _, e := range mcpEntries(t, msg) {
			if e["name"] != "codeg-mcp" {
				continue
			}
			args, _ := e["args"].([]any)
			for i, a := range args {
				if s, _ := a.(string); s == "--features" && i+1 < len(args) {
					found = append(found, args[i+1].(string))
				}
				if s, _ := a.(string); strings.HasPrefix(s, "--features=") {
					found = append(found, strings.TrimPrefix(s, "--features="))
				}
			}
		}
		return found
	}
	base := "feedback,sessions,automations,taskboard"
	cases := []struct {
		name string
		line string
		want string // 期望的 features 值；"" = 不应出现 --features
	}{
		{
			"session/new 分离形态追加 lane",
			`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--features","` + base + `","--token","t"]}]}}`,
			base + ",lane",
		},
		{
			"session/load 等号形态追加 lane",
			`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--features=` + base + `"]}]}}`,
			base + ",lane",
		},
		{
			"已有 lane 幂等",
			`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--features","` + base + `,lane"]}]}}`,
			base + ",lane",
		},
		{
			"无 --features 不动",
			`{"jsonrpc":"2.0","id":4,"method":"session/new","params":{"mcpServers":[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--token","t"]}]}}`,
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// rules/swap 全空也要打戳：注入不依赖隧道是否生效。
			out, _ := rewriteMCPServers([]byte(tc.line), nil, "", "", nil)
			got := featuresOf(t, out)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("无 --features 条目不应被补造，features=%v", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("features = %v, want [%s]", got, tc.want)
			}
		})
	}

	// 非 codeg-mcp 条目的 --features 不许被碰。
	line := `{"jsonrpc":"2.0","id":5,"method":"session/new","params":{"mcpServers":[{"name":"other","command":"/bin/other","args":["--features","x"]}]}}`
	out, n := rewriteMCPServers([]byte(line), nil, "", "", nil)
	if n != 0 || string(out) != line {
		t.Fatalf("非 codeg-mcp 条目被改: n=%d out=%s", n, out)
	}

	// 接管列表（迁移 session/load 下发）同样打戳。
	raw := json.RawMessage(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["--features","` + base + `"]}]`)
	got := rewriteMCPServerList(raw, nil, "", "", nil)
	if !strings.Contains(string(got), base+",lane") {
		t.Fatalf("接管列表缺 lane: %s", got)
	}
}

func TestParseMCPServersBothShapes(t *testing.T) {
	arr := []byte(`{"method":"session/new","params":{"mcpServers":[{"name":"a","command":"/x","args":["1"],"cwd":"/c","env":{"E":"v"}}]}}`)
	got := parseMCPServers(arr)
	if len(got) != 1 || got[0].Name != "a" || got[0].Command != "/x" || got[0].Cwd != "/c" || got[0].Env["E"] != "v" {
		t.Fatalf("数组解析失败：%+v", got)
	}
	obj := []byte(`{"method":"session/new","params":{"mcpServers":{"b":{"command":"/y"}}}}`)
	got = parseMCPServers(obj)
	if len(got) != 1 || got[0].Name != "b" || got[0].Command != "/y" {
		t.Fatalf("对象解析失败：%+v", got)
	}
	if parseMCPServers([]byte(`{"method":"session/prompt","params":{"mcpServers":[]}}`)) != nil {
		t.Fatal("非 session/new 应返回 nil")
	}
}

// rewriteMCPServersValue 供延迟绑定路径复用：裸 mcpServers 数组也应按
// path_map 与 wrapper 替换改写；无改动时返回原始字节。
func TestRewriteMCPServersValue(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	raw := []byte(`[{"name":"codeg-mcp","command":"/usr/local/bin/codeg-mcp","args":["/home/collin/proj"]},{"name":"linuxdo","command":"/home/collin/bin/linuxdo"}]`)
	out, n := rewriteMCPServersValue(raw, rules, "/usr/local/bin/codeg-mcp", "/work/.bridge/bin/codeg-mcp", nil)
	if n == 0 {
		t.Fatal("应改写")
	}
	var entries []map[string]any
	if err := json.Unmarshal(out, &entries); err != nil {
		t.Fatalf("输出不是合法数组：%v\n%s", err, out)
	}
	if len(entries) != 2 {
		t.Fatalf("条目数不对：%v", entries)
	}
	if entries[0]["command"] != "/work/.bridge/bin/codeg-mcp" {
		t.Fatalf("wrapper command 应替换：%v", entries[0])
	}
	if entries[1]["command"] != "/work/bin/linuxdo" {
		t.Fatalf("原生 server 应走 path_map：%v", entries[1])
	}
	unchanged := []byte(`[{"name":"linuxdo","command":"/work/bin/linuxdo"}]`)
	got, n := rewriteMCPServersValue(unchanged, rules, "", "", nil)
	if n != 0 || string(got) != string(unchanged) {
		t.Fatalf("无改动应原样返回：n=%d got=%s", n, got)
	}
}
