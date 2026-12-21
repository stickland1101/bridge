package preflight

// ROOTFIX-L2 回归：动态 colab 后端枚举 + 死亡信号停绑。
//
// 背景：账号从 4 个涨到 6 个（colab-e/19006、colab-f/19007）后，bridge 不该
// 要求有人在 backends.json 里给每个 colab-* 手写条目——池准入与 preflight 的
// 候选应完全由 colab-lease.json 的租约视图 + executors/*.json 的 (name, 端口)
// 动态枚举出来。共享端口的租约（primary 与通用 colab 共用 19002）仍按
// leaseDirectURL 的规则跳过直连，不能因为动态枚举把 19002 的探活结果当成
// 某个租约的直探结果。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/sched"
)

// countingHealthServer 记录被探活次数（用来证明死掉/共享端口的租约没有被直连探测）。
func countingHealthServer(t *testing.T, h client.Health, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// poolMgr 读显式租约文件，并隔离死亡标记路径。
func poolMgr(t *testing.T, leasePath string) *sched.Manager {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(dir, "executor-dead.json"))
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFrom(leasePath,
		filepath.Join(dir, "colab-control.json"), filepath.Join(dir, "colab-health.json"))
	mgr.Colab.DeadPath = filepath.Join(dir, "executor-dead.json")
	return mgr
}

func writeLeases(t *testing.T, rows ...map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "colab-lease.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "leases": rows})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func leaseRow(name, id, role string, ttl time.Duration) map[string]any {
	return map[string]any{
		"backend": name, "id": id, "status": "active", "role": role,
		"expires_at": time.Now().Add(ttl).Unix(),
	}
}

// writeExecutorOnPort 写一份 executor 策略；port 显式给出（共享端口用例）。
func writeExecutorOnPort(t *testing.T, dir, name string, port int, token, leasePath string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"version": 1, "name": name, "kind": "colab",
		"token_file": token, "lease_file": leasePath,
		"listen": map[string]any{"backend": port, "relay": 18881},
	})
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func portOf(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func colabHealth(name, leaseID string, sessions int) client.Health {
	return client.Health{OK: true, Name: name, Session: true,
		Sessions: int64(sessions), MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 11000,
		Load1: 0.2, CPU: 2, RuntimeKind: "colab", RuntimeID: leaseID,
		LeaseStatus: "active", LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()}
}

// 新增 colab-e 只需租约 + executor 文件：backends.json 里没有 colab-e 条目，
// 池准入仍自动纳入并选中它（同一份 backends.json 只留通用 colab 入口）。
func TestChoosePoolEnrollsNewBackendWithoutBackendsEntry(t *testing.T) {
	eSrv := healthServer(t, colabHealth("colab-e", "lease-e", 0))
	// 通用 colab 行的采样地址（池路径赢出后不会被用到，但配置里必须有一个入口）。
	gSrv := healthServer(t, colabHealth("colab", "lease-generic", 8))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := writeLeases(t,
		leaseRow("colab-e", "lease-e", "pool", 2*time.Hour),
		leaseRow("colab", "lease-generic", "active", 2*time.Hour),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-e", eSrv.URL, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": gSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
	})
	// 断言前提：backends.json 里确实没有 colab-e 条目。
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "colab-e") {
		t.Fatalf("测试前提不成立：backends.json 不应包含 colab-e\n%s", raw)
	}

	mgr := poolMgr(t, leasePath)
	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("新 backend 应自动入池并被选中，rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "colab-e" {
		t.Fatalf("应选中动态枚举出的 colab-e，实际 %q（reason=%s）",
			plan.Target.Lease.Backend, plan.Target.Reason)
	}
	if plan.Target.Health.RuntimeID != "lease-e" {
		t.Fatalf("Target.Health 应是 colab-e 的直探结果：%+v", plan.Target.Health)
	}
}

