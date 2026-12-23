package sessionclient

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCapBytesForToolTable(t *testing.T) {
	cfg := resultCapConfig{}.withDefaults()
	cases := []struct {
		name string
		kind string
		want int
	}{
		{"bash", "execute", 16 << 10},
		{"exec", "", 16 << 10},
		{"grep", "", 8 << 10},
		{"search", "", 8 << 10},
		{"ls", "", 8 << 10},
		{"read", "", 16 << 10},
		{"write", "", 16 << 10},
		{"unknown-tool", "", 16 << 10},
	}
	for _, tc := range cases {
		got := capBytesForTool(cfg, toolInfo{Name: tc.name, Class: classForTool(tc.name, tc.kind)})
		if got != tc.want {
			t.Errorf("%s/%s cap=%d want %d", tc.name, tc.kind, got, tc.want)
		}
	}
}

// read 的 64KiB 豁免只认显式 range 字段；逐字段覆盖文档里的名字。
func TestReadExemptFields(t *testing.T) {
	cfg := resultCapConfig{}.withDefaults()
	for _, field := range explicitRangeFields {
		raw, _ := json.Marshal(map[string]any{"rawInput": map[string]any{"file_path": "/tmp/x", field: 1}})
		var upd map[string]json.RawMessage
		if err := json.Unmarshal(raw, &upd); err != nil {
			t.Fatal(err)
		}
		info := classifyTool(upd)
		if info.Class != toolClassRead || !info.ExplicitRange {
			t.Fatalf("%s 未识别为 read 显式 range：%+v", field, info)
		}
		if got := capBytesForTool(cfg, info); got != 64<<10 {
			t.Errorf("%s 豁免 cap=%d want 64KiB", field, got)
		}
	}
	// 空值/null 不算显式。
	for _, v := range []any{"", nil} {
		raw, _ := json.Marshal(map[string]any{"rawInput": map[string]any{"file_path": "/tmp/x", "offset": v}})
		var upd map[string]json.RawMessage
		_ = json.Unmarshal(raw, &upd)
		if info := classifyTool(upd); info.ExplicitRange {
			t.Fatalf("offset=%v 不应算显式 range", v)
		}
	}
}

func TestParseByteSize(t *testing.T) {
	cases := map[string]int{"16384": 16384, "16KB": 16 << 10, "16KiB": 16 << 10, "8kb": 8 << 10, "1MB": 1 << 20}
	for in, want := range cases {
		got, ok := parseByteSize(in)
		if !ok || got != want {
			t.Errorf("parseByteSize(%q)=%d,%v want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "-1", "abc", "16XB"} {
		if _, ok := parseByteSize(bad); ok {
			t.Errorf("parseByteSize(%q) 应失败", bad)
		}
	}
}

// 抽取必须扫全文（不只看头尾），去重并按类限量，最后的 PASS/FAIL 永远保留。
func TestExtractFullTextWholeTextDedupeAndBound(t *testing.T) {
	var b strings.Builder
	b.WriteString(strings.Repeat("noise\n", 1000))
	b.WriteString("DUP-ERROR\n")
	b.WriteString("DUP-ERROR\n")
	for i := 0; i < maxExtractError+5; i++ {
		b.WriteString("error number ")
		b.WriteString(string(rune('a' + i)))
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("middle\n", 100000))
	b.WriteString("TAIL-MARKER-DONE\n")
	b.WriteString("commit abcdef0123456789abcdef0123456789abcdef01\n")
	b.WriteString("FAIL early\nPASS final\n")
	ex := extractFullText(b.String())
	if ex == nil {
		t.Fatal("未抽取到任何内容")
	}
	dup := 0
	for _, e := range ex.Error {
		if strings.Contains(e, "DUP-ERROR") {
			dup++
		}
	}
	if dup != 1 {
		t.Fatalf("error 未去重：%d", dup)
	}
	if len(ex.Error) > maxExtractError {
		t.Fatalf("error 未设上限：%d", len(ex.Error))
	}
	if ex.Overflow["error"] == 0 {
		t.Fatalf("超限未记 overflow：%+v", ex.Overflow)
	}
	if len(ex.Marker) == 0 || !strings.Contains(ex.Marker[len(ex.Marker)-1], "TAIL-MARKER-DONE") {
		t.Fatalf("tail marker 丢失：%v", ex.Marker)
	}
	if len(ex.SHA) == 0 || !strings.Contains(ex.SHA[len(ex.SHA)-1], "abcdef0123") {
		t.Fatalf("SHA 丢失：%v", ex.SHA)
	}
	if len(ex.Verdict) < 2 {
		t.Fatalf("verdict 太少：%v", ex.Verdict)
	}
	if last := ex.Verdict[len(ex.Verdict)-1]; !strings.Contains(last, "PASS") {
		t.Fatalf("最后 PASS 丢失：%v", ex.Verdict)
	}
}

func TestExitCodeOfSources(t *testing.T) {
	cases := []struct {
		raw  string
		want int // -1 表示应为 null
	}{
		{`{"_meta":{"terminal_exit":{"exit_code":7}}}`, 7},
		{`{"exitCode":3}`, 3},
		{`{"rawOutput":{"exit_code":5}}`, 5},
		{`{"status":"completed"}`, -1},
	}
	for _, tc := range cases {
		var upd map[string]json.RawMessage
		_ = json.Unmarshal([]byte(tc.raw), &upd)
		n := exitCodeOf(upd)
		if tc.want < 0 {
			if n != nil {
				t.Fatalf("%s: 应为 null，got %v", tc.raw, *n)
			}
			continue
		}
		if n == nil || *n != tc.want {
			t.Fatalf("%s: got %v want %d", tc.raw, n, tc.want)
		}
	}
}

// 灰度开关走配置文件热读：32KiB -> 16KiB -> 关闭，无需重启。
func TestCapConfigFileHotValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool-cap.json")
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_CONFIG", path)
	cases := []struct {
		body     string
		max      int
		disabled bool
	}{
		{`{"max_bytes":32768,"enabled":true}`, 32768, false},
		{`{"max_bytes":16384,"enabled":true}`, 16384, false},
		{`{"enabled":false}`, 16384, true},
	}
	for _, tc := range cases {
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := resultCapConfigFromEnv()
		if cfg.MaxBytes != tc.max || cfg.Disabled != tc.disabled {
			t.Fatalf("%s -> max=%d disabled=%v", tc.body, cfg.MaxBytes, cfg.Disabled)
		}
	}
}
