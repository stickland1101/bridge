package main

// MIGRATION-PRESERVE-WORK-2048：源租约隔离目录收获/恢复回归测试。
//
// 覆盖任务口径：迁移后 git status/补丁可达（同名路径 tar 恢复 + 状态条数
// 核对、超限时 patch 导出到同名目录 .bridge-preserve/）、超限文件跳过并
// 告警、源不可达时显式提示、干净/无候选时零回归。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathrewrite"
)

type fakeIsoSource struct {
	discovery string
	repos     string
	repoInfo  string
	diff      string
	tarBytes  []byte
	execErr   error

	getTarCalls int
	execs       []string
}

func (f *fakeIsoSource) Exec(_ context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	joined := strings.Join(r.Argv, " ")
	f.execs = append(f.execs, joined)
	if f.execErr != nil {
		return 0, f.execErr
	}
	emit := func(s string) (int, error) {
		if onEvent != nil {
			onEvent(client.Event{D: s})
		}
		return 0, nil
	}
	switch {
	case strings.Contains(joined, "/tmp/lane-*"):
		return emit(f.discovery)
	case strings.Contains(joined, "REPO"):
		return emit(f.repos)
	case strings.Contains(joined, "@HEAD"):
		return emit(f.repoInfo)
	case strings.Contains(joined, "head -c"):
		return emit(f.diff + "\n@DIFFEND\n")
	}
	return 0, nil
}

func (f *fakeIsoSource) GetTar(_ context.Context, _ string) (io.ReadCloser, error) {
	f.getTarCalls++
	return io.NopCloser(bytes.NewReader(f.tarBytes)), nil
}

type fakeIsoTarget struct {
	statusCount  int
	gitProbeFail bool
	putErr       error

	tars  map[string][]byte
	files map[string][]byte
	execs []string
}

func newFakeIsoTarget() *fakeIsoTarget {
	return &fakeIsoTarget{tars: map[string][]byte{}, files: map[string][]byte{}}
}

func (f *fakeIsoTarget) Exec(_ context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	joined := strings.Join(r.Argv, " ")
	f.execs = append(f.execs, joined)
	if f.gitProbeFail && strings.Contains(joined, "is-inside-work-tree") {
		return 3, nil
	}
	if strings.Contains(joined, "wc -l") && onEvent != nil {
		onEvent(client.Event{D: fmt.Sprintf("%d\n", f.statusCount)})
	}
	return 0, nil
}

func (f *fakeIsoTarget) PutFile(_ context.Context, remoteDir, name string, data []byte, _ int64) error {
	f.files[path.Join(remoteDir, name)] = append([]byte(nil), data...)
	return nil
}

func (f *fakeIsoTarget) PutTar(_ context.Context, dest string, r io.Reader) error {
	if f.putErr != nil {
		return f.putErr
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.tars[dest] = b
	return nil
}

const isoTestDir = "/tmp/lane-MIGRATION-PRESERVE-WORK-2048-DONE"
const isoTestRepo = isoTestDir + "/repo"

func isoTestSource(size int64, status string) *fakeIsoSource {
	now := time.Now().Unix()
	return &fakeIsoSource{
		discovery: fmt.Sprintf("DIR\t%s\t%d\t%d\n", isoTestDir, now, size),
		repos:     "REPO\t" + isoTestRepo + "\n",
		repoInfo: "@HEAD\n" + testHead + "\n@BRANCH\nfix/x\n@STATUS\n" + status +
			"@UNTRACKED\nnewfile.txt\n@ENDMULTI\n",
		diff:     "diff --git a/a.txt b/a.txt\n",
		tarBytes: []byte("FAKETAR"),
	}
}

func TestSelectIsolationDirsScoping(t *testing.T) {
	start := time.Now()
	old := start.Add(-time.Hour).Unix()
	now := start.Unix()
	cands := []isoCandidate{
		{Path: "/tmp/lane-other-old", MtimeUnix: old, SizeBytes: 1},     // 他人的旧目录：跳过
		{Path: "/tmp/lane-mine-2048", MtimeUnix: old, SizeBytes: 1},     // trace 命中：选
		{Path: "/tmp/lane-recent", MtimeUnix: now, SizeBytes: 1},        // 会话窗内：选
		{Path: "/work/share-bundle-1754", MtimeUnix: old, SizeBytes: 1}, // 显式声明的非 lane-* 路径：选
		{Path: "/tmp/lane-explicit", MtimeUnix: old, SizeBytes: 1},      // 显式声明：选
		{Path: "/tmp/lane-extra1", MtimeUnix: now, SizeBytes: 1},        // 窗内但超 cap
		{Path: "/tmp/lane-extra2", MtimeUnix: now, SizeBytes: 1},        // 窗内但超 cap
	}
	got := selectIsolationDirs(cands, "2048", []string{"/tmp/lane-explicit", "/work/share-bundle-1754"}, start, 4)
	var paths []string
	for _, c := range got {
		paths = append(paths, c.Path)
	}
	joined := strings.Join(paths, ",")
	for _, want := range []string{"/tmp/lane-mine-2048", "/tmp/lane-recent", "/tmp/lane-explicit", "/work/share-bundle-1754"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("paths=%v missing %s", paths, want)
		}
	}
	if len(got) != 4 {
		t.Fatalf("cap4: got %v", paths)
	}
	if strings.Contains(joined, "lane-other-old") {
		t.Fatalf("old foreign dir selected: %v", paths)
	}
}