// 共享端口（primary 与通用 colab 同用 19002）按现有 leaseDirectURL 规则跳过
// 直连；同池里独立端口的 colab-e 正常入池并被选中。两种形态共存不回归。
func TestChoosePoolSharedPortStillSkippedIndependentPortEnrolled(t *testing.T) {
	var sharedHits, eHits atomic.Int64
	sharedSrv := countingHealthServer(t, colabHealth("colab", "lease-generic", 9), &sharedHits)
	eSrv := countingHealthServer(t, colabHealth("colab-e", "lease-e", 0), &eHits)

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := writeLeases(t,
		leaseRow("colab", "lease-generic", "active", 2*time.Hour),
		leaseRow("colab-a", "lease-a", "pool", 2*time.Hour),
		leaseRow("colab-e", "lease-e", "pool", 2*time.Hour),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedPort := portOf(t, sharedSrv.URL)
	// colab 与 colab-a 共用 19002（迁移前的真实形态）。
	writeExecutorOnPort(t, execDir, "colab", sharedPort, token, leasePath)
	writeExecutorOnPort(t, execDir, "colab-a", sharedPort, token, leasePath)
	// colab-e 是 L1 迁移后分配的独立端口。
	writePoolExecutor(t, execDir, "colab-e", eSrv.URL, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": sharedSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
	})
	mgr := poolMgr(t, leasePath)
	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("独立端口租约应入池，rejected=%s", plan.RejectedText())
	}
	if plan.Target.Lease.Backend != "colab-e" {
		t.Fatalf("应选中独立端口的 colab-e，实际 %+v", plan.Target.Lease)
	}
	if n := eHits.Load(); n == 0 {
		t.Fatal("colab-e 应被直探过")
	}
	if n := sharedHits.Load(); n != 0 {
		// 共享端口的健康只应由 router 的普通探活（走 /v1/health）打一次，
		// 但绝不能按租约直探两次（colab 与 colab-a 各一次）。这里只断言
		// 池路径没有把共享端口当成任意一家的直连地址重复探测。
		if n > 1 {
			t.Fatalf("共享端口被重复直探 %d 次（应按 leaseDirectURL 规则跳过）", n)
		}
	}
}

// relay 判死的执行端不再探活（省掉 4 秒超时）、不再入池；全部判死时立刻
// 给出可解释的拒绝，而不是等健康探测超时。
func TestChoosePoolSkipsDeadLease(t *testing.T) {
	var deadHits atomic.Int64
	bSrv := healthServer(t, colabHealth("colab-b", "lease-b", 0))
	deadSrv := countingHealthServer(t, colabHealth("colab-e", "lease-e", 0), &deadHits)

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := writeLeases(t,
		leaseRow("colab-b", "lease-b", "pool", 2*time.Hour),
		leaseRow("colab-e", "lease-e", "pool", 2*time.Hour),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-b", bSrv.URL, token, leasePath)
	writePoolExecutor(t, execDir, "colab-e", deadSrv.URL, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": bSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
	})
	mgr := poolMgr(t, leasePath)
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "executor-events.jsonl"),
		MirrorPath: "", DeadPath: mgr.Colab.DeadPath,
	})
	if err := rep.MarkDead("colab-e", time.Now(), "abnormal: 1006 abnormal closure", time.Minute); err != nil {
		t.Fatal(err)
	}

	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Lease.Backend != "colab-b" {
		t.Fatalf("应跳过判死的 colab-e 选 colab-b：%+v rejected=%s", plan.Target, plan.RejectedText())
	}
	if n := deadHits.Load(); n != 0 {
		t.Fatalf("判死的租约不应再被直探（探了 %d 次，会白等超时）", n)
	}

	// 两台都判死：立刻拒绝，原因里能看出是死亡信号而不是普通不健康。
	if err := rep.MarkDead("colab-b", time.Now(), "abnormal: unexpected EOF", time.Minute); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	plan, err = Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatalf("全部判死时不应有目标：%+v", plan.Target)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("判死后应秒级拒绝，实际耗时 %s（仍在等探活超时？）", elapsed)
	}
	text := plan.RejectedText()
	if !strings.Contains(text, "executor dead") {
		t.Fatalf("拒绝原因应包含 executor dead：%s", text)
	}
	if code := plan.RejectedCode["colab"]; code != sched.WaitReasonBackendUnhealthy {
		t.Fatalf("code=%q，期望 %q", code, sched.WaitReasonBackendUnhealthy)
	}
}

