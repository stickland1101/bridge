package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// localSnapshotExec 在测试进程里直接跑 argv，模拟租约 executor；可选覆盖
// 发现脚本输出，避免宿主 /tmp 下其它 lane 目录干扰。
type localSnapshotExec struct {
	discoveryOverride string
}

func (e *localSnapshotExec) Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	if e.discoveryOverride != "" && strings.Contains(strings.Join(r.Argv, " "), "printf 'DIR") {
		if onEvent != nil {
			onEvent(client.Event{D: e.discoveryOverride})
		}
		return 0, nil
	}
	return runLocalExec(ctx, r, onEvent)
}

// b64SnapshotExec 把本地 stdout 模拟成真实 executor 的 base64 out 事件，
// 覆盖 client/server 线上编码路径。
type b64SnapshotExec struct{ inner snapshotExecer }

func (e b64SnapshotExec) Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	return e.inner.Exec(ctx, r, func(ev client.Event) {
		if onEvent == nil {
			return
		}
		if ev.T == "" && ev.D != "" {
			onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(ev.D))})
			return
		}
		onEvent(ev)
	})
}

func gitTestEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitTestEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initSnapshotRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "init", "-q")
	writeTestFile(t, filepath.Join(dir, "a.txt"), "base\n")
	writeTestFile(t, filepath.Join(dir, "config", "secret.txt"), "base-secret\n")
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "commit", "-q", "-m", "base")
}

func TestSessionGitSnapshotIntervalEnv(t *testing.T) {
	if got := sessionGitIntervalFromEnv(func(string) string { return "" }); got != 90*time.Second {
		t.Fatalf("默认周期 = %s, want 90s", got)
	}
	if got := sessionGitIntervalFromEnv(func(k string) string {
		if k == "BRIDGE_SESSION_GIT_INTERVAL" {
			return "75s"
		}
		return ""
	}); got != 75*time.Second {
		t.Fatalf("env duration = %s", got)
	}
	if got := sessionGitIntervalFromEnv(func(k string) string {
		if k == "BRIDGE_SESSION_GIT_SNAPSHOT_INTERVAL" {
			return "45"
		}
		return ""
	}); got != 45*time.Second {
		t.Fatalf("env seconds = %s", got)
	}
	if got := sessionGitIntervalFromEnv(func(string) string { return "bogus" }); got != 90*time.Second {
		t.Fatalf("非法 env 应回默认 90s, got %s", got)
	}
}

func TestSnapshotSkipRules(t *testing.T) {
	cases := []struct {
		path string
		size int64
		want string
	}{
		{".env", 10, "credential"},
		{".env.local", 10, "credential"},
		{"lane.env", 10, "credential"},
		{"config/credentials.json", 10, "credential"},
		{"my_secret.txt", 10, "credential"},
		{"certs/server.pem", 10, "credential"},
		{"certs/server.key", 10, "credential"},
		{".git/config", 10, "credential"},
		{".gitconfig", 10, "credential"},
		{"node_modules/pkg/index.js", 10, "generated"},
		{"dist/app.js", 10, "generated"},
		{"x.pyc", 10, "generated"},
		{"app.min.js", 10, "generated"},
		{"logo.png", 10, "binary"},
		{"archive.zip", 10, "binary"},
		{"big.txt", gitSnapshotMaxUntrackedFile + 1, "large"},
		{"src/main.go", 100, ""},
	}
	for _, tc := range cases {
		if got := classifySnapshotPath(tc.path, tc.size); got != tc.want {
			t.Errorf("classify(%q,%d)=%q want %q", tc.path, tc.size, got, tc.want)
		}
	}
}

