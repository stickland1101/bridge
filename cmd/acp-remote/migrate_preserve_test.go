package main

// LEASE-MIGRATION-WORK-1808：迁移保留导出与失败告警的回归测试。
//
// 覆盖：未跟踪清单捕获、补丁+清单导出到目标租约、HEAD 不一致拒绝 apply、
// 截断 diff 拒绝 apply、无 .git 时只导出证据、apply 失败上报、以及一次
// 模拟迁移（快照 -> 导出 -> 在同 HEAD 克隆上 git apply 后可达验证）。

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// fakePreserveTarget 记录 PutFile 落点并按脚本回答 Exec 探针。
type fakePreserveTarget struct {
	files     map[string][]byte // key: remoteDir + "/" + name
	hasGit    bool
	head      string
	applyCode int
	putErr    string
	execs     []string
}

func newFakePreserveTarget() *fakePreserveTarget {
	return &fakePreserveTarget{files: map[string][]byte{}}
}

func (f *fakePreserveTarget) PutFile(_ context.Context, remoteDir, name string, data []byte, _ int64) error {
	if f.putErr != "" {
		return errString(f.putErr)
	}
	f.files[path.Join(remoteDir, name)] = append([]byte(nil), data...)
	return nil
}

func (f *fakePreserveTarget) Exec(_ context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	joined := strings.Join(r.Argv, " ")
	f.execs = append(f.execs, joined)
	switch {
	case strings.Contains(joined, "mkdir -p"):
		return 0, nil
	case strings.Contains(joined, `[ -d`):
		if f.hasGit {
			return 0, nil
		}
		return 1, nil
	case strings.Contains(joined, "rev-parse HEAD"):
		if onEvent != nil {
			onEvent(client.Event{D: f.head + "\n"})
		}
		return 0, nil
	case strings.Contains(joined, "apply"):
		return f.applyCode, nil
	}
	return 0, nil
}

func (f *fakePreserveTarget) applied() bool {
	for _, e := range f.execs {
		if strings.Contains(e, "git -C") && strings.Contains(e, "apply") {
			return true
		}
	}
	return false
}

type errString string

func (e errString) Error() string { return string(e) }

const testHead = "da00ec99b3d66b002104c23660af4d0e3033cc4b"

func TestParseUntrackedOutputCap(t *testing.T) {
	files, trunc := parseUntrackedOutput("a.txt\n\nsub/b.txt\r\n", 512)
	if trunc || len(files) != 2 || files[0] != "a.txt" || files[1] != "sub/b.txt" {
		t.Fatalf("files=%v trunc=%v", files, trunc)
	}
	files, trunc = parseUntrackedOutput("a\nb\nc\n", 2)
	if !trunc || len(files) != 2 {
		t.Fatalf("cap: files=%v trunc=%v", files, trunc)
	}
}

