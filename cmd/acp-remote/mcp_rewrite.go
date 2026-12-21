package main

// mcp_rewrite.go 把 session/new 里的 MCP 服务配置（Pi 原生 MCP 的 mcp.json
// 同形：command/args/cwd/env）从控制面绝对路径改写到运行时路径。
//
// 背景：codeg 在 session/new 里下发的 mcpServers 与 Pi 落盘的 .pi/mcp.json
// 用的是控制面拼写（例如 /home/collin/.local/bin/linuxdo-mcp）；远端执行器
// 上只有 /work/...。旧的 rewriteMCPCommand 只按 basename 换 codeg-mcp，
// 其它 server 的 command/args/cwd/env 一个都不改，远端直接起不来。
//
// 这里复用 internal/pathmap 的前缀映射（不重写映射逻辑），只改写
// command、args、cwd、env 四个字段里的**绝对路径**；相对路径与不落在
// path_map 里的绝对路径原样保留，其余字段值不动。
//
// 改写规则：
//   command  绝对路径按 path_map 改写；随后仍保留旧的 codeg-mcp
//            basename 替换（from -> to，见 rewriteMCPCommand）。
//   args     整个参数是绝对路径时改写；`--flag=/abs` 形式改写 "=" 右侧；
//            其它参数（--root 之外的纯文本/相对路径）不动。
//   cwd      绝对路径按 path_map 改写。
//   features codeg-mcp 条目的 --features 必须含 lane（5262）：codeg 下发
//            的 features 恒为 feedback,sessions,automations,taskboard，
//            新 pi 会话的 .pi/mcp.json 就此写死、无 lane 时工具面只剩
//            原生 bash/read/edit/write。acp-remote 在转发前把 lane 补进
//            --features（两种形态都认）。lane 是 bridge 侧标记：真正启动
//            codeg-mcp 的一端是 deploy/codeg-mcp-workspace.py 聚合器，
//            它把 lane 从转发给原生 codeg-mcp 的 argv 里剥掉、并无条件
//            并入 lane_notify 工具定义（override 不动）。
//   env      值本身是绝对路径时改写；`VAR=/abs` 改写右侧；
//            `:` 分隔且每段都是绝对路径的列表逐段改写；其它值不动。
//
// 只在 method=="session/new"（新建）与 "session/load"（恢复/续跑）时生效；
// 没有可改写项时原字节返回。恢复路径必须同样改写：codeg 的 session/load
// 带的是控制面拼写的 mcpServers，不改写时远端 adapter 起不起 codeg-mcp
// wrapper（lane_notify 的提供方），工具清单就缺 lane_notify、模型只能落回
// bash（5242/5244）。迁移/延迟绑定的接管参数不是整行 RPC、走不了这个入口，
// 见 rewriteMCPServerList。

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/stickland1101/bridge/internal/pathmap"
)

// mcpServerConfig 是 session/new.mcpServers 里单个 server 的只读视图，
// 就绪门与改写共用。
type mcpServerConfig struct {
	Name    string
	Command string
	Args    []string
	Cwd     string
	Env     map[string]string
}

