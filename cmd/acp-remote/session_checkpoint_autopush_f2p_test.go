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

	"github.com/stickland1101/bridge/internal/client"
)

// Red fixture for MIGRATION-CHECKPOINT-AUTOPUSH:
// simulate a lane lease dying with unpushed dirty changes. On baseline the
// periodic remote git snapshot never pushes a checkpoint ref, so after the
// lease workspace is deleted the changes are unrecoverable. After the fix the
// checkpoint ref exists on origin and can be fetched+applied into a fresh
// clone, without leaking credential files.
func TestF2PCheckpointAutoPushSurvivesLeaseDeath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	lease := filepath.Join(root, "lane-ckpt-red")
	runGitAt := func(dir string, args ...string) string {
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
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "--bare", "-q", origin).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "--git-dir", origin, "symbolic-ref", "HEAD", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("set bare HEAD: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", lease).CombinedOutput(); err != nil {
		t.Fatalf("init lease: %v\n%s", err, out)
	}
	write(filepath.Join(lease, "a.txt"), "base\n")
	runGitAt(lease, "add", "-A")
	runGitAt(lease, "commit", "-q", "-m", "base")
	head := runGitAt(lease, "rev-parse", "HEAD")
	runGitAt(lease, "remote", "add", "origin", origin)
	runGitAt(lease, "push", "-q", "origin", "HEAD:refs/heads/main")
	// Dirty tracked change + untracked text + secret that must never enter checkpoint.
	write(filepath.Join(lease, "a.txt"), "base\nred-unpushed-change\n")
	write(filepath.Join(lease, "new-file.txt"), "red-untracked-content\n")
	write(filepath.Join(lease, ".env"), "CHECKPOINT_FIXTURE_SECRET=do-not-push\n")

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
			_ = enc.Encode(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(
				fmt.Sprintf("DIR\t%s\t%d\t4096\n", lease, 4102444800)))})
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

	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL", "5m")
	r, _ := testRunner(t, nil)
	r.cfg.trace = "tr-ckpt-red"
	r.cfg.localCwd = "/tmp"
	r.envPairs = []string{
		"BRIDGE_LANE_ID=lane-ckpt-red",
		"BRIDGE_PRESERVE_DIRS=" + lease,
	}
	s := &sessionSyncer{r: r, sid: "sid-ckpt-red", remoteGitInterval: 1}
	c := client.New(client.Backend{Name: "fake-exec", URL: srv.URL})
	s.gitSync(context.Background(), c, "tick")

	ref := "refs/heads/wip/lane-ckpt-red"
	remote := runGitAt(origin, "ls-remote", origin, ref)
	if strings.TrimSpace(remote) == "" {
		t.Fatalf("FAIL_TO_PASS: no checkpoint ref %s pushed to origin after dirty lane workspace sync; unpushed changes would be lost on lease death", ref)
	}

	// Lease dies: delete its workspace. A fresh clone must recover the work from the checkpoint ref only.
	if err := os.RemoveAll(lease); err != nil {
		t.Fatal(err)
	}
	recovered := filepath.Join(root, "recovered")
	if out, err := exec.Command("git", "clone", "-q", origin, recovered).CombinedOutput(); err != nil {
		t.Fatalf("clone recovery: %v\n%s", err, out)
	}
	runGitAt(recovered, "fetch", "-q", "origin", ref)
	ck := strings.TrimSpace(runGitAt(recovered, "rev-parse", "FETCH_HEAD"))
	if ck == head {
		t.Fatalf("checkpoint commit %s equals baseline head; dirty state was not captured", ck)
	}
	names := runGitAt(recovered, "ls-tree", "-r", "--name-only", ck)
	if strings.Contains(names, ".env") {
		t.Fatalf("credential file leaked into checkpoint commit:\n%s", names)
	}
	if strings.Contains(runGitAt(recovered, "show", ck+":a.txt"), "red-unpushed-change") != true {
		t.Fatalf("checkpoint commit missing dirty tracked file change")
	}
	if got := strings.TrimSpace(runGitAt(recovered, "rev-parse", "HEAD")); got != head {
		t.Fatalf("recovery clone HEAD=%s want base=%s", got, head)
	}
	diffCmd := exec.Command("sh", "-c", "git -C \"$1\" diff --binary \"$2\" \"$3\" | git -C \"$1\" apply --whitespace=nowarn -", "sh", recovered, head, ck)
	if out, err := diffCmd.CombinedOutput(); err != nil {
		t.Fatalf("apply checkpoint diff: %v\n%s", err, out)
	}
	gotA, err := os.ReadFile(filepath.Join(recovered, "a.txt"))
	if err != nil || !strings.Contains(string(gotA), "red-unpushed-change") {
		t.Fatalf("recovered a.txt = %q err=%v", gotA, err)
	}
	gotNew, err := os.ReadFile(filepath.Join(recovered, "new-file.txt"))
	if err != nil || string(gotNew) != "red-untracked-content\n" {
		t.Fatalf("recovered new-file.txt = %q err=%v", gotNew, err)
	}
	if _, err := os.Stat(filepath.Join(recovered, ".env")); !os.IsNotExist(err) {
		t.Fatalf("credential file restored from checkpoint (err=%v)", err)
	}
}
