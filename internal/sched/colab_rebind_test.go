package sched

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 事故形态：通用 colab 行的上一任（name=colab / 1623）异常断开后留下死亡
// 标记，热轮转把 active 交给了具名槽位 colab-i（e61986e5894a）。旧名字不会
// 再重连，所以标记不会被清；此时通用行必须按接棒者判死/准入。
func rebindFixture(t *testing.T) (*Manager, ColabLease) {
	t.Helper()
	now := time.Now()
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	dir := t.TempDir()
	leasePath := filepath.Join(dir, "colab-lease.json")
	stopped := activeLease("colab", "1623", -time.Minute)
	stopped.Status = "stopped"
	stopped.Updated = now.Add(-5 * time.Minute).Unix()
	live := activeLease("colab-i", "e61986e5894a", 7*time.Hour)
	live.Role = "active"
	writeLeaseDoc(t, leasePath, []ColabLease{stopped, live})
	m.Colab = LoadColabRuntimeStateFrom(leasePath,
		filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	m.Colab.DeadPath = filepath.Join(dir, "executor-dead.json")
	return m, live
}

func TestGenericColabRebindIgnoresOldNameDeadMark(t *testing.T) {
	now := time.Now()
	m, live := rebindFixture(t)
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("colab", now,
		"abnormal: 1006 abnormal closure, unexpected EOF", 5*time.Minute); err != nil {
		t.Fatal(err)
	}

	// sched why 的场景：探活没带 runtime id，租约状态也为空，由租约文件
	// 自己决定接棒者。
	c := colabCandidate("colab", 7*time.Hour)
	c.RuntimeID, c.LeaseStatus, c.LeaseExpiresAt = "", "", 0
	adm := m.ColabAdmission(c, now)
	if !adm.Admitted || adm.Lease.Backend != live.Backend || adm.Lease.ID != live.ID {
		t.Fatalf("通用 colab 应跟随具名 active 准入：admitted=%v lease=%+v reason=%q",
			adm.Admitted, adm.Lease, adm.Reason)
	}
	if ok, code, why := m.candidateAdmission(c, true, 2600, true, "", "", now); !ok {
		t.Fatalf("候选级准入也应通过：code=%s why=%s", code, why)
	}
}

func TestLiveRebindLeaseNeedsGenericNameActuallyDead(t *testing.T) {
	now := time.Now()
	m, _ := rebindFixture(t)
	// 通用名自己仍然是健康 active 时没有接棒，旧名字的死亡标记仍要生效。
	m.Colab.Leases["colab"] = activeLease("colab", "1623-live", 7*time.Hour)
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("colab", now,
		"abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Colab.LiveRebindLease(LeaseKindColab, "colab", "", now); ok {
		t.Fatal("通用名仍有活租约时不应判定为已接棒")
	}
	c := colabCandidate("colab", 7*time.Hour)
	c.RuntimeID = ""
	if adm := m.ColabAdmission(c, now); adm.Admitted {
		t.Fatalf("旧名字自己判死时仍应拒绝：%+v", adm)
	}
}

func TestGenericColabRebindStillRejectsDeadNamedLease(t *testing.T) {
	now := time.Now()
	m, live := rebindFixture(t)
	rep := deadReporter(t, m.Colab.DeadPath)
	if err := rep.MarkDead("colab", now, "abnormal: 1006", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := rep.MarkDead(live.Backend, now, "abnormal: unexpected EOF", time.Minute); err != nil {
		t.Fatal(err)
	}

	c := colabCandidate("colab", 7*time.Hour)
	c.RuntimeID = ""
	adm := m.ColabAdmission(c, now)
	if adm.Admitted || adm.Code != WaitReasonBackendUnhealthy ||
		!strings.Contains(adm.Reason, "executor dead") {
		t.Fatalf("接棒者自己判死时必须拒绝：%+v", adm)
	}
}

func TestRoutingOrderFollowsReboundNamedLease(t *testing.T) {
	now := time.Now()
	m, live := rebindFixture(t)
	m.Policy.Routing.Order = []string{"colab"}
	if err := deadReporter(t, m.Colab.DeadPath).MarkDead("colab", now,
		"abnormal: 1006 abnormal closure", 5*time.Minute); err != nil {
		t.Fatal(err)
	}

	named := colabCandidate(live.Backend, 7*time.Hour)
	named.RuntimeID = live.ID
	out := m.rankCandidates([]Candidate{named}, true, 2600, true, "", now)
	if len(out) != 1 || out[0].Name != live.Backend {
		t.Fatalf("routing.order=[colab] 应认当前接棒的具名租约：%+v", out)
	}

	// 别的具名槽位不因为类别相同就混进 Order 候选集。
	other := colabCandidate("colab-z", 7*time.Hour)
	other.RuntimeID = "other"
	if out := m.rankCandidates([]Candidate{other}, true, 2600, true, "", now); len(out) != 0 {
		t.Fatalf("非接棒者的具名后端不应进入 order：%+v", out)
	}
}
