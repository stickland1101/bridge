package sessionclient

// 验收矩阵（fail-first）：16KiB 结构化截断 + 分工具 cap + 全文 artifact。
// 这些断言是本 lane 的验收口径，实现改动不得修改本文件里的阈值/断言。
//
// 覆盖：
//   - exec 1MB，tail 带 marker/error/SHA/FAIL+PASS，exit_code 保留
//   - grep 100KB -> 8KiB
//   - read 带 offset 60KB 豁免 64KiB；read 无 offset 60KB -> 16KiB
//   - 大 JSON 剪枝后仍合法且保留 key/数组总数/长字符串摘要
//   - image base64 -> 占位符，原文可 artifact 取回，跨会话拒绝
//   - 小结果逐字节不变；kill switch off 逐字节不变
//   - 同进程热切 32KiB -> 16KiB
//   - 指标按工具类聚合；未启用时 Known=false（UNKNOWN）

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const accSHA = "abcdef0123456789abcdef0123456789abcdef01"

func accLine(t *testing.T, sessionID string, upd map[string]any) string {
	t.Helper()
	top := map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": sessionID, "update": upd},
	}
	b, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func accContentText(text string) map[string]any {
	return map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": text}}
}

func accToolResult(t *testing.T, sessionID, id, title string, rawInput map[string]any, content []any, meta map[string]any) string {
	t.Helper()
	upd := map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": id,
		"status": "completed", "content": content,
	}
	if title != "" {
		upd["title"] = title
	}
	if rawInput != nil {
		upd["rawInput"] = rawInput
	}
	if meta != nil {
		upd["_meta"] = meta
	}
	return accLine(t, sessionID, upd)
}

// accEnvelope 取 content 首条的文本并解析成信封 map（信封必须是合法 JSON）。
func accEnvelope(t *testing.T, upd map[string]any) map[string]any {
	t.Helper()
	items := tdContentText(t, upd)
	if len(items) == 0 {
		t.Fatalf("content 为空：%v", upd)
	}
	txt, _ := items[0]["text"].(string)
	if txt == "" {
		if inner, ok := items[0]["content"].(map[string]any); ok {
			txt, _ = inner["text"].(string)
		}
	}
	if txt == "" {
		t.Fatalf("首条没有文本：%v", items[0])
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(txt), &env); err != nil {
		t.Fatalf("信封不是合法 JSON：%v\n%s", err, txt)
	}
	return env
}

func accNum(t *testing.T, env map[string]any, key string) int {
	t.Helper()
	v, ok := env[key].(float64)
	if !ok {
		t.Fatalf("信封缺少数值字段 %s：%v", key, env)
	}
	return int(v)
}

func accContainsAny(t *testing.T, env map[string]any, class, want string) {
	t.Helper()
	ex, _ := env["extracted"].(map[string]any)
	arr, _ := ex[class].([]any)
	for _, v := range arr {
		if s, _ := v.(string); strings.Contains(s, want) {
			return
		}
	}
	t.Fatalf("extracted.%s 未包含 %q：%v", class, want, ex)
}

// exec 1MB：cap 16KiB，tail 的四类信息都在信封头，exit_code 不动。
func TestAcceptanceToolResultExecExtraction(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	big := strings.Repeat("h", 900<<10) +
		strings.Repeat("t", 100<<10) +
		"\nLANE-TAIL-MARKER-DONE\nERROR: tail exploded\ncommit " + accSHA +
		"\nFAIL first attempt\nPASS final verdict\n"
	line := accToolResult(t, "s1", "tc-exec", "bash", nil, []any{accContentText(big)},
		map[string]any{"terminal_exit": map[string]any{"terminal_id": "tc-exec", "exit_code": 7, "signal": nil}})
	got := string(tr.feed([]byte(line)))
	if got == line {
		t.Fatal("1MB exec 结果未被截断")
	}
	env := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(got, "\n")))
	if env["truncated"] != true || env["tool_class"] != "exec" {
		t.Fatalf("信封标志/工具类不对：%v", env)
	}
	if got := accNum(t, env, "cap_bytes"); got != 16384 {
		t.Fatalf("exec cap=%d, want 16384", got)
	}
	if got := accNum(t, env, "total_bytes"); got != len(big) {
		t.Fatalf("total_bytes=%d, want %d", got, len(big))
	}
	if exit, ok := env["exit_code"].(float64); !ok || int(exit) != 7 {
		t.Fatalf("exit_code 未保留：%v", env["exit_code"])
	}
	if id, _ := env["artifact_id"].(string); len(id) != 64 {
		t.Fatalf("artifact_id 不是 sha256：%q", id)
	}
	if h, _ := env["hash"].(string); h == "" {
		t.Fatal("缺 hash")
	}
	head, _ := env["head"].([]any)
	tail, _ := env["tail"].([]any)
	if len(head) != 2 || len(tail) != 2 || accNum(t, env, "elided_bytes") <= 0 {
		t.Fatalf("head/tail 范围或 elided_bytes 不对：head=%v tail=%v elided=%v", head, tail, env["elided_bytes"])
	}
	accContainsAny(t, env, "marker", "LANE-TAIL-MARKER-DONE")
	accContainsAny(t, env, "error", "tail exploded")
	accContainsAny(t, env, "sha", accSHA)
	accContainsAny(t, env, "verdict", "PASS final verdict")
	// 最终 PASS 判定必须是 verdict 的最后一条。
	ex := env["extracted"].(map[string]any)
	varr := ex["verdict"].([]any)
	if last, _ := varr[len(varr)-1].(string); !strings.Contains(last, "PASS") {
		t.Fatalf("最后一条 verdict 不是最终 PASS：%v", varr)
	}
	if !strings.Contains(got, "bridge truncated") || !strings.Contains(got, "spool=") {
		t.Fatalf("信封缺少兼容标记：%s", got)
	}

	id := env["artifact_id"].(string)
	full, err := accFetchArtifact(tr, dir, "s1", id)
	if err != nil {
		t.Fatalf("artifact 取回失败：%v", err)
	}
	if string(full) != big {
		t.Fatalf("artifact 取回不完整：got %d want %d", len(full), len(big))
	}
	if _, err := accFetchArtifact(tr, dir, "s2", id); err == nil {
		t.Fatal("跨会话取回应被拒绝")
	}

	known, truncated, before, after, stored := accMetric(tr, "exec")
	if !known || truncated == 0 || before <= after || stored == 0 {
		t.Fatalf("exec 指标不对：known=%v truncated=%d before=%d after=%d stored=%d",
			known, truncated, before, after, stored)
	}
}

