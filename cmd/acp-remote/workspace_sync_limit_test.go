package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func TestLocalDirSizeSkipsBuildCoreCachesAndKeepsSource(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x", n)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := map[string]int{
		"src/main.go":    120,
		"src/core.go":    40,
		"core/important": 30,
		".gitignore":     12,
	}
	for rel, n := range keep {
		write(rel, n)
	}
	write(".git/objects/pack/big.pack", 9000)
	write("build/app.bin", 9000)
	write(".cache/blob", 9000)
	write("__pycache__/x.pyc", 9000)
	write("sub/core", 9000)
	write("core.1234", 9000)
	write("crash.core", 9000)
	write("ignored.log", 9000)
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.log\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := localDirSize(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(0)
	for _, n := range keep {
		want += int64(n)
	}
	if got != want {
		t.Fatalf("localDirSize = %d, want %d（应只计源码，排除 .git/build/core/cache/gitignore 忽略项）", got, want)
	}
	usage, err := localDirUsage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if usage.LargestPath != "src/main.go" || usage.LargestBytes != 120 {
		t.Fatalf("最大项 = %s/%d, want src/main.go/120", usage.LargestPath, usage.LargestBytes)
	}
}

func TestWorkspaceSyncOverLimitDegradesAndRecordsDiagnostic(t *testing.T) {
	local := writeWorkspace(t, map[string]string{
		"src/main.go":  strings.Repeat("x", 2<<20),
		"src/small.go": "package small\n",
	})
	remote := "/work/over-limit"
	fc := &fakeWorkspaceClient{files: map[string][]byte{}}
	var tasks []tasklog.Record
	r := workspaceTestRunner(local, remote)
	r.f.syncMode = "none"
	r.f.syncIfMissing = true
	r.f.syncMaxMB = 1
	r.cfg.trace = "t-overlimit"
	r.errTail = tasklog.NewTail(4096)
	r.rec = tasklog.Record{Phase: "start", Trace: "t-overlimit", Kind: "acp"}
	r.appendTask = func(rec tasklog.Record) { tasks = append(tasks, rec) }

	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatalf("超限应降级继续派发，不应返回错误: %v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("本地估算超限后不应再调用 PushDirStream，实际 %d 次", fc.pushed)
	}
	if _, ok := fc.files[filepath.ToSlash(filepath.Join(remote, archive.WorkspaceManifestFile))]; ok {
		t.Fatal("跳过推送后不应写远端 manifest（会误标已同步）")
	}
	diag := r.rec.WorkspaceSync
	if diag == nil || !diag.Degraded || diag.ErrorCode != workspaceSyncOverLimitCode {
		t.Fatalf("runner 诊断记录错误: %+v", diag)
	}
	if diag.SizeBytes <= diag.LimitBytes || diag.LargestPath != "src/main.go" || diag.LimitMB != 1 {
		t.Fatalf("诊断字段不完整: %+v", diag)
	}
	if !strings.Contains(diag.Error, "src/main.go") || !strings.Contains(diag.Error, "2MB") || !strings.Contains(diag.Error, "1MB") {
		t.Fatalf("诊断文案缺少大小/上限/最大项: %q", diag.Error)
	}
	if len(tasks) == 0 {
		t.Fatal("降级应写进 tasks 记录")
	}
	last := tasks[len(tasks)-1]
	if last.WorkspaceSync == nil || last.ErrorCode != workspaceSyncOverLimitCode || !strings.Contains(last.Error, "src/main.go") {
		t.Fatalf("tasks 降级诊断缺失: %+v", last)
	}
	// 会话随后成功结束时，exit_code=0 但 error_code/error 仍保留诊断。
	r.endAttempt(0, "", "")
	var end tasklog.Record
	if len(tasks) > 0 {
		end = tasks[len(tasks)-1]
	}
	if r.rec.ExitCode != 0 || r.rec.ErrorCode != workspaceSyncOverLimitCode || !strings.Contains(r.rec.Error, "limit=1MB") {
		t.Fatalf("成功结束时应保留降级诊断: %+v", r.rec)
	}
	if end.Phase != "end" || end.ErrorCode != workspaceSyncOverLimitCode || end.WorkspaceSync == nil {
		t.Fatalf("end 任务记录未保留降级诊断: %+v", end)
	}
}

func TestWorkspaceSyncPushStreamTooLargeDegrades(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"src/main.go": "package main\n"})
	fc := &fakeWorkspaceClient{
		files:   map[string][]byte{},
		pushErr: fmt.Errorf("目录压缩后超过上限 64 bytes: %w", client.ErrPushTooLarge),
	}
	r := workspaceTestRunner(local, "/work/stream-limit")
	r.f.syncMode = "none"
	r.f.syncIfMissing = true
	r.rec = tasklog.Record{Phase: "start", Trace: "t-stream", Kind: "acp"}

	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatalf("压缩超限应降级继续派发: %v", err)
	}
	if fc.pushed != 1 {
		t.Fatalf("应尝试推送一次，实际 %d", fc.pushed)
	}
	if r.rec.WorkspaceSync == nil || r.rec.WorkspaceSync.ErrorCode != workspaceSyncOverLimitCode ||
		!strings.Contains(r.rec.WorkspaceSync.Error, "src/main.go") {
		t.Fatalf("压缩超限未记录诊断: %+v", r.rec.WorkspaceSync)
	}
}

func TestWorkspaceSyncFailureErrorIncludesSizeLimitLargest(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"src/main.go": strings.Repeat("y", 2048)})
	fc := &fakeWorkspaceClient{
		files:   map[string][]byte{},
		pushErr: errors.New("dial timeout"),
	}
	r := workspaceTestRunner(local, "/work/fail")
	r.f.syncMode = "none"
	r.f.syncIfMissing = true
	r.f.syncMaxMB = 64
	r.rec = tasklog.Record{Phase: "start", Trace: "t-fail", Kind: "acp"}

	err := r.maybePushWorkspace(context.Background(), fc)
	if err == nil {
		t.Fatal("真实推送错误仍应返回 error")
	}
	msg := err.Error()
	for _, want := range []string{"error_code=sync_failed", "limit=64MB", "largest=src/main.go"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误文案缺少 %q: %v", want, err)
		}
	}
}