func TestBuildPreservationManifestWarnings(t *testing.T) {
	m := buildPreservationManifest(nil, "tr-1", "sid-1", nil)
	if len(m.Warnings) == 0 || !strings.Contains(strings.Join(m.Warnings, " "), "no git snapshot") {
		t.Fatalf("nil snap warnings = %v", m.Warnings)
	}
	snap := &gitSnapshot{Head: testHead, Dirty: true, Diff: "partial", Truncated: true,
		Untracked: []string{"new.txt"}}
	m = buildPreservationManifest(snap, "tr-1", "sid-1", nil)
	joined := strings.Join(m.Warnings, " ")
	if !strings.Contains(joined, "truncated") || !strings.Contains(joined, "1 untracked") {
		t.Fatalf("warnings = %v", m.Warnings)
	}
	if m.Head != testHead || m.DiffBytes != len("partial") {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestPreserveGitWorkExportsBundleAndApplies(t *testing.T) {
	f := newFakePreserveTarget()
	f.hasGit = true
	f.head = testHead
	snap := &gitSnapshot{Head: testHead, Branch: "beta", Dirty: true,
		Diff: "diff --git a/a.txt b/a.txt\n", Untracked: []string{"new.txt", "sub/b.txt"}}
	res, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "trace-5213", "sid-1")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !res.Applied || !f.applied() {
		t.Fatalf("应 apply: res=%+v execs=%v", res, f.execs)
	}
	dir := "/work/proj/.bridge-preserve/trace-5213"
	if got := string(f.files[path.Join(dir, "work.patch")]); !strings.Contains(got, "a/a.txt") {
		t.Fatalf("work.patch = %q", got)
	}
	if got := string(f.files[path.Join(dir, "untracked.txt")]); got != "new.txt\nsub/b.txt\n" {
		t.Fatalf("untracked.txt = %q", got)
	}
	var m preservationManifest
	if err := json.Unmarshal(f.files[path.Join(dir, "manifest.json")], &m); err != nil {
		t.Fatalf("manifest parse: %v", err)
	}
	if m.Head != testHead || len(m.Untracked) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	// 未跟踪必须显式告警（内容只随工作区同步），不能静默。
	if len(res.Warnings) == 0 {
		t.Fatal("untracked 情况下应有 preserve-warn 告警")
	}
}

func TestPreserveGitWorkHeadMismatchRefusesApplyButExports(t *testing.T) {
	f := newFakePreserveTarget()
	f.hasGit = true
	f.head = "1111111111111111111111111111111111111111"
	snap := &gitSnapshot{Head: testHead, Dirty: true, Diff: "diff --git a/a.txt\n"}
	res, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "tr-2", "sid-1")
	if err == nil || !strings.Contains(err.Error(), "HEAD") {
		t.Fatalf("err 应明确报 HEAD 不一致: res=%+v err=%v", res, err)
	}
	if f.applied() {
		t.Fatal("HEAD 不一致时绝不能 git apply")
	}
	if _, ok := f.files["/work/proj/.bridge-preserve/tr-2/work.patch"]; !ok {
		t.Fatal("HEAD 不一致时补丁仍须导出留证")
	}
}

func TestPreserveGitWorkTruncatedAndApplyFailure(t *testing.T) {
	// 截断：拒绝 apply、导出留证、明确报错。
	f := newFakePreserveTarget()
	f.hasGit = true
	f.head = testHead
	snap := &gitSnapshot{Head: testHead, Dirty: true, Diff: "partial", Truncated: true}
	_, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "tr-3", "sid-1")
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("截断应报错: err=%v", err)
	}
	if f.applied() {
		t.Fatal("截断 patch 绝不能 apply")
	}
	if _, ok := f.files["/work/proj/.bridge-preserve/tr-3/work.patch"]; !ok {
		t.Fatal("截断 patch 仍须导出留证")
	}

	// apply 失败：报错上报（调用方发 preserve-failed），补丁已导出。
	f2 := newFakePreserveTarget()
	f2.hasGit = true
	f2.head = testHead
	f2.applyCode = 1
	snap2 := &gitSnapshot{Head: testHead, Dirty: true, Diff: "diff --git a/a.txt\n"}
	_, err = preserveGitWork(context.Background(), f2, "/work/proj", snap2, "tr-4", "sid-1")
	if err == nil || !strings.Contains(err.Error(), "git apply") {
		t.Fatalf("apply 失败应报错: err=%v", err)
	}
	if _, ok := f2.files["/work/proj/.bridge-preserve/tr-4/work.patch"]; !ok {
		t.Fatal("apply 失败时补丁仍须导出留证")
	}
}

func TestPreserveGitWorkNoGitExportsEvidenceWithWarning(t *testing.T) {
	f := newFakePreserveTarget()
	snap := &gitSnapshot{Head: testHead, Dirty: true, Diff: "diff --git a/a.txt\n", Untracked: []string{"x.txt"}}
	res, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "tr-5", "sid-1")
	if err != nil {
		t.Fatalf("无 .git 不应是硬错误: err=%v", err)
	}
	if f.applied() {
		t.Fatal("无 .git 不能 apply")
	}
	joined := strings.Join(res.Warnings, " ")
	if !strings.Contains(joined, "no .git") {
		t.Fatalf("应显式告警无 .git: warnings=%v", res.Warnings)
	}
	if _, ok := f.files["/work/proj/.bridge-preserve/tr-5/manifest.json"]; !ok {
		t.Fatal("manifest 必须导出")
	}
	// 上传失败必须上报，不静默。
	f.putErr = "disk full"
	if _, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "tr-5", "sid-1"); err == nil {
		t.Fatal("PutFile 失败必须报错")
	}
}

