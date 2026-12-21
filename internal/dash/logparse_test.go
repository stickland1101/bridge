package dash

// plug-ui 日志解析单测：结构化 JSON 行、legacy 文本行、provider 推断与
// inferred 兜底、生命周期事件分类、facets 与过滤。

import (
	"strings"
	"testing"
)

func TestParseLogLineStructuredJSON(t *testing.T) {
	line := `{"ts":1765000000,"level":"INFO","provider":"acme","backend":"acme-a","kind":"resident","event":"onboard","session_id":"s-123","msg":"provider onboarded"}`
	e := parseLogLine(line, nil, map[string]string{"acme": "resident"}, []string{"acme"})
	if e.Provider != "acme" || e.Backend != "acme-a" || e.Kind != "resident" || e.Event != "onboard" || e.SessionID != "s-123" || e.TS != 1765000000 || e.Inferred {
		t.Fatalf("结构化解析异常: %+v", e)
	}
	if IsLifecycleEvent(e.Event) != true {
		t.Fatalf("onboard 应为生命周期事件")
	}
	// slog JSON 同形（time/level/msg）。
	line2 := `{"time":"2026-12-05T17:49:04Z","level":"WARN","msg":"restart"}`
	e2 := parseLogLine(line2, nil, nil, nil)
	if e2.Level != "WARN" || e2.TS == 0 || e2.Msg != "restart" {
		t.Fatalf("slog JSON 解析异常: %+v", e2)
	}
}

func TestParseLogLineLegacyInferredByKnownProvider(t *testing.T) {
	byBackend := map[string]string{"acme-a": "acme"}
	kindBy := map[string]string{"acme": "resident"}
	providers := []string{"acme"}

	// backend 精确命中已知映射。
	e := parseLogLine("2026-12-05 17:49:04 level=INFO backend=acme-a register ack", byBackend, kindBy, providers)
	if e.Provider != "acme" || e.Kind != "resident" || e.Event != "register" || e.Inferred {
		t.Fatalf("精确命中解析异常: %+v", e)
	}
	// backend 未登记但同 provider 前缀（带分隔）→ 前缀推断。
	e = parseLogLine("2026-12-05 17:49:04 backend=acme-b drain requested", byBackend, kindBy, providers)
	if e.Provider != "acme" || e.Event != "drain" || e.Inferred {
		t.Fatalf("前缀推断异常: %+v", e)
	}
	// 同前缀但非边界分隔不应误判（acmeX 不是 acme 的后端）。
	e = parseLogLine("something backend=acmeX hello", byBackend, kindBy, providers)
	if e.Provider == "acme" || !e.Inferred {
		t.Fatalf("非边界前缀不应命中 acme: %+v", e)
	}
}

func TestParseLogLineLegacyUnknownFallsBackInferred(t *testing.T) {
	e := parseLogLine("plain text without any fields at all", nil, nil, nil)
	if e.Provider != inferredDefaultProvider || !e.Inferred {
		t.Fatalf("未知来源应归契约兜底并标注 inferred，得到 %+v", e)
	}
	e = parseLogLine("2026-12-05T17:49:04Z ERROR register failed backend=unknown-1", nil, nil, nil)
	if e.Level != "ERROR" || e.Event != "register" {
		t.Fatalf("legacy level/event 分类异常: %+v", e)
	}
}

func TestParseLogLinesFacetsAndFilter(t *testing.T) {
	lines := []string{
		`{"ts":1,"level":"INFO","provider":"acme","backend":"acme-a","event":"onboard","msg":"hi"}`,
		`{"ts":2,"level":"ERROR","provider":"zeta","backend":"zeta-a","event":"error","msg":"boom"}`,
		"text backend=acme-a drain now",
	}
	entries := parseLogLines(lines, map[string]string{"acme-a": "acme"}, nil, []string{"acme", "zeta"})
	if len(entries) != 3 {
		t.Fatalf("应解析 3 条，得到 %d", len(entries))
	}
	f := logFacets(entries)
	if strings.Join(f.Providers, ",") != "acme,zeta" {
		t.Fatalf("facets providers 异常: %v", f.Providers)
	}
	if len(f.Events) == 0 || len(f.Levels) == 0 || len(f.Backends) == 0 {
		t.Fatalf("facets 不完整: %+v", f)
	}
	got := filterLogEntries(entries, "acme", "", "drain", "")
	if len(got) != 1 || got[0].Event != "drain" {
		t.Fatalf("过滤异常: %+v", got)
	}
	got = filterLogEntries(entries, "", "", "", "")
	if len(got) != 3 {
		t.Fatalf("空过滤应全量返回，得到 %d", len(got))
	}
}

func TestProviderStatusLogEntriesLifecycle(t *testing.T) {
	st := []ProviderStatus{{
		Provider: "acme", Kind: "resident",
		Events: []ProviderEvent{
			{TS: 20, Event: "register", Backend: "acme-a", Detail: "ok"},
			{TS: 10, Event: "onboard", Backend: "acme-a", Detail: "in"},
			{TS: 30, Event: "bogus-custom", Backend: "acme-a", Detail: "weird"},
		},
	}}
	entries := providerStatusLogEntries(st)
	if len(entries) != 3 || entries[0].Event != "onboard" || entries[1].Event != "register" {
		t.Fatalf("事件排序/归一异常: %+v", entries)
	}
	if entries[2].Event != "info" {
		t.Fatalf("未知事件应归 info，得到 %+v", entries[2])
	}
	if !IsLifecycleEvent("offboard") || IsLifecycleEvent("health") || IsLifecycleEvent("info") {
		t.Fatalf("生命周期事件判定异常")
	}
}