// accFetchArtifact 通过接口取回：改前没有该方法时返回错误，让断言失败而不是
// 编译失败（验收脚本在 base 上也要能跑出有意义的 FAIL）。
func accFetchArtifact(tr *termDisplay, dir, session, id string) ([]byte, error) {
	type fetcher interface {
		fetchArtifact(string, string, string) ([]byte, error)
	}
	if f, ok := any(tr.cap).(fetcher); ok {
		return f.fetchArtifact(dir, session, id)
	}
	return nil, errAcceptanceNoArtifactAPI
}

// accMetric 用反射读指标快照：改前没有 metrics 字段时返回 known=false。
// accHotCfg 通过反射打开热调开关：改前没有 Hot 字段时保持默认，测试自然失败。
func accHotCfg(dir string) resultCapConfig {
	cfg := capCfg(dir, 0)
	v := reflect.ValueOf(&cfg).Elem().FieldByName("Hot")
	if v.IsValid() && v.CanSet() {
		v.SetBool(true)
	}
	return cfg
}

func accMetric(tr *termDisplay, class string) (known bool, truncated, before, after, stored int64) {
	rv := reflect.ValueOf(tr.cap)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return false, 0, 0, 0, 0
	}
	method := rv.MethodByName("MetricsSnapshot")
	if !method.IsValid() {
		return false, 0, 0, 0, 0
	}
	out := method.Call(nil)
	if len(out) != 1 {
		return false, 0, 0, 0, 0
	}
	m := out[0].MapIndex(reflect.ValueOf(class))
	if !m.IsValid() {
		return false, 0, 0, 0, 0
	}
	get := func(name string) int64 {
		fld := m.FieldByName(name)
		if !fld.IsValid() {
			return 0
		}
		switch fld.Kind() {
		case reflect.Bool:
			if fld.Bool() {
				return 1
			}
		case reflect.Int64, reflect.Int:
			return fld.Int()
		}
		return 0
	}
	return get("Known") == 1, get("Truncated"), get("BytesBefore"), get("BytesAfter"), get("ArtifactStored")
}

var errAcceptanceNoArtifactAPI = errorsNew("fetchArtifact API missing")

type acceptanceErr string

func (e acceptanceErr) Error() string { return string(e) }

func errorsNew(s string) error { return acceptanceErr(s) }

// grep/search/list 走 8KiB。
func TestAcceptanceToolResultSearchCap(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	big := strings.Repeat("grep hit line with some payload\n", 4000) // ~120KB
	line := accToolResult(t, "s1", "tc-grep", "grep", map[string]any{"pattern": "hit"}, []any{accContentText(big)}, nil)
	env := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(string(tr.feed([]byte(line))), "\n")))
	if got := accNum(t, env, "cap_bytes"); got != 8192 {
		t.Fatalf("grep cap=%d, want 8192", got)
	}
	if env["tool_class"] != "search" {
		t.Fatalf("grep 工具类=%v", env["tool_class"])
	}
}

// read 带显式 offset/limit：64KiB 豁免；无 offset：16KiB。
func TestAcceptanceToolResultReadExemption(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	text := strings.Repeat("line of file content\n", 3000) // ~66KB
	withRange := accToolResult(t, "s1", "tc-read-range", "read",
		map[string]any{"file_path": "/tmp/x", "offset": 0, "limit": 100}, []any{accContentText(text)}, nil)
	got := string(tr.feed([]byte(withRange)))
	if got != withRange {
		t.Fatalf("带 offset/limit 的 read 不应被截断：\n%s", got)
	}
	noRange := accToolResult(t, "s1", "tc-read-plain", "read",
		map[string]any{"file_path": "/tmp/x"}, []any{accContentText(text)}, nil)
	env := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(string(tr.feed([]byte(noRange))), "\n")))
	if got := accNum(t, env, "cap_bytes"); got != 16384 {
		t.Fatalf("无 offset 的 read cap=%d, want 16384", got)
	}
}