func TestParseIsoRepoOutput(t *testing.T) {
	r := parseIsoRepoOutput("/x/repo", "@HEAD\n"+testHead+"\n@BRANCH\nbeta\n@STATUS\n M a.go\n?? new.txt\n@UNTRACKED\nnew.txt\nsub/n.txt\n@ENDMULTI\n")
	if r.Head != testHead || r.Branch != "beta" || r.StatusLines != 2 || len(r.Untracked) != 2 || !r.dirty() {
		t.Fatalf("repo=%+v", r)
	}
	clean := parseIsoRepoOutput("/x/repo", "@HEAD\n"+testHead+"\n@STATUS\n@UNTRACKED\n@ENDMULTI\n")
	if clean.dirty() || clean.StatusLines != 0 {
		t.Fatalf("clean=%+v", clean)
	}
}

func TestHarvestAndRestoreTarSamePath(t *testing.T) {
	src := isoTestSource(4096, " M main.go\n?? newfile.txt\n")
	tgt := newFakeIsoTarget()
	tgt.statusCount = 2
	h := harvestIsolation(context.Background(), src, "2048", nil, time.Now())
	defer h.cleanup()
	if h.Unreachable || len(h.Dirs) != 1 {
		t.Fatalf("harvest=%+v err=%v", h.Dirs, h.Err)
	}
	if h.Dirs[0].Spool == "" {
		t.Fatalf("dirty dir should spool tar, warnings=%v", h.Dirs[0].Warnings)
	}
	res, err := restoreIsolationWork(context.Background(), tgt, h, "2048")
	if err != nil {
		t.Fatalf("restore err=%v", err)
	}
	if got := string(tgt.tars[isoTestDir]); got != "FAKETAR" {
		t.Fatalf("target tar at same path = %q (tars=%v)", got, tgt.tars)
	}
	if len(res.Restored) != 1 || res.Restored[0] != isoTestDir {
		t.Fatalf("restored=%v", res.Restored)
	}
	if !strings.Contains(res.Note, isoTestDir) {
		t.Fatalf("note should name restored path: %q", res.Note)
	}
	if src.getTarCalls != 1 {
		t.Fatalf("getTarCalls=%d", src.getTarCalls)
	}
}

func TestHarvestOversizeFallsBackToPatchExport(t *testing.T) {
	src := isoTestSource(maxIsolationTarBytes+1, " M main.go\n")
	tgt := newFakeIsoTarget()
	h := harvestIsolation(context.Background(), src, "2048", nil, time.Now())
	defer h.cleanup()
	if src.getTarCalls != 0 {
		t.Fatalf("oversize dir must not be tar-harvested, calls=%d", src.getTarCalls)
	}
	res, err := restoreIsolationWork(context.Background(), tgt, h, "tr-2048")
	if err != nil {
		t.Fatalf("restore err=%v", err)
	}
	if len(res.Patched) != 1 || res.Patched[0] != isoTestDir {
		t.Fatalf("patched=%v warnings=%v", res.Patched, res.Warnings)
	}
	patchKey := isoTestDir + "/.bridge-preserve/tr-2048/work-0.patch"
	if got := string(tgt.files[patchKey]); !strings.Contains(got, "diff --git") {
		t.Fatalf("patch at %s = %q files=%v", patchKey, got, tgt.files)
	}
	if _, ok := tgt.files[isoTestDir+"/.bridge-preserve/tr-2048/iso-manifest.json"]; !ok {
		t.Fatalf("manifest missing: %v", tgt.files)
	}
	joined := strings.Join(res.Warnings, " ")
	if !strings.Contains(joined, "limit") && !strings.Contains(joined, "patch") {
		t.Fatalf("oversize must warn: %v", res.Warnings)
	}
	if !strings.Contains(res.Note, ".bridge-preserve") {
		t.Fatalf("note should point at patch export: %q", res.Note)
	}
}

