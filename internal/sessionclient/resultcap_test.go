package sessionclient

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var spoolPathRe = regexp.MustCompile(`spool=([^\]]+)\]`)

func capCfg(dir string, max int) resultCapConfig {
	return resultCapConfig{MaxBytes: max, SpoolDir: dir, UsageMinInterval: time.Second, Now: time.Now}
}

// capItemText 取 content 首条的文本（兼容 {type:text} 与 {type:content,content:{...}}）。
func capItemText(t *testing.T, upd map[string]any) string {
	t.Helper()
	items := tdContentText(t, upd)
	if len(items) == 0 {
		t.Fatalf("content 为空，update=%v", upd)
	}
	if txt, ok := items[0]["text"].(string); ok {
		return txt
	}
	inner, _ := items[0]["content"].(map[string]any)
	txt, _ := inner["text"].(string)
	return txt
}

func spoolPathFrom(t *testing.T, s string) string {
	t.Helper()
	m := spoolPathRe.FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("摘要里没有 spool 路径：%q", s)
	}
	return m[1]
}

// 大文本工具结果：截断+摘要+原文完整落盘可回取。
func TestResultCapTextTruncatesAndSpools(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 1024))
	big := strings.Repeat("中", 2000) // 多字节，验证不在字符中间切断
	line := toolResultLine("tc-text", big)
	got := string(tr.feed([]byte(line)))
	u := tdParseUpdate(t, strings.TrimSuffix(got, "\n"))
	txt := tdTextOf(t, u)

	if len(txt) > 1024 {
		t.Fatalf("截断文本超过阈值：len=%d", len(txt))
	}
	for _, want := range []string{"bridge truncated", "sha256=", "spool=", "original="} {
		if !strings.Contains(txt, want) {
			t.Fatalf("摘要缺少 %q：%q", want, txt)
		}
	}
	if strings.Contains(txt, strings.Repeat("中", 1000)) {
		t.Fatal("摘要里不应保留全文")
	}
	path := spoolPathFrom(t, txt)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("回取落盘原文失败：%v", err)
	}
	if string(raw) != big {
		t.Fatalf("落盘原文不完整：got %d want %d", len(raw), len(big))
	}
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("落盘文件权限过宽：%v", st.Mode())
	}
}

// 小工具结果原样透传（不落盘、不改写）。
func TestResultCapSmallUnchanged(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 4096))
	line := toolResultLine("tc-small", "hello")
	if got := string(tr.feed([]byte(line))); got != line {
		t.Fatalf("小结果不应改写：\n got %q\nwant %q", got, line)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("小结果不应落盘，got %d files", len(ents))
	}
}

// 图片 base64：超过阈值时换成文字摘要，原图（二进制）落盘可回取。
func TestResultCapImageOmitted(t *testing.T) {
	dir := t.TempDir()
	tr := newTermDisplayWith(capCfg(dir, 512))
	img := []byte(strings.Repeat("x", 2048))
	b64 := base64.StdEncoding.EncodeToString(img)
	item, _ := json.Marshal(map[string]any{"type": "image", "mimeType": "image/png", "data": b64})
	upd, _ := json.Marshal(map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": "tc-img", "status": "completed",
		"content": []json.RawMessage{item},
	})
	top, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": "s1", "update": json.RawMessage(upd)},
	})
	got := string(tr.feed(append(top, '\n')))
	u := tdParseUpdate(t, strings.TrimSuffix(got, "\n"))
	txt := capItemText(t, u)
	if !strings.Contains(txt, "image omitted") || !strings.Contains(txt, "mime=image/png") {
		t.Fatalf("图片摘要不符：%q", txt)
	}
	if strings.Contains(got, b64) {
		t.Fatal("回传行里不应再有 base64 原图")
	}
	path := spoolPathFrom(t, txt)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("回取落盘图片失败：%v", err)
	}
	if string(raw) != string(img) {
		t.Fatalf("落盘图片不完整：got %d want %d", len(raw), len(img))
	}
}

// rawOutput 字符串与结构化形态都要有界化。
func TestResultCapRawOutput(t *testing.T) {
	dir := t.TempDir()
	// 结构化信封比旧的摘要行大：512B 放不下必填字段 + 可回取路径，
	// 用 1KiB 验证 rawOutput 有界化（生产 cap 最小 8KiB）。
	tr := newTermDisplayWith(capCfg(dir, 1024))

	t.Run("string", func(t *testing.T) {
		upd, _ := json.Marshal(map[string]any{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-ro",
			"status": "completed", "rawOutput": strings.Repeat("z", 4096),
		})
		top, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{"sessionId": "s1", "update": json.RawMessage(upd)},
		})
		u := tdParseUpdate(t, strings.TrimSuffix(string(tr.feed(append(top, '\n'))), "\n"))
		ro, _ := u["rawOutput"].(string)
		if len(ro) > 1024 || !strings.Contains(ro, "bridge truncated") {
			t.Fatalf("rawOutput 未截断：len=%d %q", len(ro), ro[:120])
		}
	})

	t.Run("structured", func(t *testing.T) {
		upd, _ := json.Marshal(map[string]any{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-ro2",
			"status": "completed", "rawOutput": map[string]any{"lines": []string{strings.Repeat("q", 4096)}},
		})
		top, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{"sessionId": "s1", "update": json.RawMessage(upd)},
		})
		u := tdParseUpdate(t, strings.TrimSuffix(string(tr.feed(append(top, '\n'))), "\n"))
		// 新信封本身是合法 JSON 对象：断言截断标志、artifact_id 与剪枝后的 json。
		ro, ok := u["rawOutput"].(map[string]any)
		if !ok {
			t.Fatalf("结构化 rawOutput 不是 JSON 信封：%#v", u["rawOutput"])
		}
		if ro["truncated"] != true || ro["artifact_id"] == "" || ro["json"] == nil {
			t.Fatalf("结构化 rawOutput 信封字段不全：%v", ro)
		}
	})
}

