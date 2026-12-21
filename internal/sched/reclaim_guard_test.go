package sched

import (
	"strings"
	"testing"
	"time"
)

// 回收演练：有活会话绑定的租约默认不回收，显式级联 + 二次确认 + 迁移预算才放行。
func TestLeaseReclaimRequiresExplicitCascadeAndConfirmation(t *testing.T) {
	now := time.Now()
	expired := func(backend, id string) ColabLease {
		return ColabLease{Backend: backend, ID: id, Status: "active", ExpiresAt: now.Add(-time.Hour).Unix()}
	}
	newFile := func() *colabLeaseFile {
		return &colabLeaseFile{Version: 1, Leases: []ColabLease{expired("colab-a", "lease-a"), expired("colab-b", "lease-b")}}
	}
	bindings := map[string][]SessionBinding{
		"colab-a": {{SessionID: "s1"}, {SessionID: "s2"}},
		"colab-b": {{SessionID: "s3"}},
	}
	budget := &MigrationBudget{MaxPerCycle: 1}

	// 默认：不回收、不删。
	f := newFile()
	reclaimed, blocked := ReapColabLeasesWithGuard(f, now, LeaseReclaimGuard{Bindings: bindings})
	if len(reclaimed) != 0 || len(blocked) != 2 || len(f.Leases) != 2 {
		t.Fatalf("默认不应回收活会话租约: reclaimed=%v blocked=%v left=%d", reclaimed, blocked, len(f.Leases))
	}

	// 只给 cascade，缺二次确认：仍阻断。
	f = newFile()
	_, blocked = ReapColabLeasesWithGuard(f, now, LeaseReclaimGuard{
		Bindings: bindings, Opts: ReclaimOptions{Cascade: true, Budget: budget},
	})
	if len(blocked) != 2 {
		t.Fatalf("缺二次确认应全部阻断: %v", blocked)
	}

	// 二次确认 token 不匹配：阻断。
	f = newFile()
	_, blocked = ReapColabLeasesWithGuard(f, now, LeaseReclaimGuard{
		Bindings: bindings, ConfirmExpected: "confirm-42",
		Opts: ReclaimOptions{Cascade: true, ConfirmToken: "wrong", Budget: budget},
	})
	if len(blocked) != 2 || !strings.Contains(blocked[0], "不匹配") {
		t.Fatalf("token 不匹配应阻断: %v", blocked)
	}

	// 显式级联 + 正确 token + 预算 1：只回收第一台，第二台因预算耗尽阻断。
	f = newFile()
	reclaimed, blocked = ReapColabLeasesWithGuard(f, now, LeaseReclaimGuard{
		Bindings: bindings, ConfirmExpected: "confirm-42",
		Opts: ReclaimOptions{Cascade: true, ConfirmToken: "confirm-42", Budget: budget},
	})
	if len(reclaimed) != 1 || reclaimed[0] != "colab-a" {
		t.Fatalf("应只回收 colab-a: %v", reclaimed)
	}
	if len(blocked) != 1 || !strings.Contains(blocked[0], "预算") {
		t.Fatalf("预算耗尽应阻断第二台: %v", blocked)
	}
	if budget.Used != 1 || budget.Available() != 0 {
		t.Fatalf("迁移预算应消耗 1: %+v", budget)
	}
	if len(f.Leases) != 1 || f.Leases[0].Backend != "colab-b" {
		t.Fatalf("回收后应只剩 colab-b: %+v", f.Leases)
	}
}

// 无活会话绑定的过期租约按原逻辑回收，不需要级联/确认。
func TestLeaseReclaimWithoutBindingsNeedsNoCascade(t *testing.T) {
	now := time.Now()
	f := &colabLeaseFile{Version: 1, Leases: []ColabLease{
		{Backend: "colab-x", Status: "reclaimed", ExpiresAt: now.Add(time.Hour).Unix()},
		{Backend: "colab-y", Status: "active", ExpiresAt: now.Add(time.Hour).Unix()},
	}}
	reclaimed, blocked := ReapColabLeasesWithGuard(f, now, LeaseReclaimGuard{})
	if len(reclaimed) != 1 || reclaimed[0] != "colab-x" || len(blocked) != 0 {
		t.Fatalf("无绑定过期租约应回收，活的应保留: reclaimed=%v blocked=%v", reclaimed, blocked)
	}
	if len(f.Leases) != 1 || f.Leases[0].Backend != "colab-y" {
		t.Fatalf("回收结果不对: %+v", f.Leases)
	}
}

// Manager 入口同样默认保住有活会话的租约。
func TestManagerReapColabLeasesWithGuard(t *testing.T) {
	now := time.Now()
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-a"] = ColabLease{Backend: "colab-a", Status: "reclaimed", ExpiresAt: now.Add(-time.Hour).Unix()}
	m.Colab.Leases["colab-b"] = ColabLease{Backend: "colab-b", Status: "active", ExpiresAt: now.Add(time.Hour).Unix()}
	guard := LeaseReclaimGuard{Bindings: map[string][]SessionBinding{
		"colab-a": {{SessionID: "s1"}},
	}}
	reclaimed, blocked := m.ReapColabLeasesWithGuard(now, guard)
	if len(reclaimed) != 0 || len(blocked) != 1 || len(m.Colab.Leases) != 2 {
		t.Fatalf("默认不应删有活会话的租约: reclaimed=%v blocked=%v leases=%d", reclaimed, blocked, len(m.Colab.Leases))
	}
	guard.Opts = ReclaimOptions{Cascade: true, ConfirmToken: "ok", Budget: &MigrationBudget{MaxPerCycle: 1}}
	reclaimed, blocked = m.ReapColabLeasesWithGuard(now, guard)
	if len(reclaimed) != 1 || reclaimed[0] != "colab-a" || len(blocked) != 0 {
		t.Fatalf("显式级联 + 确认应回收: reclaimed=%v blocked=%v", reclaimed, blocked)
	}
	if _, ok := m.Colab.Leases["colab-a"]; ok {
		t.Fatal("回收后租约应从视图中删除")
	}
	if _, ok := m.Colab.Leases["colab-b"]; !ok {
		t.Fatal("未到期租约不应被删")
	}
}