// FAIL_TO_PASS 核心：旧路径 captureGit(localCwd=/tmp) 必为 nil；新路径经
// executor API 抓到隔离仓库的 diff HEAD + 未跟踪文件内容 + HEAD/分支并落盘。
func TestRemoteGitSnapshotCaptureAndStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lane-snap")
	initSnapshotRepo(t, dir)
	head := runGitT(t, dir, "rev-parse", "HEAD")

	// 旧行为复现：控制面 localCwd=/tmp 不是 git 仓库 -> nil（没有快照）。
	legacy := captureGit("/tmp")
	if legacy != nil {
		t.Fatalf("fixture 预期 /tmp 非 git 仓库，captureGit(/tmp) 应 nil, got %+v", legacy)
	}
	if snap := captureGit(filepath.Join(t.TempDir(), "not-a-repo")); snap != nil {
		t.Fatalf("非 git 目录应 nil, got %+v", snap)
	}

	// 未提交修改 + 未跟踪文件 + 凭据/大文件/二进制/生成物。
	writeTestFile(t, filepath.Join(dir, "a.txt"), "base\nwip-uncommitted\n")
	writeTestFile(t, filepath.Join(dir, "config", "secret.txt"), "TRACKED_SECRET_VALUE_XYZ\n")
	writeTestFile(t, filepath.Join(dir, "newdir", "new.txt"), "hello untracked\n")
	writeTestFile(t, filepath.Join(dir, ".env"), "SNAPSHOT_SECRET_VALUE_XYZ=1\n")
	writeTestFile(t, filepath.Join(dir, "credentials.json"), `{"token":"SNAPSHOT_SECRET_VALUE_XYZ"}`)
	writeTestFile(t, filepath.Join(dir, "big.txt"), strings.Repeat("A", gitSnapshotMaxUntrackedFile+128))
	writeTestFile(t, filepath.Join(dir, "weird.txt"), "abc\x00def")
	writeTestFile(t, filepath.Join(dir, "dist", "out.js"), "generated\n")

	home := t.TempDir()
	t.Setenv("HOME", home)
	trace, sid := "tr-snap-test", "sid-snap-test"
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, trace, sid, []string{dir}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("captureRemoteGitSnapshot: %v", err)
	}
	if snap == nil || snap.Head != head || !snap.Dirty || !strings.Contains(snap.Diff, "wip-uncommitted") {
		t.Fatalf("snapshot 内容不对: %+v", snap)
	}
	if len(snap.Repos) != 1 || snap.Repos[0].Path != dir {
		t.Fatalf("repos=%+v", snap.Repos)
	}
	var foundNew bool
	for _, f := range snap.UntrackedContents {
		if f.Path == "newdir/new.txt" && f.Content == "hello untracked\n" {
			foundNew = true
		}
		if strings.Contains(f.Content, "SNAPSHOT_SECRET_VALUE_XYZ") || strings.Contains(f.Content, "TRACKED_SECRET_VALUE_XYZ") {
			t.Fatalf("凭据内容泄漏进快照: %+v", f)
		}
	}
	if !foundNew {
		t.Fatalf("未跟踪文件内容缺失: %+v", snap.UntrackedContents)
	}
	skipped := map[string]string{}
	for _, sk := range snap.Skipped {
		skipped[sk.Path] = sk.Reason
	}
	wantSkip := map[string]string{
		".env":              "credential",
		"credentials.json":  "credential",
		"config/secret.txt": "credential",
		"big.txt":           "large",
		"weird.txt":         "binary",
		"dist/out.js":       "generated",
	}
	for p, reason := range wantSkip {
		if skipped[p] != reason {
			t.Errorf("skipped[%q]=%q want %q (all=%v)", p, skipped[p], reason, skipped)
		}
	}
	rawSnap, _ := json.Marshal(snap)
	if strings.Contains(string(rawSnap), "SNAPSHOT_SECRET_VALUE_XYZ") || strings.Contains(string(rawSnap), "TRACKED_SECRET_VALUE_XYZ") {
		t.Fatalf("快照 JSON 泄漏凭据内容: %s", rawSnap)
	}

	writeGitSnapshot(trace, sid, snap)
	latestPath := filepath.Join(home, ".local", "state", "bridge", "session-git", trace+".json")
	raw, err := os.ReadFile(latestPath)
	if err != nil {
		t.Fatalf("最新快照未落盘 %s: %v", latestPath, err)
	}
	if st, _ := os.Stat(latestPath); st != nil && st.Mode().Perm() != 0o600 {
		t.Fatalf("latest mode=%o want 600", st.Mode().Perm())
	}
	if !strings.Contains(string(raw), `"repos"`) || !strings.Contains(string(raw), `"head"`) {
		t.Fatalf("落盘内容缺字段: %s", raw)
	}
	loaded, loadedPath := latestControlPlaneSnapshot(trace, sid)
	if loaded == nil || loaded.Head != head || len(loaded.Repos) != 1 {
		t.Fatalf("读回快照失败: %+v path=%s", loaded, loadedPath)
	}
	// 原子写无 temp 残留；历史按会话保留最近 N 份。
	entries, _ := os.ReadDir(filepath.Join(home, ".local", "state", "bridge", "session-git"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".snap-") {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
	for i := 0; i < gitSnapshotKeepHistory+4; i++ {
		snap.At++
		writeGitSnapshot(trace, sid, snap)
	}
	histDir := filepath.Join(home, ".local", "state", "bridge", "session-git", sid)
	hist, _ := os.ReadDir(histDir)
	nHist := 0
	for _, e := range hist {
		if strings.HasPrefix(e.Name(), "snapshot-") && strings.HasSuffix(e.Name(), ".json") {
			nHist++
		}
	}
	if nHist != gitSnapshotKeepHistory {
		t.Fatalf("历史快照保留 %d 份, want %d", nHist, gitSnapshotKeepHistory)
	}
}

func TestRemoteGitSnapshotDiffCap(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lane-bigdiff")
	initSnapshotRepo(t, dir)
	// 300KiB 改动，单文件 <2MiB（不触发 large skip），但 diff 超过 256KiB 上限。
	writeTestFile(t, filepath.Join(dir, "bigdiff.txt"), strings.Repeat("0123456789abcdef\n", 20000))
	runGitT(t, dir, "add", "bigdiff.txt")
	runGitT(t, dir, "commit", "-q", "-m", "big file base")
	writeTestFile(t, filepath.Join(dir, "bigdiff.txt"), strings.Repeat("fedcba9876543210\n", 20000))
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-bigdiff", "sid-bigdiff", []string{dir}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil || len(snap.Repos) != 1 {
		t.Fatalf("capture err=%v snap=%+v", err, snap)
	}
	r := snap.Repos[0]
	if !r.DiffTruncated || len(r.Diff) > gitSnapshotMaxDiff {
		t.Fatalf("diff 未按 256KiB 截断: truncated=%v len=%d", r.DiffTruncated, len(r.Diff))
	}
	var sawCap bool
	for _, sk := range r.Skipped {
		if sk.Reason == "diff_truncated_at_256KiB_cap" {
			sawCap = true
		}
	}
	if !sawCap {
		t.Fatalf("截断未记入 skipped: %+v", r.Skipped)
	}
}

