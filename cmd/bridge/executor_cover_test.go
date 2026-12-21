package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/executor"
)

// executorTestSetup 建一个含 agent（常驻）与 colab 策略的目录，返回目录与
// 两个策略的 token/lease 文件路径。
func executorTestSetup(t *testing.T) (dir, agentToken, colabToken, leaseFile string) {
	t.Helper()
	dir = t.TempDir()
	agentToken = filepath.Join(dir, "agent.token")
	colabToken = filepath.Join(dir, "colab.token")
	leaseFile = filepath.Join(dir, "lease") // 注意：不能叫 *.json，否则 LoadDir 会把它当策略读
	for _, p := range []string{agentToken, colabToken} {
		if err := os.WriteFile(p, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(leaseFile, []byte(`{"id":"lease-1","status":"active"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := map[string]any{
		"version": 1, "name": "agent", "token_file": agentToken,
		"listen":         map[string]any{"backend": 19001, "relay": 8780},
		"max_concurrent": 4, "roots": []string{"/work"},
		"sessions": map[string]any{"max": 4, "idle": "40m"},
	}
	colab := map[string]any{
		"version": 1, "name": "colab", "kind": "colab", "token_file": colabToken,
		"lease_file": leaseFile, "tunnel": "wss://relay.example/v1/tunnel/register",
		"listen":         map[string]any{"backend": 19002, "relay": 8781},
		"max_concurrent": 2, "roots": []string{"/work", "/tmp"},
		"sched": map[string]any{"enabled": true},
	}
	for name, pol := range map[string]any{"agent": agent, "colab": colab} {
		raw, _ := json.Marshal(pol)
		if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BRIDGE_EXECUTORS", dir)
	t.Setenv("BRIDGE_EXECUTOR_STATE", filepath.Join(dir, "state.json"))
	return dir, agentToken, colabToken, leaseFile
}

func executorOpts(t *testing.T) executor.Options {
	t.Helper()
	dir := t.TempDir()
	return executor.Options{
		BackendsPath: filepath.Join(dir, "backends.json"),
		SchedPath:    filepath.Join(dir, "sched.json"),
		StatePath:    filepath.Join(dir, "state.json"),
	}
}

func TestLoadPolicies(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	pols, err := loadPolicies(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pols) != 2 || pols[0].Name != "agent" || pols[1].Name != "colab" {
		t.Fatalf("应读出 2 份策略（按名排序）: %+v", pols)
	}
	one, err := loadPolicies(dir, "agent")
	if err != nil || len(one) != 1 || one[0].Name != "agent" {
		t.Fatalf("-name 应只读一份: %+v err=%v", one, err)
	}
	if _, err := loadPolicies(dir, "missing"); err == nil {
		t.Fatalf("不存在的策略名应报错")
	}
	empty := t.TempDir()
	if _, err := loadPolicies(empty, ""); err == nil {
		t.Fatalf("空目录应报错")
	}
}

func TestKindLabel(t *testing.T) {
	if kindLabel(executor.Policy{Kind: "colab"}) != "colab" {
		t.Fatalf("colab 应标 colab")
	}
	if kindLabel(executor.Policy{}) != "常驻" {
		t.Fatalf("默认应标 常驻")
	}
}

func TestPrintExecutorList(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	pols, err := loadPolicies(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	opts := executorOpts(t)
	// 配置文件尚不存在：应报漂移（待创建），不是错误。
	out := captureStdout(t, func() { printExecutorList(pols, opts, false) })
	for _, want := range []string{"agent", "colab", "漂移"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list 输出缺少 %q:\n%s", want, out)
		}
	}
	// 配置文件损坏：比对失败，状态应为“未知”。
	if err := os.WriteFile(opts.BackendsPath, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { printExecutorList(pols, opts, false) })
	if !strings.Contains(out, "未知") {
		t.Fatalf("配置损坏时 list 应报未知:\n%s", out)
	}
	if err := os.Remove(opts.BackendsPath); err != nil {
		t.Fatal(err)
	}
	jout := captureStdout(t, func() { printExecutorList(pols, opts, true) })
	if !strings.Contains(jout, `"executors"`) || !strings.Contains(jout, `"drift"`) {
		t.Fatalf("list JSON 输出不对:\n%s", jout)
	}

	// 同步一次后应显示“已同步”。
	if _, err := executor.Apply(pols, opts); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { printExecutorList(pols, opts, false) })
	if !strings.Contains(out, "已同步") {
		t.Fatalf("同步后应显示已同步:\n%s", out)
	}
}

func TestPrintExecutorShow(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	pols, err := loadPolicies(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	opts := executorOpts(t)
	var agent, colab executor.Policy
	for _, p := range pols {
		if p.Name == "agent" {
			agent = p
		} else {
			colab = p
		}
	}
	out := captureStdout(t, func() { printExecutorShow(agent, opts) })
	for _, want := range []string{"agent", "类型", "常驻", "后端", "http://127.0.0.1:19001", "relay", "密钥", "根目录", "/work", "会话", "max=4", "启动", "bridge relay", "待同步"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show(agent) 输出缺少 %q:\n%s", want, out)
		}
	}
	// backends 文件损坏时比对失败，应报“无法比对”。
	if err := os.WriteFile(opts.BackendsPath, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { printExecutorShow(agent, opts) })
	if !strings.Contains(out, "无法比对") {
		t.Fatalf("配置损坏时 show 应报无法比对:\n%s", out)
	}
	if err := os.Remove(opts.BackendsPath); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { printExecutorShow(colab, opts) })
	for _, want := range []string{"colab", "租约", "隧道", "调度", "待同步"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show(colab) 输出缺少 %q:\n%s", want, out)
		}
	}

	if _, err := executor.Apply(pols, opts); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { printExecutorShow(agent, opts) })
	if !strings.Contains(out, "已同步") {
		t.Fatalf("同步后 show 应报已同步:\n%s", out)
	}
}

func TestPrintApplyResults(t *testing.T) {
	results := []executor.Result{
		{Name: "agent", Changed: true, Changes: []executor.Change{{Target: "backends", Detail: "新增后端"}}},
		{Name: "colab", Changed: false},
	}
	out := captureStdout(t, func() { printApplyResults(results, false, false) })
	for _, want := range []string{"agent", "已更新", "backends: 新增后端", "colab", "无变化"} {
		if !strings.Contains(out, want) {
			t.Fatalf("apply 文本输出缺少 %q:\n%s", want, out)
		}
	}
	out = captureStdout(t, func() { printApplyResults(results, true, false) })
	if !strings.Contains(out, "将更新") || strings.Contains(out, "无变化") {
		t.Fatalf("dry-run 输出不对:\n%s", out)
	}
	out = captureStdout(t, func() { printApplyResults(results, false, true) })
	if !strings.Contains(out, `"dry_run"`) || !strings.Contains(out, `"results"`) {
		t.Fatalf("apply JSON 输出不对:\n%s", out)
	}
	unchanged := []executor.Result{{Name: "agent", Changed: false}}
	out = captureStdout(t, func() { printApplyResults(unchanged, true, false) })
	if !strings.Contains(out, "配置与策略一致") {
		t.Fatalf("dry-run 全无变化时应报一致:\n%s", out)
	}
}

func TestCmdExecutorLs(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	opts := executorOpts(t)
	out := captureStdout(t, func() {
		cmdExecutor([]string{"ls", "-dir", dir, "-config", opts.BackendsPath, "-sched", opts.SchedPath})
	})
	for _, want := range []string{"agent", "colab"} {
		if !strings.Contains(out, want) {
			t.Fatalf("executor ls 输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestCmdExecutorShow(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	opts := executorOpts(t)
	out := captureStdout(t, func() {
		cmdExecutor([]string{"show", "-dir", dir, "-name", "agent", "-config", opts.BackendsPath, "-sched", opts.SchedPath})
	})
	for _, want := range []string{"agent", "类型", "后端"} {
		if !strings.Contains(out, want) {
			t.Fatalf("executor show 输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestCmdExecutorApplyDryRun(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	opts := executorOpts(t)
	out := captureStdout(t, func() {
		cmdExecutor([]string{"apply", "-dir", dir, "-config", opts.BackendsPath, "-sched", opts.SchedPath, "-dry-run"})
	})
	if !strings.Contains(out, "将更新") {
		t.Fatalf("executor apply -dry-run 应报将更新:\n%s", out)
	}
	if _, err := os.Stat(opts.BackendsPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run 不应写文件")
	}
}

func TestCmdExecutorCheck(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	opts := executorOpts(t)
	pols, err := loadPolicies(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Apply(pols, opts); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		cmdExecutor([]string{"check", "-dir", dir, "-config", opts.BackendsPath, "-sched", opts.SchedPath})
	})
	if !strings.Contains(out, "配置与策略一致") {
		t.Fatalf("同步后 check 应报一致:\n%s", out)
	}
	jout := captureStdout(t, func() {
		cmdExecutor([]string{"check", "-dir", dir, "-config", opts.BackendsPath, "-sched", opts.SchedPath, "-json"})
	})
	if !strings.Contains(jout, `"ok":true`) || !strings.Contains(jout, `"drift":`) {
		t.Fatalf("check -json 输出不对:\n%s", jout)
	}
}

func TestCmdExecutorRelayPrint(t *testing.T) {
	dir, _, _, _ := executorTestSetup(t)
	opts := executorOpts(t)
	out := captureStdout(t, func() {
		cmdExecutor([]string{"relay", "-dir", dir, "-name", "agent", "-print", "-config", opts.BackendsPath, "-sched", opts.SchedPath})
	})
	// SourceDir 已设置时 RelayArgsFor 走 -policy-dir 形式。
	for _, want := range []string{"relay", "-listen", "127.0.0.1:8780", "-policy-dir", "-policy-relay-port 8780"} {
		if !strings.Contains(out, want) {
			t.Fatalf("executor relay -print 输出缺少 %q:\n%s", want, out)
		}
	}
}
