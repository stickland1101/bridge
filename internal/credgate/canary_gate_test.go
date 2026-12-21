package credgate

// Canary-gate regression tests. They pin the two spawn-gate contracts that the
// 2026-12-15 credential cutover depended on:
//
//   - capability plane ON and the helper missing: the gate repairs the shims
//     and spawns, or fails closed if it cannot; it never silently continues
//     with 0/7 keys.
//   - capability plane OFF: the gate stays inert, so an acp env file carrying
//     model secrets and a pre-staged static credential is still allowed.
//
// Everything here is hermetic: temp dirs only, fake values, no real credential
// file and no production switch is changed.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type canaryHost struct {
	tools      map[string]string
	shimCalls  int
	install    func(tools map[string]string) error
	probeCalls int
}

func newCanaryGate(t *testing.T, install func(map[string]string) error) (*Gate, *canaryHost, Config) {
	t.Helper()
	// Capability plane ON, explicit spawn gate absent: this is the production
	// shape whose auto-activation the canary must exercise.
	t.Setenv(EnvSpawnGate, "")
	t.Setenv("BRIDGE_CRED_CAPABILITY_ONLY", "on")
	t.Setenv("BRIDGE_CRED_DISPATCH", "off")

	g := NewFromEnv("v-canary-running", func(string, ...any) {})
	tmp := t.TempDir()
	host := &canaryHost{tools: map[string]string{}, install: install}
	g.cfg.BridgePath = filepath.Join(tmp, "bridge")
	g.cfg.InstallDir = filepath.Join(tmp, "bin")
	g.cfg.EnvFileDir = filepath.Join(tmp, "env")
	if err := os.MkdirAll(g.cfg.EnvFileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	g.cfg.StagedDirs = []string{filepath.Join(tmp, "gitcred-stage")}
	g.cfg.StagedFiles = []string{filepath.Join(tmp, "staged-credentials")}
	g.cfg.GitConfigPaths = []string{filepath.Join(tmp, "gitconfig")}
	g.cfg.RewriteGitConfig = func(string) error { return nil }
	g.cfg.RewriteGitRemote = func(string) error { return nil }
	g.cfg.MinInterval = time.Millisecond
	g.deps.Stat = os.Stat
	g.deps.FindTool = func(name string) string { return host.tools[name] }
	g.findInjected = true // injected resolver may describe virtual tool paths
	g.deps.InstallShims = func(bridgePath, dir string, overwrite bool) ([]string, error) {
		host.shimCalls++
		if host.install != nil {
			if err := host.install(host.tools); err != nil {
				return nil, err
			}
		}
		return []string{host.tools["cred-git-helper"], host.tools["cred-lease"]}, nil
	}
	g.deps.ProbeVersion = func(string) string {
		host.probeCalls++
		return "v-canary-running"
	}
	g.deps.Logf = func(string, ...any) {}
	return g, host, g.cfg
}

func TestCredCanaryGateCapabilityOnHelperMissing(t *testing.T) {
	t.Run("missing helper is repaired before spawn", func(t *testing.T) {
		g, host, cfg := newCanaryGate(t, func(tools map[string]string) error {
			tools["cred-git-helper"] = "/canary/bin/cred-git-helper"
			tools["cred-lease"] = "/canary/bin/cred-lease"
			return nil
		})
		envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-canary.env", fakeCredMap())
		creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{
			Kind: "session", Lane: "lane-canary",
			Argv: []string{"/usr/local/bin/bridge", "-env-file", envFile},
		})
		if err != nil {
			t.Fatalf("capability-on spawn with a repairable helper was rejected: %v (audit=%+v)", err, audit)
		}
		if len(creds) != 7 || audit.Result != "ok" || audit.RefreshAction != "refreshed" {
			t.Fatalf("creds=%d audit=%+v", len(creds), audit)
		}
		if host.shimCalls != 1 || audit.ShimsInstalled != 2 || !audit.ShimsOK {
			t.Fatalf("helper repair not audited: calls=%d audit=%+v", host.shimCalls, audit)
		}
		if audit.KeyCount != 7 || len(audit.KeyNames) != 7 {
			t.Fatalf("spawn did not get the seven-key contract: %+v", audit)
		}
	})

	t.Run("unrepairable helper fails closed", func(t *testing.T) {
		g, _, cfg := newCanaryGate(t, func(map[string]string) error {
			return errors.New("install dir is read-only (placeholder)")
		})
		envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-canary-fail.env", fakeCredMap())
		creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{
			Kind: "session", Lane: "lane-canary-fail",
			Argv: []string{"/usr/local/bin/bridge", "-env-file", envFile},
		})
		if err == nil {
			t.Fatal("missing helper that cannot be installed must reject the spawn")
		}
		if len(creds) != 0 {
			t.Fatalf("failed spawn returned %d credential keys", len(creds))
		}
		if audit.Result != "reject" || audit.Reason != "shim_install_failed" || audit.ErrorClass != "shim_install_failed" {
			t.Fatalf("rejection not explicit: %+v", audit)
		}
	})

	t.Run("helper still absent after install attempt fails closed", func(t *testing.T) {
		g, _, cfg := newCanaryGate(t, func(map[string]string) error {
			return nil // pretend the installer succeeded but wrote nothing
		})
		envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-canary-still-missing.env", fakeCredMap())
		creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{
			Kind: "session", Lane: "lane-canary-still-missing",
			Argv: []string{"/usr/local/bin/bridge", "-env-file", envFile},
		})
		if err == nil || len(creds) != 0 {
			t.Fatalf("helper still missing must fail closed: creds=%d err=%v", len(creds), err)
		}
		if audit.Result != "reject" || audit.Reason != "shim_missing" {
			t.Fatalf("helper-still-missing rejection not explicit: %+v", audit)
		}
	})
}

