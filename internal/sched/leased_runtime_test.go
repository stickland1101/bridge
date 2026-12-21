package sched

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kind 判定：colab/kaggle/modelscope 都是 leased-runtime；IsColab 只认 colab。
func TestCandidateLeaseKindDetection(t *testing.T) {
	cases := []struct {
		c       Candidate
		kind    string
		leased  bool
		isColab bool
	}{
		{Candidate{Kind: "colab"}, "colab", true, true},
		{Candidate{RuntimeKind: "colab"}, "colab", true, true},
		{Candidate{Kind: "kaggle"}, "kaggle", true, false},
		{Candidate{RuntimeKind: "kaggle"}, "kaggle", true, false},
		{Candidate{Kind: "modelscope"}, "modelscope", true, false},
		{Candidate{Kind: "Kaggle"}, "kaggle", true, false},
		{Candidate{Kind: "agent"}, "", false, false},
		{Candidate{}, "", false, false},
	}
	for _, tc := range cases {
		if got := tc.c.LeaseKind(); got != tc.kind {
			t.Errorf("%+v LeaseKind=%q want %q", tc.c, got, tc.kind)
		}
		if got := tc.c.IsLeasedRuntime(); got != tc.leased {
			t.Errorf("%+v IsLeasedRuntime=%v want %v", tc.c, got, tc.leased)
		}
		if got := tc.c.IsColab(); got != tc.isColab {
			t.Errorf("%+v IsColab=%v want %v", tc.c, got, tc.isColab)
		}
	}
}

func writeLeaseFile(t *testing.T, path string, leases ...map[string]any) {
	t.Helper()
	list := make([]any, 0, len(leases))
	for _, l := range leases {
		list = append(list, l)
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "leases": list})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 多源加载：colab 文件不带 kind（按旧语义），kaggle/modelscope 文件按来源打标。
func TestLoadColabRuntimeStateFromSourcesTagsKind(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Unix()
	colabPath := filepath.Join(dir, "colab-lease.json")
	kagglePath := filepath.Join(dir, "kaggle-lease.json")
	msPath := filepath.Join(dir, "modelscope-lease.json")
	writeLeaseFile(t, colabPath, map[string]any{
		"backend": "colab", "id": "c1", "status": "active", "expires_at": now + 3600,
	})
	writeLeaseFile(t, kagglePath, map[string]any{
		"backend": "kaggle-a", "id": "k1", "status": "active", "expires_at": now + 3600,
	})
	writeLeaseFile(t, msPath, map[string]any{
		"backend": "ms-a", "id": "m1", "status": "active", "expires_at": now + 3600,
	})
	s := LoadColabRuntimeStateFromSources([]LeaseSource{
		{Kind: "", Path: colabPath},
		{Kind: LeaseKindKaggle, Path: kagglePath},
		{Kind: LeaseKindModelScope, Path: msPath},
	}, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))

	if got := s.Leases["colab"].LeaseKind(); got != LeaseKindColab {
		t.Fatalf("colab 租约应为 colab 类: %q", got)
	}
	if got := s.Leases["kaggle-a"].LeaseKind(); got != LeaseKindKaggle {
		t.Fatalf("kaggle 租约应按来源打标: %q", got)
	}
	if got := s.Leases["ms-a"].LeaseKind(); got != LeaseKindModelScope {
		t.Fatalf("modelscope 租约应按来源打标: %q", got)
	}
	// 池枚举按类别隔离。
	if ls := s.LiveLeasesForPoolKind(LeaseKindKaggle, time.Now()); len(ls) != 1 || ls[0].Backend != "kaggle-a" {
		t.Fatalf("kaggle 池应只有 kaggle-a: %+v", ls)
	}
	// 轮转视图只认 colab。
	if rot := s.RotationView(time.Now(), 0); rot.Active == nil || rot.Active.Backend != "colab" {
		t.Fatalf("colab 轮转不应被其它类别顶替: %+v", rot.Active)
	}
	// 跨类别租约不能互相顶替。
	if l, ok := s.LeaseForKind(LeaseKindKaggle, "colab", ""); ok {
		t.Fatalf("kaggle 类别不该拿到 colab 租约: %+v", l)
	}
}

func kaggleCand(name string, sessions int64, expiresIn time.Duration) Candidate {
	c := testCandidate(name, 11000, 0, 0)
	c.Kind = LeaseKindKaggle
	c.RuntimeKind = LeaseKindKaggle
	c.CPU = 2
	c.Load1 = 0.2
	c.MemTotalMB = 12000
	c.MemAvailMB = 11000
	c.MaxSessions = 10
	c.Sessions = sessions
	c.LeaseStatus = "active"
	c.LeaseExpiresAt = time.Now().Add(expiresIn).Unix()
	return c
}

