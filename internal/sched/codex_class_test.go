package sched

import "testing"

// CODEX-CLASS：codex 是独立的 agent 类，不再继承 claude 的本地 CLI 口径
// （claude 450MB + safety 200MB = 650MB）。codex 自己的预算是
// CLI 120MB + adapter 64MB = 184MB，远端画像同样按 120MB 计。
func TestCodexAgentClassRegistration(t *testing.T) {
	for _, in := range []string{"codex", "codex-remote", "CODEX", " codex "} {
		if got := Class(in); got != "codex" {
			t.Errorf("Class(%q) = %q, want codex", in, got)
		}
	}

	p := DefaultPolicy()
	p.Local.AgentCostMB = map[string]int64{"claude": 450, "pi": 80, "codex": 120, "default": 300}
	p.Local.AdapterCostMB = map[string]int64{"claude": 120, "pi": 60, "codex": 64, "default": 100}
	p.Remote.EstMB = map[string]int64{"claude": 300, "pi": 200, "qoder": 410, "codex": 120, "default": 300}
	ap, ok := p.Agents["codex"]
	if !ok {
		t.Fatal("默认策略未注册 codex agent 类")
	}
	if ap.Home != "remote" || ap.Spill != "local" || ap.RemoteMode != "transparent" {
		t.Errorf("codex agent 策略 = %+v", ap)
	}
	if got := p.LocalCost("codex"); got != 120 {
		t.Errorf("LocalCost(codex) = %d, want 120", got)
	}
	if got := p.AdapterCost("codex"); got != 64 {
		t.Errorf("AdapterCost(codex) = %d, want 64", got)
	}
	if got := p.RemoteCost("codex"); got != 120 {
		t.Errorf("RemoteCost(codex) = %d, want 120", got)
	}
	if got := p.ProfileMB("codex", ""); got != 120 {
		t.Errorf("ProfileMB(codex) = %d, want 120", got)
	}
	if got := p.LocalCost("codex") + p.AdapterCost("codex"); got != 184 {
		t.Errorf("codex 本地预算合计 = %d, want 184", got)
	}
	// 去掉自设 safety 后 claude 成本仍保留 450MB，不额外加 200MB 固定余量。
	if got := p.LocalCost("claude") + p.Local.SafetyMB; got != 450 {
		t.Errorf("claude 本地预算 = %d, want 450", got)
	}
	if got := p.LocalCost("pi"); got != 80 {
		t.Errorf("LocalCost(pi) = %d, want 80", got)
	}
}
