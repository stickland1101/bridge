package sched

import (
	"encoding/json"
	"os"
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
	empty := CheckoutProbe{Exists: true}
	bad := CheckoutProbe{Exists: true, HasEntries: true}
	if got := DecideCheckoutRepair(ready, false); got != CheckoutAllow {
		t.Fatalf("就绪应放行，got %s", got)
	}
	if got := DecideCheckoutRepair(empty, false); got != CheckoutAllow {
		t.Fatalf("空工作区缺 .git 应降级放行，got %s", got)
	}
	if got := DecideCheckoutRepair(bad, false); got != CheckoutRepair {
		t.Fatalf("有内容但缺 .git 的首次损坏应先修复，got %s", got)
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

// 隔离在 TTL 内仍是硬门（未过期不复探/不放置）；过期后放行到只读复探，
// 就绪探测后的显式清除才恢复放置。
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
	// TTL 内仍必须拒绝，不能提前复探或提前放行。
	adm = m.ColabAdmission(checkoutTestCandidate("colab-a", now), now.Add(10*time.Minute))
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("TTL 内隔离不应放行：admitted=%v code=%s", adm.Admitted, adm.Code)
	}

	// 就绪探测后的显式清除在 TTL 内也能恢复放置。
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

func TestValidCheckoutQuarantinePath(t *testing.T) {
	valid := []string{"/work/bridge", "/work/ready", "/srv/repo"}
	invalid := []string{"", "relative/path", "/", "/tmp", "/var/tmp", "/home", "/root"}
	for _, p := range valid {
		if !ValidCheckoutQuarantinePath(p) {
			t.Fatalf("路径 %q 应合法", p)
		}
	}
	for _, p := range invalid {
		if ValidCheckoutQuarantinePath(p) {
			t.Fatalf("路径 %q 不应作为隔离依据", p)
		}
	}
}

// 旧版本把 -cwd /tmp 误写成隔离：读取健康账本时必须丢弃并写回自愈，
// 不能继续拦住健康租约；合法的 /work 隔离仍保留。
func TestCheckoutQuarantineDropsInvalidUnsafePathOnReload(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	raw, err := json.Marshal(colabHealthFile{Version: 1, Backends: map[string]ColabHealth{
		"colab-tmp": {
			CheckoutQuarantined: true, CheckoutPath: "/tmp", CheckoutReason: "缺 .git",
			CheckoutSince: now.Unix(), UpdatedAt: now.Unix(),
		},
		"colab-work": {
			CheckoutQuarantined: true, CheckoutPath: "/work/bridge", CheckoutReason: "origin 不可达",
			CheckoutSince: now.Unix(), UpdatedAt: now.Unix(),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HealthPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st.Reload()
	if h := st.Health["colab-tmp"]; h.CheckoutQuarantined || h.CheckoutPath != "" {
		t.Fatalf("旧 /tmp 隔离应在读取时丢弃：%+v", h)
	}
	if h := st.Health["colab-work"]; !h.CheckoutQuarantined {
		t.Fatalf("合法路径的隔离不应被丢弃：%+v", h)
	}
	// 写回自愈：文件里也不应再留下 /tmp 隔离。
	diskRaw, err := os.ReadFile(st.HealthPath)
	if err != nil {
		t.Fatal(err)
	}
	var disk colabHealthFile
	if err := json.Unmarshal(diskRaw, &disk); err != nil {
		t.Fatal(err)
	}
	if h := disk.Backends["colab-tmp"]; h.CheckoutQuarantined {
		t.Fatalf("健康文件应写回已清理的 /tmp 隔离：%+v", h)
	}

	m := &Manager{Policy: testPolicy(), Colab: st}
	adm := m.ColabAdmission(checkoutTestCandidate("colab-tmp", now), now)
	if !adm.Admitted {
		t.Fatalf("旧 /tmp 隔离自愈后应允许放置：code=%s reason=%s", adm.Code, adm.Reason)
	}
	adm = m.ColabAdmission(checkoutTestCandidate("colab-work", now), now)
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("合法 /work 隔离仍应拦截：admitted=%v code=%s", adm.Admitted, adm.Code)
	}
}

// 防御：即使调用方传入 /tmp，QuarantineCheckout 也不落非法隔离。
func TestQuarantineCheckoutRefusesUnsafePath(t *testing.T) {
	st := newCheckoutTestState(t)
	if err := st.QuarantineCheckout("colab-a", "/tmp", "缺 .git", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("不应为 /tmp 写隔离：%+v", h)
	}
}