// parseMCPServers 从一行 session/new 或 session/load 里解出 MCP server 列表。
// 支持 codeg 的数组形态以及 mcp.json 的 {"name":{...}} 对象形态；
// 非建会话/恢复请求 / 解析失败 / 无 mcpServers 时返回 nil。
func parseMCPServers(raw []byte) []mcpServerConfig {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			MCPServers json.RawMessage `json:"mcpServers"`
		} `json:"params"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return nil
	}
	if !isSessionStartMethod(msg.Method) || len(msg.Params.MCPServers) == 0 {
		return nil
	}
	entries := decodeMCPServerEntries(msg.Params.MCPServers)
	out := make([]mcpServerConfig, 0, len(entries))
	for _, e := range entries {
		out = append(out, mcpServerFromEntry(e.name, e.value))
	}
	return out
}

type namedMCPEntry struct {
	name  string
	value map[string]any
}

// decodeMCPServerEntries 从原始 JSON 解出 server 条目（用于只读解析）。
func decodeMCPServerEntries(raw json.RawMessage) []namedMCPEntry {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return decodeMCPServerValue(v)
}

// decodeMCPServerValue 兼容数组与对象两种 mcpServers 形态；对象按 key
// 排序，保证日志与测试稳定。返回的 map 与 v 共享底层，便于原地改写。
func decodeMCPServerValue(v any) []namedMCPEntry {
	switch x := v.(type) {
	case []any:
		out := make([]namedMCPEntry, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, namedMCPEntry{name: stringField(m, "name"), value: m})
			}
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]namedMCPEntry, 0, len(keys))
		for _, k := range keys {
			if m, ok := x[k].(map[string]any); ok {
				out = append(out, namedMCPEntry{name: k, value: m})
			}
		}
		return out
	}
	return nil
}

func mcpServerFromEntry(name string, m map[string]any) mcpServerConfig {
	s := mcpServerConfig{Name: name}
	if s.Name == "" {
		s.Name = stringField(m, "name")
	}
	s.Command = stringField(m, "command")
	s.Cwd = stringField(m, "cwd")
	s.Args = stringSliceField(m, "args")
	if env, ok := m["env"].(map[string]any); ok {
		s.Env = make(map[string]string, len(env))
		for k, v := range env {
			if sv, ok := v.(string); ok {
				s.Env[k] = sv
			}
		}
	}
	return s
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func stringSliceField(m map[string]any, key string) []string {
	switch v := m[key].(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string(nil), v...)
	}
	return nil
}

// isSessionStartMethod 判断一行是否是会（重新）创建远端会话的方法：
// session/new 建新会话、session/load 恢复旧会话带同一份 mcpServers 下发。
// 两者都必须经 MCP 改写/就绪门，否则恢复后的工具清单与新建时不一致。
func isSessionStartMethod(method string) bool {
	return method == "session/new" || method == "session/load"
}

// rewriteMCPServers 是 mcp.json 全量路径改写的入口（整行 RPC，session/new 与 session/load）。
//
// rules 为 path_map（控制面 -> 运行时）；swapFrom/swapTo 保留旧的
// codeg-mcp basename 替换语义（任一为空则不替换）。返回改写后的整行
// 与改动字段数；没有任何改动时返回原字节（保证“其它字段一个字节不动”
// 的既有不变量）。logf 可为 nil。
func rewriteMCPServers(raw []byte, rules map[string]string, swapFrom, swapTo string, logf func(string, ...any)) ([]byte, int) {
	// 无规则/无替换时不再整行早退：codeg-mcp 的 lane feature 注入
	// （见文件头）必须与隧道 wrapper 是否生效无关，否则隧道没装上时
	// 新会话的 mcp.json 连 lane 标记都没有。无改动仍原字节返回。
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, 0
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var msg map[string]any
	if err := dec.Decode(&msg); err != nil {
		return raw, 0
	}
	if !isSessionStartMethod(stringField(msg, "method")) {
		return raw, 0
	}
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		return raw, 0
	}
	rawServers, ok := params["mcpServers"]
	if !ok {
		return raw, 0
	}
	entries := decodeMCPServerValue(rawServers)
	if len(entries) == 0 {
		return raw, 0
	}
	if logf != nil {
		logf("MCP-REWRITE-BEGIN servers=%d rules=%d swap=%t", len(entries), len(rules), swapFrom != "" && swapTo != "")
	}
	total := 0
	for _, e := range entries {
		total += rewriteMCPEntry(e.name, e.value, rules, swapFrom, swapTo, logf)
	}
	if total == 0 {
		if logf != nil {
			logf("MCP-REWRITE-END servers=%d changes=0", len(entries))
		}
		return raw, 0
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return raw, 0
	}
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		out = append(out, '\n')
	}
	if logf != nil {
		logf("MCP-REWRITE-END servers=%d changes=%d", len(entries), total)
	}
	return out, total
}

// sessionNewLineWithMCPServers 把裸的 mcpServers JSON（延迟绑定时捕获的
// params.mcpServers）包成一条最小 session/new 行，供 mcpReadyGate 复用
// 同一套解析与探活逻辑。非数组/对象或空输入返回 nil。
func sessionNewLineWithMCPServers(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '[' && trimmed[0] != '{') {
		return nil
	}
	if !json.Valid(trimmed) {
		return nil
	}
	line, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			MCPServers json.RawMessage `json:"mcpServers"`
		} `json:"params"`
	}{
		JSONRPC: "2.0",
		ID:      0,
		Method:  "session/new",
		Params: struct {
			MCPServers json.RawMessage `json:"mcpServers"`
		}{MCPServers: trimmed},
	})
	if err != nil {
		return nil
	}
	return line
}

// rewriteMCPServersValue 对裸的 mcpServers JSON 应用与 session/new 相同的
// 路径/wrapper 改写（延迟绑定路径绕过 OnRawLine 的 Transform，必须在这里
// 补做，否则隧道 wrapper 路径不会生效）。没有改动时返回原始字节。
func rewriteMCPServersValue(raw json.RawMessage, rules map[string]string, swapFrom, swapTo string, logf func(string, ...any)) (json.RawMessage, int) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, 0
	}
	line := sessionNewLineWithMCPServers(raw)
	if len(line) == 0 {
		return raw, 0
	}
	out, changes := rewriteMCPServers(line, rules, swapFrom, swapTo, logf)
	if changes == 0 {
		return raw, 0
	}
	var msg struct {
		Params struct {
			MCPServers json.RawMessage `json:"mcpServers"`
		} `json:"params"`
	}
	if err := json.Unmarshal(out, &msg); err != nil || len(msg.Params.MCPServers) == 0 {
		return raw, 0
	}
	return append(json.RawMessage(nil), msg.Params.MCPServers...), changes
}

// rewriteMCPEntry 改写单个 server；返回改动字段数。
func rewriteMCPEntry(name string, entry map[string]any, rules map[string]string, swapFrom, swapTo string, logf func(string, ...any)) int {
	changes := 0
	logChange := func(field, oldVal, newVal string) {
		changes++
		if logf != nil {
			logf("MCP-REWRITE server=%q field=%s old=%q new=%q",
				name, field, redactMCPLogValue(field, oldVal), redactMCPLogValue(field, newVal))
		}
	}

	origCmd, _ := entry["command"].(string)
	isCodeg := name == "codeg-mcp" || filepath.Base(origCmd) == "codeg-mcp"

	if cmd, ok := entry["command"].(string); ok && cmd != "" {
		next := cmd
		if strings.HasPrefix(next, "/") {
			next = pathmap.Map(next, rules)
		}
		// 旧语义：basename 命中 codeg-mcp 就换到实际 wrapper；即使
		// command 是相对名（如 "codeg-mcp"）也照换。
		if swapFrom != "" && swapTo != "" && next != swapTo && filepath.Base(next) == filepath.Base(swapFrom) {
			next = swapTo
		}
		if next != cmd {
			entry["command"] = next
			logChange("command", cmd, next)
		}
	}

	args, _ := entry["args"].([]any)
	for i, a := range args {
		s, ok := a.(string)
		if !ok {
			continue
		}
		if next := rewriteMCPArg(s, rules); next != s {
			args[i] = next
			logChange("args["+strconv.Itoa(i)+"]", s, next)
		}
	}
	// lane feature 注入（5262）：只认 codeg-mcp 提供方条目，其他 server
	// 的 --features 不动。详见文件头 features 一条。
	if isCodeg {
		if next, changed := ensureLaneFeature(args); changed {
			entry["args"] = next
			logChange("args.features", mcpFeaturesValue(args), mcpFeaturesValue(next))
		}
	}

	if cwd, ok := entry["cwd"].(string); ok && cwd != "" {
		if next := rewriteMCPPath(cwd, rules); next != cwd {
			entry["cwd"] = next
			logChange("cwd", cwd, next)
		}
	}

	if env, ok := entry["env"].(map[string]any); ok && len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v, ok := env[k].(string)
			if !ok {
				continue
			}
			if next := rewriteMCPEnvValue(v, rules); next != v {
				env[k] = next
				logChange("env."+k, v, next)
			}
		}
	}
	return changes
}

// laneFeature 是 bridge 侧的 feature 标记：codeg-mcp-workspace.py
// 聚合器消费它（剥离转发 argv、并入 lane_notify 工具），原生
// codeg-mcp 从不收到这个 token。
const laneFeature = "lane"

func hasLaneFeature(v string) bool {
	for _, p := range strings.Split(v, ",") {
		if strings.TrimSpace(p) == laneFeature {
			return true
		}
	}
	return false
}

func withLaneFeature(v string) string {
	v = strings.TrimSuffix(v, ",")
	if strings.TrimSpace(v) == "" {
		return laneFeature
	}
	return v + "," + laneFeature
}

// mcpFeaturesValue 取 args 里 --features 的值（两种形态），无则空串。
// 只用于改写日志（features 值不含密钥）。
func mcpFeaturesValue(args []any) string {
	for i, a := range args {
		s, ok := a.(string)
		if !ok {
			continue
		}
		if s == "--features" && i+1 < len(args) {
			v, _ := args[i+1].(string)
			return v
		}
		if strings.HasPrefix(s, "--features=") {
			return strings.TrimPrefix(s, "--features=")
		}
	}
	return ""
}

// ensureLaneFeature 给既有 --features 值追加 lane。已含或根本没有
// --features 时原样返回（changed=false）：缺失形态走 codeg-mcp 默认
// 开关，聚合器对 tools/list 无条件并入 lane_notify，工具面不依赖
// 这个标记；凭空补一个 --features 反而可能收窄默认开关。
func ensureLaneFeature(args []any) ([]any, bool) {
	for i, a := range args {
		s, ok := a.(string)
		if !ok {
			continue
		}
		switch {
		case s == "--features":
			if i+1 >= len(args) {
				return append(args, laneFeature), true
			}
			v, ok := args[i+1].(string)
			if !ok || hasLaneFeature(v) {
				return args, false
			}
			args[i+1] = withLaneFeature(v)
			return args, true
		case strings.HasPrefix(s, "--features="):
			v := strings.TrimPrefix(s, "--features=")
			if hasLaneFeature(v) {
				return args, false
			}
			args[i] = "--features=" + withLaneFeature(v)
			return args, true
		}
	}
	return args, false
}

// rewriteMCPPath 改写单个绝对路径；相对路径/未命中映射原样返回。
func rewriteMCPPath(s string, rules map[string]string) string {
	if s == "" || len(rules) == 0 || !strings.HasPrefix(s, "/") {
		return s
	}
	return pathmap.Map(s, rules)
}

// rewriteMCPArg 改写参数里的绝对路径：整参路径，或 --flag=/abs 的右侧。
// 不做子串替换，避免把普通文本参数改坏（与 pathrewrite 的既有约定一致）。
func rewriteMCPArg(s string, rules map[string]string) string {
	if s == "" || len(rules) == 0 {
		return s
	}
	if strings.HasPrefix(s, "/") {
		return pathmap.Map(s, rules)
	}
	if i := strings.IndexByte(s, '='); i > 0 {
		rhs := s[i+1:]
		if strings.HasPrefix(rhs, "/") {
			if mapped := pathmap.Map(rhs, rules); mapped != rhs {
				return s[:i+1] + mapped
			}
		}
	}
	return s
}

// rewriteMCPEnvValue 改写 env 值：绝对路径、VAR=/abs 或全绝对的 ":" 列表。
func rewriteMCPEnvValue(s string, rules map[string]string) string {
	if s == "" || len(rules) == 0 {
		return s
	}
	if strings.HasPrefix(s, "/") {
		return pathmap.Map(s, rules)
	}
	if i := strings.IndexByte(s, '='); i > 0 && strings.HasPrefix(s[i+1:], "/") {
		if mapped := pathmap.Map(s[i+1:], rules); mapped != s[i+1:] {
			return s[:i+1] + mapped
		}
	}
	if strings.Contains(s, ":") {
		segs := strings.Split(s, ":")
		allAbs, changed := true, false
		for i, seg := range segs {
			if seg == "" {
				continue
			}
			if !strings.HasPrefix(seg, "/") {
				allAbs = false
				break
			}
			if mapped := pathmap.Map(seg, rules); mapped != seg {
				segs[i] = mapped
				changed = true
			}
		}
		if allAbs && changed {
			return strings.Join(segs, ":")
		}
	}
	return s
}

// rewriteMCPServerList 重写一份裸的 mcpServers 参数（数组或 {"name":{...}}
// 对象），供迁移/延迟绑定接管时下发 session/load 用。
//
// 接管用的 mcpServers 是在原租约上捕的（session/new 的改写结果、或回放缓冲
// 里的原始行），捕的时候新租约的 wrapper 还没装、eff 未知；直接原样下发会
// 把旧租约的生效路径/控制面路径带到新租约上，远端起不了 codeg-mcp，恢复后
// 的工具清单缺 lane_notify。因此接管下发前必须按目标租约当前生效的 wrapper
// （swapTo）与 path_map 再改一次——codeg-mcp 按 basename 命中替换，与命令
// 原来在哪个租约上被改写过无关。
//
// 对象形态归一化为数组（ACP 的 LoadSessionRequest 只认数组；原样下发对象
// 会被 buildSessionLoadParams 丢成空数组，工具整表丢失）。无条目/解析失败
// 时原样返回；数组形态且无改动时原字节返回。
func rewriteMCPServerList(raw json.RawMessage, rules map[string]string, swapFrom, swapTo string, logf func(string, ...any)) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	entries := decodeMCPServerValue(v)
	if len(entries) == 0 {
		return raw
	}
	if logf != nil {
		logf("MCP-REWRITE-LIST-BEGIN servers=%d rules=%d swap=%t", len(entries), len(rules), swapFrom != "" && swapTo != "")
	}
	total := 0
	for _, e := range entries {
		total += rewriteMCPEntry(e.name, e.value, rules, swapFrom, swapTo, logf)
	}
	isArray := trimmed[0] == '['
	if total == 0 && isArray {
		if logf != nil {
			logf("MCP-REWRITE-LIST-END servers=%d changes=0", len(entries))
		}
		return raw
	}
	var out []byte
	var err error
	if isArray {
		out, err = json.Marshal(v)
	} else {
		// 对象形态 -> 数组：补 name 字段（键就是 server 名）。
		list := make([]any, 0, len(entries))
		for _, e := range entries {
			if stringField(e.value, "name") == "" && e.name != "" {
				e.value["name"] = e.name
			}
			list = append(list, e.value)
		}
		out, err = json.Marshal(list)
	}
	if err != nil {
		return raw
	}
	if logf != nil {
		logf("MCP-REWRITE-LIST-END servers=%d changes=%d", len(entries), total)
	}
	return json.RawMessage(out)
}

// mcpServersHasEntries 判断一份 mcpServers 参数里是否真有 server 条目。
// `[]`、缺字段、null 都算没有——恢复时的 session/load 常带空数组，若拿它
// 覆盖 session/new 捕到的好配置，之后的迁移接管就发不出工具清单。
func mcpServersHasEntries(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	return len(decodeMCPServerValue(v)) > 0
}

// mcpServerListNames 只取 server 名（不带参数），供接管/恢复日志定位工具提供方。
func mcpServerListNames(raw json.RawMessage) []string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	entries := decodeMCPServerValue(v)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.name
		if name == "" {
			name = stringField(e.value, "name")
		}
		names = append(names, name)
	}
	return names
}

// redactMCPLogValue 避免把密钥类 env 的旧/新值写进日志。
func redactMCPLogValue(field, value string) string {
	if !strings.HasPrefix(field, "env.") {
		return value
	}
	if secretLikeEnvName(strings.TrimPrefix(field, "env.")) {
		return "<redacted>"
	}
	return value
}

func secretLikeEnvName(name string) bool {
	u := strings.ToUpper(name)
	for _, m := range []string{"TOKEN", "KEY", "SECRET", "PASSWORD", "PASSWD", "AUTH", "CREDENTIAL"} {
		if strings.Contains(u, m) {
			return true
		}
	}
	return false
}
