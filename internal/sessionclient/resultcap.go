package sessionclient

// 工具结果回传面瘦身（隧道前）。
//
// 背景：relay/cloudflared 转录与工具回传突发 250-334MB/min。acp-remote 的
// stdout 会经隧道回传控制面/模型，工具结果（文件读、命令输出、图片 base64）
// 是其中最大的一块。控制面侧已经做了落盘结算，本文件在回传 **之前**再做一次
// 有界化：
//
//   - 超过阈值的文本/图片/JSON 工具结果：结构化截断（默认 16KiB，分工具
//     cap），全文按 sha256 落到会话 artifact 目录，信封里带 artifact_id 与
//     可读路径；详见 toolresult.go 与 toolartifact.go。
//   - usage_update 高频小包：按“值变化 + 最小间隔”降频，首条、满额、回退
//     （新 turn）必发，其余最多每 interval 一条。心跳（proto.TypeHeartbeat）
//     不在这里，保持原节拍，判活信号不受影响。
//
// 解析失败、非目标类型一律不改写，绝不丢行。未截断结果与今天逐字节相同。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// defaultToolResultMaxBytes 是单个工具结果的默认上限（16KiB）。
	// 分工具 cap 见 toolresult.go：grep/search/list 8KiB，read 带显式
	// offset/limit/range 时 64KiB。BRIDGE_ACP_TOOL_RESULT_MAX_BYTES 可覆盖。
	defaultToolResultMaxBytes = defaultToolResultBaseBytes
	// defaultUsageMinInterval 是 usage_update 的最小回传间隔：1s。
	// usage 是上下文占用表，不是判活信号；1s 足够 UI 平滑，又能把
	// token 级更新压到每秒一条。BRIDGE_ACP_USAGE_MIN_INTERVAL 可覆盖。
	defaultUsageMinInterval = time.Second
	// toolResultSpoolSubdir 是落盘原文在会话临时目录下的子目录。
	toolResultSpoolSubdir = "bridge-tool-results"
)

// resultCapConfig 是回传瘦身的可调参数（零值取默认）。
type resultCapConfig struct {
	MaxBytes         int
	SearchBytes      int
	ReadBytes        int
	ReadExemptBytes  int
	HeadPercent      int
	JSONMaxDepth     int
	JSONMaxArray     int
	JSONMaxString    int
	ArtifactTTL      time.Duration
	Disabled         bool // kill switch：true 时整行不改写
	Hot              bool // true 时每条结果重新读 env/配置文件（热调）
	SpoolDir         string
	UsageMinInterval time.Duration
	Now              func() time.Time
}

// resultCapConfigFromEnv 读取环境变量并补齐默认值。Hot=true 让调用方在同一个
// 进程里热切 cap（32KB -> 16KB）或关掉（BRIDGE_ACP_TOOL_RESULT_CAP=off）。
func resultCapConfigFromEnv() resultCapConfig {
	cfg := resultCapConfig{
		MaxBytes:         defaultToolResultMaxBytes,
		SearchBytes:      defaultToolResultSearchBytes,
		ReadBytes:        defaultToolResultReadBytes,
		ReadExemptBytes:  defaultToolResultReadExemptBytes,
		HeadPercent:      defaultToolResultHeadPercent,
		JSONMaxDepth:     defaultToolJSONMaxDepth,
		JSONMaxArray:     defaultToolJSONMaxArray,
		JSONMaxString:    defaultToolJSONMaxString,
		ArtifactTTL:      artifactTTLFromEnv(),
		UsageMinInterval: defaultUsageMinInterval,
		Hot:              true,
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_ACP_TOOL_RESULT_CAP")); v != "" {
		switch strings.ToLower(v) {
		case "off", "0", "false", "no", "disabled":
			cfg.Disabled = true
		}
	}
	for _, f := range []struct {
		env string
		dst *int
	}{
		{"BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", &cfg.MaxBytes},
		{"BRIDGE_ACP_TOOL_RESULT_SEARCH_BYTES", &cfg.SearchBytes},
		{"BRIDGE_ACP_TOOL_RESULT_READ_BYTES", &cfg.ReadBytes},
		{"BRIDGE_ACP_TOOL_RESULT_READ_EXEMPT_BYTES", &cfg.ReadExemptBytes},
	} {
		if v := strings.TrimSpace(os.Getenv(f.env)); v != "" {
			if n, ok := parseByteSize(v); ok && n > 0 {
				*f.dst = n
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_ACP_TOOL_RESULT_HEAD_PERCENT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 100 {
			cfg.HeadPercent = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_ACP_USAGE_MIN_INTERVAL")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			cfg.UsageMinInterval = d
		}
	}
	cfg.SpoolDir = defaultToolResultSpoolDir()
	cfg = applyCapConfigFile(cfg)
	return cfg
}

// defaultToolResultSpoolDir 选原文落盘根目录：
// 显式 BRIDGE_ACP_TOOL_SPOOL_DIR > 会话专属临时目录（BRIDGE_SESSION_TMP，
// 随租约清理）> 系统临时目录。真正文件在 <root>/<session>/artifacts/。
func defaultToolResultSpoolDir() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_ACP_TOOL_SPOOL_DIR")); v != "" {
		return v
	}
	base := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_TMP"))
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, toolResultSpoolSubdir)
}

