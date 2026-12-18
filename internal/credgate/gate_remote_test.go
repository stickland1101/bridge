package credgate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credtools"
)

// CRED-HELPER-CBT-2248: spawn gate / refresh-lane must install the
// GitHub -> broker remote rewrite alongside credential.helper.

func tmpGitconfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(p, []byte("[credential]\n\thelper = store\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRefreshInstallsBrokerRemoteRewrite(t *testing.T) {
	gate, _, _ := newFakeGate(t, "installed")
	gitconfig := tmpGitconfig(t)
	var remotePaths []string
	gate.cfg.GitConfigPaths = []string{gitconfig}
	gate.cfg.BrokerURL = "https://broker.example/v1/cred"
	gate.cfg.RewriteGitRemote = func(p string) error { remotePaths = append(remotePaths, p); return nil }
	audit, err := gate.RefreshLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(remotePaths) != 1 || audit.GitRemoteRewrite != 1 || !audit.GitRemoteRewriteOK {
		t.Fatalf("paths=%v audit=%+v", remotePaths, audit)
	}
}

func TestRefreshInstallsDefaultRemoteRewriteWithoutBrokerURL(t *testing.T) {
	gate, _, _ := newFakeGate(t, "installed")
	gate.cfg.GitConfigPaths = []string{tmpGitconfig(t)}
	gate.cfg.BrokerURL = ""
	calls := 0
	gate.cfg.RewriteGitRemote = func(string) error { calls++; return nil }
	audit, err := gate.RefreshLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || audit.GitRemoteRewrite != 1 || !audit.GitRemoteRewriteOK {
		t.Fatalf("calls=%d rewrite=%d ok=%v want canonical default install", calls, audit.GitRemoteRewrite, audit.GitRemoteRewriteOK)
	}
	if want := BrokerRewriteProof(credtools.DefaultBrokerURL); audit.GitRewriteProof != want {
		t.Fatalf("proof=%q want=%q", audit.GitRewriteProof, want)
	}
}

func TestRefreshRemoteRewriteFromSpawnEnvHint(t *testing.T) {
	gate, _, _ := newFakeGate(t, "installed")
	gate.cfg.GitConfigPaths = []string{tmpGitconfig(t)}
	gate.cfg.BrokerURL = ""
	var remotePaths []string
	gate.cfg.RewriteGitRemote = func(p string) error { remotePaths = append(remotePaths, p); return nil }
	_, audit, err := gate.PrepareSpawn(context.Background(), SpawnRequest{
		Kind: "exec", Lane: "lane-remote-hint", ExtraEnv: fakeCredMap(),
	})
	if err != nil {
		t.Fatalf("PrepareSpawn: %v audit=%+v", err, audit)
	}
	if len(remotePaths) != 1 || !audit.GitRemoteRewriteOK {
		t.Fatalf("spawn creds URL hint must drive rewrite: %v audit=%+v", remotePaths, audit)
	}
}

func TestSpawnEnvFileBootstrapsCleanGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	g, _, cfg := newFakeGate(t, "installed")
	home := filepath.Join(t.TempDir(), "clean-home")
	p := filepath.Join(home, ".gitconfig")
	g.cfg.GitConfigPaths = []string{p}
	g.cfg.RewriteGitConfig = rewriteGitConfigCapability
	g.cfg.RewriteGitRemote = nil
	g.cfg.BrokerURL = "https://stale.example/cred"
	fileValues := fakeCredMap()
	fileValues["BRIDGE_CRED_URL"] = "https://fresh.example/cred"
	path := writeEnvFile(t, cfg.EnvFileDir, "acp-fresh.env", fileValues)
	req := SpawnRequest{Argv: []string{"/bin/sh", "-c", `. "$1"`, "acp-env", path}, ExtraEnv: fakeCredMap()}
	creds, audit, err := g.PrepareSpawn(context.Background(), req)
	if err != nil || creds["BRIDGE_CRED_URL"] != fileValues["BRIDGE_CRED_URL"] || !audit.GitConfigOK || !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 {
		t.Fatalf("file URL did not drive config bootstrap: audit=%+v err=%v", audit, err)
	}
	raw, err := os.ReadFile(p)
	if err != nil || strings.Contains(string(raw), fileValues["BRIDGE_CRED_TOKEN"]) || !strings.Contains(string(raw), "!cred-git-helper") {
		t.Fatalf("missing helper or unexpected credential material: %v", err)
	}
	cmd := exec.Command("git", "ls-remote", "--get-url", "https://github.com/org/repo.git")
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_DIR="+os.DevNull, "GIT_CONFIG_GLOBAL="+p, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0", "GIT_CONFIG_PARAMETERS=")
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "https://fresh.example/cred/v1/git/git/github/org/repo.git" {
		t.Fatalf("fresh Git process did not find the sourced broker rewrite: %v", err)
	}
	fileValues["BRIDGE_CRED_URL"] = ""
	writeEnvFile(t, cfg.EnvFileDir, "acp-fresh.env", fileValues)
	if _, audit, err := g.PrepareSpawn(context.Background(), req); err == nil || !strings.HasPrefix(audit.ErrorClass, "missing_cred_env:") {
		t.Fatalf("empty sourced URL must not fall back to request URL: audit=%+v err=%v", audit, err)
	}
}