func TestRemoteGitSnapshotDoesNotGrabOtherLane(t *testing.T) {
	root := t.TempDir()
	ours := filepath.Join(root, "lane-tr-mine-123")
	other := filepath.Join(root, "lane-other-999")
	initSnapshotRepo(t, ours)
	initSnapshotRepo(t, other)
	writeTestFile(t, filepath.Join(ours, "a.txt"), "base\nmine\n")
	writeTestFile(t, filepath.Join(other, "a.txt"), "base\nother\n")
	oldTime := time.Now().Add(-24 * time.Hour).Unix()
	now := time.Now().Unix()
	discovery := fmt.Sprintf("DIR\t%s\t%d\t4096\nDIR\t%s\t%d\t4096\n", ours, now, other, oldTime)
	ex := b64SnapshotExec{inner: &localSnapshotExec{discoveryOverride: discovery}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-mine", "sid-mine", nil, time.Now())
	if err != nil || snap == nil {
		t.Fatalf("capture err=%v snap=%+v", err, snap)
	}
	if len(snap.Repos) != 1 || snap.Repos[0].Path != ours {
		t.Fatalf("应只抓本会话目录，不该抓别的 lane: %+v", snap.Repos)
	}
}

// 验证 sessionSync.gitSync 的周期接线：经真实 HTTP client.Exec 抓远端快照，
// 落在 session-git/<trace>.json；周期内后续变更会刷新快照。
func TestSessionSyncerGitSyncRemoteSnapshotPeriodic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lane-periodic")
	initSnapshotRepo(t, dir)
	head := runGitT(t, dir, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(dir, "a.txt"), "base\nperiodic-wip-1\n")
	writeTestFile(t, filepath.Join(dir, "new.txt"), "periodic untracked\n")

	home := t.TempDir()
	t.Setenv("HOME", home)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var er client.ExecReq
		if err := json.NewDecoder(req.Body).Decode(&er); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		enc := json.NewEncoder(w)
		if strings.Contains(strings.Join(er.Argv, " "), "printf 'DIR") {
			now := time.Now().Unix()
			_ = enc.Encode(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(
				fmt.Sprintf("DIR\t%s\t%d\t4096\n", dir, now)))})
			_ = enc.Encode(client.Event{T: "exit"})
			return
		}
		var raw bytes.Buffer
		code, err := runLocalExec(req.Context(), er, func(ev client.Event) { raw.WriteString(ev.D) })
		if err != nil {
			code = 1
		}
		if raw.Len() > 0 {
			_ = enc.Encode(client.Event{T: "out", D: base64.StdEncoding.EncodeToString(raw.Bytes())})
		}
		_ = enc.Encode(client.Event{T: "exit", Code: code})
	}))
	defer srv.Close()

	r, _ := testRunner(t, nil)
	r.cfg.trace = "tr-periodic"
	r.envPairs = []string{"BRIDGE_PRESERVE_DIRS=" + dir}
	r.startedAt = time.Now()
	s := &sessionSyncer{r: r, sid: "sid-periodic", remoteGitInterval: 40 * time.Millisecond, stopc: make(chan struct{})}
	c := client.New(client.Backend{Name: "fake-exec", URL: srv.URL})

	// /tmp 旧路径必 nil（fixture）。
	if captureGit("/tmp") != nil {
		t.Fatal("fixture 预期 /tmp 非 git 仓库")
	}
	s.gitSync(context.Background(), c, "tick")
	latest := filepath.Join(home, ".local", "state", "bridge", "session-git", "tr-periodic.json")
	raw, err := os.ReadFile(latest)
	if err != nil {
		t.Fatalf("周期快照未落盘 %s: %v", latest, err)
	}
	var snap gitSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Head != head || !strings.Contains(snap.Diff, "periodic-wip-1") {
		t.Fatalf("快照缺 HEAD/diff: %+v", snap)
	}
	if len(snap.Repos) != 1 || len(snap.Repos[0].UntrackedContents) == 0 ||
		snap.Repos[0].UntrackedContents[0].Path != "new.txt" {
		t.Fatalf("快照缺未跟踪内容: %+v", snap.Repos)
	}

	// 周期内改动 + 等过一个周期后再抓，应刷新到第二版。
	writeTestFile(t, filepath.Join(dir, "a.txt"), "base\nperiodic-wip-2\n")
	s.gitSync(context.Background(), c, "immediate-throttled")
	raw2, _ := os.ReadFile(latest)
	if strings.Contains(string(raw2), "periodic-wip-2") {
		t.Fatal("未到周期不应立刻刷新")
	}
	time.Sleep(60 * time.Millisecond)
	s.gitSync(context.Background(), c, "next-period")
	raw3, _ := os.ReadFile(latest)
	if !strings.Contains(string(raw3), "periodic-wip-2") {
		t.Fatalf("下个周期未刷新快照: %s", raw3)
	}
}

