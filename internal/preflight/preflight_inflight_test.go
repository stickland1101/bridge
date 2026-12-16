package preflight

// ROOTFIX-L3FIX2 复现 + 回归：一次派发最多记一笔在途预留。
//
// backends.json 里可以有 7 行 colab kind（colab、colab-a…colab-f，L2 按账号
// 动态枚举写入），每行都走进 colabPoolTarget → ColabAdmissionForPool，改动前
// 每次池准入成功都 ReserveInflight +1，一次 Choose 最多记 7 笔。实测
// colab-inflight.json 呈“每约 5 秒一批 7 条”的形态；槽位门限把这批预留折进
// sessions 之后 adj.Sessions 越过 max_sessions，池准入整池全拒
//（2026-12-02 05:3x：colab-f 真实 sessions=10 / max=58，预留却 49–56 条）。
//
// 预留应以「一次 Choose / 一次派发」为单位，而不是「每个后端行」为单位。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// colabPoolRows 造 7 行 colab kind 的 backends.json（与线上 L2 枚举结果同形）。
func colabPoolRows(healthURL string) []map[string]any {
	names := []string{"colab", "colab-a", "colab-b", "colab-c", "colab-d", "colab-e", "colab-f"}
	rows := make([]map[string]any, 0, len(names))
	for i, n := range names {
		rows = append(rows, map[string]any{
			"name": n, "url": healthURL, "kind": "colab",
			"priority": 50 + i, "session": true, "exec": true,
			"agents": []string{"pi", "claude"},
		})
	}
	return rows
}

func TestChoosePoolReservesAtMostOncePerDispatch(t *testing.T) {
	// 真实会话数很低（10/58），预留数才是唯一的饱和来源。
	live := healthServer(t, client.Health{OK: true, Name: "colab-f", Session: true,
		Sessions: 10, MaxSessions: 58, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-f",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "colab-f", "id": "lease-f", "status": "active",
			"role": "active", "expires_at": time.Now().Add(3 * time.Hour).Unix()},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-f", live.URL, token, leasePath)

	rt := loadRouter(t, backends(t, colabPoolRows(live.URL)))
	mgr := testManager(t, nil, leasePath, filepath.Join(dir, "colab-control.json"))

	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("池准入应通过，rejected=%s", plan.RejectedText())
	}
	now := time.Now()
	got := mgr.Colab.InflightCounts(now)
	total := 0
	for _, n := range got {
		total += n
	}
	if total > 1 {
		t.Fatalf("一次 Choose 最多记一笔在途预留，实际 %d 笔: %+v", total, got)
	}
	if total != 1 {
		t.Fatalf("池准入成功后应记一笔在途预留，实际 %d 笔: %+v", total, got)
	}
	if plan.Target.Inflight == "" {
		t.Fatalf("选中的目标应带着它占用的在途预留句柄: %+v", plan.Target)
	}
	if !strings.HasPrefix(plan.Target.Inflight, plan.Target.Lease.Backend+"/") || got[plan.Target.Lease.Backend] != 1 {
		t.Fatalf("预留句柄应指向实际被占的租约，句柄=%q 计数=%+v",
			plan.Target.Inflight, got)
	}
	// 只有第一个目标带句柄：其余行复用的同一份池决策不能各自再认领一笔。
	carriers := 0
	for _, tg := range plan.Ordered {
		if tg.Inflight != "" {
			carriers++
		}
	}
	if carriers != 1 {
		t.Fatalf("同一笔预留只能由一个目标认领，实际 %d 个", carriers)
	}
}

// 池准入全部被拒时不记预留（拒绝路径不能记账）。
func TestChoosePoolRejectsWithoutReserving(t *testing.T) {
	// 只剩 1 个槽位且保留槽位门限会拒（Sessions 撑满 max）。
	full := healthServer(t, client.Health{OK: true, Name: "colab-f", Session: true,
		Sessions: 58, MaxSessions: 58, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-f",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "colab-f", "id": "lease-f", "status": "active",
			"role": "active", "expires_at": time.Now().Add(3 * time.Hour).Unix()},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-f", full.URL, token, leasePath)

	rt := loadRouter(t, backends(t, colabPoolRows(full.URL)))
	mgr := testManager(t, nil, leasePath, filepath.Join(dir, "colab-control.json"))

	plan, err := Choose(context.Background(), rt, mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatalf("槽位满时不应有可选目标: %+v", plan.Target)
	}
	if got := mgr.Colab.InflightCounts(time.Now()); len(got) != 0 {
		t.Fatalf("拒绝路径不应记在途预留: %+v", got)
	}
}

// 连续 60 次「准入成功→绑定失败」：每次都在同一个 Choose 之后立刻交还预留，
// 槽位门限不能被幻影预留饱和（真实会话数不变）。
func TestChoosePoolRepeatedBindFailureKeepsAdmitting(t *testing.T) {
	live := healthServer(t, client.Health{OK: true, Name: "colab-f", Session: true,
		Sessions: 10, MaxSessions: 26, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: "lease-f",
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(3 * time.Hour).Unix()})

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": []any{
		map[string]any{"backend": "colab-f", "id": "lease-f", "status": "active",
			"role": "active", "expires_at": time.Now().Add(3 * time.Hour).Unix()},
	}})
	if err := os.WriteFile(leasePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-f", live.URL, token, leasePath)

	rt := loadRouter(t, backends(t, colabPoolRows(live.URL)))
	mgr := testManager(t, nil, leasePath, filepath.Join(dir, "colab-control.json"))

	for i := 0; i < 60; i++ {
		plan, err := Choose(context.Background(), rt, mgr, Options{
			NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
		})
		if err != nil {
			t.Fatalf("第 %d 次 Choose: %v", i+1, err)
		}
		if !plan.OK() {
			t.Fatalf("第 %d 次派发被幻影预留挡住（真实 sessions=10/26）: %s",
				i+1, plan.RejectedText())
		}
		// 绑定失败/成功都立即交还本笔预留（acp-remote 的 runTargets 行为）。
		mgr.ReleaseColabInflight(plan.Target.Inflight)
	}
	if got := mgr.Colab.InflightCounts(time.Now()); len(got) != 0 {
		t.Fatalf("全部交还后不应还剩预留: %+v", got)
	}
}
