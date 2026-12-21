package sched

import (
	"strings"
	"testing"
	"time"
)

func rotationLease(backend, id, role, status string, expiresIn time.Duration) ColabLease {
	l := activeLease(backend, id, expiresIn)
	l.Role = role
	l.Status = status
	return l
}

func TestRotationViewActiveWarm(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = rotationLease("colab-a", "lease-a", "active", "active", 2*time.Hour)
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "active", 3*time.Hour)

	rot := m.Colab.RotationView(time.Now(), 3600)
	if rot.Active == nil || rot.Active.ID != "lease-a" {
		t.Fatalf("active 应为 lease-a: %+v", rot.Active)
	}
	if rot.Warm == nil || rot.Warm.ID != "lease-b" {
		t.Fatalf("warm 应为 lease-b: %+v", rot.Warm)
	}
	if !rot.WarmReady(time.Now()) {
		t.Fatal("warm active 应就绪")
	}
	if rot.WarmExpected {
		t.Fatal("已有 warm 时不应 WarmExpected")
	}
}

func TestRotationViewLegacyRoleEmpty(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	// 轮转前的文件：role 为空、backend="colab"，仍要认出 active。
	m.Colab.Leases["colab"] = activeLease("colab", "lease-1", 2*time.Hour)

	rot := m.Colab.RotationView(time.Now(), 3600)
	if rot.Active == nil || rot.Active.ID != "lease-1" {
		t.Fatalf("旧文件应认出 active: %+v", rot.Active)
	}
	if rot.Warm != nil || rot.WarmExpected {
		t.Fatalf("2h 剩余不应 WarmExpected: %+v", rot)
	}

	// 剩余 30m（< lead 3600）且无 warm：warm 应已存在。
	m.Colab.Leases["colab"] = activeLease("colab", "lease-1", 30*time.Minute)
	if rot := m.Colab.RotationView(time.Now(), 3600); !rot.WarmExpected {
		t.Fatal("剩余 < lead 且无 warm 时应 WarmExpected")
	}
}

func TestRotationViewWarmNotReady(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	m.Colab.Leases["colab-a"] = rotationLease("colab-a", "lease-a", "active", "active", 2*time.Hour)

	// warm 还在 bootstrap（starting）：不就绪。
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "starting", 3*time.Hour)
	if rot := m.Colab.RotationView(now, 3600); rot.WarmReady(now) {
		t.Fatal("starting 的 warm 不应就绪")
	}
	// warm 已过期：不就绪。
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "active", -time.Hour)
	if rot := m.Colab.RotationView(now, 3600); rot.WarmReady(now) {
		t.Fatal("过期的 warm 不应就绪")
	}
	// warm degraded：不就绪。
	warm := rotationLease("colab-b", "lease-b", "warm", "active", 3*time.Hour)
	warm.Degraded = true
	m.Colab.Leases["colab-b"] = warm
	if rot := m.Colab.RotationView(now, 3600); rot.WarmReady(now) {
		t.Fatal("degraded 的 warm 不应就绪")
	}
}

func TestColabDrainingRejectsWithoutWarm(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	active := rotationLease("colab", "lease-1", "active", "active", 2*time.Hour)
	active.Draining = true
	m.Colab.Leases["colab"] = active

	c := colabCandidate("colab", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || adm.Fatal || !strings.Contains(adm.Reason, "draining") {
		t.Fatalf("排空中无 warm 应拒绝新会话但不 fatal: %+v", adm)
	}
	// 已有会话的接续不受影响：fitForAffinity 只看 Fatal。
	if !m.fitForAffinity(c, 300, true, time.Now()) {
		t.Fatal("draining 不应挡住已有会话的接续")
	}
}

func TestColabDrainingAdmitsViaWarm(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	active := rotationLease("colab", "lease-1", "active", "active", 2*time.Hour)
	active.Draining = true
	m.Colab.Leases["colab"] = active
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "active", 3*time.Hour)

	c := colabCandidate("colab", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted || !adm.ViaWarm {
		t.Fatalf("warm 就绪时排空应改走 warm: %+v", adm)
	}
	if !strings.Contains(adm.Reason, "via warm") {
		t.Fatalf("原因应说明走了 warm: %q", adm.Reason)
	}
	if adm.Lease.ID != "lease-b" {
		t.Fatalf("准入应按 warm 租约算: %+v", adm.Lease)
	}
	if adm.RemainingS < int64(2*time.Hour/time.Second) {
		t.Fatalf("剩余时间应按 warm 的 3h 算，得到 %d", adm.RemainingS)
	}
}

func TestColabDrainingAdmitsViaWarmDespiteActiveExpiring(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	// active 只剩 5 分钟：按它自己算会被 MinRemainingS/DrainBeforeS 挡住，
	// 但 warm 已就绪时新会话走 warm，不应被 active 的剩余时间连累。
	active := rotationLease("colab", "lease-1", "active", "active", 5*time.Minute)
	active.Draining = true
	m.Colab.Leases["colab"] = active
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "active", 3*time.Hour)

	c := colabCandidate("colab", 5*time.Minute)
	if adm := m.ColabAdmission(c, time.Now()); !adm.Admitted || !adm.ViaWarm {
		t.Fatalf("warm 就绪时 active 临期不应挡住新会话: %+v", adm)
	}
}

func TestColabDrainingWarmStartingRejects(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	active := rotationLease("colab", "lease-1", "active", "active", 2*time.Hour)
	active.Draining = true
	m.Colab.Leases["colab"] = active
	m.Colab.Leases["colab-b"] = rotationLease("colab-b", "lease-b", "warm", "starting", 3*time.Hour)

	c := colabCandidate("colab", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !strings.Contains(adm.Reason, "warm") {
		t.Fatalf("warm 未就绪时排空应拒绝：%+v", adm)
	}
}

func TestColabRotationLeadDefault(t *testing.T) {
	p := DefaultPolicy()
	p.normalize()
	if p.Colab.RotationLeadS != 3600 {
		t.Fatalf("rotation_lead_s 默认应为 3600（1h），得到 %d", p.Colab.RotationLeadS)
	}
}
