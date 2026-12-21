package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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

// 只使用基线已有的类型/字段，便于在修前（ade3cff）与修后分别运行：
// 合成仓有未提交 diff + 新未跟踪文件，控制面 localCwd=/tmp；修前
// gitSync 调 captureGit(/tmp) 恒 nil -> session-git 无文件（FAIL）；修后
// 经 executor API 抓到远端隔离仓 -> 周期内落盘含 diff/untracked/HEAD（PASS）。
func TestF2PRemoteGitSnapshotLandsInPeriod(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	dir := filepath.Join(t.TempDir(), "lane-f2p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("init", "-q")
	write(filepath.Join(dir, "a.txt"), "base\n")
	runGit("add", "-A")
	runGit("commit", "-q", "-m", "base")
	head := runGit("rev-parse", "HEAD")
	write(filepath.Join(dir, "a.txt"), "base\nf2p-uncommitted\n")
	write(filepath.Join(dir, "untracked.txt"), "f2p-untracked-content\n")

	localExec := func(ctx context.Context, er client.ExecReq, onEvent func(client.Event)) (int, error) {
		cwd := er.Cwd
		if cwd == "" {
			cwd = "/tmp"
		}
		cmd := exec.CommandContext(ctx, er.Argv[0], er.Argv[1:]...)
		cmd.Dir = cwd
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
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
		code, err := localExec(req.Context(), er, func(ev client.Event) { raw.WriteString(ev.D) })
		if err != nil {
			code = 1
		}
		if raw.Len() > 0 {
			_ = enc.Encode(client.Event{T: "out", D: base64.StdEncoding.EncodeToString(raw.Bytes())})
		}
		_ = enc.Encode(client.Event{T: "exit", Code: code})
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	r, _ := testRunner(t, nil)
	r.cfg.trace = "tr-f2p-evidence"
	r.cfg.localCwd = "/tmp" // 生产控制面占位 cwd：不是 git 仓库
	r.envPairs = []string{"BRIDGE_PRESERVE_DIRS=" + dir}
	r.startedAt = time.Now()
	s := &sessionSyncer{r: r, sid: "sid-f2p-evidence"}
	c := client.New(client.Backend{Name: "fake-exec", URL: srv.URL})
	s.gitSync(context.Background(), c, "tick")

	path := filepath.Join(home, ".local", "state", "bridge", "session-git", "tr-f2p-evidence.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("FAIL_TO_PASS: 旧 captureGit(localCwd=/tmp) 路径未产出 session-git 快照 (%s): %v", path, err)
	}
	var snap gitSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Head != head || !strings.Contains(snap.Diff, "f2p-uncommitted") ||
		!strings.Contains(string(raw), "f2p-untracked-content") {
		t.Fatalf("快照缺 diff/untracked/HEAD: head=%s raw=%s", snap.Head, raw)
	}
}
