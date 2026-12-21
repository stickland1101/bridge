package credgate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeCredMap() map[string]string {
	return map[string]string{
		"BRIDGE_CRED_URL":         "https://broker.example/base",
		"BRIDGE_CRED_TOKEN":       "cbt_fakecapability000000000000",
		"BRIDGE_CRED_EXPIRES":     "2099-01-01T00:00:00Z",
		"BRIDGE_CRED_MAX_EXPIRES": "2099-01-02T00:00:00Z",
		"BRIDGE_CRED_ID":          "cap-1",
		"BRIDGE_CRED_LANE":        "lane-1",
		"BRIDGE_CRED_LEASE":       "lease-1",
	}
}

func writeEnvFile(t *testing.T, dir, name string, m map[string]string) string {
	t.Helper()
	var b strings.Builder
	for k, v := range m {
		b.WriteString("export " + k + "='" + v + "'\n")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type fakeHost struct {
	mu          sync.Mutex
	tools       map[string]string
	shimCalls   int
	scrubCalls  int
	cfgRewrites int
	version     string
	downloads   int
	versionSeq  []string
}

func newFakeGate(t *testing.T, mode string) (*Gate, *fakeHost, Config) {
	t.Helper()
	tmp := t.TempDir()
	host := &fakeHost{tools: map[string]string{}}
	if mode == "installed" {
		host.tools["cred-git-helper"] = filepath.Join(tmp, "cred-git-helper")
		host.tools["cred-lease"] = filepath.Join(tmp, "cred-lease")
	}
	if host.version == "" {
		host.version = "v2"
	}
	envDir := filepath.Join(tmp, "env")
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Enabled:          true,
		BridgeVersion:    "v1-running",
		BridgePath:       filepath.Join(tmp, "bridge"),
		InstallDir:       filepath.Join(tmp, "bin"),
		EnvFileDir:       envDir,
		LaneEnvFile:      "",
		StagedDirs:       []string{filepath.Join(tmp, "gitcred-stage")},
		StagedFiles:      []string{filepath.Join(tmp, "no-such-credential")},
		GitConfigPaths:   []string{filepath.Join(tmp, "no-such-gitconfig")},
		MinInterval:      50 * time.Millisecond,
		BackoffBase:      40 * time.Millisecond,
		BackoffMax:       80 * time.Millisecond,
		RewriteGitConfig: func(string) error { host.cfgRewrites++; return nil },
		RewriteGitRemote: func(string) error { return nil },
	}
	deps := Deps{
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) { return host.tools[name], nil },
		Stat: func(p string) (os.FileInfo, error) {
			return os.Stat(p)
		},
		FindTool: func(name string) string {
			host.mu.Lock()
			defer host.mu.Unlock()
			return host.tools[name]
		},
		InstallShims: func(bp, dir string, overwrite bool) ([]string, error) {
			host.mu.Lock()
			defer host.mu.Unlock()
			host.shimCalls++
			host.tools["cred-git-helper"] = filepath.Join(dir, "cred-git-helper")
			host.tools["cred-lease"] = filepath.Join(dir, "cred-lease")
			return []string{host.tools["cred-git-helper"], host.tools["cred-lease"]}, nil
		},
		ProbeVersion: func(string) string {
			host.mu.Lock()
			defer host.mu.Unlock()
			if len(host.versionSeq) > 0 {
				v := host.versionSeq[0]
				host.versionSeq = host.versionSeq[1:]
				host.version = v
				return v
			}
			return host.version
		},
		Download: func(ctx context.Context, url, sha string) ([]byte, error) {
			host.mu.Lock()
			defer host.mu.Unlock()
			host.downloads++
			return []byte("new-bridge-binary"), nil
		},
		Now:  time.Now,
		Logf: func(string, ...any) {},
	}
	// Make WriteFile atomic replace observable but hermetic.
	deps.WriteFile = func(p string, b []byte, mode os.FileMode) error { return os.WriteFile(p, b, mode) }
	deps.Rename = func(a, b string) error { return os.Rename(a, b) }
	deps.Remove = os.Remove
	deps.RemoveAll = os.RemoveAll
	deps.MkdirAll = os.MkdirAll
	deps.ReadFile = os.ReadFile
	return New(cfg, deps), host, cfg
}