// 大 JSON：剪枝后仍是合法 JSON，保留 key、数组头+总数、长字符串摘要。
func TestAcceptanceToolResultJSONPrune(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	arr := make([]any, 100)
	for i := range arr {
		arr[i] = i
	}
	obj := map[string]any{
		"keep": "value", "arr": arr,
		"long":   strings.Repeat("x", 100000),
		"nested": map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": 1}}}},
	}
	raw, _ := json.Marshal(obj)
	line := accToolResult(t, "s1", "tc-json", "read", map[string]any{"file_path": "/tmp/j"}, []any{accContentText(string(raw))}, nil)
	env := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(string(tr.feed([]byte(line))), "\n")))
	pruned, ok := env["json"].(map[string]any)
	if !ok {
		t.Fatalf("信封缺少剪枝后的 json 对象：%v", env)
	}
	if pruned["keep"] != "value" {
		t.Fatalf("key 结构丢失：%v", pruned)
	}
	pa, _ := pruned["arr"].([]any)
	if len(pa) == 0 || len(pa) > 21 {
		t.Fatalf("数组未按头上限剪枝：len=%d", len(pa))
	}
	if last, _ := pa[len(pa)-1].(string); !strings.Contains(last, "more") {
		t.Fatalf("数组尾未注总数：%v", pa[len(pa)-1])
	}
	if ls, _ := pruned["long"].(string); len(ls) >= 100000 || !strings.Contains(ls, "[+") {
		t.Fatalf("长字符串未截断注长：len=%d", len(ls))
	}
	if _, err := json.Marshal(pruned); err != nil {
		t.Fatalf("剪枝结果不是合法 JSON：%v", err)
	}
}

// image base64：只留占位符，原文可回取；跨会话 metadata 校验拒绝。
func TestAcceptanceToolResultBinaryPlaceholder(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	img := make([]byte, 32768)
	for i := range img {
		img[i] = byte(i % 251)
	}
	b64 := base64.StdEncoding.EncodeToString(img)
	item := map[string]any{"type": "image", "mimeType": "image/png", "data": b64}
	line := accToolResult(t, "s1", "tc-img", "read_image", nil, []any{item}, nil)
	got := string(tr.feed([]byte(line)))
	if strings.Contains(got, b64) {
		t.Fatal("回传行里仍有 base64 原文")
	}
	env := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(got, "\n")))
	if env["binary"] != true || env["mime"] != "image/png" {
		t.Fatalf("二进制占位符字段不对：%v", env)
	}
	if got := accNum(t, env, "total_bytes"); got != len(img) {
		t.Fatalf("total_bytes=%d want %d", got, len(img))
	}
	id := env["artifact_id"].(string)
	full, err := accFetchArtifact(tr, dir, "s1", id)
	if err != nil || string(full) != string(img) {
		t.Fatalf("二进制原文取回失败：err=%v len=%d", err, len(full))
	}

}

// 小结果逐字节不变；kill switch off 逐字节不变。
func TestAcceptanceToolResultSmallAndKillSwitch(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 0))
	small := accToolResult(t, "s1", "tc-small", "bash", nil, []any{accContentText("hello world")}, nil)
	if got := string(tr.feed([]byte(small))); got != small {
		t.Fatalf("小结果被改写：\n got %q\nwant %q", got, small)
	}

	t.Setenv("BRIDGE_ACP_TOOL_RESULT_CAP", "off")
	off := newTermDisplayWith(accHotCfg(dir))
	big := accToolResult(t, "s1", "tc-off", "bash", nil, []any{accContentText(strings.Repeat("q", 200000))}, nil)
	if got := string(off.feed([]byte(big))); got != big {
		t.Fatal("kill switch off 时仍改写了结果")
	}
	if known, _, _, _, _ := accMetric(off, "exec"); known {
		t.Fatal("关闭时指标应为 UNKNOWN")
	}
}

// 同一进程里热切 32KiB -> 16KiB。
func TestAcceptanceToolResultHotReload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", "32768")
	tr := newTermDisplayWith(accHotCfg(dir))
	line := func(id string) string {
		return accToolResult(t, "s1", id, "bash", nil, []any{accContentText(strings.Repeat("w", 100000))}, nil)
	}
	env1 := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(string(tr.feed([]byte(line("tc-hot-1")))), "\n")))
	if got := accNum(t, env1, "cap_bytes"); got != 32768 {
		t.Fatalf("热调前 cap=%d, want 32768", got)
	}
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", "16384")
	env2 := accEnvelope(t, tdParseUpdate(t, strings.TrimSuffix(string(tr.feed([]byte(line("tc-hot-2")))), "\n")))
	if got := accNum(t, env2, "cap_bytes"); got != 16384 {
		t.Fatalf("热调后 cap=%d, want 16384", got)
	}
}
