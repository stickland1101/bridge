package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

func readDecisionLog(t *testing.T, tasks string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(tasks), "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("读取 dispatch-decision.log 失败: %v", err)
	}
	return string(raw)
}

func assertDecisionFailureCodes(t *testing.T, raw string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, "stage=") || !strings.Contains(line, "outcome=") || !strings.Contains(line, "error_code=") {
			t.Fatalf("决策日志缺少结构化字段: %s", line)
		}
		if decisionFailureOutcome(fieldValue(line, "outcome")) {
			code := fieldValue(line, "error_code")
			if code == "" || code == "-" {
				t.Fatalf("失败决策必须带非空 error_code: %s", line)
			}
		}
	}
}

func fieldValue(line, key string) string {
	prefix := key + "="
	for _, f := range strings.Fields(line) {
		if strings.HasPrefix(f, prefix) {
			return strings.TrimPrefix(f, prefix)
		}
	}
	return ""
}

func TestEarlySpawnFailureWritesDispatchDecisionLog(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks.jsonl")
	f := &acpFlags{tasksFlag: tasks, traceFlag: "t-dec-early", adapter: "/remote/pi", cwd: "/work/x"}
	recordEarlySpawnFailure(f, nil, "config_load_failed", 1, errors.New("加载配置 /missing/backends.json: boom"))
	raw := readDecisionLog(t, tasks)
	for _, want := range []string{
		"trace=t-dec-early", "stage=spawn", "outcome=fail", "error_code=config_load_failed",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("早期门决策日志缺少 %q: %s", want, raw)
		}
	}
	assertDecisionFailureCodes(t, raw)
}

func TestRunnerDecisionLogsStagesAndFailureCodes(t *testing.T) {
	r, tasks := testRunner(t, nil)
	r.handleStepError(stepTarget("agent"), errors.New("push boom"), "sync_failed", 0, 2, pushStep)
	r.handleStepError(stepTarget("agent"), errors.New("caps unavailable"), "capability_unavailable", 0, 2, capabilityStep)
	raw := readDecisionLog(t, tasks)
	if !strings.Contains(raw, "stage=sync outcome=next error_code=sync_failed") {
		t.Fatalf("sync 阶段失败决策未结构化落盘: %s", raw)
	}
	if !strings.Contains(raw, "stage=capability outcome=next error_code=capability_unavailable") {
		t.Fatalf("capability 阶段失败决策未结构化落盘: %s", raw)
	}
	assertDecisionFailureCodes(t, raw)
}

func TestEndAttemptAndSessionFailureAlwaysCarryErrorCode(t *testing.T) {
	r, tasks := testRunner(t, nil)
	r.endAttempt(3, "boom", "")
	recs := readTaskPhases(t, tasks)
	if code := toStr(recs[1]["error_code"]); code == "" || code == "-" {
		t.Fatalf("空码失败落账应收敛为非空稳定码: %+v", recs[1])
	}

	// 会话异常退出但 Result 未带分类码：任务记录与决策日志都不能空码。
	r2, tasks2 := testRunner(t, nil)
	s := r2.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 9}, 0, twoTargets())
	if s.action != stepExit || s.code != 9 {
		t.Fatalf("action/code = %v/%d, want stepExit/9", s.action, s.code)
	}
	recs2 := readTaskPhases(t, tasks2)
	code2 := toStr(recs2[1]["error_code"])
	if code2 == "" || code2 == "-" {
		t.Fatalf("异常退出记录应带非空稳定码: %+v", recs2[1])
	}
	raw2 := readDecisionLog(t, tasks2)
	if !strings.Contains(raw2, "outcome=exit") || !strings.Contains(raw2, "error_code="+code2) {
		t.Fatalf("异常退出决策应带与任务记录一致的码 %s: %s", code2, raw2)
	}
	assertDecisionFailureCodes(t, raw2)
}

func TestCheckoutAndSyncDecisionsArePersisted(t *testing.T) {
	// checkout：就绪与隔离都写结构化决策，隔离分支带 checkout_not_ready。
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/ready-log"
	st := checkoutGateState(t)
	tasks := filepath.Join(t.TempDir(), "tasks.jsonl")
	r := checkoutGateRunner(t, local, remote, st)
	r.cfg.tasksPath = tasks
	r.decision = openDispatchDecisionLog(tasks, r.cfg.trace)
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\norigin=https://example.test/bridge.git\n",
		reachable: true,
	}
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("就绪租约应放行: %v", err)
	}
	bad := &checkoutGateClient{probeOut: "exists=1\nentries=1\n"}
	if err := r.ensureCheckoutReady(context.Background(), bad, "colab-b", remote); !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("损坏租约应隔离: %v", err)
	}
	raw := readDecisionLog(t, tasks)
	if !strings.Contains(raw, "stage=checkout outcome=ok") {
		t.Fatalf("checkout 就绪决策未记录: %s", raw)
	}
	if !strings.Contains(raw, "stage=checkout outcome=quarantine error_code=checkout_not_ready") {
		t.Fatalf("checkout 隔离决策未带码: %s", raw)
	}

	// sync：push 模式成功决策记录 start/ok。
	syncDir := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	syncRemote := "/work/sync-log"
	syncTasks := filepath.Join(t.TempDir(), "tasks.jsonl")
	sr := &acpRunner{
		f:   &acpFlags{syncMode: "push", syncMaxMB: 64},
		cfg: &acpConfig{localCwd: syncDir, remoteCwd: syncRemote, trace: "t-dec-sync", tasksPath: syncTasks},
	}
	sr.decision = openDispatchDecisionLog(syncTasks, sr.cfg.trace)
	sf := &fakeWorkspaceClient{
		files:   map[string][]byte{},
		execOut: "go.mod\n.bridge-workspace-manifest.json\n",
	}
	if err := sr.maybePushWorkspace(context.Background(), sf); err != nil {
		t.Fatalf("sync push 失败: %v", err)
	}
	if sf.pushed != 1 {
		t.Fatalf("应推送 1 次，实际 %d", sf.pushed)
	}
	sraw := readDecisionLog(t, syncTasks)
	if !strings.Contains(sraw, "stage=sync outcome=start") || !strings.Contains(sraw, "stage=sync outcome=ok") {
		t.Fatalf("sync 决策未记录 start/ok: %s", sraw)
	}
	assertDecisionFailureCodes(t, raw)
	assertDecisionFailureCodes(t, sraw)

	// 失败 sync 决策（不可读文件）必须带码，且不是 "-"。
	unreadable := filepath.Join(t.TempDir(), "missing-source")
	failTasks := filepath.Join(t.TempDir(), "tasks.jsonl")
	fr := &acpRunner{
		f:   &acpFlags{syncMode: "push", syncMaxMB: 64},
		cfg: &acpConfig{localCwd: unreadable, remoteCwd: "/work/missing", trace: "t-dec-sync-fail", tasksPath: failTasks},
	}
	fr.decision = openDispatchDecisionLog(failTasks, fr.cfg.trace)
	ff := &fakeWorkspaceClient{
		stat:    client.StatResp{Exists: true, IsDir: true, Entries: 1},
		files:   map[string][]byte{},
		execOut: "go.mod\n",
	}
	if err := fr.maybePushWorkspace(context.Background(), ff); err != nil {
		t.Fatalf("source 缺失按 skip 处理，不应报错: %v", err)
	}
	fraw := readDecisionLog(t, failTasks)
	if !strings.Contains(fraw, "stage=sync outcome=skip") {
		t.Fatalf("source 缺失应记录 sync skip 决策: %s", fraw)
	}
	assertDecisionFailureCodes(t, fraw)
}
