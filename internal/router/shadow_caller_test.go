package router

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/execcap"
)

// S4 wiring + S1 happy: CandidatesFor 选后必须写 capability-manifest-shadow
// decision 行（applied=false），且 legacy 选择不被影子结果改变。
func TestCandidatesForLogsManifestShadowRow(t *testing.T) {
	legacy := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4, "session": true, "exec": true})
	linux := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4, "session": true, "exec": true, "os": "linux"})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "legacy-first", "url": legacy.URL, "priority": 10, "session": true, "exec": true},
			{"name": "linux-second", "url": linux.URL, "priority": 2, "session": true, "exec": true},
		},
		"health_ttl_s": 30,
	})
	var logs []string
	old := Logf
	Logf = func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { Logf = old })

	got := rt.CandidatesFor(context.Background(), Request{
		NeedSession: true,
		Require:     execcap.Capability{OS: "linux"},
	})
	if len(got) != 2 || got[0].Name != "legacy-first" {
		t.Fatalf("legacy 选择被影子改变: %+v", got)
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{
		"capability-manifest-shadow",
		`"mode":"shadow"`,
		`"applied":false`,
		`"legacy_pick":"legacy-first"`,
		`"shadow_pick":"linux-second"`,
		`"verdict":"disagree"`,
		"os_unknown",
		`"legacy_state":"rejected"`,
		`"node_id":"legacy-first","accepted":false`,
		`"node_id":"linux-second","accepted":true`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("shadow decision 行缺 %q; logs=%s", want, joined)
		}
	}
}

// S2 boundary: 无候选时不写 shadow 行、不 panic。
func TestCandidatesForNoShadowRowWhenEmpty(t *testing.T) {
	rt := loadRouter(t, map[string]any{"backends": []map[string]any{}, "health_ttl_s": 30})
	var logs []string
	old := Logf
	Logf = func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { Logf = old })
	if got := rt.CandidatesFor(context.Background(), Request{NeedSession: true}); len(got) != 0 {
		t.Fatalf("空候选应为空: %+v", got)
	}
	if strings.Contains(strings.Join(logs, "\n"), "capability-manifest-shadow") {
		t.Fatalf("无候选不应写 shadow 行: %v", logs)
	}
}

// S5 regression: 影子同意时 verdict=agree 且选择不变。
func TestCandidatesForManifestShadowAgree(t *testing.T) {
	linux := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4, "session": true, "exec": true, "os": "linux"})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "linux-only", "url": linux.URL, "priority": 1, "session": true, "exec": true},
		},
		"health_ttl_s": 30,
	})
	var logs []string
	old := Logf
	Logf = func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { Logf = old })
	got := rt.CandidatesFor(context.Background(), Request{NeedSession: true, Require: execcap.Capability{OS: "linux"}})
	if len(got) != 1 || got[0].Name != "linux-only" {
		t.Fatalf("选择异常: %+v", got)
	}
	if !strings.Contains(strings.Join(logs, "\n"), `"verdict":"agree"`) {
		t.Fatalf("应 agree: %v", logs)
	}
}

// S3 error/边界: 无能力需求时不写 shadow 行（避免日志污染与无意义对账）。
func TestCandidatesForNoShadowRowWhenRequireEmpty(t *testing.T) {
	linux := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4, "session": true, "exec": true, "os": "linux"})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "linux-only", "url": linux.URL, "priority": 1, "session": true, "exec": true},
		},
		"health_ttl_s": 30,
	})
	var logs []string
	old := Logf
	Logf = func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { Logf = old })
	got := rt.CandidatesFor(context.Background(), Request{NeedSession: true})
	if len(got) != 1 {
		t.Fatalf("选择异常: %+v", got)
	}
	if strings.Contains(strings.Join(logs, "\n"), "capability-manifest-shadow") {
		t.Fatalf("无需求不应写 shadow 行: %v", logs)
	}
}
