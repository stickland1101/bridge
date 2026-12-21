//go:build !windows

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

// --get-url exercises Git's ordinary config lookup without a network request.
const gitExpansionScript = `set -e
export GIT_CONFIG_NOSYSTEM=1
git ls-remote --get-url https://github.com/org/repo.git
git ls-remote --get-url git@cnb.cool:org/repo.git`

func expectGitExpansion(t *testing.T, out, broker, path string) {
	t.Helper()
	want := broker + "/v1/git/git/github/org/repo.git\n" + broker + "/v1/git/git/cnb/org/repo.git\n"
	if out != want {
		t.Fatal("child Git did not expand both remotes to the verified broker")
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected private Git config at %s: %v", path, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "cbt_") || !strings.Contains(string(raw), "!cred-git-helper") {
		t.Fatalf("expected helper and no capability material in %s: %v", path, err)
	}
	t.Logf("fresh Git expanded GitHub and CNB via persisted 0600 config: %s", path)
}

func TestCredSpawnUsesEffectiveGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	// Nonempty serve values will only be inherited once explicitly set below.
	t.Setenv("HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	root := t.TempDir()
	home := filepath.Join(root, "child-home")
	explicitHome := filepath.Join(root, "exec-home")
	passHome := filepath.Join(root, "passthrough-home")
	passConfig := filepath.Join(root, "pass-config", "gitconfig")
	fileHome := filepath.Join(root, "file-home")
	fileConfig := filepath.Join(root, "file's-config", "gitconfig")
	explicitConfig := filepath.Join(root, "request", "gitconfig")
	var envDir string
	gate := newTestCredGate(t, func(cfg *credgate.Config) {
		envDir = cfg.EnvFileDir
		cfg.BrokerURL = "https://stale.example.invalid/cred"
		cfg.RewriteGitConfig, cfg.RewriteGitRemote = nil, nil // real Git, fake shim install/version only
		cfg.MinInterval = time.Hour                           // config changes must not hit a cache for a different path
	})
	ts, srv := newResumableTestServer(t, Config{
		AllowedRoots: []string{root}, ChildHome: home, AllowSession: true, CredGate: gate,
		EnvPassthrough: []string{"HOME", "GIT_CONFIG_GLOBAL"}, SessionDetachGrace: 5 * time.Second,
	})
	t.Cleanup(srv.Close)
	c := client.New(client.Backend{Name: "t", URL: ts.URL, Token: testToken})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runExec := func(t *testing.T, env map[string]string, wantPath string) {
		t.Helper()
		var out strings.Builder
		code, err := c.Exec(ctx, client.ExecReq{Argv: []string{"/bin/sh", "-c", gitExpansionScript}, Cwd: root, Env: env}, func(ev client.Event) {
			if ev.T == "out" {
				out.Write(ev.Bytes())
			}
		})
		if err != nil || code != 0 {
			t.Fatalf("Git child failed: code=%d err=%v", code, err)
		}
		expectGitExpansion(t, out.String(), env["BRIDGE_CRED_URL"], wantPath)
	}
	runExec(t, testCredKeyMap(), filepath.Join(home, ".gitconfig"))
	fi, err := os.Stat(home)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 clean child HOME: %v", err)
	}

	t.Setenv("HOME", passHome)
	runExec(t, testCredKeyMap(), filepath.Join(passHome, ".gitconfig"))
	env := testCredKeyMap()
	env["HOME"] = explicitHome
	runExec(t, env, filepath.Join(explicitHome, ".gitconfig"))
	t.Setenv("GIT_CONFIG_GLOBAL", passConfig)
	runExec(t, env, passConfig)
	env["GIT_CONFIG_GLOBAL"] = explicitConfig
	runExec(t, env, explicitConfig)

	for _, selector := range []string{"", "relative-config"} {
		env["GIT_CONFIG_GLOBAL"] = selector // even empty wins over a working passthrough
		_, err := c.Exec(ctx, client.ExecReq{Argv: []string{"/bin/sh", "-c", "exit 42"}, Cwd: root, Env: env}, func(client.Event) {
			t.Error("credential rejection must happen before streaming events")
		})
		if !client.IsCredSpawnRejected(err) || !strings.Contains(err.Error(), "gitremote_rewrite_failed") {
			t.Fatalf("unusable Git selector was not rejected: %v", err)
		}
	}

	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(envDir, "dispatch.env")
	writeDispatch := func(global, broker string) {
		t.Helper()
		values := testCredKeyMap()
		values["BRIDGE_CRED_URL"] = broker
		values["GIT_CONFIG_GLOBAL"] = global
		values["HOME"] = fileHome
		var body strings.Builder
		for k, v := range values {
			body.WriteString("export " + k + "='" + strings.ReplaceAll(v, "'", `'\''`) + "'\n")
		}
		if err := os.WriteFile(envPath, []byte(body.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	argv := []string{"/bin/sh", "-c", `. "$1"; test "$HOME" = "$2" || exit 3; ` + gitExpansionScript, "acp-env", envPath, fileHome}
	const fileBroker = "https://dispatch.example.invalid/cred"
	writeDispatch("", fileBroker)
	res, out, dials := runCredSpawnSession(ctx, c, root, argv)
	if res.ErrorCode != proto.CredSpawnRejected || !res.NeverConnected || !res.Fallback || res.Migratable ||
		!strings.Contains(res.Reason, "gitremote_rewrite_failed") || out != "" || dials != 1 || srv.LiveSessions() != 0 {
		t.Fatalf("expected pre-start credential refusal, got %+v dials=%d", res, dials)
	}
	writeDispatch(fileConfig, fileBroker)
	res, out, _ = runCredSpawnSession(ctx, c, root, argv)
	if !res.Exited || res.Code != 0 {
		t.Fatalf("sourced WebSocket Git child failed: %+v", res)
	}
	expectGitExpansion(t, out, fileBroker, fileConfig)
}

func runCredSpawnSession(ctx context.Context, c *client.Client, dir string, argv []string) (sessionclient.Result, string, int) {
	input := sessionclient.NewInput(4096)
	input.Feed(strings.NewReader(""))
	var out strings.Builder
	dials := 0
	res := sessionclient.Run(ctx, sessionclient.Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			dials++
			return c.SessionResumableTraced(ctx, dir, argv, "spawn-git")
		},
		Resume: true, Input: input, Stdout: &out, FirstAttempts: 1, MaxAttempts: 1, StartRetryAttempts: 3,
	})
	return res, out.String(), dials
}

