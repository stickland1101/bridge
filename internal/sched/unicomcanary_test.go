package sched

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func boolp(v bool) *bool { return &v }

func TestUnicomCanaryDefaultOffAllowsEverything(t *testing.T) {
	var rp RoutingPolicy
	if rp.UnicomCanary.EnabledNow() {
		t.Fatal("未配置时 canary 门不能默认打开")
	}
	g := rp.UnicomCanary.NewUnicomCanaryGate("lane-a", time.Now())
	if g != nil {
		t.Fatalf("默认关闭时不应构造门: %+v", g)
	}
	if ok, why := g.Allow("unicom"); !ok || why != "" {
		t.Fatalf("默认关闭必须放行: ok=%v why=%q", ok, why)
	}
	raw, err := json.Marshal(DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "unicom_canary") {
		t.Fatalf("默认策略不应输出 unicom_canary: %s", raw)
	}
}

func TestUnicomCanaryEnforceSingleLane(t *testing.T) {
	p := &UnicomCanaryPolicy{Enabled: boolp(true), Mode: "enforce", LaneID: "lane-8068"}
	now := time.Unix(1_800_000_000, 0)

	g := p.NewUnicomCanaryGate("lane-8068", now)
	if ok, why := g.Allow("unicom-win"); !ok || why != "" {
		t.Fatalf("canary lane 应放行 unicom 别名: ok=%v why=%q", ok, why)
	}

	g = p.NewUnicomCanaryGate("lane-other", now)
	if ok, why := g.Allow("unicom"); ok || why != "not-canary-lane" {
		t.Fatalf("非 canary lane 必须拒绝: ok=%v why=%q", ok, why)
	}
	if ok, why := g.Allow("colab-a"); !ok || why != "" {
		t.Fatalf("其它后端不受影响: ok=%v why=%q", ok, why)
	}

	g = p.NewUnicomCanaryGate("", now)
	if ok, why := g.Allow("unicom"); ok || why != "lane-unknown" {
		t.Fatalf("lane 身份未知必须拒绝: ok=%v why=%q", ok, why)
	}

	p.LaneID = ""
	g = p.NewUnicomCanaryGate("lane-8068", now)
	if ok, why := g.Allow("unicom"); ok || why != "canary-lane-unset" {
		t.Fatalf("未配置 canary lane 必须 fail closed: ok=%v why=%q", ok, why)
	}
}

func TestUnicomCanaryShadowHas24hOutlet(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	p := &UnicomCanaryPolicy{Enabled: boolp(true), Mode: "shadow", LaneID: "lane-8068"}
	if got := p.EffectiveCutoverMS(now); got != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("缺省 shadow 出口应钳到 24h: got=%d", got)
	}
	p.CutoverAtMS = now.Add(72 * time.Hour).UnixMilli()
	if got := p.EffectiveCutoverMS(now); got != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("超过 24h 的 shadow 出口应被钳住: got=%d", got)
	}
	p.CutoverAtMS = now.Add(10 * time.Minute).UnixMilli()

	g := p.NewUnicomCanaryGate("lane-other", now)
	if ok, why := g.Allow("unicom"); !ok || !strings.HasPrefix(why, "shadow:") {
		t.Fatalf("shadow 窗口内应放行但记账: ok=%v why=%q", ok, why)
	}
	if g.ShadowActive() != true {
		t.Fatal("窗口内 ShadowActive 应为 true")
	}
	if ok, why := g.Allow("unicom"); !ok || why != "shadow:not-canary-lane" {
		t.Fatalf("shadow 第二次记账不符: ok=%v why=%q", ok, why)
	}
	if sum := g.Summary(); !strings.Contains(sum, "would_deny=2") || !strings.Contains(sum, "enforced=false") {
		t.Fatalf("shadow 摘要不符: %s", sum)
	}

	// 到点后同一个门立即 enforce，不需要重启或改配置。
	late := now.Add(11 * time.Minute)
	g = p.NewUnicomCanaryGate("lane-other", late)
	if ok, why := g.Allow("unicom"); ok || why != "not-canary-lane" {
		t.Fatalf("shadow 到期必须转 enforce: ok=%v why=%q", ok, why)
	}
}

func TestUnicomCanaryEnvEscapeHatch(t *testing.T) {
	p := &UnicomCanaryPolicy{Enabled: boolp(true), LaneID: "lane-8068"}
	t.Setenv(UnicomCanaryEnv, "0")
	if p.EnabledNow() {
		t.Fatal("逃生开关 0 必须立即关闭")
	}
	t.Setenv(UnicomCanaryEnv, "1")
	off := &UnicomCanaryPolicy{}
	if !off.EnabledNow() {
		t.Fatal("显式 1 应可灰度打开")
	}
	t.Setenv(UnicomCanaryEnv, "off")
	if p.EnabledNow() {
		t.Fatal("off 必须关闭")
	}
}

func TestUnicomCanaryJSONRoundTrip(t *testing.T) {
	in := `{"routing":{"mode":"priority","unicom_canary":{"enabled":true,"mode":"shadow","cutover_at_ms":123,"lane_id":"lane-8068"}}}`
	var p Policy
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	uc := p.Routing.UnicomCanary
	if uc == nil || uc.Enabled == nil || !*uc.Enabled || uc.Mode != "shadow" || uc.CutoverAtMS != 123 || uc.LaneID != "lane-8068" {
		t.Fatalf("unicom_canary 解析不符: %+v", uc)
	}
	raw, err := json.Marshal(p.Routing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"unicom_canary"`) {
		t.Fatalf("显式配置必须往返: %s", raw)
	}
}

func TestLaneIDFromEnvOrder(t *testing.T) {
	env := map[string]string{"BRIDGE_LANE": "b", "BRIDGE_LANE_ID": "a", "CODEG_LANE_ID": "c"}
	got := LaneIDFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if got != "a" {
		t.Fatalf("lane id 优先级不符: %q", got)
	}
	if got := LaneIDFromEnv(func(string) (string, bool) { return "", false }); got != "" {
		t.Fatalf("无身份必须返回空，不猜: %q", got)
	}
}