// 通用行的旧名字判死后，热轮转接棒的具名租约仍能入池。修复前 Choose 在
// 池路径之前就按 b.Name=="colab" 的死亡标记整行拒绝，colab-i 永远没机会。
func TestChooseGenericRowRebindsPastOldNameDeadMark(t *testing.T) {
	gSrv := healthServer(t, colabHealth("colab", "1623", 8))
	iSrv := healthServer(t, colabHealth("colab-i", "e61986e5894a", 0))

	dir := t.TempDir()
	execDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leasePath := writeLeases(t,
		map[string]any{"backend": "colab", "id": "1623", "status": "stopped", "role": "active",
			"expires_at": time.Now().Add(-time.Minute).Unix()},
		leaseRow("colab-i", "e61986e5894a", "active", 7*time.Hour),
	)
	token := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	writePoolExecutor(t, execDir, "colab-i", iSrv.URL, token, leasePath)

	cfg := backends(t, []map[string]any{
		{"name": "colab", "url": gSrv.URL, "kind": "colab", "priority": 50,
			"session": true, "exec": true},
	})
	mgr := poolMgr(t, leasePath)
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "executor-events.jsonl"),
		MirrorPath: "", DeadPath: mgr.Colab.DeadPath,
	})
	if err := rep.MarkDead("colab", time.Now(),
		"abnormal: 1006 abnormal closure, unexpected EOF", 5*time.Minute); err != nil {
		t.Fatal(err)
	}

	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: execDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Lease.Backend != "colab-i" {
		t.Fatalf("旧名字判死不应挡住接棒的 colab-i：%+v rejected=%s",
			plan.Target, plan.RejectedText())
	}
}

// 非 colab 的普通后端同样受死亡信号约束：不再只按（可能陈旧的）health 判。
func TestChooseRejectsDeadPlainBackend(t *testing.T) {
	srv := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		MemTotalMB: 12000, MemAvailMB: 11000, CPU: 2, Load1: 0.1})
	cfg := backends(t, []map[string]any{
		{"name": "agent", "url": srv.URL, "priority": 10, "session": true, "exec": true},
	})
	dir := t.TempDir()
	deadPath := filepath.Join(dir, "executor-dead.json")
	t.Setenv("BRIDGE_EXECUTOR_DEAD", deadPath)
	mgr := sched.NewManager(sched.DefaultPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	mgr.Colab = sched.LoadColabRuntimeStateFrom(filepath.Join(dir, "colab-lease.json"),
		filepath.Join(dir, "colab-control.json"), filepath.Join(dir, "colab-health.json"))
	mgr.Colab.DeadPath = deadPath
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "executor-events.jsonl"), MirrorPath: "", DeadPath: deadPath,
	})
	if err := rep.MarkDead("agent", time.Now(), "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	plan, err := Choose(context.Background(), loadRouter(t, cfg), mgr, Options{
		NeedSession: true, Agent: "pi", EstMB: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.OK() {
		t.Fatalf("判死后端不应有目标：%+v", plan.Target)
	}
	if !strings.Contains(plan.Rejected["agent"], "executor dead") {
		t.Fatalf("rejected=%s", plan.RejectedText())
	}
	if plan.RejectedCode["agent"] != sched.WaitReasonBackendUnhealthy {
		t.Fatalf("code=%q", plan.RejectedCode["agent"])
	}
}
