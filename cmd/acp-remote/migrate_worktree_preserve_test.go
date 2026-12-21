package main

// V3-1248：模拟迁移丢 linked worktree 的端到端回归。
//
// 用真实 git 创建主仓 + linked worktree（含未提交修改/未跟踪文件），
// harvest 后删除源目录模拟旧主机/旧租约消失；再用与服务端一致、
// 会跳过 .git 的 tar 恢复到目标同名路径，验证：
//   - worktree 被识别并整包收获；
//   - 未提交文件/未跟踪文件恢复到位；
//   - git 元数据缺失时 fail-loud 告警并导出 .bridge-preserve/<trace>/ 恢复包
//     与恢复指引（修前红：旧实现只发一条 probe failed，不导出恢复包/指引）。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
)

type localIsoSource struct {
	discoveryOut string
	tarCalls     int
}

func (s *localIsoSource) Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	joined := strings.Join(r.Argv, " ")
	// 隔离发现脚本用真实 shell 会扫宿主 /work；测试用显式目录，直接回放发现结果。
	if strings.Contains(joined, "printf 'DIR") {
		if onEvent != nil && s.discoveryOut != "" {
			onEvent(client.Event{D: s.discoveryOut})
		}
		return 0, nil
	}
	return runLocalExec(ctx, r, onEvent)
}

func (s *localIsoSource) GetTar(ctx context.Context, src string) (io.ReadCloser, error) {
	s.tarCalls++
	var buf bytes.Buffer
	// 与 internal/server/fs.go 的 handleFSGet 一致：TarGz 默认跳过 .git。
	if err := archive.TarGz(&buf, src, archive.Options{MaxFileSize: 256 << 20}); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

type localIsoTarget struct{}

func (t *localIsoTarget) Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	return runLocalExec(ctx, r, onEvent)
}

func (t *localIsoTarget) PutFile(_ context.Context, remoteDir, name string, data []byte, mode int64) error {
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(remoteDir, name), data, os.FileMode(mode))
}

func (t *localIsoTarget) PutTar(_ context.Context, dest string, r io.Reader) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	_, err := archive.ExtractTarGz(r, dest)
	return err
}

func runLocalExec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error) {
	if len(r.Argv) == 0 {
		return 0, fmt.Errorf("empty argv")
	}
	cwd := r.Cwd
	if cwd == "" {
		cwd = "/tmp"
	}
	timeout := time.Duration(r.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, r.Argv[0], r.Argv[1:]...)
	cmd.Dir = cwd
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if stdout.Len() > 0 && onEvent != nil {
		onEvent(client.Event{D: stdout.String()})
	}
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// tarHeaderNames 仅用于调试/断言 tar 不包含 .git。
func tarHeaderNames(t *testing.T, data []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar read: %v", err)
		}
		names = append(names, h.Name)
	}
	return names
}

