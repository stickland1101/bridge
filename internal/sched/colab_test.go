package sched

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func colabCandidate(name string, expiresIn time.Duration) Candidate {
	c := testCandidate(name, 11000, 0, 0)
	c.CPU = 2
	c.Load1 = 0.1
	c.MemTotalMB = 12000
	c.MemAvailMB = 11000
	c.MaxSessions = 2
	c.Sessions = 0
	c.Kind = "colab"
	c.RuntimeKind = "colab"
	c.RuntimeID = "lease-1"
	c.LeaseStatus = "active"
	c.LeaseExpiresAt = time.Now().Add(expiresIn).Unix()
	c.Accelerator = "CPU"
	return c
}

func activeLease(name, id string, expiresIn time.Duration) ColabLease {
	return ColabLease{
		Backend: name, ID: id, Status: "active",
		Accelerator: "CPU", ExpiresAt: time.Now().Add(expiresIn).Unix(),
		Updated: time.Now().Unix(),
	}
}

func TestColabRequiresLeaseMetadata(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 2*time.Hour)
	c.RuntimeID, c.LeaseStatus, c.LeaseExpiresAt = "", "", 0
	m.Colab = nil
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !adm.Fatal || !strings.Contains(adm.Reason, "unknown") {
		t.Fatalf("没有租约元数据必须拒绝: %+v", adm)
	}
}

func TestColabAdmitsActiveLease(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted {
		t.Fatalf("active lease 应放行: %+v", adm)
	}
	if adm.RemainingS < 3600 {
		t.Fatalf("remaining=%d", adm.RemainingS)
	}
}

func TestColabDegradedLeaseRejectsNewSessionsButKeepsAffinity(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	lease := activeLease("colab", "lease-1", 2*time.Hour)
	lease.Degraded = true
	m.Colab.Leases["colab"] = lease
	c := colabCandidate("colab", 2*time.Hour)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || adm.Fatal || !strings.Contains(adm.Reason, "degraded") {
		t.Fatalf("degraded 应拒绝新会话但不 fatal: %+v", adm)
	}
	// 已有会话的接续不受影响：fitForAffinity 只看 Fatal。
	if !m.fitForAffinity(c, 300, true, time.Now()) {
		t.Fatalf("degraded 不应挡住已有会话的接续")
	}
}

func TestColabExpiringLeaseRejectsNewSessions(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 5*time.Minute)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || adm.Fatal || !strings.Contains(adm.Reason, "expiring") {
		t.Fatalf("临期应拒绝但不 fatal: %+v", adm)
	}
}

func TestColabDrainWindowRejectsNewSessions(t *testing.T) {
	p := testPolicy()
	p.Colab.MinRemainingS = 600
	p.Colab.DrainBeforeS = 900
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 700*time.Second)
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || adm.Fatal || !strings.Contains(adm.Reason, "draining") {
		t.Fatalf("排空窗口应拒绝但不 fatal: %+v", adm)
	}
}

func TestColabReservedSlot(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 2*time.Hour)
	c.Sessions = 1 // 2 个槽位，保留 1 个
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !strings.Contains(adm.Reason, "reserve") {
		t.Fatalf("保留槽位应拒绝: %+v", adm)
	}
	if p.Colab.Reserved() != 1 {
		t.Fatalf("reserved=%d", p.Colab.Reserved())
	}
}

func TestColabManualDrainAndResume(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 2*time.Hour)
	if err := m.ColabDrain("colab", 10*time.Minute, "maintenance"); err != nil {
		t.Fatal(err)
	}
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !strings.Contains(adm.Reason, "drain") || !strings.Contains(adm.Reason, "maintenance") {
		t.Fatalf("手动排空应拒绝: %+v", adm)
	}
	if err := m.ColabResume("colab"); err != nil {
		t.Fatal(err)
	}
	if adm := m.ColabAdmission(c, time.Now()); !adm.Admitted {
		t.Fatalf("取消排空后应放行: %+v", adm)
	}
}

func TestColabFailureCooldown(t *testing.T) {
	p := testPolicy()
	p.Colab.FailureThreshold = 2
	p.Colab.FailureCooldownS = 300
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := colabCandidate("colab", 2*time.Hour)

	m.NoteRemoteFailure("colab", "dial timeout")
	if adm := m.ColabAdmission(c, time.Now()); !adm.Admitted {
		t.Fatalf("第一次失败不应冷却: %+v", adm)
	}
	m.NoteRemoteFailure("colab", "dial timeout")
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !strings.Contains(adm.Reason, "cooldown") {
		t.Fatalf("连续失败应冷却: %+v", adm)
	}

	m.NoteRemoteSuccess("colab")
	if adm := m.ColabAdmission(c, time.Now()); !adm.Admitted {
		t.Fatalf("成功后应清零: %+v", adm)
	}
}