func TestRestoreGitSnapshotIsolation(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "lane-restore")
	initSnapshotRepo(t, src)
	head := runGitT(t, src, "rev-parse", "HEAD")
	cleanClone := filepath.Join(root, "clean-clone")
	runGitT(t, root, "clone", "-q", src, cleanClone)

	writeTestFile(t, filepath.Join(src, "a.txt"), "base\nwip-restored\n")
	writeTestFile(t, filepath.Join(src, "newdir", "new.txt"), "restored untracked\n")
	writeTestFile(t, filepath.Join(src, ".env"), "RESTORE_SECRET_DO_NOT_LEAK=1\n")

	home := t.TempDir()
	t.Setenv("HOME", home)
	trace, sid := "tr-restore", "sid-restore"
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, trace, sid, []string{src}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: %v", err)
	}
	writeGitSnapshot(trace, sid, snap)
	loaded, snapPath := latestControlPlaneSnapshot(trace, sid)
	if loaded == nil || loaded.Head != head {
		t.Fatalf("load snapshot failed: %+v path=%s", loaded, snapPath)
	}

	// 模拟源租约消失：删除源目录，用同 HEAD 的干净克隆作为新租约同名目录。
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cleanClone, src); err != nil {
		t.Fatal(err)
	}
	res, err := restoreGitSnapshotIsolation(context.Background(), &localIsoTarget{}, loaded, trace, snapPath)
	if err != nil {
		t.Fatalf("restore err=%v res=%+v", err, res)
	}
	if len(res.Restored) != 1 || res.Restored[0] != src {
		t.Fatalf("restored=%v note=%s", res.Restored, res.Note)
	}
	for _, want := range []string{"控制面周期快照", "跳过清单", ".env", "恢复路径"} {
		if !strings.Contains(res.Note, want) {
			t.Errorf("note 缺 %q: %s", want, res.Note)
		}
	}
	gotA, _ := os.ReadFile(filepath.Join(src, "a.txt"))
	if string(gotA) != "base\nwip-restored\n" {
		t.Fatalf("a.txt 未恢复: %q", gotA)
	}
	gotNew, _ := os.ReadFile(filepath.Join(src, "newdir", "new.txt"))
	if string(gotNew) != "restored untracked\n" {
		t.Fatalf("untracked 未恢复: %q", gotNew)
	}
	if _, err := os.Stat(filepath.Join(src, ".env")); err == nil {
		t.Fatal("凭据 .env 不应被恢复")
	}
	status := runGitT(t, src, "status", "--porcelain")
	if !strings.Contains(status, "M a.txt") || !strings.Contains(status, "?? newdir/") {
		t.Fatalf("恢复后 git status 不含脏态:\n%s", status)
	}
}

