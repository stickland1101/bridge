package sched

import (
	"strings"
	"testing"
	"time"
)

func residentCandidate() Candidate {
	return Candidate{
		Name: "prized", Kind: "resident", Provider: "prized",
		Healthy: true, CanSession: true, CanAgent: true,
		Priority: 100, MemAvailMB: 8192, Load1: 0.5, CPU: 4,
		Sessions: 0, MaxSessions: 2,
	}
}

func TestResidentCandidateKinds(t *testing.T) {
	c := residentCandidate()
	if !c.IsResidentRuntime() || c.IsLeasedRuntime() || c.LeaseKind() != "" {
		t.Fatalf("resident 候选归类错误: kind=%q leased=%v", c.LeaseKind(), c.IsLeasedRuntime())
	}
	legacy := c
	legacy.Kind = ""
	if !legacy.IsResidentRuntime() {
		t.Fatal("legacy 空 kind 应视为 resident")
	}
	generic := c
	generic.Kind = "leased"
	generic.Provider = "kaggle"
	if !generic.IsLeasedRuntime() || generic.LeaseKind() != "kaggle" {
		t.Fatalf("generic leased 应归到 provider 池: %q", generic.LeaseKind())
	}
	generic.Provider = "acme"
	if generic.LeaseKind() != "leased" {
		t.Fatalf("generic leased 无具体池应为 leased: %q", generic.LeaseKind())
	}
}

func TestResidentAdmissionAndDrain(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	c := residentCandidate()
	ok, code, why := m.candidateAdmission(c, true, 200, true, "", "", time.Now())
	if !ok {
		t.Fatalf("健康 resident 应准入: code=%s why=%s", code, why)
	}
	if err := m.ColabDrain("prized", 10*time.Minute, "offboard"); err != nil {
		t.Fatal(err)
	}
	// ColabDrain 写文件后 reload，Control 里应有条目。
	ok, code, why = m.candidateAdmission(c, true, 200, true, "", "", time.Now())
	if ok || !strings.Contains(why, "resident drain") || !strings.Contains(why, "offboard") {
		t.Fatalf("排空 resident 应拒绝新会话: ok=%v code=%s why=%s", ok, code, why)
	}
	if got := m.ResidentWhy(c, 200); !strings.Contains(got, "draining") {
		t.Fatalf("ResidentWhy 应报排空：%q", got)
	}
	if err := m.ColabResume("prized"); err != nil {
		t.Fatal(err)
	}
	if ok, _, why := m.candidateAdmission(c, true, 200, true, "", "", time.Now()); !ok {
		t.Fatalf("取消排空后应放行: %s", why)
	}
}

func TestResidentFailureCooldownBlocksAdmission(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	c := residentCandidate()
	c.RuntimeID = "inst-1"
	m.Colab.Health[c.Name] = ColabHealth{
		InstanceID: "inst-1", ConsecutiveFailures: 2, CooldownUntil: now.Add(2 * time.Minute).Unix(),
	}
	ok, code, why := m.candidateAdmission(c, true, 200, true, "", "", now)
	if ok || code != WaitReasonCooldown || !strings.Contains(why, "resident cooldown") {
		t.Fatalf("resident 冷却应拒绝: ok=%v code=%s why=%s", ok, code, why)
	}
	if m.fitForAffinity(c, 200, true, now) {
		t.Fatal("affinity 也不该撞冷却中的 resident")
	}
	// 冷却到期后恢复。
	m.Colab.Health[c.Name] = ColabHealth{InstanceID: "inst-1", CooldownUntil: now.Add(-time.Second).Unix()}
	if ok, _, why := m.candidateAdmission(c, true, 200, true, "", "", now); !ok {
		t.Fatalf("冷却到期后应放行: %s", why)
	}
}

func TestRankCandidatesResidentFirst(t *testing.T) {
	resident := residentCandidate()
	resident.RuntimeTier = RuntimeTierResident
	resident.MemAvailMB = 600 // 分数更低，也不能被 leased 挤到后面
	leased := residentCandidate()
	leased.Name = "colab-a"
	leased.Kind = "colab"
	leased.Provider = "colab"
	leased.RuntimeTier = RuntimeTierColab
	leased.MemAvailMB = 8192
	got := orderByRuntimeTier([]Candidate{leased, resident})
	if len(got) != 2 || got[0].Name != resident.Name {
		t.Fatalf("resident 应排第一: %+v", []string{got[0].Name, got[1].Name})
	}
}

func TestResidentWhyReadable(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	c := residentCandidate()
	if got := m.ResidentWhy(c, 200); !strings.Contains(got, "ready") || !strings.Contains(got, "prized") {
		t.Fatalf("ready 文案：%q", got)
	}
	c.Healthy = false
	if got := m.ResidentWhy(c, 200); !strings.Contains(got, "unhealthy") {
		t.Fatalf("unhealthy 文案：%q", got)
	}
	c = residentCandidate()
	c.Sessions = 2
	c.MaxSessions = 2
	if got := m.ResidentWhy(c, 200); !strings.Contains(got, "slots") {
		t.Fatalf("槽位满文案：%q", got)
	}
	c = residentCandidate()
	c.Load1 = 99
	c.CPU = 2
	if got := m.ResidentWhy(c, 200); !strings.Contains(got, "load") {
		t.Fatalf("负载文案：%q", got)
	}
	c = residentCandidate()
	c.MemAvailMB = 600 // 扣 reserve 512 后不足单会话需求
	if got := m.ResidentWhy(c, 2000); !strings.Contains(got, "mem") {
		t.Fatalf("内存文案：%q", got)
	}
	// leased 候选不走 ResidentWhy。
	leased := residentCandidate()
	leased.Kind = "colab"
	if got := m.ResidentWhy(leased, 200); got != "" {
		t.Fatalf("leased 不应有 resident 文案：%q", got)
	}
}
