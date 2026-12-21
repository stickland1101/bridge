package dash

// 日志结构化解析（冻结契约）：
// 字段 {ts,level,provider,backend,kind,event,session_id?,msg}，
// event ∈ onboard|register|health|drain|migrate|offboard|error|info。
//
// 两条路径：
//   - JSON 行（slog JSON handler 同形：time/level/msg + 任意结构化字段）；
//     已有 provider/backend/kind/event/session_id 字段时原样采用。
//   - legacy 纯文本行：从 key=value 与关键词里抽字段；provider 先按已知
//     backend 名精确匹配，再按 provider 名前缀推断；都推断不出时按契约归
//     默认值并标注 inferred=true（前端在过滤器里显式展示该标记）。
//
// 已知 provider/backend 集合全部由 discovery 数据派生（见
// knownProviderMaps），本文件除契约规定的 inferred 默认值外不出现任何
// 编译期 provider 名单。

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// inferredDefaultProvider 是契约规定的兜底 provider：legacy 日志推断不出
// provider 时归此值并标注 inferred。仅此一处出现该字面量（日志解析层，
// 非 UI 渲染层）；新增 provider 不依赖它。
const inferredDefaultProvider = "colab"

// LogEntry 是统一的日志条目（下发前端做动态过滤与事件行呈现）。
type LogEntry struct {
	TS        int64  `json:"ts,omitempty"`
	Level     string `json:"level"`
	Provider  string `json:"provider"`
	Backend   string `json:"backend,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Event     string `json:"event"`
	SessionID string `json:"session_id,omitempty"`
	Msg       string `json:"msg"`
	Raw       string `json:"raw,omitempty"`
	Inferred  bool   `json:"inferred,omitempty"`
}

// LogFacets 是按数据生成的过滤器选项（前端不写死任何选项）。
type LogFacets struct {
	Providers []string `json:"providers"`
	Backends  []string `json:"backends"`
	Levels    []string `json:"levels"`
	Events    []string `json:"events"`
}

// lifecycleEvents 是契约定义中需要在日志视图以“事件行”呈现的类别。
var lifecycleEvents = map[string]bool{
	"onboard": true, "register": true, "drain": true, "migrate": true, "offboard": true,
}

// IsLifecycleEvent 报告该 event 是否为生命周期事件（onboard/register/
// drain/migrate/offboard）——日志视图对这类条目用事件行样式呈现。
func IsLifecycleEvent(event string) bool {
	return lifecycleEvents[strings.ToLower(strings.TrimSpace(event))]
}

// normalizeLogEvent 把任意事件名归一到契约枚举；未知值归 info（原文进 Msg）。
func normalizeLogEvent(event string) string {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "onboard", "register", "health", "drain", "migrate", "offboard", "error", "info":
		return strings.ToLower(strings.TrimSpace(event))
	}
	return "info"
}

// parseLogLines 批量解析（保留输入顺序）。known 三件套来自 knownProviderMaps。
func parseLogLines(lines []string, byBackend, kindByProvider map[string]string, providers []string) []LogEntry {
	out := make([]LogEntry, 0, len(lines))
	for _, ln := range lines {
		out = append(out, parseLogLine(ln, byBackend, kindByProvider, providers))
	}
	return out
}

func parseLogLine(line string, byBackend, kindByProvider map[string]string, providers []string) LogEntry {
	e := LogEntry{Level: "INFO", Event: "info", Raw: line, Msg: line}
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "{") {
		if parseJSONLogLine(trimmed, &e) {
			finishLogEntry(&e, byBackend, kindByProvider, providers)
			return e
		}
	}
	parseTextLogLine(line, &e)
	finishLogEntry(&e, byBackend, kindByProvider, providers)
	return e
}

// parseJSONLogLine 解析 JSON 日志行：兼容契约字段名与 slog 默认字段名
// （time/level/msg）。ts 支持 unix 秒数字与 RFC3339 字符串。
func parseJSONLogLine(s string, e *LogEntry) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return false
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				var str string
				if err := json.Unmarshal(v, &str); err == nil && strings.TrimSpace(str) != "" {
					return str
				}
			}
		}
		return ""
	}
	if v := getStr("msg", "message"); v != "" {
		e.Msg = v
	}
	if v := getStr("level", "lvl"); v != "" {
		e.Level = strings.ToUpper(v)
	}
	e.Provider = getStr("provider")
	e.Backend = getStr("backend")
	e.Kind = getStr("kind", "provider_kind")
	e.Event = normalizeLogEvent(getStr("event"))
	e.SessionID = getStr("session_id", "sessionId", "sid")
	if raw, ok := m["ts"]; ok {
		e.TS = parseTSValue(raw)
	} else if raw, ok := m["time"]; ok {
		e.TS = parseTSValue(raw)
	}
	return true
}

func parseTSValue(raw json.RawMessage) int64 {
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return int64(n)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return v
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.Unix()
		}
		if t, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

var logKVKeys = []string{"provider", "backend", "kind", "event", "level", "session_id", "sid"}

// parseTextLogLine 解析 legacy 文本行：抽 ts 前缀、level 关键词、
// key=value 字段（backend= 等），其余原文进 Msg。
func parseTextLogLine(line string, e *LogEntry) {
	e.TS = parseLeadingTS(line)
	lower := strings.ToLower(line)
	switch {
	case containsWord(lower, "error") || containsWord(lower, "fatal") || containsWord(lower, "panic"):
		e.Level = "ERROR"
	case containsWord(lower, "warn"):
		e.Level = "WARN"
	case containsWord(lower, "debug"):
		e.Level = "DEBUG"
	}
	// slog 文本处理器同形：level=INFO / msg="..."，优先于关键词猜测。
	kv := extractLogKV(line)
	if v := kv["level"]; v != "" {
		e.Level = strings.ToUpper(v)
	}
	e.Provider = kv["provider"]
	e.Backend = kv["backend"]
	e.Kind = kv["kind"]
	if ev := kv["event"]; ev != "" {
		e.Event = normalizeLogEvent(ev)
	} else {
		e.Event = classifyLogEvent(lower, e.Level)
	}
	e.SessionID = kv["session_id"]
	if e.SessionID == "" {
		e.SessionID = kv["sid"]
	}
}

// classifyLogEvent 按关键词把 legacy 文本归类到契约事件枚举。
// 顺序即优先级：生命周期事件优先于 health/error（排空中的错误仍是 drain 事件）。
func classifyLogEvent(lower, level string) string {
	switch {
	case strings.Contains(lower, "offboard"):
		return "offboard"
	case strings.Contains(lower, "onboard"):
		return "onboard"
	case strings.Contains(lower, "drain"):
		return "drain"
	case strings.Contains(lower, "migrat"):
		return "migrate"
	case strings.Contains(lower, "register"):
		return "register"
	case strings.Contains(lower, "health"):
		if level == "ERROR" {
			return "error"
		}
		return "health"
	case level == "ERROR":
		return "error"
	}
	return "info"
}

func containsWord(s, w string) bool {
	for i := 0; i+len(w) <= len(s); i++ {
		if s[i:i+len(w)] != w {
			continue
		}
		before := i == 0 || !isLogWordByte(s[i-1])
		after := i+len(w) == len(s) || !isLogWordByte(s[i+len(w)])
		if before && after {
			return true
		}
	}
	return false
}

func isLogWordByte(b byte) bool {
	return b == '_' || b == '-' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// extractLogKV 抽取 key=value（value 可带双引号）字段，仅认日志常见键。
func extractLogKV(line string) map[string]string {
	out := map[string]string{}
	for _, key := range logKVKeys {
		idx := strings.Index(line, key+"=")
		if idx < 0 {
			continue
		}
		rest := line[idx+len(key)+1:]
		var val string
		if strings.HasPrefix(rest, "\"") {
			if end := strings.IndexByte(rest[1:], '"'); end >= 0 {
				val = rest[1 : 1+end]
			}
		} else {
			end := len(rest)
			for i := 0; i < len(rest); i++ {
				if rest[i] == ' ' || rest[i] == '\t' {
					end = i
					break
				}
			}
			val = rest[:end]
		}
		out[key] = strings.Trim(val, "\"',")
	}
	return out
}

// parseLeadingTS 尝试解析行首时间戳（RFC3339 或 "2006-01-02 15:04:05"），
// 解析不出返回 0（不猜测）。
func parseLeadingTS(line string) int64 {
	s := strings.TrimSpace(line)
	if len(s) < 19 {
		return 0
	}
	cand := s[:19]
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, cand, time.Local); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// finishLogEntry 补齐 provider/backend/kind/event：
//   - backend 已知 → provider 精确匹配；
//   - 否则按 provider 名对 backend 做前缀推断；
//   - 都不行 → 契约兜底（inferredDefaultProvider + Inferred=true）。
func finishLogEntry(e *LogEntry, byBackend, kindByProvider map[string]string, providers []string) {
	e.Level = strings.ToUpper(strings.TrimSpace(e.Level))
	if e.Level == "" {
		e.Level = "INFO"
	}
	e.Event = normalizeLogEvent(e.Event)
	if e.Kind == "" && e.Provider != "" {
		e.Kind = kindByProvider[strings.ToLower(e.Provider)]
	}
	if e.Provider != "" {
		return
	}
	backendLower := strings.ToLower(strings.TrimSpace(e.Backend))
	if backendLower != "" {
		if p, ok := byBackend[backendLower]; ok {
			e.Provider = p
			if e.Kind == "" {
				e.Kind = kindByProvider[p]
			}
			return
		}
		// 前缀推断需分隔边界：provider "acme" 匹配 "acme-a"/"acme_a"，
		// 不匹配只是恰好同前缀的别的名字。
		best := ""
		for _, p := range providers {
			if backendLower == p || strings.HasPrefix(backendLower, p+"-") || strings.HasPrefix(backendLower, p+"_") || strings.HasPrefix(backendLower, p+".") {
				if len(p) > len(best) {
					best = p
				}
			}
		}
		if best != "" {
			e.Provider = best
			if e.Kind == "" {
				e.Kind = kindByProvider[best]
			}
			return
		}
	}
	e.Provider = inferredDefaultProvider
	e.Inferred = true
}

// logFacets 从条目集合生成过滤器选项（去重排序，空集合返回空切片保证 JSON 稳定）。
func logFacets(entries []LogEntry) LogFacets {
	f := LogFacets{Providers: []string{}, Backends: []string{}, Levels: []string{}, Events: []string{}}
	ps, bs, ls, es := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if e.Provider != "" {
			ps[e.Provider] = true
		}
		if e.Backend != "" {
			bs[e.Backend] = true
		}
		if e.Level != "" {
			ls[e.Level] = true
		}
		if e.Event != "" {
			es[e.Event] = true
		}
	}
	for k := range ps {
		f.Providers = append(f.Providers, k)
	}
	for k := range bs {
		f.Backends = append(f.Backends, k)
	}
	for k := range ls {
		f.Levels = append(f.Levels, k)
	}
	for k := range es {
		f.Events = append(f.Events, k)
	}
	sort.Strings(f.Providers)
	sort.Strings(f.Backends)
	sort.Strings(f.Levels)
	sort.Strings(f.Events)
	return f
}

// filterLogEntries 按 query 过滤（空参数=不过滤），比较不区分大小写。
func filterLogEntries(entries []LogEntry, provider, backend, event, level string) []LogEntry {
	eq := func(a, b string) bool {
		return b == "" || strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	out := make([]LogEntry, 0, len(entries))
	for _, e := range entries {
		if eq(e.Provider, provider) && eq(e.Backend, backend) && eq(e.Event, event) && eq(e.Level, level) {
			out = append(out, e)
		}
	}
	return out
}

// providerStatusLogEntries 把 discovery 状态里的 events[] 转成日志条目，
// 供日志视图的生命周期事件行呈现（onboard/register/drain/offboard 等）。
func providerStatusLogEntries(statuses []ProviderStatus) []LogEntry {
	var out []LogEntry
	for _, st := range statuses {
		for _, ev := range st.Events {
			e := LogEntry{
				TS:       ev.TS,
				Level:    "INFO",
				Provider: st.Provider,
				Kind:     st.Kind,
				Backend:  ev.Backend,
				Event:    normalizeLogEvent(ev.Event),
				Msg:      ev.Detail,
			}
			if e.Event == "error" {
				e.Level = "ERROR"
			}
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out
}