func TestRestoreGitSnapshotHeadMismatchDegrades(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "lane-mismatch")
	initSnapshotRepo(t, src)
	cleanClone := filepath.Join(root, "clean-clone")
	runGitT(t, root, "clone", "-q", src, cleanClone)
	writeTestFile(t, filepath.Join(src, "a.txt"), "base\nmismatch-wip\n")
	writeTestFile(t, filepath.Join(src, "new.txt"), "mismatch untracked\n")
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, "tr-mismatch", "sid-mismatch", []string{src}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: %v", err)
	}
	// 模拟源消失 + 目标同名目录是同仓但 HEAD 已前进。
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cleanClone, src); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(src, "other.txt"), "new head\n")
	runGitT(t, src, "add", "other.txt")
	runGitT(t, src, "commit", "-q", "-m", "target moved")
	targetHead := runGitT(t, src, "rev-parse", "HEAD")
	if targetHead == snap.Head {
		t.Fatal("测试需要 HEAD 不一致")
	}
	res, err := restoreGitSnapshotIsolation(context.Background(), &localIsoTarget{}, snap, "tr-mismatch", "mem")
	if err != nil {
		t.Fatalf("降级不应返回致命错误: %v", err)
	}
	gotA, _ := os.ReadFile(filepath.Join(src, "a.txt"))
	if string(gotA) != "base\n" {
		t.Fatalf("HEAD 不一致不应强 apply: %q", gotA)
	}
	if _, err := os.Stat(filepath.Join(src, "new.txt")); err == nil {
		t.Fatal("HEAD 不一致不应把未跟踪文件直接写进工作区")
	}
	bundle := filepath.Join(src, ".bridge-preserve", "tr-mismatch")
	if _, err := os.Stat(filepath.Join(bundle, "work.patch")); err != nil {
		t.Fatalf("patch 应保留在恢复目录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bundle, "untracked-files", "new.txt")); err != nil {
		t.Fatalf("未跟踪内容应保留在恢复包: %v", err)
	}
	if !strings.Contains(res.Note, "未强 apply") || !strings.Contains(res.Note, "HEAD") {
		t.Fatalf("prompt note 缺降级提示: %s", res.Note)
	}
}

