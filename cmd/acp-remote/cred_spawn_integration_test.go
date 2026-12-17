//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

// Integration regression for the empty-checkout credential block:
//
//   - refresh runs against the real server with session selectors forwarded
//     (HOME) but GIT_CONFIG_GLOBAL stripped because an issuer is active;
//   - maintenance Exec does not inherit the backend's static environment;
//   - a capability is issued by the real broker admin socket;
//   - the 0600 env file uploaded for the session carries the capability but
//     not the stripped static Git pointer;
//   - the session gate bootstraps a missing gitconfig, installs both the
//     helper and the broker insteadOf rewrite, and a fresh Git process expands
//     GitHub and CNB remotes through it.
func TestDispatchRefreshIssueUploadWebSocketGitExpansion(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	const (
		broker     = "https://broker.example.invalid/v1/cred"
		laneVer    = "integration-lane-version"
		token      = "integration-server-token"
		lane       = "lane-integration"
		lease      = "lease-integration"
		repo       = "owner/demo.git"
		backendKey = "BRIDGE_IT_BACKEND_ONLY"
	)
	proof := credgate.BrokerRewriteProof(broker)
	if proof == "" {
		t.Fatal("test broker URL did not produce a rewrite proof")
	}

	root := t.TempDir()
	childHome := filepath.Join(root, "child-home")
	sessionHome := filepath.Join(root, "session-home")
	strippedConfig := filepath.Join(root, "stripped-gitconfig")
	toolsDir := filepath.Join(root, "bin")
	fakeBridge := filepath.Join(root, "bridge")
	refreshLog := filepath.Join(root, "refresh.log")
	stagedDir := filepath.Join(root, "no-stage")
	stagedFile := filepath.Join(root, "no-cred")
	trace := fmt.Sprintf("it-%d", time.Now().UnixNano())

	ok := true
	report, err := json.Marshal(credRefreshReport{
		OK: &ok, Result: "ok", DiskVersion: laneVer,
		ShimsOK: true, StagedClean: true,
		GitConfigOK: true, GitRemoteRewriteOK: true, GitRemoteRewrite: 1, GitRewriteProof: proof,
		UpdateMode: "atomic_replace_no_restart", ServeRestart: "skipped", InFlight: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in
--version) printf '%s\n' 'bridge ` + laneVer + `'; exit 0 ;;
cred)
  if [ "${2-}" = refresh-lane ] && [ "${3-}" = -h ]; then exit 0; fi
  ;;
esac
{
  printf 'HOME=%s\n' "${HOME-<unset>}"
  printf 'GIT_CONFIG_GLOBAL=%s\n' "${GIT_CONFIG_GLOBAL-<unset>}"
  printf 'BACKEND_ONLY=%s\n' "${` + backendKey + `-<unset>}"
  printf 'BRIDGE_CRED_URL=%s\n' "${BRIDGE_CRED_URL-<unset>}"
} > ` + shSingleQuote(refreshLog) + `
[ "${HOME-}" = ` + shSingleQuote(sessionHome) + ` ] || exit 11
[ -z "${GIT_CONFIG_GLOBAL+x}" ] || exit 12
[ -z "${` + backendKey + `+x}" ] || exit 13
[ "${BRIDGE_CRED_URL-}" = ` + shSingleQuote(broker) + ` ] || exit 14
printf '%s\n' ` + shSingleQuote(string(report)) + `
`
	if err := os.WriteFile(fakeBridge, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	tools := map[string]string{}
	var auditMu sync.Mutex
	var audits []string
	logf := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		if !strings.Contains(line, "CRED-SPAWN-AUDIT") {
			return
		}
		auditMu.Lock()
		audits = append(audits, line)
		auditMu.Unlock()
	}
	gate := credgate.New(credgate.Config{
		// Auto mode: neither forced on nor disabled for rollback. The uploaded
		// env file is what activates the gate for this spawn.
		Enabled: false, AutoDisabled: false,
		BridgeVersion: laneVer, RequiredVersion: laneVer,
		BridgePath: fakeBridge, InstallDir: toolsDir,
		EnvFileDir:     credgate.DefaultEnvFileDir,
		GitConfigPaths: []string{filepath.Join(childHome, ".gitconfig")},
		StagedDirs:     []string{stagedDir}, StagedFiles: []string{stagedFile},
		MinInterval: time.Hour,
	}, credgate.Deps{
		Getenv:    func(string) string { return "" },
		LookupEnv: func(string) (string, bool) { return "", false },
		FindTool:  func(name string) string { return tools[name] },
		InstallShims: func(bridgePath, dir string, _ bool) ([]string, error) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
			for _, name := range []string{credtools.HelperName, credtools.LeaseName} {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					return nil, err
				}
				tools[name] = p
			}
			return []string{tools[credtools.HelperName], tools[credtools.LeaseName]}, nil
		},
		ProbeVersion: func(string) string { return laneVer },
		Logf:         logf,
	})

	ts := httptest.NewServer(server.New(server.Config{
		Token: token, AllowedRoots: []string{root, "/tmp"},
		ChildHome: childHome, MaxJobs: 4, MaxSessions: 4,
		AllowSession: true, SessionDetachGrace: 5 * time.Second,
		CredGate: gate,
	}).Handler())
	t.Cleanup(ts.Close)
	c := client.New(client.Backend{
		Name: "integration", URL: ts.URL, Token: token,
		Env: map[string]string{backendKey: "must-not-reach-maintenance-exec"},
	})

	r, _ := testRunner(t, &acpFlags{
		adapter: "/bin/sh", adapterArgs: []string{"-c", integrationGitExpansionScript},
		envFile: true, syncMode: "none",
	})
	t.Cleanup(r.cancelRun)
	r.cfg.trace = trace
	r.cfg.lane = lane
	r.cfg.localCwd = root
	r.logf = logf
	r.envPairs = []string{
		"HOME=" + sessionHome,
		"GIT_CONFIG_GLOBAL=" + strippedConfig,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=store --file=" + filepath.Join(root, "static-credentials"),
		"BRIDGE_IT_SAFE_SENTINEL=must-survive",
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}

	_, sock, _ := stage7Broker(t)
	dCfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: broker,
		Spec: credbroker.DispatchSpec{Repo: repo, Grants: []credbroker.Grant{{
			Entry: "git/test", Ops: []string{credbroker.OpFetch},
		}}},
	}
	r.credDispatch = &credDispatchIssuer{cfg: dCfg, client: mustAdminClient(dCfg), logf: logf}
	r.credRefresh = credRefreshConfig{
		Enabled: true, BridgePath: fakeBridge, InstallDir: toolsDir,
		RequiredVersion: laneVer, StagedDir: stagedDir, BrokerURL: broker,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rep, err := r.refreshLaneForDispatch(ctx, c)
	if err != nil {
		t.Fatalf("lane refresh: %v", err)
	}
	if !rep.GitConfigOK || !rep.GitRemoteRewriteOK || rep.GitRemoteRewrite != 1 || rep.GitRewriteProof != proof {
		t.Fatalf("refresh did not prove the broker rewrite: %+v", rep)
	}
	rawLog, err := os.ReadFile(refreshLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"HOME=" + sessionHome,
		"GIT_CONFIG_GLOBAL=<unset>",
		"BACKEND_ONLY=<unset>",
		"BRIDGE_CRED_URL=" + broker,
	} {
		if !strings.Contains(string(rawLog), want) {
			t.Fatalf("maintenance refresh env missing %q:\n%s", want, rawLog)
		}
	}

	target := preflight.Target{
		Backend: client.Backend{Name: "integration", URL: ts.URL},
		Lease:   stage7Target(lease).Lease,
		Health:  stage7Target(lease).Health,
	}
	env, handle, err := r.issueDispatchCredentialHandle(ctx, target, r.envPairs)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if handle == nil || handle.Lane != lane || handle.Lease != lease {
		t.Fatalf("issued handle binding = %+v, want lane=%s lease=%s", handle, lane, lease)
	}
	t.Cleanup(func() { _ = handle.Cancel("test-cleanup") })

	argv, envPath, err := buildArgv(ctx, c, "/bin/sh", []string{"-c", integrationGitExpansionScript}, env, true, trace)
	if err != nil {
		t.Fatalf("build argv: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(envPath) })
	rawEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(envPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file is not private: %v", err)
	}
	for _, key := range credtools.CredKeys() {
		if !strings.Contains(string(rawEnv), "export "+key+"=") {
			t.Fatalf("env file missing %s", key)
		}
	}
	for _, forbidden := range []string{
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_",
		"static-credentials",
	} {
		if strings.Contains(string(rawEnv), forbidden) {
			t.Fatalf("static Git pointer %q survived into the session env file", forbidden)
		}
	}
	if !strings.Contains(string(rawEnv), "HOME="+shSingleQuote(sessionHome)) ||
		!strings.Contains(string(rawEnv), "export BRIDGE_IT_SAFE_SENTINEL=") {
		t.Fatalf("session HOME selector was not uploaded")
	}

	res, out := runIntegrationCredSession(ctx, c, root, argv)
	if !res.Exited || res.Code != 0 {
		t.Fatalf("session failed: %+v output=%q", res, out)
	}
	want := broker + "/v1/git/git/github/org/repo.git\n" + broker + "/v1/git/git/cnb/org/repo.git\n"
	if out != want {
		t.Fatalf("fresh Git expansion = %q, want %q", out, want)
	}

	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Fatalf("session env file was not cleaned up: %v", err)
	}
	if _, err := os.Stat(strippedConfig); !os.IsNotExist(err) {
		t.Fatalf("stripped GIT_CONFIG_GLOBAL was used: %v", err)
	}
	gitconfig := filepath.Join(sessionHome, ".gitconfig")
	for p, wantMode := range map[string]os.FileMode{sessionHome: 0o700, gitconfig: 0o600} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != wantMode {
			t.Fatalf("mode of %s: %v (want %o)", p, err, wantMode)
		}
	}
	rawConfig, err := os.ReadFile(gitconfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawConfig), "!cred-git-helper") || strings.Contains(string(rawConfig), "cbt_") {
		t.Fatalf("bootstrapped gitconfig missing helper or leaked a capability")
	}
	rewrites, err := exec.Command("git", "config", "--file", gitconfig, "--get-all",
		"url."+broker+"/v1/git/git/github/.insteadOf").Output()
	if err != nil {
		t.Fatalf("read insteadOf rewrite: %v", err)
	}
	if vals := strings.Fields(string(rewrites)); len(vals) != 2 || vals[0] != "https://github.com/" || vals[1] != "git@github.com:" {
		t.Fatalf("insteadOf values = %v", vals)
	}

	auditMu.Lock()
	joinedAudit := strings.Join(audits, "\n")
	auditMu.Unlock()
	if !strings.Contains(joinedAudit, `"git_remote_rewrite_ok":true`) ||
		!strings.Contains(joinedAudit, `"git_rewrite_proof":"`+proof+`"`) {
		t.Fatalf("spawn audit did not record the verified rewrite: %s", joinedAudit)
	}
}

// --get-url exercises Git's ordinary config lookup without a network request.
const integrationGitExpansionScript = `set -e
export GIT_CONFIG_NOSYSTEM=1
git ls-remote --get-url https://github.com/org/repo.git
git ls-remote --get-url git@cnb.cool:org/repo.git`

func runIntegrationCredSession(ctx context.Context, c *client.Client, dir string, argv []string) (sessionclient.Result, string) {
	input := sessionclient.NewInput(4096)
	input.Feed(strings.NewReader(""))
	var out strings.Builder
	res := sessionclient.Run(ctx, sessionclient.Config{
		Dial: func(ctx context.Context) (*websocket.Conn, error) {
			return c.SessionResumableTraced(ctx, dir, argv, "spawn-git-integration")
		},
		Resume: true, Input: input, Stdout: &out, FirstAttempts: 1, MaxAttempts: 1, StartRetryAttempts: 3,
	})
	return res, out.String()
}
