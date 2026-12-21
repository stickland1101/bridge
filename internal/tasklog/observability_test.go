package tasklog

import (
	"strings"
	"testing"
)

func TestAppendSanitizesAndBoundsDiagnostics(t *testing.T) {
	path := t.TempDir() + "/tasks.jsonl"
	secret := "sk-tasklog-secret-value"
	rec := Record{
		Phase: "end", Trace: "t-obs", ExitCode: 1, ErrorCode: "adapter_exited",
		Error:      "spawn failed ANTHROPIC_AUTH_TOKEN=" + secret,
		StderrTail: "PASSWORD=" + secret + "\n" + strings.Repeat("z", 6000) + "\nHTTP 503 model overloaded",
	}
	if err := Append(path, rec); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("read: %+v %v", got, err)
	}
	r := got[0]
	if strings.Contains(r.Error, secret) || strings.Contains(r.StderrTail, secret) {
		t.Fatalf("tasklog 泄露密钥: %+v", r)
	}
	if !strings.Contains(r.StderrTail, "HTTP 503 model overloaded") {
		t.Fatalf("stderr_tail 丢失诊断文本: %q", r.StderrTail)
	}
	if len(r.StderrTail) > 4096 {
		t.Fatalf("stderr_tail 未限长: %d", len(r.StderrTail))
	}
}