func TestPrepareSpawnRefreshesInjectsAndIsIdempotent(t *testing.T) {
	t.Helper()
	g, host, cfg := newFakeGate(t, "missing")
	// Stage a fake legacy store: gate must scrub by existence/unlink only.
	stagedDir := cfg.StagedDirs[0]
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, ".git-credentials"), []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}

	envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-lane1.env", fakeCredMap())
	creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "lane-1", Argv: []string{"/bin/sh", "-c", "script", "acp-env", envFile}})
	if err != nil {
		t.Fatalf("PrepareSpawn: %v", err)
	}
	if len(creds) != 7 || audit.Result != "ok" || audit.RefreshAction != "refreshed" {
		t.Fatalf("creds=%d audit=%+v", len(creds), audit)
	}
	if host.shimCalls != 1 || audit.ShimsOK == false || !audit.StagedClean || audit.StagedScrubbed != 1 {
		t.Fatalf("host shimCalls=%d audit=%+v", host.shimCalls, audit)
	}
	if _, statErr := os.Stat(stagedDir); !os.IsNotExist(statErr) {
		t.Fatalf("staged dir still exists: %v", statErr)
	}
	if audit.ServeRestart != "skipped" || !audit.InFlightPreserved {
		t.Fatalf("restart policy not audited: %+v", audit)
	}
	// Returned env is per-lane copy; mutating it must not affect other lanes.
	creds["BRIDGE_CRED_LANE"] = "mutated"
	creds2, audit2, err := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "lane-2", Argv: []string{"/bin/sh", "-c", "script", "acp-env", envFile}})
	if err != nil {
		t.Fatalf("second PrepareSpawn: %v", err)
	}
	if creds2["BRIDGE_CRED_LANE"] != "lane-1" {
		t.Fatalf("cross-lane mutation leaked: %q", creds2["BRIDGE_CRED_LANE"])
	}
	if audit2.RefreshAction != "noop" {
		t.Fatalf("second refresh not idempotent: %+v", audit2)
	}
	if host.shimCalls != 1 {
		t.Fatalf("shims reinstalled on no-op: %d", host.shimCalls)
	}
}

func TestPrepareSpawnFailClosedMissingCreds(t *testing.T) {
	g, _, cfg := newFakeGate(t, "installed")
	// env file with one key missing must fail closed and never return partial env.
	m := fakeCredMap()
	delete(m, "BRIDGE_CRED_EXPIRES")
	envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-short.env", m)
	creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "short", Argv: []string{"/bin/sh", "-c", "x", "acp-env", envFile}})
	if err == nil {
		t.Fatal("expected fail-closed error")
	}
	if len(creds) != 0 || audit.Result != "reject" || !strings.Contains(audit.ErrorClass, "missing_cred_env") || !strings.Contains(audit.ErrorClass, "BRIDGE_CRED_EXPIRES") {
		t.Fatalf("unexpected creds=%v audit=%+v", creds, audit)
	}
	// An acp env file without any BRIDGE_CRED_* is still an active credential
	// dispatch spawn and must be rejected, not silently treated as legacy.
	worldFile := writeEnvFile(t, cfg.EnvFileDir, "acp-world.env", fakeCredMap())
	if err := os.Chmod(worldFile, 0o644); err != nil {
		t.Fatal(err)
	}
	creds, _, err = g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "world", Argv: []string{"/bin/sh", "-c", "x", "acp-env", worldFile}})
	if err == nil || len(creds) != 0 {
		t.Fatalf("world-readable env file must be rejected: creds=%d err=%v", len(creds), err)
	}
	emptyFile := writeEnvFile(t, cfg.EnvFileDir, "acp-empty.env", map[string]string{"PATH": "/usr/bin"})
	creds, _, err = g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "empty", Argv: []string{"/bin/sh", "-c", "x", "acp-env", emptyFile}})
	if err == nil || len(creds) != 0 {
		t.Fatalf("expected 0/7 env to be rejected: creds=%v err=%v", creds, err)
	}
}