// 池准入泛化：kaggle 候选按同一打分选空闲租约，拒绝文案带类别名。
func TestLeasedPoolAdmissionPickAndReject(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	cands := []Candidate{
		kaggleCand("kaggle-a", 9, 2*time.Hour), // 只剩 1 槽，reserve 门拒
		kaggleCand("kaggle-b", 1, 2*time.Hour), // 空闲，最优
		kaggleCand("kaggle-c", 5, 2*time.Hour),
	}
	adm := m.ColabAdmissionForPool(cands, now, true)
	if !adm.Admitted {
		t.Fatalf("应选中空闲 kaggle 租约: %+v", adm)
	}
	if adm.Lease.Backend != "kaggle-b" {
		t.Fatalf("应选 kaggle-b，实际 %s（%s）", adm.Lease.Backend, adm.Reason)
	}
	if !strings.Contains(adm.Reason, "kaggle") || !strings.Contains(adm.Reason, "pool 最优") {
		t.Fatalf("kaggle 池原因应带类别名: %q", adm.Reason)
	}

	// 全部不合格：保留槽位、临期。
	all := []Candidate{
		kaggleCand("kaggle-a", 9, 2*time.Hour),
		kaggleCand("kaggle-b", 0, 5*time.Minute),
	}
	rej := m.ColabAdmissionForPool(all, now, true)
	if rej.Admitted {
		t.Fatalf("全部不合格必须拒绝: %+v", rej)
	}
	if !strings.HasPrefix(rej.Reason, "kaggle pool: all 2 leases rejected") ||
		!strings.Contains(rej.Reason, "kaggle-a") || !strings.Contains(rej.Reason, "kaggle-b") {
		t.Fatalf("拒绝原因应逐台列出: %q", rej.Reason)
	}
}

// 同分先比剩余时间（长者胜），再比后端名（字典序）。
func TestLeasedPoolTieBreak(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	short := kaggleCand("kaggle-a", 2, 1*time.Hour)
	long := kaggleCand("kaggle-b", 2, 3*time.Hour)
	adm := m.ColabAdmissionForPool([]Candidate{short, long}, now, true)
	if !adm.Admitted || adm.Lease.Backend != "kaggle-b" {
		t.Fatalf("同分应选剩余时间更长者: %+v", adm)
	}

	a := kaggleCand("kaggle-a", 2, 2*time.Hour)
	b := kaggleCand("kaggle-b", 2, 2*time.Hour)
	adm = m.ColabAdmissionForPool([]Candidate{b, a}, now, true)
	if !adm.Admitted || adm.Lease.Backend != "kaggle-a" {
		t.Fatalf("同分同剩余应选名字靠前者: %+v", adm)
	}
}

// sched 段按 kind 隔离：kaggle 的临期门限只管 kaggle，不影响 colab。
func TestSchedSectionsGatePerKind(t *testing.T) {
	p := testPolicy()
	p.Kaggle.MinRemainingS = 3600
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))

	k := kaggleCand("kaggle-a", 0, 30*time.Minute)
	if adm := m.ColabAdmission(k, time.Now()); adm.Admitted || !strings.Contains(adm.Reason, "kaggle lease expiring") {
		t.Fatalf("kaggle 段门限应拒绝临期: %+v", adm)
	}
	col := colabCandidate("colab", 30*time.Minute)
	if adm := m.ColabAdmission(col, time.Now()); !adm.Admitted {
		t.Fatalf("colab 段不应被 kaggle 门限影响: %+v", adm)
	}

	// 关掉 kaggle 段只停 kaggle。
	p.Kaggle.Enabled = boolPtr(false)
	m2, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	if adm := m2.ColabAdmission(k, time.Now()); adm.Admitted || !strings.Contains(adm.Reason, "kaggle disabled") {
		t.Fatalf("kaggle disabled 应拒绝: %+v", adm)
	}
	if adm := m2.ColabAdmission(col, time.Now()); !adm.Admitted {
		t.Fatalf("colab 不受 kaggle disabled 影响: %+v", adm)
	}
}

// floor 计数：默认只数 colab；开关打开后跨池相加。
func TestServiceableCountFloorSwitch(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	exp := now.Add(2 * time.Hour).Unix()
	m.Colab.Leases["colab"] = ColabLease{Backend: "colab", ID: "c", Status: "active", ExpiresAt: exp}
	m.Colab.Leases["kaggle-a"] = ColabLease{Backend: "kaggle-a", Kind: LeaseKindKaggle, ID: "k", Status: "active", ExpiresAt: exp}
	m.Colab.Leases["ms-a"] = ColabLease{Backend: "ms-a", Kind: LeaseKindModelScope, ID: "m", Status: "active", ExpiresAt: exp}
	// 死的/排空的/降级的不算。
	m.Colab.Leases["kaggle-dead"] = ColabLease{Backend: "kaggle-dead", Kind: LeaseKindKaggle, ID: "kd", Status: "stopped", ExpiresAt: exp}
	m.Colab.Leases["kaggle-drain"] = ColabLease{Backend: "kaggle-drain", Kind: LeaseKindKaggle, ID: "kr", Status: "active", Draining: true, ExpiresAt: exp}

	if got := m.ServiceableCount(now); got != 1 {
		t.Fatalf("默认 floor 只数 colab，得到 %d", got)
	}
	m.Policy.Floor.IncludeLeasedPools = boolPtr(true)
	if got := m.ServiceableCount(now); got != 3 {
		t.Fatalf("打开跨池后应为 colab+kaggle+modelscope=3，得到 %d", got)
	}
}