func TestHarvestSourceUnreachableNote(t *testing.T) {
	src := isoTestSource(1, " M x\n")
	src.execErr = errString("dial refused")
	h := harvestIsolation(context.Background(), src, "2048", nil, time.Now())
	if !h.Unreachable {
		t.Fatalf("expected unreachable, got %+v", h)
	}
	tgt := newFakeIsoTarget()
	res, err := restoreIsolationWork(context.Background(), tgt, h, "2048")
	if err != nil {
		t.Fatalf("unreachable must not error the migration: %v", err)
	}
	if !strings.Contains(res.Note, "不可达") || !strings.Contains(res.Note, "/tmp/lane-*") {
		t.Fatalf("note=%q", res.Note)
	}
	if len(tgt.tars) != 0 || len(tgt.files) != 0 {
		t.Fatalf("target must stay untouched: tars=%v files=%v", tgt.tars, tgt.files)
	}
}

// 干净的非仓库目录保持零动作（旧回归口径）。
func TestHarvestCleanNonRepoDirZeroAction(t *testing.T) {
	src := isoTestSource(4096, "")
	src.repos = ""
	tgt := newFakeIsoTarget()
	h := harvestIsolation(context.Background(), src, "2048", nil, time.Now())
	defer h.cleanup()
	if src.getTarCalls != 0 {
		t.Fatalf("clean non-repo dir must not be tar-harvested")
	}
	res, err := restoreIsolationWork(context.Background(), tgt, h, "2048")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if res.Note != "" || len(res.Restored) != 0 || len(res.Patched) != 0 || len(tgt.tars) != 0 || len(tgt.files) != 0 {
		t.Fatalf("clean non-repo dir must be zero-action: res=%+v tars=%v files=%v", res, tgt.tars, tgt.files)
	}
}

// MIGRATION-WORKTREE-PRESERVE（20261218）：干净 clone 也必须整包保留 git
// 状态（旧实现按 dirty 跳过，导致 6159/6183 迁移丢 clone）。
func TestHarvestCleanRepoPreserved(t *testing.T) {
	src := isoTestSource(4096, "")
	src.repoInfo = "@HEAD\n" + testHead + "\n@BRANCH\nfix/okx\n@STATUS\n@UNTRACKED\n@GITDIR\n/work/okx/.git\n@ENDMULTI\n"
	tgt := newFakeIsoTarget()
	h := harvestIsolation(context.Background(), src, "2048", nil, time.Now())
	defer h.cleanup()
	if src.getTarCalls != 1 {
		t.Fatalf("clean git repo must be tar-harvested, calls=%d", src.getTarCalls)
	}
	if len(h.Dirs) != 1 || h.Dirs[0].Spool == "" {
		t.Fatalf("clean repo spool missing: %+v warnings=%v", h.Dirs, h.warnings())
	}
	res, err := restoreIsolationWork(context.Background(), tgt, h, "2048")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if len(res.Restored) != 1 || res.Restored[0] != isoTestDir {
		t.Fatalf("clean repo not restored: %+v", res)
	}
}

func TestIsolationExplicitDirsIncludeSessionWorkspace(t *testing.T) {
	r := &acpRunner{cfg: &acpConfig{trace: "complete25", localCwd: "/tmp", remoteCwd: "/work"}}
	r.noteSessionCwd("/work/okx")
	dirs := r.isolationExplicitDirs()
	joined := strings.Join(dirs, ",")
	if !strings.Contains(joined, "/work/okx") {
		t.Fatalf("session workspace /work/okx not explicit: %v", dirs)
	}
	if strings.Contains(joined, ",/work,") || strings.HasSuffix(joined, "/work") || strings.Contains(joined, ",/tmp,") {
		t.Fatalf("unsafe root leaked into explicit dirs: %v", dirs)
	}
	// 控制面拼写也映射到执行端 /work 拼写。
	r2 := &acpRunner{cfg: &acpConfig{trace: "t", localCwd: "/tmp", remoteCwd: "/work"}}
	r2.cfg.fwd = pathrewrite.New(map[string]string{"/home/collin/okx": "/work/okx"}, false)
	r2.cfg.rev = pathrewrite.New(map[string]string{"/home/collin/okx": "/work/okx"}, true)
	r2.noteSessionCwd("/home/collin/okx")
	dirs = r2.isolationExplicitDirs()
	if !strings.Contains(strings.Join(dirs, ","), "/work/okx") {
		t.Fatalf("mapped session workspace missing from explicit dirs: %v", dirs)
	}
}

func TestExplicitPreserveDirsEnv(t *testing.T) {
	got := explicitPreserveDirs([]string{"A=1", "BRIDGE_PRESERVE_DIRS=/tmp/lane-a:/work/share/../etc:/work/share-bundle-1"})
	if len(got) != 2 || got[0] != "/tmp/lane-a" || got[1] != "/work/share-bundle-1" {
		t.Fatalf("got=%v", got)
	}
}