// 冒烟：真实 git 合成仓 -> 真跑远端快照 -> 控制面落盘 -> 源删除 -> 同 HEAD
// 新目录 -> 真调用恢复 -> 输出原始 git status。
func TestSmokeSessionGitSnapshotAndRestore(t *testing.T) {
	root := t.TempDir()
	trace, sid := "tr-smoke-20261218", "sid-smoke"
	src, err := os.MkdirTemp("/tmp", "lane-"+trace+"-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(src)
	initSnapshotRepo(t, src)
	head := runGitT(t, src, "rev-parse", "HEAD")
	cleanClone := filepath.Join(root, "clean-clone")
	runGitT(t, root, "clone", "-q", src, cleanClone)

	writeTestFile(t, filepath.Join(src, "a.txt"), "base\nsmoke-wip\n")
	writeTestFile(t, filepath.Join(src, "untracked.txt"), "smoke untracked\n")
	writeTestFile(t, filepath.Join(src, ".env"), "SMOKE_SECRET=1\n")

	home := t.TempDir()
	t.Setenv("HOME", home)
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	// 不传显式目录：走真实发现脚本 /tmp/lane-* + trace 名匹配；sessionStart
	// 设为未来以排除宿主上其它 lane 目录（本目录名含 trace 仍会入选）。
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, trace, sid, nil, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: err=%v snap=%+v", err, snap)
	}
	writeGitSnapshot(trace, sid, snap)
	loaded, snapPath := latestControlPlaneSnapshot(trace, sid)
	if loaded == nil {
		t.Fatal("snapshot 未落盘")
	}
	t.Logf("SMOKE snapshot path=%s head=%s diff_len=%d skipped=%v",
		snapPath, loaded.Head, len(loaded.Diff), loaded.Skipped)
	if loaded.Head != head {
		t.Fatalf("head mismatch: %s != %s", loaded.Head, head)
	}

	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cleanClone, src); err != nil {
		t.Fatal(err)
	}
	res, err := restoreGitSnapshotIsolation(context.Background(), &localIsoTarget{}, loaded, trace, snapPath)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	statusCmd := exec.Command("git", "-C", src, "status", "--porcelain")
	statusOut, serr := statusCmd.CombinedOutput()
	if serr != nil {
		t.Fatalf("git status: %v\n%s", serr, statusOut)
	}
	t.Logf("SMOKE restore note=%s", res.Note)
	t.Logf("SMOKE git status --porcelain:\n%s", strings.TrimRight(string(statusOut), "\n"))
	if !strings.Contains(string(statusOut), " M a.txt") || !strings.Contains(string(statusOut), "?? untracked.txt") {
		t.Fatalf("恢复后 dirty 态不符:\n%s", statusOut)
	}
	_ = fmt.Sprintf("")
}

func TestPruneSnapshotHistoryByteBudget(t *testing.T) {
	dir := t.TempDir()
	var names []string
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("snapshot-%020d.json", i)
		if err := os.WriteFile(filepath.Join(dir, name), bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	// keep=8 would retain all 5 by count; byte budget 250 keeps only newest 2.
	pruneSnapshotHistoryBudget(dir, 8, 250)
	for i, name := range names {
		_, err := os.Stat(filepath.Join(dir, name))
		if i < 3 && !os.IsNotExist(err) {
			t.Fatalf("old over-budget snapshot kept: %s", name)
		}
		if i >= 3 && err != nil {
			t.Fatalf("newest snapshot removed: %s err=%v", name, err)
		}
	}
	// A single newest snapshot larger than the budget must never be deleted.
	bigDir := t.TempDir()
	bigName := "snapshot-00000000000000000001.json"
	if err := os.WriteFile(filepath.Join(bigDir, bigName), bytes.Repeat([]byte("y"), 500), 0o600); err != nil {
		t.Fatal(err)
	}
	pruneSnapshotHistoryBudget(bigDir, 8, 100)
	if _, err := os.Stat(filepath.Join(bigDir, bigName)); err != nil {
		t.Fatalf("newest snapshot must always be kept: %v", err)
	}
}