func TestCredCanaryGateCapabilityOffAllowsStaged(t *testing.T) {
	// Rollback shape: both credential-plane switches are off and the child argv
	// still names an acp env file. That file may carry model secrets; it is not
	// a credential dispatch.
	t.Setenv(EnvSpawnGate, "")
	t.Setenv("BRIDGE_CRED_CAPABILITY_ONLY", "off")
	t.Setenv("BRIDGE_CRED_DISPATCH", "off")

	tmp := t.TempDir()
	stagedDir := filepath.Join(tmp, "gitcred-stage")
	stagedFile := filepath.Join(tmp, ".git-credentials")
	gitConfig := filepath.Join(tmp, ".gitconfig")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Placeholder bytes only. The gate must never read, log or scrub them.
	if err := os.WriteFile(filepath.Join(stagedDir, ".git-credentials"), []byte("fake-placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedFile, []byte("fake-placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitConfig, []byte("[credential]\n\thelper = store --file=/tmp/fake\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	envDir := filepath.Join(tmp, "env")
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	envFile := writeEnvFile(t, envDir, "acp-rollback.env", fakeCredMap())

	g := NewFromEnv("v-canary-running", func(string, ...any) {})
	g.cfg.EnvFileDir = envDir
	g.cfg.StagedDirs = []string{stagedDir}
	g.cfg.StagedFiles = []string{stagedFile}
	g.cfg.GitConfigPaths = []string{gitConfig}
	g.cfg.RewriteGitConfig = func(string) error {
		t.Fatal("capability-off spawn must not rewrite git config")
		return nil
	}
	g.deps.Remove = func(string) error {
		t.Fatal("capability-off spawn must not scrub staged files")
		return nil
	}
	g.deps.RemoveAll = func(string) error {
		t.Fatal("capability-off spawn must not scrub staged dirs")
		return nil
	}
	g.deps.InstallShims = func(string, string, bool) ([]string, error) {
		t.Fatal("capability-off spawn must not install shims")
		return nil, nil
	}

	creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{
		Kind: "session", Lane: "lane-rollback",
		Argv: []string{"/usr/local/bin/bridge", "-env-file", envFile},
	})
	if err != nil {
		t.Fatalf("capability-off spawn was rejected: %v (audit=%+v)", err, audit)
	}
	if len(creds) != 0 {
		t.Fatalf("capability-off spawn injected %d credential keys", len(creds))
	}
	if audit.Result != "skip" || audit.Reason != "cred_plane_disabled" {
		t.Fatalf("capability-off spawn not reported as an explicit skip: %+v", audit)
	}
	for _, p := range []string{filepath.Join(stagedDir, ".git-credentials"), stagedFile, gitConfig, envFile} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("staged/rollback path %s was touched: %v", p, statErr)
		}
	}
}