func (c resultCapConfig) withDefaults() resultCapConfig {
	if c.MaxBytes <= 0 {
		c.MaxBytes = defaultToolResultMaxBytes
	}
	if c.SearchBytes <= 0 {
		c.SearchBytes = defaultToolResultSearchBytes
	}
	if c.ReadBytes <= 0 {
		c.ReadBytes = defaultToolResultReadBytes
	}
	if c.ReadExemptBytes <= 0 {
		c.ReadExemptBytes = defaultToolResultReadExemptBytes
	}
	if c.HeadPercent <= 0 || c.HeadPercent >= 100 {
		c.HeadPercent = defaultToolResultHeadPercent
	}
	if c.SpoolDir == "" {
		c.SpoolDir = defaultToolResultSpoolDir()
	}
	if c.UsageMinInterval < 0 {
		c.UsageMinInterval = 0
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// resultCapper 对单行 update 做有界化；热调时 cfg 只是构造时的快照。
type resultCapper struct {
	cfg     resultCapConfig
	hot     bool
	metrics *toolCapMetrics
}

func newResultCapper(cfg resultCapConfig) *resultCapper {
	cfg = cfg.withDefaults()
	return &resultCapper{
		cfg: cfg, hot: cfg.Hot,
		metrics: newToolCapMetrics(!cfg.Disabled),
	}
}

// configNow 在热调模式下每条结果重新读 env/JSON 配置；否则用构造快照。
// MetricsSnapshot 暴露按工具类聚合的计数（dash/测试消费）。
func (c *resultCapper) MetricsSnapshot() map[string]ToolCapStats {
	if c == nil || c.metrics == nil {
		return nil
	}
	return c.metrics.Snapshot()
}

func (c *resultCapper) configNow() resultCapConfig {
	if c == nil {
		return resultCapConfig{}.withDefaults()
	}
	if c.hot {
		cfg := resultCapConfigFromEnv().withDefaults()
		// 构造时的 SpoolDir 可能已带 pump 子目录；热调只重读 cap/开关，
		// 不把落盘作用域退回全局根。
		if c.cfg.SpoolDir != "" {
			cfg.SpoolDir = c.cfg.SpoolDir
		}
		return cfg
	}
	return c.cfg
}

// capUpdate 原地瘦身 upd 的 content / rawOutput，返回是否有改动。
// 只处理工具结果字段：rawInput（请求）、toolCallId、status、_meta 不动。
func (c *resultCapper) capUpdate(sessionID string, upd map[string]json.RawMessage) bool {
	if c == nil || upd == nil {
		return false
	}
	cfg := c.configNow()
	if c.metrics != nil {
		c.metrics.setEnabled(!cfg.Disabled)
	}
	if cfg.Disabled {
		return false
	}
	info := classifyTool(upd)
	capBytes := capBytesForTool(cfg, info)
	exit := exitCodeOf(upd)
	before, after := 0, 0
	changed := false

	if raw, ok := upd["content"]; ok {
		before += len(raw)
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) == nil {
			out, itemChanged := c.capContent(cfg, sessionID, info, capBytes, exit, items)
			if itemChanged {
				if b, err := json.Marshal(out); err == nil {
					upd["content"] = b
					changed = true
				}
			}
		}
		after += len(upd["content"])
	}

	if raw, ok := upd["rawOutput"]; ok {
		before += len(raw)
		if len(raw) > capBytes {
			if s, isStr := rawString(upd, "rawOutput"); isStr {
				repl := c.capCombined(cfg, sessionID, info, capBytes, exit, s)
				upd["rawOutput"] = mustMarshal(repl)
				changed = true
			} else if v, ok := decodeJSONValue(raw); ok {
				repl := c.capJSON(cfg, sessionID, info.Name, info.Class, info.MIME, raw, v, capBytes, exit)
				upd["rawOutput"] = json.RawMessage(repl)
				changed = true
			} else {
				repl := c.capText(cfg, sessionID, info.Name, info.Class, info.MIME, string(raw), capBytes, exit)
				upd["rawOutput"] = mustMarshal(repl)
				changed = true
			}
		}
		after += len(upd["rawOutput"])
	}

	if c.metrics != nil && (before > 0 || after > 0) {
		c.metrics.record(info.Class, before, after, changed, 0, 0)
	}
	return changed
}

type textShape struct {
	item    map[string]json.RawMessage
	wrapper string // "text" 或 "content"
}

// capContent 分类处理 content 数组：text 合并后统一 cap；image/audio
// 等二进制条目换占位符。非 text 条目原样保留，顺序不变。
func (c *resultCapper) capContent(cfg resultCapConfig, sessionID string, info toolInfo, capBytes int, exit *int, items []json.RawMessage) ([]json.RawMessage, bool) {
	out := make([]json.RawMessage, 0, len(items))
	var texts []string
	var textIdx []int
	var shapes []textShape
	changed := false
	for _, it := range items {
		var m map[string]json.RawMessage
		if json.Unmarshal(it, &m) != nil {
			out = append(out, it)
			continue
		}
		typ, _ := rawString(m, "type")
		switch typ {
		case "text":
			if s, ok := rawString(m, "text"); ok {
				if looksBinary(s) {
					payload := []byte(s)
					ph := c.capBinary(cfg, sessionID, info.Name, info.Class, guessMIME("", payload), payload, capBytes, "binary", exit)
					out = append(out, mustMarshal(map[string]any{"type": "text", "text": ph}))
					changed = true
					continue
				}
				textIdx = append(textIdx, len(out))
				texts = append(texts, s)
				shapes = append(shapes, textShape{item: m, wrapper: "text"})
				out = append(out, it)
				continue
			}
		case "content":
			var inner map[string]json.RawMessage
			if json.Unmarshal(m["content"], &inner) == nil {
				if ityp, _ := rawString(inner, "type"); ityp == "text" {
					if s, ok := rawString(inner, "text"); ok {
						if looksBinary(s) {
							payload := []byte(s)
							ph := c.capBinary(cfg, sessionID, info.Name, info.Class, guessMIME("", payload), payload, capBytes, "binary", exit)
							inner["text"] = mustMarshal(ph)
							m["content"] = mustMarshal(inner)
							out = append(out, mustMarshal(m))
							changed = true
							continue
						}
						textIdx = append(textIdx, len(out))
						texts = append(texts, s)
						shapes = append(shapes, textShape{item: m, wrapper: "content"})
						out = append(out, it)
						continue
					}
				}
			}
		case "image", "audio":
			data, ok := rawString(m, "data")
			if ok {
				mimeType, _ := rawString(m, "mimeType")
				payload, _ := decodeBase64Lenient(data)
				mt := guessMIME(mimeType, payload)
				ph := c.capBinary(cfg, sessionID, info.Name, info.Class, mt, payload, capBytes, typ, exit)
				out = append(out, mustMarshal(map[string]any{"type": "text", "text": ph}))
				changed = true
				continue
			}
		}
		out = append(out, it)
	}
	joined := strings.Join(texts, "\n")
	if len(joined) == 0 || len(joined) <= capBytes {
		return out, changed
	}
	repl := c.capCombined(cfg, sessionID, info, capBytes, exit, joined)
	sh := shapes[0]
	var envItem json.RawMessage
	if sh.wrapper == "content" {
		sh.item["content"] = mustMarshal(map[string]any{"type": "text", "text": repl})
		envItem = mustMarshal(sh.item)
	} else {
		sh.item["text"] = mustMarshal(repl)
		envItem = mustMarshal(sh.item)
	}
	final := make([]json.RawMessage, 0, len(out)-len(textIdx)+1)
	ti := 0
	for i, it := range out {
		if ti < len(textIdx) && i == textIdx[ti] {
			if ti == 0 {
				final = append(final, envItem)
			}
			ti++
			continue
		}
		final = append(final, it)
	}
	return final, true
}

// capCombined 对合并后的文本选择 JSON 剪枝或文本头尾。
func (c *resultCapper) capCombined(cfg resultCapConfig, sessionID string, info toolInfo, capBytes int, exit *int, s string) string {
	if v, ok := decodeJSONValue([]byte(s)); ok {
		return c.capJSON(cfg, sessionID, info.Name, info.Class, info.MIME, []byte(s), v, capBytes, exit)
	}
	return c.capText(cfg, sessionID, info.Name, info.Class, info.MIME, s, capBytes, exit)
}

// fetchArtifact 是测试/模型入口的取回：sessionID 不匹配即拒绝。
func (c *resultCapper) fetchArtifact(spoolDir, sessionID, artifactID string) ([]byte, error) {
	st := newToolArtifactStore(spoolDir, sessionID, artifactTTLFromEnv(), nil)
	st.metrics = c.metrics
	data, _, err := st.get(artifactID)
	return data, err
}

// clipUTF8Head 取前 n 字节（不切断多字节字符）。
func clipUTF8Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clipUTF8Tail 取后 n 字节（不切断多字节字符）。
func clipUTF8Tail(s string, n int) string {
	if n <= 0 || len(s) <= n {
		if n <= 0 {
			return ""
		}
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

func mustMarshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return b
}

// --- usage_update 降频 ---

type usageSeen struct {
	used, size int64
	at         time.Time // 上次实际回传的时间；未回传时不推进
}

// usageThrottle 按“值变化 + 最小间隔”保留 usage_update。
type usageThrottle struct {
	min  time.Duration
	now  func() time.Time
	last map[string]usageSeen
}

func newUsageThrottle(cfg resultCapConfig) *usageThrottle {
	return &usageThrottle{min: cfg.UsageMinInterval, now: cfg.Now, last: make(map[string]usageSeen)}
}

// keep 返回这一条 usage_update 是否回传。首条、回退（新 turn）、
// 首次满额必发；其余同值丢弃、不同值最多每 min 一条。
func (u *usageThrottle) keep(key string, used, size int64) bool {
	if u == nil || u.min < 0 {
		return true
	}
	now := u.now()
	st, ok := u.last[key]
	emit := !ok
	if ok {
		switch {
		case used == st.used && size == st.size:
			return false
		case used < st.used: // 新 turn / 上下文重置
			emit = true
		case size > 0 && used >= size && st.used < size: // 首次满额
			emit = true
		case now.Sub(st.at) >= u.min:
			emit = true
		}
	}
	if len(u.last) > 256 && !ok { // 防 map 无界（会话 id 异常多时）
		u.last = make(map[string]usageSeen)
	}
	st.used, st.size = used, size
	if emit {
		st.at = now
	}
	u.last[key] = st
	return emit
}

// usageValues 取 usage_update 的 used/size（缺失时为 0）。
func usageValues(upd map[string]json.RawMessage) (used, size int64) {
	for k, dst := range map[string]*int64{"used": &used, "size": &size} {
		if raw, ok := upd[k]; ok {
			var v float64
			if json.Unmarshal(raw, &v) == nil {
				*dst = int64(v)
			}
		}
	}
	return used, size
}

// safeSpoolName 只保留文件名安全字符。
func safeSpoolName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "result"
	}
	return b.String()
}
