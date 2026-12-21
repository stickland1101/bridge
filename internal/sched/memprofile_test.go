package sched

import "testing"

// 播种值 = 静态 EstMB（pi 200 / claude 300 / qoder 410 / codex 120 / default 300）× lane 系数。
func memProfilePolicy() Policy {
	p := DefaultPolicy()
	p.Remote.EstMB = map[string]int64{"claude": 300, "pi": 200, "qoder": 410, "codex": 120, "default": 300}
	return p
}

func TestMemProfileSeedValues(t *testing.T) {
	p := memProfilePolicy()
	cases := []struct {
		agent, lane string
		want        int64
	}{
		{"pi", "", 200}, {"pi", "audit", 200}, {"pi", "crawl", 200}, {"pi", "merge", 200},
		{"pi", "build-go", 300}, {"pi", "test-go", 300}, {"pi", "build-node", 300}, {"pi", "pytest", 300},
		{"claude", "", 300}, {"claude", "audit", 300}, {"claude", "build-go", 450},
		{"qoder", "", 410}, {"qoder", "pytest", 615}, // 410*1.5
		{"codex", "", 120}, {"codex", "audit", 120}, {"codex", "build-go", 180}, // 120*1.5
		{"default", "", 300}, {"other", "test-go", 450},
		{"pi", "unknown-lane", 200}, // 未知 lane 走 agent 默认画像
	}
	for _, c := range cases {
		if got := p.ProfileMB(c.agent, c.lane); got != c.want {
			t.Errorf("ProfileMB(%q,%q)=%d, want %d", c.agent, c.lane, got, c.want)
		}
	}
}

// 声明只选 lane 类防低估：画像 p90 与声明值取大。
func TestMemProfileEstMBMaxAntiUnderestimate(t *testing.T) {
	p := memProfilePolicy()
	if got := p.ProfileEstMB("pi", "build-go", 100); got != 300 {
		t.Errorf("声明 100 低于画像 300，应取大得 300，实际 %d", got)
	}
	if got := p.ProfileEstMB("pi", "build-go", 500); got != 500 {
		t.Errorf("声明 500 高于画像，应取 500，实际 %d", got)
	}
	if got := p.ProfileEstMB("claude", "", 0); got != 300 {
		t.Errorf("未声明应走 agent 默认画像 300，实际 %d", got)
	}
}

// sched.json 可选段 mem_profile.lanes 覆盖播种值；缺省条目仍用播种值。
func TestMemProfileConfigOverride(t *testing.T) {
	p := memProfilePolicy()
	p.MemProfile = &MemProfilePolicy{Lanes: map[string]map[string]int64{
		"build-go": {"pi": 512, "default": 700},
	}}
	if got := p.ProfileMB("pi", "build-go"); got != 512 {
		t.Errorf("覆盖后 pi/build-go 应为 512，实际 %d", got)
	}
	if got := p.ProfileMB("claude", "build-go"); got != 700 {
		t.Errorf("未单独配置的类应落 lane 的 default 700，实际 %d", got)
	}
	if got := p.ProfileMB("pi", "pytest"); got != 300 {
		t.Errorf("未覆盖的 lane 应仍用播种值 300，实际 %d", got)
	}
}