// V3-1248：发现脚本必须覆盖 /work/bridge-<lane>-uniq 这类隔离 worktree，
// 不能只扫 /tmp/lane-* 与 /work/lane-*（修前红：旧脚本无 /work/bridge-*）。
func TestIsolationDiscoveryCoversBridgeWorktreeDirs(t *testing.T) {
	const wt = "/work/bridge-migwork1248-uniq"
	now := time.Now().Unix()
	src := isoTestSource(4096, " M main.go\n?? new.txt\n")
	src.discovery = fmt.Sprintf("DIR\t%s\t%d\t%d\n", wt, now, 4096)
	src.repos = "REPO\t" + wt + "\tworktree\n"
	src.repoInfo = "@HEAD\n" + testHead + "\n@BRANCH\nfix/x\n@STATUS\n M main.go\n?? new.txt\n" +
		"@UNTRACKED\nnew.txt\n@GITDIR\n/work/bridge/.git/worktrees/bridge-migwork1248-uniq\n@ENDMULTI\n"
	h := harvestIsolation(context.Background(), src, "1248", nil, time.Now())
	defer h.cleanup()
	if h.Unreachable || len(h.Dirs) != 1 || h.Dirs[0].Path != wt {
		t.Fatalf("harvest=%+v err=%v", h.Dirs, h.Err)
	}
	if len(h.Dirs[0].Repos) != 1 || !h.Dirs[0].Repos[0].dirty() {
		t.Fatalf("worktree repo not harvested: %+v", h.Dirs[0].Repos)
	}
	if len(src.execs) == 0 || !strings.Contains(src.execs[0], "/work/bridge-*") || !strings.Contains(src.execs[0], "/work/*-*") {
		t.Fatalf("discovery script must scan /work/bridge-* and /work/*-*: %q", src.execs)
	}
}

// V3-1248：模拟迁移丢 linked worktree（tar 不含 .git 元数据）后探针失败，
// 必须 fail-loud 告警 + 导出 WIP 恢复包 + 把恢复指引写进 resume note。
func TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint(t *testing.T) {
	const wt = "/work/bridge-migwork1248-uniq"
	now := time.Now().Unix()
	src := isoTestSource(4096, " M main.go\n?? new.txt\n")
	src.discovery = fmt.Sprintf("DIR\t%s\t%d\t%d\n", wt, now, 4096)
	src.repos = "REPO\t" + wt + "\tworktree\n"
	src.repoInfo = "@HEAD\n" + testHead + "\n@BRANCH\nfix/x\n@STATUS\n M main.go\n?? new.txt\n" +
		"@UNTRACKED\nnew.txt\n@GITDIR\n/work/bridge/.git/worktrees/bridge-migwork1248-uniq\n@ENDMULTI\n"
	tgt := newFakeIsoTarget()
	tgt.gitProbeFail = true
	h := harvestIsolation(context.Background(), src, "tr-wt", nil, time.Now())
	defer h.cleanup()
	res, err := restoreIsolationWork(context.Background(), tgt, h, "tr-wt")
	if err != nil {
		t.Fatalf("restore err=%v", err)
	}
	warn := strings.Join(res.Warnings, " ")
	if !strings.Contains(warn, "worktree") {
		t.Fatalf("worktree probe failure must be explicit: warnings=%v", res.Warnings)
	}
	if !strings.Contains(res.Note, ".bridge-preserve") || !strings.Contains(res.Note, "恢复指引") || !strings.Contains(res.Note, "worktree") {
		t.Fatalf("resume note must include recovery guidance: %q", res.Note)
	}
	dir := wt + "/.bridge-preserve/tr-wt"
	if got := string(tgt.files[dir+"/work-0.patch"]); !strings.Contains(got, "diff --git") {
		t.Fatalf("work-0.patch = %q files=%v", got, tgt.files)
	}
	if got := string(tgt.files[dir+"/untracked-0.txt"]); !strings.Contains(got, "new.txt") {
		t.Fatalf("untracked-0.txt = %q", got)
	}
	var man isoManifest
	if err := json.Unmarshal(tgt.files[dir+"/iso-manifest.json"], &man); err != nil {
		t.Fatalf("manifest parse: %v", err)
	}
	if man.Mode != "restored-wip-checkpoint" || len(man.Repos) != 1 {
		t.Fatalf("manifest = %+v", man)
	}
	if !strings.Contains(string(tgt.files[dir+"/iso-manifest.json"]), `"is_worktree": true`) {
		t.Fatalf("manifest missing worktree marker: %s", tgt.files[dir+"/iso-manifest.json"])
	}
	if !strings.Contains(string(tgt.files[dir+"/recovery.txt"]), "worktree") {
		t.Fatalf("recovery.txt missing: %v", tgt.files)
	}
}
