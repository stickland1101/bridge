package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWIPPushIntervalEnv(t *testing.T) {
	if got := wipPushIntervalFromEnv(func(string) string { return "" }); got != 10*time.Minute {
		t.Fatalf("默认 WIP 周期 = %s, want 10m（租约暴死最多丢 10min）", got)
	}
	if got := wipPushIntervalFromEnv(func(k string) string {
		if k == "BRIDGE_WIP_PUSH_INTERVAL" {
			return "7m"
		}
		return ""
	}); got != 7*time.Minute {
		t.Fatalf("env duration = %s", got)
	}
	if got := wipPushIntervalFromEnv(func(string) string { return "bogus" }); got != 10*time.Minute {
		t.Fatalf("非法 env 应回默认 10m, got %s", got)
	}
}

func TestWIPRefsAlwaysInsideLanePolicy(t *testing.T) {
	cases := []struct {
		repo, task, branch, lane string
		wantTask, wantWIP        string
	}{
		{"fix/real-20261221", "", "", "lane-1", "fix/real-20261221", "fix/real-20261221-wip"},
		{"main", "", "", "lane-1", "fix/lane-1", "fix/lane-1-wip"},
		{"beta", "", "", "lane-1", "fix/lane-1", "fix/lane-1-wip"},
		{"", "feat/thing", "", "lane-1", "feat/thing", "feat/thing-wip"},
		{"", "", "refs/heads/fix/from-env", "lane-1", "fix/from-env", "fix/from-env-wip"},
		{"", "report/naked", "", "lane-1", "fix/report-naked", "fix/report-naked-wip"},
	}
	for _, c := range cases {
		gotTask, gotWIP := wipRefs(c.repo, c.task, c.branch, c.lane)
		if gotTask != c.wantTask || gotWIP != c.wantWIP {
			t.Fatalf("wipRefs(%q,%q,%q,%q) = (%q,%q), want (%q,%q)",
				c.repo, c.task, c.branch, c.lane, gotTask, gotWIP, c.wantTask, c.wantWIP)
		}
		if !strings.HasPrefix(gotWIP, "fix/") && !strings.HasPrefix(gotWIP, "feat/") {
			t.Fatalf("WIP ref %q 不在 fix/* 或 feat/* 内", gotWIP)
		}
	}
}

func TestWIPEarlyPushExcludesSecretsAndCleansAfterVerifiedHead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_BRANCH", "fix/wip-early-test")
	t.Setenv("BRIDGE_LANE_ID", "wip-early-test")
	dir := filepath.Join(t.TempDir(), "work")
	initSnapshotRepo(t, dir)
	remote := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	runGitT(t, dir, "remote", "add", "origin", remote)

	writeTestFile(t, filepath.Join(dir, "a.txt"), "changed\n")
	writeTestFile(t, filepath.Join(dir, "new.txt"), "new file\n")
	writeTestFile(t, filepath.Join(dir, ".env"), "TOKEN=do-not-push\n")
	writeTestFile(t, filepath.Join(dir, "huge.bin"), strings.Repeat("x", 3<<20))
	writeTestFile(t, filepath.Join(dir, "dist", "bundle.js"), "generated\n")

	ex := &localSnapshotExec{}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-wip", "sid-wip",
		[]string{dir}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil || len(snap.Repos) != 1 {
		t.Fatalf("snapshot = %+v, err=%v", snap, err)
	}
	r := &acpRunner{cfg: &acpConfig{trace: "tr-wip"}}
	s := &sessionSyncer{r: r, sid: "sid-wip", wipPushInterval: time.Nanosecond}
	s.maybePushWIP(context.Background(), ex, snap, "test")

	if len(snap.Wip) != 1 {
		t.Fatalf("wip results = %+v", snap.Wip)
	}
	first := snap.Wip[0]
	if first.Status != "pushed" || first.Ref != "refs/heads/fix/wip-early-test-wip" {
		t.Fatalf("first wip = %+v", first)
	}
	// WIP 提交里有改动和未跟踪文本，没有凭据/大文件/生成物。
	if got := runGitT(t, dir, "show", first.Commit+":a.txt"); got != "changed" {
		t.Fatalf("a.txt in WIP = %q", got)
	}
	if got := runGitT(t, dir, "show", first.Commit+":new.txt"); got != "new file" {
		t.Fatalf("new.txt in WIP = %q", got)
	}
	for _, p := range []string{".env", "huge.bin", "dist/bundle.js"} {
		cmd := exec.Command("git", "-C", dir, "cat-file", "-e", first.Commit+":"+p)
		if err := cmd.Run(); err == nil {
			t.Fatalf("%s 不应进入 WIP 提交", p)
		}
	}
	if out := runGitT(t, remote, "show-ref", "--verify", first.Ref); !strings.Contains(out, first.Commit) {
		t.Fatalf("远端 WIP ref = %q, want %s", out, first.Commit)
	}

	// 任务支远端头 == HEAD 且 WIP 树已包含在 HEAD 里：下一轮应回收 WIP。
	// 工作树仍有未推内容时不得回收（WIP 是唯一副本）。
	s.mu.Lock()
	s.lastWIPPushAt = time.Time{}
	s.mu.Unlock()
	s.maybePushWIP(context.Background(), ex, snap, "test-dirty-keep")
	if len(snap.Wip) != 1 || snap.Wip[0].Status == "cleaned" || snap.Wip[0].Status == "already_clean" {
		t.Fatalf("工作树未推时不应回收: %+v", snap.Wip)
	}
	runGitT(t, dir, "add", "a.txt", "new.txt")
	runGitT(t, dir, "commit", "-qm", "task work")
	runGitT(t, dir, "push", "origin", "HEAD:refs/heads/fix/wip-early-test")
	s.mu.Lock()
	s.lastWIPPushAt = time.Time{}
	s.mu.Unlock()
	s.maybePushWIP(context.Background(), ex, snap, "test-clean")
	if len(snap.Wip) != 1 || snap.Wip[0].Status != "cleaned" {
		t.Fatalf("cleanup wip = %+v", snap.Wip)
	}
	if err := exec.Command("git", "-C", remote, "show-ref", "--verify", first.Ref).Run(); err == nil {
		t.Fatalf("WIP ref %s 仍存在", first.Ref)
	}
}

