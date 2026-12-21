package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckpointPushIntervalFromEnv(t *testing.T) {
	cases := []struct {
		val  string
		want time.Duration
	}{
		{"", defaultCheckpointPushInterval},
		{"0", 0},
		{"off", 0},
		{"false", 0},
		{"disabled", 0},
		{"30s", 30 * time.Second},
		{"15m", 15 * time.Minute},
		{"90", 90 * time.Second},
		{"invalid", defaultCheckpointPushInterval},
		{"-5", 0},
	}
	for _, tc := range cases {
		got := checkpointPushIntervalFromEnv(func(string) string { return tc.val })
		if got != tc.want {
			t.Errorf("BRIDGE_CHECKPOINT_PUSH_INTERVAL=%q got=%s want=%s", tc.val, got, tc.want)
		}
	}
}

func TestCheckpointRefForPrefersLaneAndSanitizes(t *testing.T) {
	ref, id := checkpointRefFor([]string{"BRIDGE_LANE_ID=lane-ckpt-1"}, "trace/other", "sid")
	if ref != "refs/heads/wip/lane-ckpt-1" || id != "lane-ckpt-1" {
		t.Fatalf("lane ref=%s id=%s", ref, id)
	}
	ref, _ = checkpointRefFor(nil, "trace/a b", "sid")
	if ref != "refs/heads/wip/trace-a-b" {
		t.Fatalf("trace sanitize ref=%s", ref)
	}
	ref, _ = checkpointRefFor(nil, "", "sid-x")
	if ref != "refs/heads/wip/sid-x" {
		t.Fatalf("sid fallback ref=%s", ref)
	}
	ref, _ = checkpointRefFor(nil, "", "")
	if !strings.HasPrefix(ref, "refs/heads/wip/") || strings.HasSuffix(ref, "/") {
		t.Fatalf("empty identity ref=%s", ref)
	}
}

func TestCheckpointFingerprintTracksSafeContent(t *testing.T) {
	base := snapshotRepo{
		Head: "abc", Diff: "diff-a",
		UntrackedContents: []snapshotFile{{Path: "new.txt", Content: "one", Size: 3, Mode: 0o644}},
	}
	fp1 := snapshotRepoCheckpointFingerprint(base)
	base.Diff = "diff-b"
	if fp2 := snapshotRepoCheckpointFingerprint(base); fp2 == fp1 {
		t.Fatal("fingerprint should change when diff changes")
	}
	base.Diff = "diff-a"
	base.UntrackedContents[0].Content = "two"
	if fp3 := snapshotRepoCheckpointFingerprint(base); fp3 == fp1 {
		t.Fatal("fingerprint should change when untracked content changes")
	}
}

type checkpointFixture struct {
	root   string
	origin string
	lease  string
	head   string
	trace  string
	sid    string
	env    []string
}

func newCheckpointFixture(t *testing.T, lane string) *checkpointFixture {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	lease := filepath.Join(root, lane)
	runGitT(t, root, "init", "--bare", "-q", origin)
	runGitT(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	initSnapshotRepo(t, lease)
	runGitT(t, lease, "remote", "add", "origin", origin)
	head := runGitT(t, lease, "rev-parse", "HEAD")
	runGitT(t, lease, "push", "-q", "origin", "HEAD:refs/heads/main")
	return &checkpointFixture{
		root: root, origin: origin, lease: lease, head: head,
		trace: "tr-" + lane, sid: "sid-" + lane,
		env: []string{"BRIDGE_LANE_ID=" + lane, "BRIDGE_PRESERVE_DIRS=" + lease},
	}
}

func (f *checkpointFixture) dirty(t *testing.T, tracked, untracked, secret string) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.lease, "a.txt"), "base\n"+tracked+"\n")
	writeTestFile(t, filepath.Join(f.lease, "new-file.txt"), untracked)
	writeTestFile(t, filepath.Join(f.lease, ".env"), secret)
}

func (f *checkpointFixture) capture(t *testing.T, s *sessionSyncer) *gitSnapshot {
	t.Helper()
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, f.trace, f.sid, []string{f.lease}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: snap=%+v err=%v", snap, err)
	}
	return snap
}

