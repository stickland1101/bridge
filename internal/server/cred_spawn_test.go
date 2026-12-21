package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credgate"
)

func testCredKeyMap() map[string]string {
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

func testCredGate(t *testing.T) *credgate.Gate {
	t.Helper()
	return newTestCredGate(t, nil)
}

func newTestCredGate(t *testing.T, configure func(*credgate.Config)) *credgate.Gate {
	t.Helper()
	tmp := t.TempDir()
	tools := map[string]string{}
	cfg := credgate.Config{
		Enabled:          true,
		BridgeVersion:    "vtest",
		BridgePath:       filepath.Join(tmp, "bridge"),
		InstallDir:       filepath.Join(tmp, "bin"),
		EnvFileDir:       filepath.Join(tmp, "env"),
		StagedDirs:       []string{filepath.Join(tmp, "no-stage")},
		StagedFiles:      []string{filepath.Join(tmp, "no-cred")},
		GitConfigPaths:   []string{filepath.Join(tmp, "no-gitconfig")},
		RewriteGitConfig: func(string) error { return nil },
		RewriteGitRemote: func(string) error { return nil },
	}
	deps := credgate.Deps{
		Getenv:   func(string) string { return "" },
		FindTool: func(name string) string { return tools[name] },
		InstallShims: func(bp, dir string, overwrite bool) ([]string, error) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
			for _, n := range []string{"cred-git-helper", "cred-lease"} {
				p := filepath.Join(dir, n)
				if err := os.WriteFile(p, []byte("shim"), 0o755); err != nil {
					return nil, err
				}
				tools[n] = p
			}
			return []string{tools["cred-git-helper"], tools["cred-lease"]}, nil
		},
		ProbeVersion: func(string) string { return "vtest" },
		Logf:         func(string, ...any) {},
	}
	if configure != nil {
		configure(&cfg)
	}
	return credgate.New(cfg, deps)
}

func TestHandleExecCredGateRejectsFailClosed(t *testing.T) {
	tmp := t.TempDir()
	s := New(Config{
		AllowedRoots: []string{tmp},
		ChildHome:    filepath.Join(tmp, "home"),
		MaxJobs:      2,
		CredGate:     testCredGate(t),
	})
	m := testCredKeyMap()
	delete(m, "BRIDGE_CRED_TOKEN")
	body, _ := json.Marshal(execReq{Argv: []string{"/bin/sh", "-c", "echo SHOULD_NOT_RUN"}, Cwd: tmp, Env: m})
	req := httptest.NewRequest(http.MethodPost, "/v1/exec", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleExec(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "cred_spawn_rejected") || !strings.Contains(rec.Body.String(), "BRIDGE_CRED_TOKEN") {
		t.Fatalf("rejection body missing class/missing key names: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SHOULD_NOT_RUN") || strings.Contains(rec.Body.String(), "cbt_") {
		t.Fatalf("child ran or token leaked in rejection: %s", rec.Body.String())
	}
}

func TestHandleExecCredGateInjectsSevenPerLaneKeys(t *testing.T) {
	tmp := t.TempDir()
	s := New(Config{
		AllowedRoots: []string{tmp},
		ChildHome:    filepath.Join(tmp, "home"),
		MaxJobs:      2,
		CredGate:     testCredGate(t),
	})
	body, _ := json.Marshal(execReq{
		Argv: []string{"/bin/sh", "-c", `env | grep -c '^BRIDGE_CRED_'`},
		Cwd:  tmp,
		Env:  testCredKeyMap(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/exec", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleExec(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
		var ev execEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.T == "out" {
			b, _ := base64.StdEncoding.DecodeString(ev.D)
			out.Write(b)
		}
	}
	if strings.TrimSpace(out.String()) != "7" {
		t.Fatalf("child saw %q BRIDGE_CRED_* vars, want 7; body=%s", out.String(), rec.Body.String())
	}
}
