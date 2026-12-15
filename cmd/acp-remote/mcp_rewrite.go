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
//   env      值本身是绝对路径时改写；`VAR=/abs` 改写右侧；
//            `:` 分隔且每段都是绝对路径的列表逐段改写；其它值不动。
//
// 只在 method=="session/new" 时生效；没有可改写项时原字节返回。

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

// parseMCPServers 从一行 session/new 里解出 MCP server 列表。
// 支持 codeg 的数组形态以及 mcp.json 的 {"name":{...}} 对象形态；
// 非 session/new / 解析失败 / 无 mcpServers 时返回 nil。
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
	if msg.Method != "session/new" || len(msg.Params.MCPServers) == 0 {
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

// rewriteMCPServers 是 mcp.json 全量路径改写的入口。
//
// rules 为 path_map（控制面 -> 运行时）；swapFrom/swapTo 保留旧的
// codeg-mcp basename 替换语义（任一为空则不替换）。返回改写后的整行
// 与改动字段数；没有任何改动时返回原字节（保证“其它字段一个字节不动”
// 的既有不变量）。logf 可为 nil。
func rewriteMCPServers(raw []byte, rules map[string]string, swapFrom, swapTo string, logf func(string, ...any)) ([]byte, int) {
	if len(rules) == 0 && (swapFrom == "" || swapTo == "") {
		return raw, 0
	}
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
	if msg["method"] != "session/new" {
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

	if args, ok := entry["args"].([]any); ok {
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