func TestCredSpawnRefusalIsNotBusyOrOrdinaryStartFailure(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv := New(Config{AllowedRoots: []string{root}, ChildHome: root, MaxJobs: 1, CredGate: testCredGate(t), Token: testToken})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	c := client.New(client.Backend{Name: "t", URL: ts.URL, Token: testToken})
	req := client.ExecReq{Argv: []string{"/bin/sh", "-c", "exit 42"}, Cwd: root, TimeoutS: 1}
	_, err := c.Exec(ctx, req, nil)
	var status *client.HTTPStatusError
	if !client.IsCredSpawnRejected(err) || !errors.As(err, &status) || status.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing typed pre-stream refusal: %v", err)
	}
	srv.sem <- struct{}{}
	_, err = c.Exec(ctx, req, nil)
	<-srv.sem
	if !errors.As(err, &status) || status.Code != http.StatusServiceUnavailable || status.Body != "busy" || client.IsCredSpawnRejected(err) {
		t.Fatalf("busy misclassified: %v", err)
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer relay.Close()
	_, err = client.New(client.Backend{URL: relay.URL}).Exec(ctx, req, nil)
	if !errors.As(err, &status) || status.Code != http.StatusServiceUnavailable || status.Body != "" || client.IsCredSpawnRejected(err) {
		t.Fatalf("empty relay misclassified: %v", err)
	}

	ws, ordinary := newResumableTestServer(t, Config{
		AllowedRoots: []string{root}, ChildHome: root, AllowSession: true, SessionDetachGrace: 5 * time.Second,
	})
	t.Cleanup(ordinary.Close)
	c = client.New(client.Backend{Name: "t", URL: ws.URL, Token: testToken})
	res, _, dials := runCredSpawnSession(ctx, c, root, []string{filepath.Join(root, "missing-adapter")})
	if res.ErrorCode != "adapter_start_failed" || !res.NeverConnected || !res.Fallback || dials != 1 {
		t.Fatalf("ordinary startup failure misclassified: %+v dials=%d", res, dials)
	}
}