func TestF2PCheckpointPushDisabledAtZero(t *testing.T) {
	f := newCheckpointFixture(t, "lane-disabled")
	f.dirty(t, "disabled-change", "disabled-untracked\n", "SECRET=1\n")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL", "0")
	r, _ := testRunner(t, nil)
	r.cfg.trace = f.trace
	r.cfg.localCwd = "/tmp"
	r.envPairs = f.env
	s := &sessionSyncer{r: r, sid: f.sid}
	snap := f.capture(t, s)
	s.maybePushCheckpoint(b64SnapshotExec{inner: &localSnapshotExec{}}, snap, "tick")
	ref := "refs/heads/wip/lane-disabled"
	if out := runGitT(t, f.origin, "ls-remote", f.origin, ref); strings.TrimSpace(out) != "" {
		t.Fatalf("interval=0 must disable push, got %q", out)
	}
	if snap.Repos[0].CheckpointRef != "" {
		t.Fatalf("disabled push should not set checkpoint metadata: %+v", snap.Repos[0])
	}
}

func TestF2PCheckpointPushThrottledAndFastForwardChained(t *testing.T) {
	f := newCheckpointFixture(t, "lane-throttle")
	f.dirty(t, "v1-change", "v1-untracked\n", "SECRET=1\n")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL", "5m")
	r, _ := testRunner(t, nil)
	r.cfg.trace = f.trace
	r.cfg.localCwd = "/tmp"
	r.envPairs = f.env
	s := &sessionSyncer{r: r, sid: f.sid, checkpointPushInterval: time.Hour}
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap1 := f.capture(t, s)
	s.maybePushCheckpoint(ex, snap1, "first")
	ref := "refs/heads/wip/lane-throttle"
	first := strings.TrimSpace(runGitT(t, f.origin, "ls-remote", f.origin, ref))
	if first == "" {
		t.Fatal("first push did not create checkpoint ref")
	}
	commit1 := strings.Fields(first)[0]

	f.dirty(t, "v2-change", "v2-untracked\n", "SECRET=2\n")
	snap2 := f.capture(t, s)
	s.maybePushCheckpoint(ex, snap2, "throttled")
	still := strings.TrimSpace(runGitT(t, f.origin, "ls-remote", f.origin, ref))
	if strings.Fields(still)[0] != commit1 {
		t.Fatalf("push happened before configured interval: before=%s after=%s", commit1, still)
	}
	// 模拟配置间隔已届满（capture 本身耗时不定，直接推进节流时钟）。
	s.mu.Lock()
	s.lastCheckpointPushAt = time.Now().Add(-2 * time.Hour)
	s.mu.Unlock()
	s.maybePushCheckpoint(ex, snap2, "second")
	second := strings.TrimSpace(runGitT(t, f.origin, "ls-remote", f.origin, ref))
	commit2 := strings.Fields(second)[0]
	if commit2 == commit1 {
		t.Fatal("second push after interval did not advance checkpoint ref")
	}
	parent := runGitT(t, f.origin, "rev-parse", commit2+"^")
	if parent != commit1 {
		t.Fatalf("checkpoint commit should fast-forward chain: parent=%s want=%s", parent, commit1)
	}
	if got := runGitT(t, f.origin, "show", commit2+":a.txt"); !strings.Contains(got, "v2-change") {
		t.Fatalf("second checkpoint tree missing v2: %q", got)
	}
}