// 模拟迁移：源仓库有未提交修改与未跟踪文件 -> captureGit -> 导出到“新租约”
// -> 在同 HEAD 的克隆上 apply 导出的 patch，验证 git status/内容可达。
func TestSimulatedMigrationPreservesUncommittedWork(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	src := t.TempDir()
	runIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
	}
	// 用 shell 写文件更省事，但保持与现有 TestCaptureGitSnapshot 同风格。
	write := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runIn(src, "init", "-q")
	write(filepath.Join(src, ".gitignore"), "ignored.log\n")
	write(filepath.Join(src, "a.txt"), "line1\n")
	runIn(src, "add", "-A")
	runIn(src, "commit", "-q", "-m", "init")
	headB, _ := exec.Command("git", "-C", src, "rev-parse", "HEAD").Output()
	head := strings.TrimSpace(string(headB))

	// 未提交工作：修改已跟踪文件 + 新未跟踪文件 + 应忽略文件。
	write(filepath.Join(src, "a.txt"), "line1\nline2-uncommitted\n")
	write(filepath.Join(src, "new-untracked.txt"), "brand new\n")
	write(filepath.Join(src, "ignored.log"), "must not appear\n")

	snap := captureGit(src)
	if snap == nil || snap.Head != head {
		t.Fatalf("snap = %+v want head %s", snap, head)
	}
	found := false
	for _, u := range snap.Untracked {
		if u == "new-untracked.txt" {
			found = true
		}
		if u == "ignored.log" {
			t.Fatalf("被忽略文件不应进清单: %v", snap.Untracked)
		}
	}
	if !found {
		t.Fatalf("未跟踪清单缺 new-untracked.txt: %v (dirty=%v diff=%q)", snap.Untracked, snap.Dirty, snap.Diff)
	}
	if !strings.Contains(snap.Diff, "line2-uncommitted") {
		t.Fatalf("tracked diff 缺未提交改动: %q", snap.Diff)
	}

	// 迁移到新租约（fake 记录导出物；apply 在真实克隆上验证）。
	f := newFakePreserveTarget()
	f.hasGit = true
	f.head = head
	res, err := preserveGitWork(context.Background(), f, "/work/proj", snap, "trace-5213", "sid-5213")
	if err != nil {
		t.Fatalf("preserve err = %v", err)
	}
	if !res.Applied {
		t.Fatal("同 HEAD 时应 apply")
	}
	dir := "/work/proj/.bridge-preserve/trace-5213"
	patch := f.files[path.Join(dir, "work.patch")]
	untrackedList := string(f.files[path.Join(dir, "untracked.txt")])
	if !strings.Contains(untrackedList, "new-untracked.txt") {
		t.Fatalf("导出的未跟踪清单 = %q", untrackedList)
	}

	// 新主机视角：在干净克隆（同 HEAD）上 apply 导出的 patch。
	dst := filepath.Join(t.TempDir(), "clone")
	clone := exec.Command("git", "clone", "-q", src, dst)
	clone.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	runIn(dst, "checkout", "-q", head)
	// 克隆不带未提交/未跟踪内容，正是旧租约死亡后的处境。
	if b, _ := os.ReadFile(filepath.Join(dst, "a.txt")); strings.Contains(string(b), "line2") {
		t.Fatal("前置条件不成立：克隆不应已有未提交改动")
	}
	patchFile := filepath.Join(t.TempDir(), "work.patch")
	if err := os.WriteFile(patchFile, patch, 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(dst, "apply", "--whitespace=nowarn", patchFile)
	got, err := os.ReadFile(filepath.Join(dst, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "line2-uncommitted") {
		t.Fatalf("apply 后内容 = %q", got)
	}
	st, _ := exec.Command("git", "-C", dst, "status", "--porcelain").Output()
	if !strings.Contains(string(st), "a.txt") {
		t.Fatalf("apply 后 git status 应可见改动: %q", st)
	}
}
