package sessionclient

// 工具结果结构化截断（在 resultcap.go 的既有回传瘦身层内实现）。
//
// 作用面：acp-remote pump 写出下游之前的 session/update 行，也就是模型面
// （以及同一行落转录的面）。不另造第二套截断层：entry 仍是
// termDisplay.transformLine -> resultCapper.capUpdate。
//
// 默认 cap 16KiB，分工具：
//   - exec/bash/shell/terminal/command/run/process: 16KiB，head 60% + tail 40%
//   - grep/search/list/ls/find/glob/ripgrep:         8KiB，head/tail + 命中计数
//   - read/cat/head/tail/view/open/file:            16KiB；rawInput 带显式
//     offset/limit/range/start/end/start_line/end_line/line_start/line_end
//     时豁免到 64KiB
//   - 其它/未知工具:                                16KiB
//   - JSON 结果在对应 cap 内做结构化剪枝（限深、数组截头注总数、长字符串截断）
//   - binary/image: 占位符（mime/总字节/sha256/artifact_id），原始数据不进转录
//
// 每条被截断结果都是合法 JSON 信封（见 toolResultEnvelope），字段顺序把
// extracted 放在头部；marker/error/SHA/PASS-FAIL 在 cap 前扫全文抽取。

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultToolResultBaseBytes       = 16 << 10
	defaultToolResultSearchBytes     = 8 << 10
	defaultToolResultReadBytes       = 16 << 10
	defaultToolResultReadExemptBytes = 64 << 10
	defaultToolResultHeadPercent     = 60
	defaultToolJSONMaxDepth          = 6
	defaultToolJSONMaxArray          = 20
	defaultToolJSONMaxString         = 2 << 10
	maxExtractMarker                 = 24
	maxExtractError                  = 12
	maxExtractSHA                    = 12
	maxExtractVerdict                = 12
	maxExtractEntryBytes             = 512
)

// 工具类：只用于选 cap 与计数，不改变 ACP 字段。
const (
	toolClassExec    = "exec"
	toolClassSearch  = "search"
	toolClassRead    = "read"
	toolClassWrite   = "write"
	toolClassImage   = "image"
	toolClassUnknown = "unknown"
)

// explicitRangeFields 是 read 类 64KiB 豁免的唯一依据（rawInput 顶层字段，
// 出现且值非 null 即算显式）。字段名固定如下，测试逐项覆盖。
var explicitRangeFields = []string{
	"offset", "limit", "range",
	"start", "end", "start_line", "end_line", "line_start", "line_end",
}

type toolInfo struct {
	Name          string
	Class         string
	MIME          string
	ExplicitRange bool
}

// classifyTool 从 update 的 title/kind/rawInput 推断工具名与类别。
// 归类表写在上面的文件头；未知工具走默认 cap。
func classifyTool(upd map[string]json.RawMessage) toolInfo {
	title, _ := rawString(upd, "title")
	kind, _ := rawString(upd, "kind")
	name := strings.TrimSpace(title)
	if v, ok := rawString(upd, "toolName"); ok && strings.TrimSpace(v) != "" {
		name = v
	}
	if v, ok := rawString(upd, "name"); ok && strings.TrimSpace(v) != "" {
		name = v
	}
	var rawInput map[string]json.RawMessage
	if r, ok := upd["rawInput"]; ok {
		_ = json.Unmarshal(r, &rawInput)
	}
	explicit := rawInputHasExplicitRange(rawInput)
	if name == "" && len(rawInput) > 0 {
		// rawInput 的键本身就是强信号：command/file_path/pattern。
		switch {
		case rawInput["command"] != nil, rawInput["cmd"] != nil, rawInput["argv"] != nil:
			name = "bash"
		case rawInput["pattern"] != nil, rawInput["glob"] != nil, rawInput["query"] != nil:
			name = "grep"
		case rawInput["file_path"] != nil, rawInput["path"] != nil:
			name = "read"
		}
	}
	if name == "" {
		name = kind
	}
	info := toolInfo{Name: name, Class: classForTool(name, kind), ExplicitRange: explicit}
	if info.Class == toolClassRead {
		if explicit {
			info.MIME = "read-range"
		}
	}
	return info
}

