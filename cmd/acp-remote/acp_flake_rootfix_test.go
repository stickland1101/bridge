package main

// ACP-FLAKE-ROOTFIX red: run 52677581826 两测 flake 根因之一是
// checkpoint 恢复 restored=0 时 skip reason 不进 Warnings、迁移日志只报
// restored 计数，失败不可观测（dirty_target/fetch_failed 等被吞）。
// 场景表 then_hash=f8d93b077db3a61967c3da27ddec53f6f396d7b13b15d1d43eb7dc97980a1338
// S1 happy / S3 error: dirty target -> restored=0 且 warnings 含 dirty_target。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpointRestoreSkipReasonSurfacedInWarnings(t *testing.T) {
	f := newCheckpointFixture(t, "lane-recover-dirty-reason")
	f.dirty(t, "checkpoint-change", "checkpoint-untracked\n", "DIRTY_SECRET=<redacted>\n")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL", "5m")
	r, _ := testRunner(t, nil)
	r.cfg.trace = f.trace
	r.cfg.localCwd = "/tmp"
	r.envPairs = f.env
	s := &sessionSyncer{r: r, sid: f.sid}
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap := f.capture(t, s)
	s.maybePushCheckpoint(ex, snap, "tick")
	if snap.Repos[0].CheckpointRef == "" {
		t.Fatal("checkpoint ref metadata not recorded")
	}
	if err := os.RemoveAll(f.lease); err != nil {
		t.Fatal(err)
	}
	runGitT(t, f.root, "clone", "-q", f.origin, f.lease)
	writeTestFile(t, filepath.Join(f.lease, "a.txt"), "target-dirty\n")

	res, err := restoreCheckpointIsolation(context.Background(), &localIsoTarget{}, f.trace, f.sid, f.env, []string{f.lease})
	if err != nil {
		t.Fatalf("restoreCheckpointIsolation err=%v res=%+v", err, res)
	}
	if len(res.Restored) != 0 {
		t.Fatalf("dirty target 不得恢复，restored=%v", res.Restored)
	}
	joined := strings.Join(res.Warnings, ";")
	if !strings.Contains(joined, "dirty_target") {
		t.Fatalf("skip reason 必须进 Warnings 可观测，warnings=%v note=%s", res.Warnings, res.Note)
	}
}
