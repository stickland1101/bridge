package preflight

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

// P0-2 回归：proxy 探活采样到拥挤的 colab-b（只剩 1 槽，保留门限即拒），
// 单租约老路径会把整个 colab 后端拒掉，尽管空闲的 colab-d（active 角色）
// 完全能接。池内准入应直探两台、选中 d。
func TestChoosePoolAdmissionPicksFreeLease(t *testing.T) {
	// b：9/10 会话，保留 1 槽 → 单租约准入会被 reserve 门拒掉。
	bSrv := healthServer(t, client.Health{OK: true, Name: "colab-b", Session: true,
		Sessions: 9, MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 2000,
		Load1: 8.0, CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-b",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	// d：1/10 会话，空闲，剩余时间更长。
	dSrv := healthServer(t, client.Health{OK: true, Name: "colab-d", Session: true,
		Sessions: 1, MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-d",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})

	// 路由器的 colab 行指向 b（采样到的就是拥挤的那台）。
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": bSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi", "claude"}},
	}))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 注意：租约文件不能放在 executors 目录里——LoadDir 会把目录下全部
	// *.json 都当策略读，colab-lease.json 不是策略、会报 token_file 缺失。
	leasePath := filepath.Join(dir, "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "colab-b", "id": "lease-b", "status": "active",
			"role": "pool", "expires_at": time.Now().Add(2 * time.Hour).Unix()},
		map[string]any{"backend": "colab-d", "id": "lease-d", "status": "active",
			"role": "active", "expires_at": time.Now().Add(3 * time.Hour).Unix()},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-b", bSrv.URL, token, leasePath)
	writePoolExecutor(t, execDir, "colab-d", dSrv.URL, token, leasePath)

	p := sched.DefaultPolicy()
	mgr := sched.NewManager(p, sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFrom(leasePath,
		filepath.Join(dir, "colab-control.json"),
		filepath.Join(dir, "colab-health.json"))

	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("池内准入应选中空闲租约，rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "colab-d" {
		t.Fatalf("应选中 colab-d，实际选中 %s（reason=%s）",
			plan.Target.Lease.Backend, plan.Target.Reason)
	}
	if !strings.Contains(plan.Target.Reason, "pool 最优") {
		t.Fatalf("原因应说明是池内最优: %q", plan.Target.Reason)
	}
	// Target.Health 应是胜出租约的直探健康，不是采样到的 b。
	if plan.Target.Health.Sessions != 1 || plan.Target.Health.RuntimeID != "lease-d" {
		t.Fatalf("Target.Health 应是 colab-d 的直探健康: %+v", plan.Target.Health)
	}
}

// 池路径不可用（executors 目录为空）时退回单租约老路径：采样到的租约
// 本身健康即应选中，不应因池路径缺失而整体失败。
func TestChoosePoolFallbackWhenNoExecutors(t *testing.T) {
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
	}))
	mgr := testManager(t, map[string]any{"backend": "colab", "id": "lease-1",
		"status": "active", "expires_at": time.Now().Add(2 * time.Hour).Unix()}, "", "")

	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", ExecutorsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "colab" {
		t.Fatalf("无 executors 时应退回单租约路径并选中 colab，rejected=%s", plan.RejectedText())
	}
}

// writePoolExecutor 写一份最小可用的 executor 策略：名字 + colab kind +
// 直连端口（取自健康服务器的 URL 端口）+ token/lease 文件。
func writePoolExecutor(t *testing.T, dir, name, healthURL, token, leasePath string) {
	t.Helper()
	u, err := url.Parse(healthURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"version": 1, "name": name, "kind": "colab",
		"token_file": token, "lease_file": leasePath,
		"listen": map[string]any{"backend": port, "relay": 18881},
	})
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
