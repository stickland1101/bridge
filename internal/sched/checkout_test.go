package sched

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 2026-12-16 P0：放置前 checkout 就绪门的单元用例。
// 覆盖任务验收要求的“空仓租约被隔离、就绪租约正常放置”两类判定。

func TestCheckoutProbeReady(t *testing.T) {
	cases := []struct {
		name   string
		probe  CheckoutProbe
		ready  bool
		reason string
	}{
		{
			name:   "missing_dir",
			probe:  CheckoutProbe{},
			ready:  false,
			reason: "不存在",
		},
		{
			// 空仓：目录里只有 .pi/mcp.json，没有 .git。
			name:   "empty_repo",
			probe:  CheckoutProbe{Exists: true},
			ready:  false,
			reason: ".git",
		},
		{
			name:   "no_origin",
			probe:  CheckoutProbe{Exists: true, GitDir: true, HeadOK: true},
			ready:  false,
			reason: "origin",
		},
		{
			// 有 .git/origin 但 HEAD 无效（空仓库没有任何提交）。
			name:   "empty_repo_head",
			probe:  CheckoutProbe{Exists: true, GitDir: true, Origin: "https://example.test/r.git", OriginReachable: true},
			ready:  false,
			reason: "HEAD",
		},
		{
			name:   "origin_unreachable",
			probe:  CheckoutProbe{Exists: true, GitDir: true, HeadOK: true, Origin: "https://example.test/r.git"},
			ready:  false,
			reason: "不可达",
		},
		{
			name:  "ready",
			probe: CheckoutProbe{Exists: true, GitDir: true, HeadOK: true, Origin: "https://example.test/r.git", OriginReachable: true},
			ready: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.probe.Ready(); got != tc.ready {
				t.Fatalf("Ready()=%v want %v (probe=%+v)", got, tc.ready, tc.probe)
			}
			reason := tc.probe.NotReadyReason()
			if tc.ready {
				if reason != "" {
					t.Fatalf("Ready 时 NotReadyReason 应为空，got %q", reason)
				}
				return
			}
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("NotReadyReason()=%q 应包含 %q", reason, tc.reason)
			}
		})
	}
}

func TestDecideCheckoutRepair(t *testing.T) {
	ready := CheckoutProbe{Exists: true, GitDir: true, HeadOK: true, Origin: "https://example.test/r.git", OriginReachable: true}
	bad := CheckoutProbe{Exists: true}
	if got := DecideCheckoutRepair(ready, false); got != CheckoutAllow {
		t.Fatalf("就绪应放行，got %s", got)
	}
	if got := DecideCheckoutRepair(bad, false); got != CheckoutRepair {
		t.Fatalf("首次未就绪应先修复，got %s", got)
	}
	if got := DecideCheckoutRepair(bad, true); got != CheckoutQuarantine {
		t.Fatalf("修复后仍坏应隔离，got %s", got)
	}
}

func checkoutTestCandidate(name string, now time.Time) Candidate {
	return Candidate{
		Name:           name,
		Kind:           LeaseKindColab,
		Healthy:        true,
		CanSession:     true,
		CanAgent:       true,
		Priority:       100,
		LeaseStatus:    "active",
		LeaseExpiresAt: now.Add(time.Hour).Unix(),
		Sessions:       1,
		MaxSessions:    6,
	}
}

func newCheckoutTestState(t *testing.T) *ColabRuntimeState {
	t.Helper()
	dir := t.TempDir()
	return &ColabRuntimeState{
		HealthPath: filepath.Join(dir, "colab-health.json"),
		DeadPath:   filepath.Join(dir, "executor-dead.json"),
		Leases:     map[string]ColabLease{},
		Control:    map[string]ColabControl{},
		Health:     map[string]ColabHealth{},
	}
}

// 空仓租约被隔离：隔离没有到期时间，只有一次就绪探测后的清除才放行。
func TestCheckoutQuarantineBlocksAdmissionUntilCleared(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	if err := st.QuarantineCheckout("colab-a", "/work/bridge", "缺 .git（不是 git checkout）", now); err != nil {
		t.Fatal(err)
	}
	m := &Manager{Policy: testPolicy(), Colab: st}

	adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("隔离租约不应被放置：admitted=%v code=%s reason=%s", adm.Admitted, adm.Code, adm.Reason)
	}
	// 冷却会过期，隔离不会：半小时后（仍在租约有效期内）仍必须拒绝。
	adm = m.ColabAdmission(checkoutTestCandidate("colab-a", now), now.Add(30*time.Minute))
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("隔离不应随时间消失：admitted=%v code=%s", adm.Admitted, adm.Code)
	}

	// 就绪探测后的显式清除才恢复放置。
	if err := st.ClearCheckoutQuarantine("colab-a"); err != nil {
		t.Fatal(err)
	}
	adm = m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
	if !adm.Admitted {
		t.Fatalf("清除隔离后应正常放置：code=%s reason=%s", adm.Code, adm.Reason)
	}
}