func TestF2PRestoreCheckpointWithoutControlPlaneSnapshot(t *testing.T) {
	f := newCheckpointFixture(t, "lane-recover-fallback")
	f.dirty(t, "fallback-change", "fallback-untracked\n", "FALLBACK_SECRET=1\n")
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

	// 租约死亡：旧目录直接消失；新租约只有同 HEAD 的干净克隆。
	if err := os.RemoveAll(f.lease); err != nil {
		t.Fatal(err)
	}
	recovered := filepath.Join(f.root, "lane-recover-fallback-new")
	runGitT(t, f.root, "clone", "-q", f.origin, recovered)
	res, err := restoreCheckpointIsolation(context.Background(), &localIsoTarget{}, f.trace, f.sid, f.env, []string{recovered})
	if err != nil {
		t.Fatalf("restoreCheckpointIsolation err=%v res=%+v", err, res)
	}
	if len(res.Restored) != 1 || res.Restored[0] != recovered {
		t.Fatalf("restored=%v note=%s warnings=%v", res.Restored, res.Note, res.Warnings)
	}
	if got, _ := os.ReadFile(filepath.Join(recovered, "a.txt")); !strings.Contains(string(got), "fallback-change") {
		t.Fatalf("a.txt not restored: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(recovered, "new-file.txt")); string(got) != "fallback-untracked\n" {
		t.Fatalf("new-file.txt not restored: %q", got)
	}
	if _, err := os.Stat(filepath.Join(recovered, ".env")); !os.IsNotExist(err) {
		t.Fatalf(".env must not be restored (err=%v)", err)
	}
}

func TestRestoreSnapshotUsesCheckpointWhenPayloadLost(t *testing.T) {
	f := newCheckpointFixture(t, "lane-recover-snapshot")
	f.dirty(t, "snapshot-change", "snapshot-untracked\n", "SNAPSHOT_SECRET=1\n")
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
	ck := snap.Repos[0]
	if ck.CheckpointRef == "" || ck.CheckpointCommit == "" {
		t.Fatalf("missing checkpoint metadata: %+v", ck)
	}
	// 模拟控制面快照 payload 丢失，只剩落盘的 checkpoint 定位信息。
	legacy := &gitSnapshot{
		Head: snap.Head, Dirty: true, Trace: f.trace, SID: f.sid,
		Repos: []snapshotRepo{{
			Path: ck.Path, Head: ck.Head, Dirty: true,
			CheckpointRef: ck.CheckpointRef, CheckpointCommit: ck.CheckpointCommit,
		}},
	}
	if err := os.RemoveAll(f.lease); err != nil {
		t.Fatal(err)
	}
	runGitT(t, f.root, "clone", "-q", f.origin, f.lease)
	res, err := restoreGitSnapshotIsolation(context.Background(), &localIsoTarget{}, legacy, f.trace, "mem")
	if err != nil {
		t.Fatalf("restore err=%v res=%+v", err, res)
	}
	if len(res.Restored) != 1 || res.Restored[0] != f.lease {
		t.Fatalf("restored=%v note=%s", res.Restored, res.Note)
	}
	if got, _ := os.ReadFile(filepath.Join(f.lease, "a.txt")); !strings.Contains(string(got), "snapshot-change") {
		t.Fatalf("a.txt not restored via checkpoint: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(f.lease, "new-file.txt")); string(got) != "snapshot-untracked\n" {
		t.Fatalf("new-file.txt not restored via checkpoint: %q", got)
	}
	if _, err := os.Stat(filepath.Join(f.lease, ".env")); !os.IsNotExist(err) {
		t.Fatalf(".env must not be restored (err=%v)", err)
	}
	if !strings.Contains(res.Note, "checkpoint") {
		t.Fatalf("restore note should mention checkpoint retrieval: %s", res.Note)
	}
}

func TestIsolationDiscoveryCoversTmpLaneWorkSuffix(t *testing.T) {
	for _, want := range []string{"/tmp/lane-*", "/tmp/lane-*/work", "/work/*"} {
		if !strings.Contains(isolationDiscoveryScript, want) {
			t.Fatalf("discovery script missing %q", want)
		}
	}
	old := time.Now().Add(-48 * time.Hour).Unix()
	cands := []isoCandidate{{Path: "/tmp/lane-tr-suffix/work", MtimeUnix: old, SizeBytes: 10}}
	got := selectIsolationDirs(cands, "tr-suffix", nil, time.Now(), maxIsolationDirs)
	if len(got) != 1 || got[0].Path != "/tmp/lane-tr-suffix/work" {
		t.Fatalf("suffix dir with trace in parent not selected: %+v", got)
	}
}