// usage_update：首条必发、同值/窗口内丢弃、周期点、满额、回退（新 turn）必发。
func TestUsageThrottle(t *testing.T) {
	now := time.Unix(0, 0)
	cfg := resultCapConfig{MaxBytes: 1024, SpoolDir: t.TempDir(), UsageMinInterval: time.Second,
		Now: func() time.Time { return now }}
	tr := newTermDisplayWith(cfg)
	feed := func(used, size int) int {
		out := tr.feed([]byte(usageLine(used, size)))
		return strings.Count(string(out), "\n")
	}
	if n := feed(1, 100); n != 1 {
		t.Fatalf("首条应回传，got %d", n)
	}
	if n := feed(2, 100); n != 0 {
		t.Fatalf("窗口内增长应丢弃，got %d", n)
	}
	if n := feed(2, 100); n != 0 {
		t.Fatalf("同值应丢弃，got %d", n)
	}
	now = now.Add(500 * time.Millisecond)
	if n := feed(3, 100); n != 0 {
		t.Fatalf("窗口未到应丢弃，got %d", n)
	}
	now = now.Add(600 * time.Millisecond)
	// 窗口到：补发突发末条（used=3）+ 当前条（used=4），共 2 行。
	if n := feed(4, 100); n != 2 {
		t.Fatalf("窗口到应回传末条+当前条，got %d", n)
	}
	if n := feed(100, 100); n != 1 {
		t.Fatalf("首次满额应回传，got %d", n)
	}
	if n := feed(102, 100); n != 0 {
		t.Fatalf("满额后窗口内应丢弃，got %d", n)
	}
	// 回退（新 turn）：补发刚被丢弃的 used=102 + 当前 used=1。
	if n := feed(1, 100); n != 2 {
		t.Fatalf("回退（新 turn）应回传，got %d", n)
	}
}

// 被降频的 usage_update 不能吞掉后续正常行，也不能留下空行。
func TestUsageDropKeepsFollowingLine(t *testing.T) {
	tr := newTermDisplayWith(capCfg(t.TempDir(), 1024))
	var b strings.Builder
	b.Write(tr.feed([]byte(usageLine(1, 100))))
	b.Write(tr.feed([]byte(usageLine(2, 100))))
	msg := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}` + "\n"
	b.Write(tr.feed([]byte(msg)))
	got := b.String()
	if n := strings.Count(got, `"usage_update"`); n != 2 {
		t.Fatalf("期望首条+突发末条 usage 共 2 条，got %d：%q", n, got)
	}
	if !strings.Contains(got, `"hi"`) {
		t.Fatalf("后续消息被吞：%q", got)
	}
	// 最后一条 usage（used=2）必须在消息之前补发，不能丢最后值。
	lastUsage := strings.LastIndex(got, `"used":2`)
	if lastUsage < 0 || lastUsage > strings.Index(got, `"hi"`) {
		t.Fatalf("最后一条 usage 未在消息前补发：%q", got)
	}
}

// 阈值/间隔可由环境变量覆盖，非法值回落默认。
func TestResultCapEnvConfig(t *testing.T) {
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", "12345")
	t.Setenv("BRIDGE_ACP_USAGE_MIN_INTERVAL", "250ms")
	t.Setenv("BRIDGE_ACP_TOOL_SPOOL_DIR", "/tmp/spool-x")
	cfg := resultCapConfigFromEnv()
	if cfg.MaxBytes != 12345 || cfg.UsageMinInterval != 250*time.Millisecond || cfg.SpoolDir != "/tmp/spool-x" {
		t.Fatalf("env 覆盖不符：%+v", cfg)
	}
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", "bad")
	t.Setenv("BRIDGE_ACP_USAGE_MIN_INTERVAL", "-1s")
	if cfg := resultCapConfigFromEnv(); cfg.MaxBytes != defaultToolResultMaxBytes || cfg.UsageMinInterval != defaultUsageMinInterval {
		t.Fatalf("非法值应回落默认：%+v", cfg)
	}
}
