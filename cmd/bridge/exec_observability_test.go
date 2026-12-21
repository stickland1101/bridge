package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tasklog"
)

// TestExecTaskRecordsFailureObservability 覆盖 bridge exec 任务记录缺口：
// 非 0 退出必须落稳定 error_code，stderr 尾部走 tasklog 统一脱敏/限长；
// 退出码为 0 但 stderr 有内容时也保留尾部，供“静默失败”排障。
func TestExecTaskRecordsFailureObservability(t *testing.T) {
	tl := filepath.Join(t.TempDir(), "tasks.jsonl")
	s := &execSession{
		f:       execFlags{tasks: tl, trace: "obs-1", agent: "pi", argv: []string{"/bin/sh"}},
		ctx:     nil,
		tlPath:  tl,
		traceID: "obs-1",
		rec: tasklog.Record{
			Trace: "obs-1", Kind: "exec", Backend: "local", Mode: "local",
			StartedAt: tasklog.NowMS(),
		},
	}
	const secret = "sk-observability-secret-value-0123456789"
	s.endTask(1, "", remoteStats{
		PID:        42,
		StderrTail: "upstream model 503 service unavailable\nOPENAI_API_KEY=" + secret + "\n",
	}, time.Second)
	s.endTask(0, "", remoteStats{
		PID:        43,
		StderrTail: "warning: only on stderr\n",
	}, time.Second)

	recs, err := tasklog.Read(tl, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 { // 同一 trace 按 merge 规则只保留一条
		t.Fatalf("want 1 merged record, got %d: %+v", len(recs), recs)
	}
	rec := recs[0]
	if rec.ErrorCode != "" || rec.ExitCode != 0 {
		t.Fatalf("final zero-exit record should not keep prior failure code: %+v", rec)
	}
	if !strings.Contains(rec.StderrTail, "only on stderr") {
		t.Fatalf("zero-exit stderr tail lost: %+v", rec)
	}

	// 另跑一次非 0 失败，确认 error_code/脱敏/限长。
	tl2 := filepath.Join(t.TempDir(), "tasks2.jsonl")
	s2 := &execSession{
		f:       execFlags{tasks: tl2, trace: "obs-2", argv: []string{"/bin/sh"}},
		tlPath:  tl2,
		traceID: "obs-2",
		rec: tasklog.Record{
			Trace: "obs-2", Kind: "exec", Backend: "local", Mode: "local",
			StartedAt: tasklog.NowMS(),
		},
	}
	long := strings.Repeat("x", 9000) + "\nmodel 503 service unavailable\nOPENAI_API_KEY=" + secret + "\n"
	s2.endTask(1, "", remoteStats{StderrTail: long}, time.Second)
	recs2, err := tasklog.Read(tl2, 0)
	if err != nil || len(recs2) != 1 {
		t.Fatalf("read failed: %v recs=%+v", err, recs2)
	}
	r2 := recs2[0]
	if r2.ErrorCode != "model_503" {
		t.Fatalf("error_code=%q want model_503 (%+v)", r2.ErrorCode, r2)
	}
	if len(r2.StderrTail) > 4096 {
		t.Fatalf("stderr_tail not bounded: %d", len(r2.StderrTail))
	}
	if !strings.Contains(r2.StderrTail, "OPENAI_API_KEY=<redacted>") {
		t.Fatalf("stderr_tail not redacted: %q", r2.StderrTail)
	}
	raw, _ := os.ReadFile(tl2)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret leaked into tasks jsonl: %s", raw)
	}
	var decoded tasklog.Record
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ErrorCode != "model_503" {
		t.Fatalf("decoded error_code=%q", decoded.ErrorCode)
	}
}

func TestRunLocalExecObservedCapturesStderr(t *testing.T) {
	code, st := runLocalExecObserved(context.Background(), []string{"/bin/sh", "-c",
		"printf '%s\\n' 'model 503 service unavailable' >&2; exit 3"}, t.TempDir(), 10, "obs-local")
	if code != 3 {
		t.Fatalf("code=%d want 3", code)
	}
	if !strings.Contains(st.StderrTail, "model 503 service unavailable") {
		t.Fatalf("stderr tail=%q", st.StderrTail)
	}
}
