package credgate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credtools"
)

func TestRefreshDirectFetchInstallsStaticPushAndDirectFetchConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	const broker = "https://broker.example/v1/cred"
	path := filepath.Join(t.TempDir(), ".gitconfig")
	if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, _, _ := newFakeGate(t, "installed")
	g.cfg.GitConfigPaths = []string{path}
	g.cfg.BrokerURL = broker
	g.cfg.DirectFetch = true
	g.cfg.RewriteGitConfig = rewriteGitConfigCapability
	g.cfg.RewriteGitRemote = nil
	audit, err := g.RefreshLocal(context.Background())
	if err != nil {
		t.Fatalf("refresh: %v audit=%+v", err, audit)
	}
	if !audit.DirectFetch || !audit.GitRemoteRewriteOK || audit.GitRemoteRewrite != 1 {
		t.Fatalf("audit = %+v", audit)
	}
	prefix, _ := credtools.BrokerRemotePrefix(broker)
	if v, _ := exec.Command("git", "config", "--file", path, "--get-all", "url."+prefix+".insteadOf").Output(); strings.Contains(string(v), "github.com") {
		t.Fatalf("direct mode retained fetch insteadOf: %q", v)
	}
	if v, _ := exec.Command("git", "config", "--file", path, "--get-all", "url."+prefix+".pushInsteadOf").Output(); !strings.Contains(string(v), "https://github.com/") {
		t.Fatalf("pushInsteadOf missing: %q", v)
	}
	if v, _ := exec.Command("git", "config", "--file", path, "--get", "credential.https://github.com.useHttpPath").Output(); strings.TrimSpace(string(v)) != "true" {
		t.Fatalf("useHttpPath=%q", v)
	}
	if v, _ := exec.Command("git", "config", "--file", path, "--get", "credential.https://github.com.helper").Output(); strings.TrimSpace(string(v)) != "!cred-git-helper --direct" {
		t.Fatalf("github helper=%q", v)
	}
	// Fresh git fetch URL must stay on github.com directly.
	cmd := exec.Command("git", "ls-remote", "--get-url", "https://github.com/org/repo.git")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+path, "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR="+os.DevNull)
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "https://github.com/org/repo.git" {
		t.Fatalf("fetch URL = %q err=%v", out, err)
	}
}

func TestDirectFetchEnvFlagDefaultsOffAndActivates(t *testing.T) {
	off, _, _ := newFakeGate(t, "installed")
	if off.cfg.DirectFetch {
		t.Fatal("direct fetch must default off")
	}
	g := New(Config{BridgeVersion: "v", GitConfigPaths: []string{tmpGitconfig(t)}}, Deps{
		Getenv: func(k string) string {
			if k == credtools.EnvDirectFetch {
				return "on"
			}
			return ""
		},
	})
	if !g.cfg.DirectFetch {
		t.Fatal("env flag did not activate direct fetch")
	}
}

// The canary flag is delivered in the lane env file, not in the serving
// process environment. PrepareSpawn must therefore read the sourced value for
// the gitconfig rewrite, and an explicit 0 must restore the legacy rewrite on
// the rollback path. Fail-first: the old code only looked at g.cfg.DirectFetch.
func TestSpawnEnvFileDirectFlagDrivesRewriteAndRollback(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	const broker = "https://broker.example/v1/cred"
	g, _, cfg := newFakeGate(t, "installed")
	path := filepath.Join(t.TempDir(), ".gitconfig")
	g.cfg.GitConfigPaths = []string{path}
	g.cfg.BrokerURL = broker
	g.cfg.RewriteGitConfig = rewriteGitConfigCapability
	g.cfg.RewriteGitRemote = nil
	g.cfg.MinInterval = time.Nanosecond

	vals := fakeCredMap()
	vals["BRIDGE_CRED_URL"] = broker
	vals[credtools.EnvDirectFetch] = "1"
	envPath := writeEnvFile(t, cfg.EnvFileDir, "acp-direct.env", vals)
	req := SpawnRequest{Argv: []string{"/bin/sh", "-c", `. "$1"`, "acp-env", envPath}}

	if _, audit, err := g.PrepareSpawn(context.Background(), req); err != nil || !audit.DirectFetch {
		t.Fatalf("direct flag from sourced env not loaded: audit=%+v err=%v", audit, err)
	}
	gitValues := func(key string) []string {
		out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
		if err != nil {
			return nil
		}
		return strings.Fields(strings.TrimSpace(string(out)))
	}
	prefix, _ := credtools.BrokerRemotePrefix(broker)
	if got := gitValues("url." + prefix + ".insteadOf"); len(got) != 0 {
		t.Fatalf("direct mode retained GitHub insteadOf: %v", got)
	}
	if got := gitValues("url." + prefix + ".pushInsteadOf"); len(got) != 2 {
		t.Fatalf("direct mode pushInsteadOf = %v", got)
	}
	if got := gitValues("credential.https://github.com.helper"); len(got) != 2 || got[0] != "!cred-git-helper" || got[1] != "--direct" {
		t.Fatalf("direct mode host helper = %v", got)
	}
	if got := gitValues("credential.https://github.com.useHttpPath"); len(got) != 1 || got[0] != "true" {
		t.Fatalf("direct mode useHttpPath = %v", got)
	}

	// Escape hatch: explicit 0 in the same lane env file must win over any
	// process-level default and remove the direct-only keys.
	vals[credtools.EnvDirectFetch] = "0"
	writeEnvFile(t, cfg.EnvFileDir, "acp-direct.env", vals)
	if _, audit, err := g.PrepareSpawn(context.Background(), req); err != nil || audit.DirectFetch {
		t.Fatalf("rollback flag not loaded: audit=%+v err=%v", audit, err)
	}
	if got := gitValues("url." + prefix + ".insteadOf"); len(got) != 2 {
		t.Fatalf("rollback legacy insteadOf = %v", got)
	}
	if got := gitValues("url." + prefix + ".pushInsteadOf"); len(got) != 0 {
		t.Fatalf("rollback left pushInsteadOf = %v", got)
	}
	if got := gitValues("credential.https://github.com.helper"); len(got) != 0 {
		t.Fatalf("rollback left host helper = %v", got)
	}
	if got := gitValues("credential.https://github.com.useHttpPath"); len(got) != 0 {
		t.Fatalf("rollback left useHttpPath = %v", got)
	}
}
