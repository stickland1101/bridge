package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// L2：含 .bridge-preserve 的工作区夹具抓快照时，快照内容不含
// .bridge-preserve 递归项。
func TestSessionGitSnapshotPreserveExcluded(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "lane-preserve")
	initSnapshotRepo(t, src)
	writeTestFile(t, filepath.Join(src, "a.txt"), "base\nwip\n")
	writeTestFile(t, filepath.Join(src, ".bridge-preserve", "nested", "file.txt"), "self-ref\n")
	writeTestFile(t, filepath.Join(src, ".bridge-workspace-manifest.json"), "{}\n")
	runGitT(t, src, "add", "-A")

	home := t.TempDir()
	t.Setenv("HOME", home)
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-preserve", "sid-preserve", []string{src}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: %v", err)
	}
	for _, repo := range snap.Repos {
		for _, p := range repo.Untracked {
			if isBridgeSelfSnapshotPath(p) {
				t.Fatalf("untracked contains self-ref path: %s", p)
			}
		}
		for _, f := range repo.UntrackedContents {
			if isBridgeSelfSnapshotPath(f.Path) {
				t.Fatalf("untracked content contains self-ref path: %s", f.Path)
			}
		}
		for _, sk := range repo.Skipped {
			if isBridgeSelfSnapshotPath(sk.Path) {
				t.Fatalf("skipped contains self-ref path: %s", sk.Path)
			}
		}
	}
	// 顶层兼容字段也不应出现自引用路径
	for _, p := range snap.Untracked {
		if isBridgeSelfSnapshotPath(p) {
			t.Fatalf("top-level untracked contains self-ref path: %s", p)
		}
	}
	// 确保 .bridge-preserve 文件确实存在于工作区（夹具有效）
	if _, err := os.Stat(filepath.Join(src, ".bridge-preserve", "nested", "file.txt")); err != nil {
		t.Fatal(err)
	}
	_ = strings.HasPrefix
}

// L2：v3 模式连续两周期工作区不变时，对象/引用目录零新文件。
func TestSessionGitSnapshotV3ZeroNewFilesOnUnchanged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "on")
	trace, sid := "tr-zero-new", "sid-zero-new"
	snap := &gitSnapshot{Head: "abc", Dirty: true, Diff: "same", At: 1}

	writeGitSnapshot(trace, sid, snap)
	root := filepath.Join(home, ".local", "state", "bridge", "session-git")
	sessionDir := filepath.Join(root, sid)

	countFiles := func() int {
		n := 0
		_ = filepath.WalkDir(sessionDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	mtime := func() time.Time {
		st, _ := os.Stat(filepath.Join(root, trace+".json"))
		if st == nil {
			return time.Time{}
		}
		return st.ModTime()
	}

	firstCount := countFiles()
	firstMtime := mtime()
	writeGitSnapshot(trace, sid, snap)
	secondCount := countFiles()
	secondMtime := mtime()

	if secondCount != firstCount {
		t.Fatalf("file count changed: %d -> %d", firstCount, secondCount)
	}
	if !secondMtime.Equal(firstMtime) {
		t.Fatalf("latest mtime changed: %v -> %v", firstMtime, secondMtime)
	}
}

// 代码内自检（读端兼容、对象回收、恢复路径解码）。
func TestSessionGitSnapshotFlipPrereqSelfCheck(t *testing.T) {
	if err := sessionGitSnapshotFlipPrereqSelfCheck(); err != nil {
		t.Fatal(err)
	}
}