func rawInputHasExplicitRange(rawInput map[string]json.RawMessage) bool {
	for _, k := range explicitRangeFields {
		raw, ok := rawInput[k]
		if !ok {
			continue
		}
		v := strings.TrimSpace(string(raw))
		if v != "" && v != "null" && v != `""` {
			return true
		}
	}
	return false
}

func classForTool(name, kind string) string {
	low := strings.ToLower(name + " " + kind)
	tokens := strings.FieldsFunc(low, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	has := func(want ...string) bool {
		for _, t := range tokens {
			for _, w := range want {
				if t == w {
					return true
				}
			}
		}
		return false
	}
	contains := func(want ...string) bool {
		for _, w := range want {
			if strings.Contains(low, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("bash", "shell", "sh", "zsh", "exec", "execute", "terminal", "command", "cmd", "run", "process", "powershell") || contains("execute", "terminal"):
		return toolClassExec
	case has("grep", "search", "find", "glob", "ls", "list", "dir", "readdir", "tree", "rg", "ripgrep", "query"):
		return toolClassSearch
	case has("read", "cat", "head", "tail", "view", "open", "file", "filesystem") || contains("read_file", "readfile"):
		return toolClassRead
	case has("write", "edit", "patch", "apply", "save", "create"):
		return toolClassWrite
	default:
		return toolClassUnknown
	}
}

// capBytesForTool 返回该工具类实际生效的 cap。
func capBytesForTool(cfg resultCapConfig, info toolInfo) int {
	base := cfg.MaxBytes
	if base <= 0 {
		base = defaultToolResultBaseBytes
	}
	switch info.Class {
	case toolClassSearch:
		if cfg.SearchBytes > 0 {
			return cfg.SearchBytes
		}
		return defaultToolResultSearchBytes
	case toolClassRead:
		if info.ExplicitRange && cfg.ReadExemptBytes > 0 {
			return cfg.ReadExemptBytes
		}
		if cfg.ReadBytes > 0 {
			return cfg.ReadBytes
		}
		return defaultToolResultReadBytes
	default:
		return base
	}
}

// exitCodeOf 只读元数据字段，永不参与截断。
func exitCodeOf(upd map[string]json.RawMessage) *int {
	if meta, ok := metaMap(upd); ok {
		if raw, ok := meta["terminal_exit"]; ok {
			var v struct {
				ExitCode *float64 `json:"exit_code"`
			}
			if json.Unmarshal(raw, &v) == nil && v.ExitCode != nil {
				n := int(*v.ExitCode)
				return &n
			}
		}
	}
	for _, key := range []string{"exitCode", "exit_code"} {
		if raw, ok := upd[key]; ok {
			var n float64
			if json.Unmarshal(raw, &n) == nil {
				v := int(n)
				return &v
			}
		}
	}
	if raw, ok := upd["rawOutput"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			for _, key := range []string{"exitCode", "exit_code"} {
				if v, ok := m[key]; ok {
					var n float64
					if json.Unmarshal(v, &n) == nil {
						x := int(n)
						return &x
					}
				}
			}
		}
	}
	return nil
}

// --- 全文抽取（硬门） ---

var (
	extractMarkerRe  = regexp.MustCompile(`\b[A-Z][A-Z0-9]*(?:[-_][A-Z0-9]+)*[-_](?:DONE|BLOCKED)\b`)
	extractErrorRe   = regexp.MustCompile(`(?i)\b(?:error|fatal|panic|exception|traceback|fail(?:ed|ure)?)\b`)
	extractSHArRe    = regexp.MustCompile(`(?i)\b[0-9a-f]{40}\b|\b[0-9a-f]{64}\b`)
	extractVerdictRe = regexp.MustCompile(`(?i)\b(?:PASS|FAIL|PASSED|FAILED)\b`)
)

type toolResultExtraction struct {
	Marker   []string       `json:"marker,omitempty"`
	Error    []string       `json:"error,omitempty"`
	SHA      []string       `json:"sha,omitempty"`
	Verdict  []string       `json:"verdict,omitempty"`
	Overflow map[string]int `json:"overflow,omitempty"`
}

func (e *toolResultExtraction) empty() bool {
	return e == nil || (len(e.Marker) == 0 && len(e.Error) == 0 && len(e.SHA) == 0 && len(e.Verdict) == 0)
}

// extractFullText 扫全文（不只看头尾），去重后按类限量；marker 与最后一个
// PASS/FAIL 判定永远保留，超出的只进 overflow 计数。
func extractFullText(s string) *toolResultExtraction {
	ex := &toolResultExtraction{}
	seen := map[string]bool{}
	add := func(class string, line string, dst *[]string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		line = clipUTF8Head(line, maxExtractEntryBytes)
		key := class + "\x00" + line
		if seen[key] {
			return
		}
		seen[key] = true
		*dst = append(*dst, line)
	}
	for _, line := range strings.Split(s, "\n") {
		if extractMarkerRe.MatchString(line) {
			add("marker", line, &ex.Marker)
		}
		if extractErrorRe.MatchString(line) {
			add("error", line, &ex.Error)
		}
		if extractSHArRe.MatchString(line) {
			add("sha", line, &ex.SHA)
		}
		if extractVerdictRe.MatchString(line) {
			add("verdict", line, &ex.Verdict)
		}
	}
	ex.Marker, _ = trimExtract(ex.Marker, maxExtractMarker, ex, "marker")
	ex.Error, _ = trimExtract(ex.Error, maxExtractError, ex, "error")
	ex.SHA, _ = trimExtract(ex.SHA, maxExtractSHA, ex, "sha")
	ex.Verdict, _ = trimExtract(ex.Verdict, maxExtractVerdict, ex, "verdict")
	if ex.empty() {
		return nil
	}
	return ex
}

// trimExtract 保留前 N-1 条与最后一条（最后一条可能是最终判定）。
func trimExtract(in []string, max int, ex *toolResultExtraction, class string) ([]string, int) {
	if len(in) <= max {
		return in, 0
	}
	out := make([]string, 0, max)
	out = append(out, in[:max-1]...)
	out = append(out, in[len(in)-1])
	over := len(in) - len(out)
	if ex.Overflow == nil {
		ex.Overflow = map[string]int{}
	}
	ex.Overflow[class] = over
	return out, over
}

// --- JSON 结构化剪枝 ---

type jsonPruneLimits struct {
	MaxDepth  int
	MaxArray  int
	MaxString int
}

func defaultJSONLimits(cfg resultCapConfig) jsonPruneLimits {
	l := jsonPruneLimits{MaxDepth: cfg.JSONMaxDepth, MaxArray: cfg.JSONMaxArray, MaxString: cfg.JSONMaxString}
	if l.MaxDepth <= 0 {
		l.MaxDepth = defaultToolJSONMaxDepth
	}
	if l.MaxArray <= 0 {
		l.MaxArray = defaultToolJSONMaxArray
	}
	if l.MaxString <= 0 {
		l.MaxString = defaultToolJSONMaxString
	}
	return l
}

// pruneJSON 保留 key 结构与标量；超深子树换摘要字符串，数组保留头部并追加
// “[+N more]”字符串元素（注明总数），长字符串裁断并注原长度。
func pruneJSON(v any, lim jsonPruneLimits) any {
	return pruneJSONDepth(v, 0, lim)
}

func pruneJSONDepth(v any, depth int, lim jsonPruneLimits) any {
	if depth >= lim.MaxDepth {
		switch v.(type) {
		case map[string]any, []any:
			return "[bridge: max depth]"
		}
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = pruneJSONDepth(vv, depth+1, lim)
		}
		return out
	case []any:
		if len(x) > lim.MaxArray {
			kept := make([]any, 0, lim.MaxArray+1)
			for _, it := range x[:lim.MaxArray] {
				kept = append(kept, pruneJSONDepth(it, depth+1, lim))
			}
			kept = append(kept, fmt.Sprintf("[+%d more]", len(x)-lim.MaxArray))
			return kept
		}
		out := make([]any, 0, len(x))
		for _, it := range x {
			out = append(out, pruneJSONDepth(it, depth+1, lim))
		}
		return out
	case string:
		if len(x) > lim.MaxString {
			return clipUTF8Head(x, lim.MaxString) + fmt.Sprintf("…[+%d bytes]", len(x)-lim.MaxString)
		}
		return x
	default:
		return v
	}
}

func decodeJSONValue(raw []byte) (any, bool) {
	trim := strings.TrimSpace(string(raw))
	if trim == "" || (trim[0] != '{' && trim[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(trim))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

// --- 信封 ---

type toolResultEnvelope struct {
	Truncated     bool                  `json:"truncated"`
	Extracted     *toolResultExtraction `json:"extracted,omitempty"`
	TotalBytes    int                   `json:"total_bytes"`
	RetainedBytes int                   `json:"retained_bytes"`
	Hash          string                `json:"hash"`
	ArtifactID    string                `json:"artifact_id"`
	ArtifactPath  string                `json:"artifact_path,omitempty"`
	ArtifactError string                `json:"artifact_error,omitempty"`
	ExitCode      *int                  `json:"exit_code"`
	Tool          string                `json:"tool"`
	ToolClass     string                `json:"tool_class"`
	CapBytes      int                   `json:"cap_bytes"`
	HeadRange     [2]int                `json:"head"`
	TailRange     [2]int                `json:"tail"`
	ElidedBytes   int                   `json:"elided_bytes"`
	MIME          string                `json:"mime,omitempty"`
	Binary        bool                  `json:"binary,omitempty"`
	JSON          json.RawMessage       `json:"json,omitempty"`
	HeadText      string                `json:"head_text,omitempty"`
	TailText      string                `json:"tail_text,omitempty"`
	Notice        string                `json:"notice,omitempty"`
}

func (e *toolResultEnvelope) marshal() []byte {
	b, err := json.Marshal(e)
	if err != nil {
		// 字段都是可 marshal 的类型；兜底不产出半截 JSON。
		fallback := map[string]any{"truncated": true, "artifact_error": "envelope marshal failed"}
		b, _ = json.Marshal(fallback)
	}
	return b
}

// capText 生成文本类信封：抽取全文 -> 落 artifact -> head/tail 头尾。
func (c *resultCapper) capText(cfg resultCapConfig, sessionID, tool, class, mime, text string, capBytes int, exit *int) string {
	ex := extractFullText(text)
	env := toolResultEnvelope{
		Truncated: true, Extracted: ex, TotalBytes: len(text),
		ExitCode: exit, Tool: tool, ToolClass: class, CapBytes: capBytes,
		MIME: mime,
	}
	id, path, aerr := c.storeArtifact(cfg, sessionID, []byte(text), tool, class, mime)
	env.ArtifactID = id
	if aerr != nil {
		env.ArtifactError = aerr.Error()
	}
	env.Hash = id
	if env.Hash == "" {
		env.Hash = sha256Hex([]byte(text))
	}
	env.Notice = textNotice(class, len(text), env.Hash, path)
	c.fitTextEnvelope(&env, text, capBytes, cfg)
	out := string(env.marshal())
	return out
}

func textNotice(class string, total int, hash, path string) string {
	if path == "" {
		return fmt.Sprintf("[bridge truncated: kind=%s original=%dB sha256=%s spool=unavailable]", class, total, hash)
	}
	return fmt.Sprintf("[bridge truncated: kind=%s original=%dB sha256=%s spool=%s]", class, total, hash, path)
}

// fitTextEnvelope 把信封压到 cap 内：先保必填字段与抽取，再分 head/tail。
func (c *resultCapper) fitTextEnvelope(env *toolResultEnvelope, text string, capBytes int, cfg resultCapConfig) {
	pct := cfg.HeadPercent
	if pct <= 0 || pct >= 100 {
		pct = defaultToolResultHeadPercent
	}
	// 先估算不含头尾的固定开销。
	probe := *env
	probe.HeadText, probe.TailText = "", ""
	probe.RetainedBytes = 0
	base := len(probe.marshal())
	budget := capBytes - base
	if budget < 0 {
		budget = 0
	}
	head := clipUTF8Head(text, budget*pct/100)
	tail := clipUTF8Tail(text, budget-len(head))
	env.HeadText, env.TailText = head, tail
	env.HeadRange = [2]int{0, len(head)}
	env.TailRange = [2]int{len(text) - len(tail), len(text)}
	env.ElidedBytes = len(text) - len(head) - len(tail)
	if env.ElidedBytes < 0 {
		env.ElidedBytes = 0
	}
	// retained_bytes 是保留的原文 head+tail 字节数（不是信封长度）。
	for i := 0; i < 4; i++ {
		env.RetainedBytes = len(head) + len(tail)
		out := env.marshal()
		if len(out) <= capBytes {
			return
		}
		over := len(out) - capBytes
		if len(tail) >= over {
			tail = clipUTF8Tail(text, len(tail)-over)
			env.TailText = tail
		} else if len(head) >= over-len(tail) {
			cut := over - len(tail)
			tail = ""
			head = clipUTF8Head(text, len(head)-cut)
			env.HeadText, env.TailText = head, tail
		} else {
			env.HeadText, env.TailText = "", ""
			env.Notice = ""
			break
		}
		env.HeadRange = [2]int{0, len(head)}
		env.TailRange = [2]int{len(text) - len(tail), len(text)}
		env.ElidedBytes = len(text) - len(head) - len(tail)
	}
	env.RetainedBytes = len(env.HeadText) + len(env.TailText)
	env.HeadRange = [2]int{0, len(env.HeadText)}
	env.TailRange = [2]int{len(text) - len(env.TailText), len(text)}
	env.ElidedBytes = len(text) - env.RetainedBytes
	if env.ElidedBytes < 0 {
		env.ElidedBytes = 0
	}
}

// capJSON 生成 JSON 结果信封：剪枝后仍是合法 JSON（放在 "json" 字段里）。
func (c *resultCapper) capJSON(cfg resultCapConfig, sessionID, tool, class, mime string, raw []byte, v any, capBytes int, exit *int) string {
	ex := extractFullText(string(raw))
	env := toolResultEnvelope{
		Truncated: true, Extracted: ex, TotalBytes: len(raw),
		ExitCode: exit, Tool: tool, ToolClass: class, CapBytes: capBytes, MIME: mime,
	}
	id, path, aerr := c.storeArtifact(cfg, sessionID, raw, tool, class, mime)
	env.ArtifactID, env.Hash = id, id
	if aerr != nil {
		env.ArtifactError = aerr.Error()
	}
	if env.Hash == "" {
		env.Hash = sha256Hex(raw)
	}
	env.Notice = textNotice(class, len(raw), env.Hash, path)

	lim := defaultJSONLimits(cfg)
	var best []byte
	for attempt := 0; attempt < 8; attempt++ {
		pruned := pruneJSON(v, lim)
		b, err := json.Marshal(pruned)
		if err != nil {
			break
		}
		env.JSON = b
		env.RetainedBytes = 0
		out := env.marshal()
		if len(out) <= capBytes {
			env.RetainedBytes = len(b)
			env.HeadRange = [2]int{0, 0}
			env.TailRange = [2]int{len(raw), len(raw)}
			env.ElidedBytes = len(raw) - len(b)
			if env.ElidedBytes < 0 {
				env.ElidedBytes = 0
			}
			if out2 := env.marshal(); len(out2) <= capBytes {
				return string(out2)
			}
		}
		best = b
		// 收紧一级再试。
		if lim.MaxString > 128 {
			lim.MaxString /= 2
		} else if lim.MaxArray > 2 {
			lim.MaxArray /= 2
		} else if lim.MaxDepth > 2 {
			lim.MaxDepth--
		} else {
			break
		}
	}
	// 仍放不下：json 字段退化为剪枝结果的字符串摘要，信封本身仍合法。
	env.JSON = nil
	summary := ""
	if best != nil {
		summary = clipUTF8Head(string(best), 256)
	}
	env.HeadText = summary
	env.HeadRange = [2]int{0, len(summary)}
	env.TailRange = [2]int{len(raw), len(raw)}
	env.RetainedBytes = len(summary)
	env.ElidedBytes = len(raw) - len(summary)
	if env.ElidedBytes < 0 {
		env.ElidedBytes = 0
	}
	out := env.marshal()
	return string(out)
}

// capBinary 用占位符替代二进制/base64 大块；原文进 artifact。
func (c *resultCapper) capBinary(cfg resultCapConfig, sessionID, tool, class, mime string, payload []byte, capBytes int, kind string, exit *int) string {
	env := toolResultEnvelope{
		Truncated: true, TotalBytes: len(payload), ExitCode: exit,
		Tool: tool, ToolClass: class, CapBytes: capBytes, MIME: mime, Binary: true,
		HeadRange: [2]int{0, 0}, TailRange: [2]int{len(payload), len(payload)},
		ElidedBytes: len(payload),
	}
	id, path, aerr := c.storeArtifact(cfg, sessionID, payload, tool, class, mime)
	env.ArtifactID, env.Hash = id, id
	if aerr != nil {
		env.ArtifactError = aerr.Error()
	}
	if env.Hash == "" {
		env.Hash = sha256Hex(payload)
	}
	if path != "" {
		env.Notice = fmt.Sprintf("[%s omitted: mime=%s original=%dB sha256=%s spool=%s]", kind, mime, len(payload), env.Hash, path)
	} else {
		env.Notice = fmt.Sprintf("[%s omitted: mime=%s original=%dB sha256=%s spool=unavailable]", kind, mime, len(payload), env.Hash)
	}
	out := env.marshal()
	return string(out)
}

func (c *resultCapper) storeArtifact(cfg resultCapConfig, sessionID string, data []byte, tool, class, mime string) (id, path string, err error) {
	if cfg.SpoolDir == "" {
		return sha256Hex(data), "", fmt.Errorf("artifact dir empty")
	}
	st := newToolArtifactStore(cfg.SpoolDir, sessionID, cfg.ArtifactTTL, nil)
	id, path, err = st.put(data, tool, class, mime)
	if c.metrics != nil {
		if err != nil {
			c.metrics.failed(class)
		} else {
			c.metrics.stored(class)
		}
	}
	if err != nil {
		return id, "", err
	}
	st.prune()
	return id, path, nil
}

// fetchToolArtifact 是按 artifact_id 取回的模型/lane 可用入口（同名逻辑也由
// bridge CLI 暴露）。sessionID 是调用方作用域，跨会话一律拒绝。
func fetchToolArtifact(spoolDir, sessionID, artifactID string) ([]byte, error) {
	st := newToolArtifactStore(spoolDir, sessionID, artifactTTLFromEnv(), nil)
	data, _, err := st.get(artifactID)
	return data, err
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// guessMIME 优先使用协议给的 mime，其次嗅探内容。
func guessMIME(given string, data []byte) string {
	if strings.TrimSpace(given) != "" {
		return given
	}
	if mt := http.DetectContentType(data); mt != "" {
		if med, _, err := mime.ParseMediaType(mt); err == nil && med != "" {
			return med
		}
		return mt
	}
	return "application/octet-stream"
}

// decodeBase64Lenient 解 data 字段；非法 base64 时原样当文本。
func decodeBase64Lenient(s string) ([]byte, bool) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	return []byte(s), false
}

// looksBinary 判断文本是否其实是二进制（非法 UTF-8 或含 NUL）。
func looksBinary(s string) bool {
	return !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0
}

// capConfigFromFile 读取热调 JSON 文件；不存在/解析失败时保持 env 值。
func applyCapConfigFile(cfg resultCapConfig) resultCapConfig {
	path := strings.TrimSpace(os.Getenv("BRIDGE_ACP_TOOL_RESULT_CONFIG"))
	if path == "" {
		return cfg
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	var fc struct {
		Enabled         *bool  `json:"enabled"`
		MaxBytes        *int   `json:"max_bytes"`
		SearchBytes     *int   `json:"search_bytes"`
		ReadBytes       *int   `json:"read_bytes"`
		ReadExemptBytes *int   `json:"read_exempt_bytes"`
		HeadPercent     *int   `json:"head_percent"`
		JSONMaxDepth    *int   `json:"json_max_depth"`
		JSONMaxArray    *int   `json:"json_max_array"`
		JSONMaxString   *int   `json:"json_max_string"`
		ArtifactTTL     string `json:"artifact_ttl"`
	}
	if json.Unmarshal(raw, &fc) != nil {
		return cfg
	}
	if fc.Enabled != nil {
		cfg.Disabled = !*fc.Enabled
	}
	if fc.MaxBytes != nil && *fc.MaxBytes > 0 {
		cfg.MaxBytes = *fc.MaxBytes
	}
	if fc.SearchBytes != nil && *fc.SearchBytes > 0 {
		cfg.SearchBytes = *fc.SearchBytes
	}
	if fc.ReadBytes != nil && *fc.ReadBytes > 0 {
		cfg.ReadBytes = *fc.ReadBytes
	}
	if fc.ReadExemptBytes != nil && *fc.ReadExemptBytes > 0 {
		cfg.ReadExemptBytes = *fc.ReadExemptBytes
	}
	if fc.HeadPercent != nil && *fc.HeadPercent > 0 && *fc.HeadPercent < 100 {
		cfg.HeadPercent = *fc.HeadPercent
	}
	if fc.JSONMaxDepth != nil && *fc.JSONMaxDepth > 0 {
		cfg.JSONMaxDepth = *fc.JSONMaxDepth
	}
	if fc.JSONMaxArray != nil && *fc.JSONMaxArray > 0 {
		cfg.JSONMaxArray = *fc.JSONMaxArray
	}
	if fc.JSONMaxString != nil && *fc.JSONMaxString > 0 {
		cfg.JSONMaxString = *fc.JSONMaxString
	}
	if fc.ArtifactTTL != "" {
		if d, err := time.ParseDuration(fc.ArtifactTTL); err == nil {
			cfg.ArtifactTTL = d
		}
	}
	return cfg
}

// sortStrings 给测试/日志一个确定顺序。
func sortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// parseByteSize 接受 16384 / 16KB / 16KiB（配置热调方便）。
func parseByteSize(s string) (int, bool) {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0, false
	}
	mult := 1
	for _, suf := range []struct {
		s string
		m int
	}{{"KIB", 1024}, {"KB", 1024}, {"MIB", 1024 * 1024}, {"MB", 1024 * 1024}} {
		if strings.HasSuffix(s, suf.s) {
			mult = suf.m
			s = strings.TrimSpace(strings.TrimSuffix(s, suf.s))
			break
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n * mult, true
}
