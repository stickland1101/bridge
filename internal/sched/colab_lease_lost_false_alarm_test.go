package sched

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeLeaseDoc 把一条条租约写进真实格式的 colab-lease.json（列表）。
func writeLeaseDoc(t *testing.T, path string, leases []ColabLease) {
	t.Helper()
	raw, err := json.Marshal(colabLeaseFile{Version: 1, Updated: time.Now().Unix(), Leases: leases})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 复现 B6：租约文件里同时有健康的 rotation active 和 stale lost/过期记录时，
// `sched why` 这条读口径不能挑到 stale 记录并报 lease lost / admit=false。
func TestColabAdmissionIgnoresStaleLostLease(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))

	dir := t.TempDir()
	leasePath := filepath.Join(dir, "colab-lease.json")
	controlPath := filepath.Join(dir, "control.json")
	healthPath := filepath.Join(dir, "health.json")
	live := ColabLease{
		Backend: "colab-d", ID: "lease-live", Status: "active", Role: "active",
		ExpiresAt: now.Add(4 * time.Hour).Unix(), Updated: now.Unix(),
	}
	staleLost := ColabLease{
		Backend: "colab", ID: "lease-stale-lost", Status: "lost", Role: "active",
		ExpiresAt: now.Add(-time.Hour).Unix(), Updated: now.Add(10 * time.Minute).Unix(),
	}
	staleExpired := ColabLease{
		Backend: "colab-a", ID: "lease-stale-expired", Status: "active", Role: "active",
		ExpiresAt: now.Add(-30 * time.Minute).Unix(), Updated: now.Add(5 * time.Minute).Unix(),
	}
	trueLost := ColabLease{
		Backend: "colab-b", ID: "lease-true-lost", Status: "lost", Role: "active",
		ExpiresAt: now.Add(-time.Hour).Unix(), Updated: now.Add(-2 * time.Hour).Unix(),
	}
	writeLeaseDoc(t, leasePath, []ColabLease{staleLost, staleExpired, trueLost, live})
	m.Colab = LoadColabRuntimeStateFrom(leasePath, controlPath, healthPath)

	// 面板/派发前的权威口径：rotation active 只能是未过期、未排空的 active。
	rot := m.Colab.RotationView(now, 3600)
	if rot.Active == nil || rot.Active.ID != live.ID {
		t.Errorf("rotation active 应为健康租约 %s，得到 %+v", live.ID, rot.Active)
	}

	// sched why 的读口径：执行端 self-report 尚未来得及带 runtime id 时，
	// 必须仍按 rotation active 放行，不能被 backend="colab" 的 stale lost 挡住。
	c := colabCandidate("colab", 4*time.Hour)
	c.RuntimeID = ""
	c.LeaseStatus = ""
	c.LeaseExpiresAt = 0
	adm := m.ColabAdmission(c, now)
	if !adm.Admitted || adm.Fatal || adm.Lease.ID != live.ID {
		t.Fatalf("stale lost 不应造成 lease lost 误报: admitted=%v fatal=%v lease=%+v reason=%q",
			adm.Admitted, adm.Fatal, adm.Lease, adm.Reason)
	}

	// 真正的 lost 租约仍要被认出来：runtime id 明确指向它时不能被洗白。
	l, ok := m.Colab.LeaseFor("colab-b", trueLost.ID)
	if !ok || l.Status != "lost" {
		t.Fatalf("真 lost 租约应仍可查到: %+v ok=%v", l, ok)
	}
	cb := colabCandidate("colab-b", time.Hour)
	cb.RuntimeID = trueLost.ID
	cb.LeaseStatus = "lost"
	if lostAdm := m.ColabAdmission(cb, now); lostAdm.Admitted || !lostAdm.Fatal ||
		!strings.Contains(lostAdm.Reason, "lost") {
		t.Fatalf("真 lost 租约必须拒绝: %+v", lostAdm)
	}
}
