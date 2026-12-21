package main

// FAIL_TO_PASS: mechanism E observability for acp-remote subprocess stderr.
//
// 目标：
//  1. adapter/本地回退子进程写到 stderr 的内容必须进入任务记录（脱敏、限长）；
//  2. 非 0 退出/Initialize 失败等终局必须带可机读 error_code 分类
//     （model_503 / path_env / adapter_exited 等），不能只有空 error_code。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/sessionclient"
)

func stderrLocalAdapter(t *testing.T, msg string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "adapter-stderr.sh")
	script := "#!/bin/sh\ncat >&2 <<'EOF'\n" + msg + "\nEOF\nexit " + itoa(code) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func lastEndRecord(t *testing.T, path string) map[string]any {
	t.Helper()
	recs := readTaskPhases(t, path)
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i]["phase"] == "end" {
			return recs[i]
		}
	}
	t.Fatalf("没有 end 任务记录: %+v", recs)
	return nil
}

func TestNonZeroExitTaskRecordHasErrorCodeAndSanitizedStderr(t *testing.T) {
	r, tasksFile := testRunner(t, nil)
	secret := "sk-live-super-secret-token"
	longTail := strings.Repeat("x", 6000) + "\nHTTP 503 model overloaded\nANTHROPIC_AUTH_TOKEN=" + secret
	if _, err := r.errTail.Write([]byte(longTail)); err != nil {
		t.Fatal(err)
	}
	s := r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 1}, 0, twoTargets())
	if s.action != stepExit || s.code != 1 {
		t.Fatalf("action/code = %v/%d, want stepExit/1", s.action, s.code)
	}
	rec := lastEndRecord(t, tasksFile)
	if got, _ := rec["error_code"].(string); got != "model_503" {
		t.Fatalf("error_code = %q, want model_503; record=%v", got, rec)
	}
	tail, _ := rec["stderr_tail"].(string)
	if !strings.Contains(tail, "HTTP 503 model overloaded") {
		t.Fatalf("stderr_tail 未捕获 adapter stderr: %q", tail)
	}
	if strings.Contains(tail, secret) {
		t.Fatalf("stderr_tail 泄露明文密钥: %q", tail)
	}
	if !strings.Contains(tail, "<redacted>") {
		t.Fatalf("stderr_tail 应保留脱敏标记: %q", tail)
	}
	if len(tail) > 4096 {
		t.Fatalf("stderr_tail 未限长: len=%d", len(tail))
	}
	raw, _ := json.Marshal(rec)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("任务记录 JSON 泄露明文密钥: %s", raw)
	}
}

func TestLocalFallbackCapturesStderrAndClassifiesPathEnv(t *testing.T) {
	script := stderrLocalAdapter(t, "env: node: No such file or directory", 7)
	f := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: script}
	r, tasksFile := testRunner(t, f)
	s := r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "dial fail", ErrorCode: "dial", NeverConnected: true, Fallback: true,
	}, 0, twoTargets()[:1])
	if s.action != stepExit || s.code != 7 {
		t.Fatalf("action/code = %v/%d, want stepExit/7", s.action, s.code)
	}
	rec := lastEndRecord(t, tasksFile)
	if got, _ := rec["error_code"].(string); got != "path_env" {
		t.Fatalf("error_code = %q, want path_env; record=%v", got, rec)
	}
	tail, _ := rec["stderr_tail"].(string)
	if !strings.Contains(tail, "env: node: No such file or directory") {
		t.Fatalf("本地回退 stderr 未进入任务记录: %q", tail)
	}
}

func TestLocalFallbackLaunchFailureRecordsPathEnvCode(t *testing.T) {
	f := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: "/nonexistent/local-adapter"}
	r, tasksFile := testRunner(t, f)
	s := r.handleStepError(stepTarget("agent"), os.ErrNotExist, "sync_failed", 0, 1, pushStep)
	if s.action != stepExit || s.code != 1 {
		t.Fatalf("action/code = %v/%d, want stepExit/1", s.action, s.code)
	}
	rec := lastEndRecord(t, tasksFile)
	if got, _ := rec["error_code"].(string); got != "path_env" {
		t.Fatalf("error_code = %q, want path_env; record=%v", got, rec)
	}
}