func TestSpawnRefreshesAfterLocalRefreshWithoutBroker(t *testing.T) {
	g, _, _ := newFakeGate(t, "installed")
	if audit, err := g.RefreshLocal(context.Background()); err != nil || !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 {
		t.Fatalf("URL-less refresh must install the canonical default rewrite: audit=%+v err=%v", audit, err)
	}
	if _, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{ExtraEnv: fakeCredMap()}); err != nil || !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 {
		t.Fatalf("spawn skipped rewrite inside refresh interval: audit=%+v err=%v", audit, err)
	}
}

func TestRefreshRemoteRewriteRequiresConfig(t *testing.T) {
	for _, broker := range []string{"https://broker.example/cred", "https://broker.example/cred?"} {
		g, _, _ := newFakeGate(t, "installed")
		g.cfg.GitConfigPaths = nil
		g.cfg.BrokerURL = broker
		audit, err := g.RefreshLocal(context.Background())
		if err == nil || audit.ErrorClass != "gitremote_rewrite_failed" || audit.GitRemoteRewriteOK {
			t.Fatalf("refresh claimed a rewrite with no config: audit=%+v err=%v", audit, err)
		}
	}
}

func TestSpawnRejectsInvalidBrokerBeforeRefresh(t *testing.T) {
	g, _, _ := newFakeGate(t, "installed")
	g.cfg.RewriteGitRemote = func(string) error { t.Error("bad input touched Git config"); return nil }
	m := fakeCredMap()
	m["BRIDGE_CRED_URL"] = "https://user:pass@broker.example/cred"
	if _, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{ExtraEnv: m}); err == nil || audit.ErrorClass != "cred_url_invalid" {
		t.Fatalf("invalid broker was not rejected: audit=%+v err=%v", audit, err)
	}
}

func TestNewFromEnvForHomeUsesChildGitConfig(t *testing.T) {
	parent, child := t.TempDir(), t.TempDir()
	t.Setenv("HOME", parent)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(parent, "global"))
	g := NewFromEnvForHome("test", child, nil)
	if len(g.cfg.GitConfigPaths) != 1 || g.cfg.GitConfigPaths[0] != filepath.Join(child, ".gitconfig") {
		t.Fatalf("expected child HOME config, got %v", g.cfg.GitConfigPaths)
	}
	g = NewFromEnv("test", nil)
	if len(g.cfg.GitConfigPaths) != 1 || g.cfg.GitConfigPaths[0] != filepath.Join(parent, "global") {
		t.Fatalf("standalone refresh should honor GIT_CONFIG_GLOBAL, got %v", g.cfg.GitConfigPaths)
	}
}