// 隔离记在真实租约名（colab-a）上时，通用名（colab）候选也必须被拦住。
func TestCheckoutQuarantineMergesFromRealLease(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	st.Health["colab-a"] = ColabHealth{
		CheckoutQuarantined: true,
		CheckoutPath:        "/work/bridge",
		CheckoutReason:      "缺 remote.origin",
		CheckoutSince:       now.Unix(),
	}
	// 让通用名 colab 的候选解析到具名租约 colab-a：隔离记在真实租约名下。
	st.Leases["colab-a"] = ColabLease{
		Backend:   "colab-a",
		Kind:      LeaseKindColab,
		Status:    "active",
		ExpiresAt: now.Add(time.Hour).Unix(),
	}
	m := &Manager{Policy: testPolicy(), Colab: st}
	adm := m.ColabAdmission(checkoutTestCandidate("colab", now), now)
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("真实租约的隔离应合并到候选名：admitted=%v code=%s lease=%s health=%+v", adm.Admitted, adm.Code, adm.Lease.Backend, adm.Health)
	}
	if !strings.Contains(adm.Reason, "缺 remote.origin") {
		t.Fatalf("原因应带隔离记录：%q", adm.Reason)
	}
}

// 一次普通成功不能清掉隔离：只有就绪探测后的 ClearCheckoutQuarantine 可以。
func TestCheckoutQuarantineSurvivesNoteSuccess(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	if err := st.QuarantineCheckout("colab-a", "/work/bridge", "origin 不可达", now); err != nil {
		t.Fatal(err)
	}
	if err := st.NoteSuccess("colab-a"); err != nil {
		t.Fatal(err)
	}
	st.Reload()
	h, ok := st.Health["colab-a"]
	if !ok || !h.CheckoutQuarantined {
		t.Fatalf("NoteSuccess 不应清隔离：health=%+v ok=%v", h, ok)
	}
	if h.ConsecutiveFailures != 0 || h.CooldownUntil != 0 {
		t.Fatalf("NoteSuccess 应清失败计数/冷却，got %+v", h)
	}
}

// 旧 /tmp 隔离必须自愈丢弃；正常隔离超过 TTL 后过期，不再永久拦住租约。
func TestCheckoutQuarantineUnsafeDropAndExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	if err := st.QuarantineCheckout("colab-a", "/tmp", "缺 .git", now); err != nil {
		t.Fatal(err)
	}
	if err := st.QuarantineCheckout("colab-b", "/work/bridge", "HEAD 无效", now); err != nil {
		t.Fatal(err)
	}
	cleared := st.DropUnsafeCheckoutQuarantines()
	if len(cleared) != 1 || cleared[0] != "colab-a" {
		t.Fatalf("应只丢弃 unsafe-root 隔离 colab-a，got %v", cleared)
	}
	st.Reload()
	if st.Health["colab-a"].CheckoutQuarantined {
		t.Fatal("/tmp 隔离应已清除")
	}
	if !st.Health["colab-b"].CheckoutQuarantined {
		t.Fatal("正确路径的隔离不应被误删")
	}
	if CheckoutQuarantineActive(st.Health["colab-b"], now.Add(30*time.Minute)) != true {
		t.Fatal("TTL 内隔离应生效")
	}
	if CheckoutQuarantineActive(st.Health["colab-b"], now.Add(2*time.Hour)) {
		t.Fatal("超过 TTL 的隔离应过期")
	}
	m := &Manager{Policy: testPolicy(), Colab: st}
	later := now.Add(2 * time.Hour)
	adm := m.ColabAdmission(checkoutTestCandidate("colab-b", later), later)
	if !adm.Admitted {
		t.Fatalf("过期隔离不应继续拦截：code=%s reason=%s", adm.Code, adm.Reason)
	}
}