func TestSimulatedMigrationLosesLinkedWorktreeFilesAndCheckpoint(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wt := filepath.Join(root, "bridge-migwork-sim-uniq")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "init", "-q")
	write(filepath.Join(mainRepo, "a.txt"), "base\n")
	runGit(mainRepo, "add", "-A")
	runGit(mainRepo, "commit", "-q", "-m", "init")
	runGit(mainRepo, "worktree", "add", "-q", "-b", "fix/sim-wt", wt)

	// 迁移前未提交工作：已跟踪修改 + 未跟踪文件。
	write(filepath.Join(wt, "a.txt"), "base\nwip-uncommitted\n")
	write(filepath.Join(wt, "untracked.txt"), "new work\n")

	now := time.Now().Unix()
	src := &localIsoSource{discoveryOut: fmt.Sprintf("DIR\t%s\t%d\t%d\n", wt, now, 4096)}
	h := harvestIsolation(context.Background(), src, "tr-simworktree", []string{wt}, time.Now().Add(24*time.Hour))
	defer h.cleanup()
	if h.Unreachable || len(h.Dirs) != 1 {
		t.Fatalf("harvest=%+v err=%v", h.Dirs, h.Err)
	}
	d := h.Dirs[0]
	if d.Path != wt || len(d.Repos) != 1 {
		t.Fatalf("dir harvest=%+v repos=%+v", d, d.Repos)
	}
	if !d.Repos[0].dirty() {
		t.Fatalf("linked worktree not detected/dirty: %+v", d.Repos[0])
	}
	if !strings.Contains(d.Repos[0].Diff, "wip-uncommitted") {
		t.Fatalf("diff missing uncommitted edit: %q", d.Repos[0].Diff)
	}
	if d.Spool == "" {
		t.Fatalf("dirty worktree should be tar-spooled: warnings=%v", d.Warnings)
	}
	// 模拟服务端 tar：.git（worktree 的 gitdir 指针）不随整包迁移。
	if _, err := os.Stat(filepath.Join(wt, ".git")); err != nil {
		t.Fatalf("precondition: worktree .git file missing: %v", err)
	}

	// 模拟迁移后旧租约/旧主机消失：删除主仓与 worktree。
	if err := os.RemoveAll(mainRepo); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}

	tgt := &localIsoTarget{}
	res, err := restoreIsolationWork(context.Background(), tgt, h, "tr-simworktree")
	if err != nil {
		t.Fatalf("restore err=%v", err)
	}
	if len(res.Restored) != 1 || res.Restored[0] != wt {
		t.Fatalf("restored=%v warnings=%v", res.Restored, res.Warnings)
	}
	// 未提交内容/未跟踪内容必须已恢复到位。
	gotA, err := os.ReadFile(filepath.Join(wt, "a.txt"))
	if err != nil {
		t.Fatalf("restored a.txt: %v", err)
	}
	if !strings.Contains(string(gotA), "wip-uncommitted") {
		t.Fatalf("restored a.txt = %q", gotA)
	}
	gotU, err := os.ReadFile(filepath.Join(wt, "untracked.txt"))
	if err != nil || string(gotU) != "new work\n" {
		t.Fatalf("restored untracked.txt = %q err=%v", gotU, err)
	}

	// 新主机上 worktree .git 元数据缺失：必须告警 + 导出恢复包 + 恢复指引。
	warn := strings.Join(res.Warnings, " ")
	if !strings.Contains(warn, "worktree") || !strings.Contains(warn, ".bridge-preserve") {
		t.Fatalf("missing worktree fail-loud warning: %v", res.Warnings)
	}
	if !strings.Contains(res.Note, "恢复指引") || !strings.Contains(res.Note, ".bridge-preserve") {
		t.Fatalf("resume note missing recovery guidance: %q", res.Note)
	}
	bundle := filepath.Join(wt, ".bridge-preserve", "tr-simworktree")
	patch, err := os.ReadFile(filepath.Join(bundle, "work-0.patch"))
	if err != nil {
		t.Fatalf("recovery patch missing: %v files=%v", err, res.Warnings)
	}
	if !strings.Contains(string(patch), "wip-uncommitted") {
		t.Fatalf("recovery patch = %q", patch)
	}
	if b, err := os.ReadFile(filepath.Join(bundle, "untracked-0.txt")); err != nil || !strings.Contains(string(b), "untracked.txt") {
		t.Fatalf("recovery untracked list = %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(bundle, "recovery.txt")); err != nil || !strings.Contains(string(b), "worktree") {
		t.Fatalf("recovery.txt = %q err=%v", b, err)
	}
	rawMan, err := os.ReadFile(filepath.Join(bundle, "iso-manifest.json"))
	if err != nil {
		t.Fatalf("iso-manifest missing: %v", err)
	}
	var man isoManifest
	if err := json.Unmarshal(rawMan, &man); err != nil {
		t.Fatalf("manifest parse: %v", err)
	}
	if man.Mode != "restored-wip-checkpoint" || len(man.Repos) != 1 {
		t.Fatalf("manifest = %+v", man)
	}
	if !strings.Contains(string(rawMan), `"is_worktree": true`) {
		t.Fatalf("manifest missing worktree marker: %s", rawMan)
	}
}

// 防止误改 server 行为假设：验证 archive.TarGz 确实不打包 .git。
func TestArchiveTarGzSkipsWorktreeGitFile(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "x")
	write(".git", "gitdir: /tmp/elsewhere\n")
	var buf bytes.Buffer
	if err := archive.TarGz(&buf, root, archive.Options{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range tarHeaderNames(t, buf.Bytes()) {
		if n == ".git" || strings.HasPrefix(n, ".git/") {
			t.Fatalf("tar unexpectedly contains .git: %v", n)
		}
	}
}