func TestRefreshRepairsAllGitConfigStates(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	const broker = "https://code.stickland.top/v1/cred"
	const prefix = "https://code.stickland.top/v1/cred/v1/git/git/github/"
	const key = "url." + prefix + ".insteadOf"
	cases := []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{"absent", func(t *testing.T, path string) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"empty", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"helper-only", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"wrong-target", func(t *testing.T, path string) {
			raw := "[credential]\n\thelper = !cred-git-helper\n[url \"" + prefix + "\"]\n\tinsteadOf = https://wrong.example/\n"
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, _, _ := newFakeGate(t, "installed")
			path := filepath.Join(t.TempDir(), ".gitconfig")
			tc.setup(t, path)
			g.cfg.GitConfigPaths = []string{path}
			g.cfg.BrokerURL = broker
			g.cfg.RewriteGitConfig = func(string) error { return nil }
			g.cfg.RewriteGitRemote = nil // exercise the real persisted rewrite
			audit, err := g.RefreshLocal(context.Background())
			if err != nil {
				t.Fatalf("refresh: %v audit=%+v", err, audit)
			}
			if !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 || audit.Reason != "" {
				t.Fatalf("unexpected audit: %+v", audit)
			}
			if audit.GitRewriteProof != BrokerRewriteProof(broker) {
				t.Fatalf("proof = %q, want %q", audit.GitRewriteProof, BrokerRewriteProof(broker))
			}
			out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
			if err != nil {
				t.Fatalf("git config get-all: %v", err)
			}
			got := strings.Fields(string(out))
			if len(got) != 2 || !((got[0] == "https://github.com/" && got[1] == "git@github.com:") || (got[0] == "git@github.com:" && got[1] == "https://github.com/")) {
				t.Fatalf("insteadOf = %v", got)
			}
		})
	}
}

func TestInstallWrittenRewriteMatchesRefreshProof(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	gitconfig := filepath.Join(home, ".gitconfig")
	bridge := filepath.Join(root, "bridge")
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const broker = "https://code.stickland.top/v1/cred"
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", gitconfig)
	t.Setenv("BRIDGE_CRED_URL", broker)
	var out, errOut bytes.Buffer
	if code := credtools.RunInstall([]string{"-bridge", bridge, "-dir", filepath.Join(root, "bin")}, &out, &errOut); code != 0 {
		t.Fatalf("cred install = %d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	// Refresh/bootstrap must observe the exact rewrite install wrote and emit
	// the broker-specific proof acp-remote dispatch validates.
	g, _, _ := newFakeGate(t, "installed")
	g.cfg.GitConfigPaths = []string{gitconfig}
	g.cfg.BrokerURL = broker
	g.cfg.RewriteGitConfig = rewriteGitConfigCapability
	g.cfg.RewriteGitRemote = nil
	audit, err := g.RefreshLocal(context.Background())
	if err != nil {
		t.Fatalf("refresh after install: %v audit=%+v", err, audit)
	}
	if !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 || audit.GitRewriteProof != BrokerRewriteProof(broker) {
		t.Fatalf("proof mismatch after install: audit=%+v want=%q", audit, BrokerRewriteProof(broker))
	}
	if _, ok := credtools.BrokerRemotePrefix(broker); !ok {
		t.Fatal("install broker prefix became invalid")
	}
}

func TestRefreshBrokerRewriteFailureIsStructured(t *testing.T) {
	g, _, _ := newFakeGate(t, "installed")
	// A directory at the config path is not a regular file; rewrite must fail
	// loudly with the stable class and never report success.
	path := filepath.Join(t.TempDir(), "gitconfig-is-a-dir")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	g.cfg.GitConfigPaths = []string{path}
	g.cfg.BrokerURL = "https://code.stickland.top/v1/cred"
	g.cfg.RewriteGitConfig = func(string) error { return nil }
	g.cfg.RewriteGitRemote = nil
	audit, err := g.RefreshLocal(context.Background())
	if err == nil || audit.Reason != "gitremote_rewrite_failed" || audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 0 {
		t.Fatalf("failure was silent or misclassified: err=%v audit=%+v", err, audit)
	}
}