func TestMaintenanceDoesNotReadUploadedEnvFile(t *testing.T) {
	g, _, cfg := newFakeGate(t, "missing")
	g.cfg.Enabled = false
	p := writeEnvFile(t, cfg.EnvFileDir, "acp-upload.env", fakeCredMap())
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{{"chmod", "600", p}, {"rm", "-f", p}} {
		if _, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Argv: argv}); err != nil || audit.Result != "skip" {
			t.Fatalf("maintenance activated auto-gating: audit=%+v err=%v", audit, err)
		}
	}
	launch := SpawnRequest{Argv: []string{"/bin/sh", "-c", `. "$1"`, "acp-env", p}, ExtraEnv: fakeCredMap()}
	if _, audit, err := g.PrepareSpawn(context.Background(), launch); err == nil || audit.ErrorClass != "cred_source_error" {
		t.Fatalf("unsafe launch was not rejected: audit=%+v err=%v", audit, err)
	}
	g.cfg.Enabled = true
	if _, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Argv: []string{"chmod", "600", p}}); err == nil || !strings.HasPrefix(audit.ErrorClass, "missing_cred_env:") {
		t.Fatalf("forced gating was bypassed: audit=%+v err=%v", audit, err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, audit, err := g.PrepareSpawn(context.Background(), launch); err != nil || !audit.GitRemoteRewriteOK {
		t.Fatalf("previous bad input poisoned the lease refresh: audit=%+v err=%v", audit, err)
	}
}

func TestPrepareSpawnVersionUpdateIsAtomicNoRestartAndBackoff(t *testing.T) {
	g, host, cfg := newFakeGate(t, "installed")
	cfg.RequiredVersion = "v3"
	host.version = "v2"
	g.cfg.RequiredVersion = "v3"
	g.cfg.BridgeURL = "https://example.invalid/bridge"
	// First attempt has a stale binary and no URL configured: fail closed.
	g.cfg.BridgeURL = ""
	envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-v.env", fakeCredMap())
	_, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "v", Argv: []string{"/bin/sh", "-c", "x", "acp-env", envFile}})
	if err == nil || audit.Result != "reject" || audit.Reason != "version_stale_no_updater" {
		t.Fatalf("expected stale version fail-closed: err=%v audit=%+v", err, audit)
	}
	// Immediate retry is rate-limited/backed off without probing/updating.
	_, audit2, err2 := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "v2", Argv: []string{"/bin/sh", "-c", "x", "acp-env", envFile}})
	if err2 == nil || audit2.Reason != "refresh_backoff" {
		t.Fatalf("expected backoff: err=%v audit=%+v", err2, audit2)
	}
	// After backoff, configure updater: probe returns v2 then v3 after atomic replace.
	host.versionSeq = []string{"v2", "v3", "v3", "v3"}
	host.version = "v2"
	g.cfg.BridgeURL = "https://example.invalid/bridge"
	g.states[g.cfg.LeaseID].lastFailure = time.Now().Add(-time.Hour)
	creds, audit3, err3 := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "v3", Argv: []string{"/bin/sh", "-c", "x", "acp-env", envFile}})
	if err3 != nil {
		t.Fatalf("updated spawn failed: %v audit=%+v", err3, audit3)
	}
	if len(creds) != 7 || host.downloads != 1 || audit3.RefreshAction != "updated" {
		t.Fatalf("downloads=%d audit=%+v", host.downloads, audit3)
	}
	if audit3.UpdateMode != "atomic_replace_no_restart" || audit3.ServeRestart != "skipped" || !audit3.InFlightPreserved {
		t.Fatalf("restart policy audit wrong: %+v", audit3)
	}
	if host.downloads != 1 || host.version != "v3" {
		t.Fatalf("unexpected update state downloads=%d version=%s", host.downloads, host.version)
	}
}

func TestParseEnvPairsAndAuditJSONHasNoValues(t *testing.T) {
	m := fakeCredMap()
	p := writeEnvFile(t, t.TempDir(), "x.env", m)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	got := parseEnvPairs(raw)
	if got["BRIDGE_CRED_TOKEN"] != m["BRIDGE_CRED_TOKEN"] {
		t.Fatalf("parse failed: keys=%d", len(got))
	}
	g, _, cfg := newFakeGate(t, "installed")
	envFile := writeEnvFile(t, cfg.EnvFileDir, "acp-audit.env", m)
	_, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{Kind: "session", Lane: "audit", Argv: []string{"/bin/sh", "-c", "x", "acp-env", envFile}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(audit)
	if strings.Contains(string(b), m["BRIDGE_CRED_TOKEN"]) || strings.Contains(string(b), "broker.example") {
		t.Fatalf("audit leaked credential values: %s", b)
	}
}

func TestNewFromEnvRollbackAllowsStagedSpawn(t *testing.T) {
	// Kill-switch contract for a single-lease canary rollback: when the
	// credential plane switches are off, an acp-remote env file may still exist
	// for model secrets and must not be treated as a credential dispatch.
	cases := []struct {
		name           string
		spawnGate      string
		dispatch       string
		capabilityOnly string
	}{
		{"plane off auto dormant", "", "off", "off"},
		{"explicit spawn gate off", "off", "on", "on"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvSpawnGate, tc.spawnGate)
			t.Setenv("BRIDGE_CRED_DISPATCH", tc.dispatch)
			t.Setenv("BRIDGE_CRED_CAPABILITY_ONLY", tc.capabilityOnly)
			g := NewFromEnv("v-test", func(string, ...any) {})
			envFile := filepath.Join(DefaultEnvFileDir, "acp-rollback.env")
			creds, audit, err := g.PrepareSpawn(context.Background(), SpawnRequest{
				Kind: "session", Lane: "lane-rollback",
				Argv: []string{"/usr/local/bin/bridge", "-env-file", envFile},
			})
			if err != nil {
				t.Fatalf("rollback spawn rejected: %v (audit=%+v)", err, audit)
			}
			if len(creds) != 0 {
				t.Fatalf("rollback spawn must inject no credentials, got %d keys", len(creds))
			}
			if strings.Contains(audit.ErrorClass, "missing_cred_env") || strings.Contains(audit.Reason, "missing_cred_env") {
				t.Fatalf("rollback spawn hit missing_cred_env: %+v", audit)
			}
		})
	}
}