func TestWIPPushFailureIsAccountedNotFatal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_BRANCH", "fix/wip-fail-test")
	t.Setenv("BRIDGE_LANE_ID", "wip-fail-test")
	dir := filepath.Join(t.TempDir(), "work")
	initSnapshotRepo(t, dir)
	runGitT(t, dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "missing.git"))
	writeTestFile(t, filepath.Join(dir, "a.txt"), "dirty\n")

	ex := &localSnapshotExec{}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-wip-fail", "sid-wip-fail",
		[]string{dir}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("snapshot = %+v, err=%v", snap, err)
	}
	r := &acpRunner{cfg: &acpConfig{trace: "tr-wip-fail"}}
	s := &sessionSyncer{r: r, sid: "sid-wip-fail", wipPushInterval: time.Nanosecond}
	s.maybePushWIP(context.Background(), ex, snap, "test-fail")
	if len(snap.Wip) != 1 || snap.Wip[0].Status != "failed" {
		t.Fatalf("wip results = %+v", snap.Wip)
	}
	if s.wipPushFailures != 1 {
		t.Fatalf("wipPushFailures = %d, want 1", s.wipPushFailures)
	}
	// 失败后工作树和 HEAD 不受影响：下一次还能继续。
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatalf("worktree damaged: %v", err)
	}
}

// 租约暴死模拟：WIP 周期是丢失窗口的上界。距离上次推送不足一个周期时
// 不重复推（最坏丢失 < interval）；到点后即使上次失败/租约已死也会再推。
func TestWIPThrottleCapsLeaseLossAtInterval(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_BRANCH", "fix/wip-lease-test")
	t.Setenv("BRIDGE_LANE_ID", "wip-lease-test")
	dir := filepath.Join(t.TempDir(), "work")
	initSnapshotRepo(t, dir)
	remote := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	runGitT(t, dir, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(dir, "a.txt"), "lease-window\n")

	ex := &localSnapshotExec{}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-lease", "sid-lease",
		[]string{dir}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("snapshot = %+v, err=%v", snap, err)
	}
	r := &acpRunner{cfg: &acpConfig{trace: "tr-lease"}}
	s := &sessionSyncer{r: r, sid: "sid-lease", wipPushInterval: 10 * time.Minute}
	// 已过 9m59s：未到周期，不推，此前最后一次 WIP 最多 10 分钟旧。
	s.lastWIPPushAt = time.Now().Add(-(10*time.Minute - time.Second))
	s.maybePushWIP(context.Background(), ex, snap, "lease-dead-just-before")
	if len(snap.Wip) != 0 {
		t.Fatalf("未到周期不应推: %+v", snap.Wip)
	}
	// 到 10min：租约已死也要再推一次，窗口封顶。
	s.mu.Lock()
	s.lastWIPPushAt = time.Now().Add(-10 * time.Minute)
	s.mu.Unlock()
	s.maybePushWIP(context.Background(), ex, snap, "lease-dead-at-interval")
	if len(snap.Wip) != 1 || !snap.Wip[0].ok() {
		t.Fatalf("到点应重推: %+v", snap.Wip)
	}
}