func TestColabLeaseFileLoadsLatest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-lease.json")
	now := time.Now().Unix()
	doc := `{"version":1,"leases":[
	  {"backend":"colab","id":"old","status":"lost","updated":1},
	  {"backend":"colab","id":"new","status":"active","expires_at":` +
		itoa(now+3600) + `,"updated":2}
	]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := LoadColabRuntimeStateFrom(path, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	l, ok := s.LeaseFor("colab", "")
	if !ok || l.ID != "new" || l.Status != "active" {
		t.Fatalf("应取最新租约: %+v ok=%v", l, ok)
	}
}

func TestColabAffinityInvalidatedOnRuntimeChange(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{
		Key: "sid:colab", Agent: "pi", Backend: "colab",
		RuntimeID: "lease-old", UpdatedAt: time.Now().Unix(),
	})
	m.Colab.Leases["colab"] = activeLease("colab", "lease-new", 2*time.Hour)

	c := colabCandidate("colab", 2*time.Hour)
	c.RuntimeID = "lease-new"
	c.Sessions = 0
	d, err := m.Decide(Request{
		Key: "sid:colab", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates: []Candidate{c}, ConfiguredBackends: []string{"colab"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "colab" {
		t.Fatalf("runtime 换代后应按默认选路回到 colab: mode=%s backend=%s rejected=%v",
			d.Mode, d.Backend, d.Rejected)
	}
	a, ok, _ := m.Affinity.Get("sid:colab")
	if !ok || a.RuntimeID != "lease-new" {
		t.Fatalf("affinity 应更新到新 runtime: %+v ok=%v", a, ok)
	}
}

func TestColabReserveMakesPiFallBackLocal(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = activeLease("colab", "lease-1", 2*time.Hour)
	c := colabCandidate("colab", 2*time.Hour)
	c.Sessions = 1 // 满了保留位
	d, err := m.Decide(Request{
		Key: "cwd:/work", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{c}, ConfiguredBackends: []string{"colab"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("保留位用尽应回落本地: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	if !strings.Contains(d.Rejected["colab"], "reserve") {
		t.Fatalf("应说明被拒原因: %v", d.Rejected)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

// 终态租约不得遮住同后端的活租约：文件里 backend="colab" 的最新一条是
// stopped，但同后端还有一条更旧的 active，reload 必须留活的那条。
func TestColabReloadPrefersLiveLeaseOverTerminal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-lease.json")
	now := time.Now().Unix()
	doc := `{"version":1,"leases":[
	  {"backend":"colab","id":"live","status":"active","expires_at":` +
		itoa(now+3600) + `,"updated":50},
	  {"backend":"colab","id":"dead","status":"stopped","role":"active","updated":100}
	]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := LoadColabRuntimeStateFrom(path, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	l, ok := s.LeaseFor("colab", "")
	if !ok || l.ID != "live" || l.Status != "active" {
		t.Fatalf("应留活租约而不是最新终态租约: %+v ok=%v", l, ok)
	}
}

// 该后端没有任何活租约时，保留最新终态记录，供准入报出真实原因。
func TestColabReloadKeepsTerminalWhenNoLiveLease(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-lease.json")
	doc := `{"version":1,"leases":[
	  {"backend":"colab","id":"dead","status":"stopped","role":"active","updated":100}
	]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := LoadColabRuntimeStateFrom(path, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	l, ok := s.LeaseFor("colab", "")
	if !ok || l.ID != "dead" || l.Status != "stopped" {
		t.Fatalf("无活租约时应保留终态记录: %+v ok=%v", l, ok)
	}
}

// 生产场景：backend="colab" 只剩 stopped 记录，健康池租约 colab-b
// 是另一后端名。准入必须兜底到池租约放行，而不是 fatal。
func TestColabAdmissionFallsBackToHealthyPoolLease(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = ColabLease{
		Backend: "colab", ID: "lease-dead", Status: "stopped", Role: "active",
		ExpiresAt: time.Now().Add(-time.Hour).Unix(),
		Updated:   time.Now().Unix(),
	}
	m.Colab.Leases["colab-b"] = ColabLease{
		Backend: "colab-b", ID: "lease-pool-b", Status: "active", Role: "pool",
		Accelerator: "CPU", ExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
		Updated: time.Now().Unix(),
	}
	c := colabCandidate("colab", 2*time.Hour)
	c.RuntimeID = "lease-dead"
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted || !adm.ViaPool {
		t.Fatalf("应兜底到池租约放行: %+v", adm)
	}
	if adm.Lease.ID != "lease-pool-b" || adm.Lease.Backend != "colab-b" {
		t.Fatalf("兜底租约应为池租约: %+v", adm.Lease)
	}
}

// 没有任何健康池租约时，兜底失败，仍报原来的死因（fatal）。
func TestColabAdmissionFatalWhenNoHealthyPoolLease(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = ColabLease{
		Backend: "colab", ID: "lease-dead", Status: "stopped", Role: "active",
		ExpiresAt: time.Now().Add(-time.Hour).Unix(),
		Updated:   time.Now().Unix(),
	}
	c := colabCandidate("colab", 2*time.Hour)
	c.RuntimeID = "lease-dead"
	adm := m.ColabAdmission(c, time.Now())
	if adm.Admitted || !adm.Fatal || !strings.Contains(adm.Reason, "stopped") {
		t.Fatalf("无健康池租约时应 fatal 报 stopped: %+v", adm)
	}
}

// role=active 全是终态时，RotationView 不应把死租约当 active；
// 池租约也不能被当成 active（池是扩容角色，不参与轮转），
// 活路由准入层的 fallbackLease 找。
func TestColabRotationViewSkipsDeadActiveLeases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab-lease.json")
	now := time.Now().Unix()
	doc := `{"version":1,"leases":[
	  {"backend":"colab","id":"dead","status":"stopped","role":"active","updated":100},
	  {"backend":"colab-b","id":"pool-b","status":"active","role":"pool","expires_at":` +
		itoa(now+3600) + `,"updated":90}
	]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := LoadColabRuntimeStateFrom(path, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))
	rot := s.RotationView(time.Now(), 3600)
	if rot.Active != nil {
		t.Fatalf("active 应为空（死租约被跳过，池不当 active）: %+v", rot.Active)
	}
	if fb, ok := s.HealthyPoolLease(time.Now()); !ok || fb.ID != "pool-b" {
		t.Fatalf("准入兜底应找到健康池租约: %+v %v", fb, ok)
	}
}

// Colab 是溢出层：常驻执行端能接时，不应因为 Colab 内存数字更大就抢先。
func TestColabIsSpillTierBehindStableBackend(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = activeLease("colab", "lease-1", 2*time.Hour)

	stable := testCandidate("agent", 0, 1800, 500) // 旧执行端不报资源字段
	stable.Priority = 100
	col := colabCandidate("colab", 2*time.Hour)
	col.Priority = 50

	d, err := m.Decide(Request{
		Key: "cwd:/work", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{col, stable}, ConfiguredBackends: []string{"agent", "colab"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("常驻执行端应优先: mode=%s backend=%s ordered=%v", d.Mode, d.Backend, d.Ordered)
	}
	if len(d.Ordered) < 2 || d.Ordered[0] != "agent" || d.Ordered[1] != "colab" {
		t.Fatalf("ordered=%v", d.Ordered)
	}
}

// admin 文件里的旧 lost 记录不能把执行端已经换上的新 runtime 永久挡住。
func TestColabStaleLeaseFileDoesNotHideNewRuntime(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = ColabLease{
		Backend: "colab", ID: "lease-old", Status: "lost",
		Updated: time.Now().Add(-time.Hour).Unix(),
	}
	c := colabCandidate("colab", 2*time.Hour)
	c.RuntimeID = "lease-new"
	adm := m.ColabAdmission(c, time.Now())
	if !adm.Admitted {
		t.Fatalf("新 runtime 自报 active 时应放行: %+v", adm)
	}
	if adm.Lease.ID != "lease-new" {
		t.Fatalf("应以执行端自报为准: %+v", adm.Lease)
	}
}

func TestColabReserveNegativeIsNoReserve(t *testing.T) {
	p := DefaultPolicy()
	p.Colab.ReserveSlots = -1
	p.normalize()
	if got := p.Colab.Reserved(); got != 0 {
		t.Fatalf("reserve_slots=-1 应表示不保留，得到 %d", got)
	}
	p.Colab.ReserveSlots = 0
	p.normalize()
	if got := p.Colab.Reserved(); got != 0 {
		t.Fatalf("reserve_slots=0 应表示不预留，得到 %d", got)
	}
}
