package preflight

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

func residentBackendRow(srvURL string) []map[string]any {
	return []map[string]any{
		{"name": "prized", "url": srvURL, "kind": "resident", "provider": "prized", "priority": 100,
			"session": true, "exec": true, "max_concurrent": 2},
	}
}

func TestResidentChooseHealthyViaRelay(t *testing.T) {
	srv := healthServer(t, client.Health{OK: true, Name: "prized", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2, Load1: 0.5, CPU: 4, MemAvailMB: 8192})
	rt := loadRouter(t, backends(t, residentBackendRow(srv.URL)))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi", EstMB: 200})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "prized" {
		t.Fatalf("resident 健康应选中：%+v rejected=%s", plan.Target, plan.RejectedText())
	}
	if !strings.Contains(plan.Target.Reason, "resident ready") {
		t.Fatalf("目标原因应可读：%q", plan.Target.Reason)
	}
}

func TestResidentUnhealthyReasonSanitized(t *testing.T) {
	srv := healthServerStatus(t, http.StatusServiceUnavailable)
	rt := loadRouter(t, backends(t, residentBackendRow(srv.URL)))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("503 的 resident 不应选中")
	}
	reason := plan.Rejected["prized"]
	if !strings.Contains(reason, "resident unhealthy") || !strings.Contains(reason, "503") {
		t.Fatalf("原因应归一化且带状态码：%q", reason)
	}
	if strings.Contains(reason, "empty backend") || strings.Contains(reason, "dial tcp") {
		t.Fatalf("原因不应裸露原始探活错误：%q", reason)
	}
}

func TestResidentRefusedReasonSanitized(t *testing.T) {
	rt := loadRouter(t, backends(t, residentBackendRow("http://127.0.0.1:1")))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	reason := plan.Rejected["prized"]
	if !strings.Contains(reason, "resident unhealthy") {
		t.Fatalf("拒连原因应归一化：%q", reason)
	}
	if strings.Contains(reason, "dial tcp") || strings.Contains(reason, "connection refused") {
		t.Fatalf("原因不应裸露拨号细节：%q", reason)
	}
}

func TestResidentDrainBlocksNewSessions(t *testing.T) {
	srv := healthServer(t, client.Health{OK: true, Name: "prized", Session: true, MaxJobs: 2, MaxSessions: 2})
	rt := loadRouter(t, backends(t, residentBackendRow(srv.URL)))
	control := filepath.Join(t.TempDir(), "colab-control.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "backends": map[string]any{
		"prized": map[string]any{"drain_until": time.Now().Add(10 * time.Minute).Unix(), "reason": "offboard"},
	}})
	if err := os.WriteFile(control, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := testManager(t, nil, "", control)
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("排空中 resident 不应接新会话")
	}
	if !strings.Contains(plan.Rejected["prized"], "resident drain") {
		t.Fatalf("原因应指出排空：%q", plan.Rejected["prized"])
	}
}

func TestResidentSaturatedReason(t *testing.T) {
	srv := healthServer(t, client.Health{OK: true, Name: "prized", Session: true,
		MaxJobs: 2, Sessions: 2, MaxSessions: 2})
	rt := loadRouter(t, backends(t, residentBackendRow(srv.URL)))
	mgr := testManager(t, nil, "", "")
	plan, err := Choose(context.Background(), rt, mgr, Options{NeedSession: true, Agent: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatal("槽位满的 resident 不应选中")
	}
	reason := plan.Rejected["prized"]
	if !strings.Contains(reason, "saturated") || !strings.Contains(reason, "resident") {
		t.Fatalf("原因应指明 resident 槽位：%q", reason)
	}
}
