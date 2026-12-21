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

// P1-S4c：池内准入泛化到 kaggle。采样到的 kaggle-a 很挤（9/10，保留 1 槽
// 即拒），空闲的 kaggle-b 应被直探选中；colab 的租约/策略不参与。
func TestChooseLeasedPoolPicksFreeKaggleLease(t *testing.T) {
	aSrv := healthServer(t, client.Health{OK: true, Name: "kaggle-a", Session: true,
		Sessions: 9, MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 2000,
		Load1: 8.0, CPU: 2, RuntimeKind: "kaggle", RuntimeID: "lease-ka",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	bSrv := healthServer(t, client.Health{OK: true, Name: "kaggle-b", Session: true,
		Sessions: 1, MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "kaggle", RuntimeID: "lease-kb",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})

	rt := loadRouter(t, backends(t, []map[string]any{
		{"name": "kaggle", "url": aSrv.URL, "kind": "kaggle", "priority": 50,
			"session": true, "exec": true, "agents": []string{"pi", "claude"}},
	}))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "kaggle-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "kaggle-a", "id": "lease-ka", "status": "active",
			"role": "pool", "expires_at": time.Now().Add(2 * time.Hour).Unix()},
		map[string]any{"backend": "kaggle-b", "id": "lease-kb", "status": "active",
			"role": "active", "expires_at": time.Now().Add(3 * time.Hour).Unix()},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "kaggle.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeKindExecutor(t, execDir, "kaggle-a", "kaggle", aSrv.URL, token, leasePath)
	writeKindExecutor(t, execDir, "kaggle-b", "kaggle", bSrv.URL, token, leasePath)

	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFromSources([]sched.LeaseSource{
		{Kind: sched.LeaseKindKaggle, Path: leasePath},
	}, filepath.Join(dir, "control.json"), filepath.Join(dir, "health.json"))

	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("kaggle 池应选中空闲租约，rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "kaggle-b" {
		t.Fatalf("应选中 kaggle-b，实际 %s（reason=%s）", plan.Target.Lease.Backend, plan.Target.Reason)
	}
	if !strings.Contains(plan.Target.Reason, "kaggle") || !strings.Contains(plan.Target.Reason, "pool 最优") {
		t.Fatalf("原因应带 kaggle 类别: %q", plan.Target.Reason)
	}
	if plan.Target.Health.RuntimeID != "lease-kb" {
		t.Fatalf("Target.Health 应是 kaggle-b 的直探健康: %+v", plan.Target.Health)
	}
}

// writeKindExecutor 写一份指定 kind 的最小 executor 策略（直连端口取自健康
// 服务器 URL 端口）。
func writeKindExecutor(t *testing.T, dir, name, kind, healthURL, token, leasePath string) {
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
		"version": 1, "name": name, "kind": kind,
		"token_file": token, "lease_file": leasePath,
		"listen": map[string]any{"backend": port, "relay": 18882},
	})
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
