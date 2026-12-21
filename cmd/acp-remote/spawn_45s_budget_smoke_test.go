package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func spawnBudgetSmokeBinary(t *testing.T) string {
	t.Helper()
	bin := strings.TrimSpace(os.Getenv("SMOKE_ACP_BIN"))
	if bin == "" {
		t.Skip("set SMOKE_ACP_BIN")
	}
	return bin
}

func writeSmokeAdapter(t *testing.T, root, sid string) string {
	t.Helper()
	adapter := filepath.Join(root, "bin", "budget-adapter.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) printf '%%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}' ;;
    *'"session/new"'*) printf '%%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"%s"}}' ;;
  esac
done
`, sid)
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return adapter
}

func writeSmokeDeadAdapter(t *testing.T, root string) string {
	t.Helper()
	adapter := filepath.Join(root, "bin", "dead-adapter.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return adapter
}

func writeSmokeBackends(t *testing.T, root string, backends []map[string]any) string {
	t.Helper()
	cfgPath := filepath.Join(root, "backends.json")
	raw, err := json.Marshal(map[string]any{"health_ttl_s": 1, "backends": backends})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func startSmokeBinary(t *testing.T, bin string, args []string, env []string) (*exec.Cmd, io.WriteCloser, *bytes.Buffer, *bytes.Buffer, *sync.Mutex) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var out bytes.Buffer
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				mu.Lock()
				out.Write(buf[:n])
				mu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	return cmd, stdin, &out, &stderr, &mu
}

// Real-binary smoke F1: slow/503 first candidate during pre-session prep must
// fail over to the healthy second candidate despite the first candidate
// consuming longer than the cold-start ready budget.
func TestSmokeRealBinarySpawnBudgetF1(t *testing.T) {
	bin := spawnBudgetSmokeBinary(t)
	isolateColabState(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	remote := filepath.Join(root, "remote-work")
	for _, d := range []string{home, remote} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	adapter := writeSmokeAdapter(t, root, "sid-smoke-f1")
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)
	targetURL, err := url.Parse(leaseA.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/fs/stat") {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			rp.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/fs/put") &&
			strings.Contains(r.URL.Query().Get("dest"), ".acp-env") {
			http.Error(w, "service unavailable: busy", http.StatusServiceUnavailable)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfgPath := writeSmokeBackends(t, root, []map[string]any{
		{"name": "lease-a", "url": proxy.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "lease-b", "url": leaseB.ts.URL, "kind": "resident", "token": "tok", "priority": 50, "session": true, "exec": true, "max_concurrent": 4},
	})
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cmd, stdin, out, stderr, mu := startSmokeBinary(t, bin, []string{
		"-config", cfgPath, "-backend", "auto", "-adapter", adapter,
		"-cwd", remote, "-sync", "none", "-sync-if-missing=false", "-ensure=true", "-mcp-tunnel=false",
		"-set", "API_KEY=smoke",
		"-trace", "smoke-f1-budget-binary", "-tasks", tasksPath, "-log",
	}, []string{
		"HOME=" + home, "BRIDGE_COLDSTART=on", "BRIDGE_COLDSTART_INIT_BUDGET=20ms",
		"BRIDGE_COLDSTART_READY_BUDGET=150ms", "BRIDGE_COLDSTART_PROGRESS_EVERY=20ms",
		"BRIDGE_ABNORMAL_CLOSE_RETRIES=0", "BRIDGE_SPAWN_BREAKER=" + filepath.Join(home, "spawn-breaker.json"),
		"BRIDGE_ARTIFACT_BREAKER=" + filepath.Join(home, "artifact-breaker.json"),
		"PI_CODING_AGENT_DIR=" + filepath.Join(home, ".pi", "agent"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(home, "sessions"),
		"BRIDGE_SESSION_TMP=", "BRIDGE_DISPATCH_DEFER=off",
	})
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	time.Sleep(100 * time.Millisecond)
	fmt.Fprintf(stdin, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`+"\n", remote)
	deadline := time.Now().Add(8 * time.Second)
	for {
		mu.Lock()
		outNow := out.String()
		mu.Unlock()
		logs := stderr.String()
		if strings.Contains(outNow, `"sessionId":"sid-smoke-f1"`) && strings.Contains(logs, "backend=lease-b") {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("binary did not fail over to lease-b: stdout=%s stderr=%s", outNow, logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("binary did not exit after stdin close: stderr=%s", stderr.String())
	}
	mu.Lock()
	outNow := out.String()
	mu.Unlock()
	logs := stderr.String()
	if waitErr != nil {
		t.Fatalf("binary exit err=%v stdout=%s stderr=%s", waitErr, outNow, logs)
	}
	decision, err := os.ReadFile(filepath.Join(root, "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("read dispatch-decision.log: %v stderr=%s", err, logs)
	}
	ds := string(decision)
	if strings.Contains(ds, "artifact_failed") || strings.Contains(ds, "outcome=fatal") {
		t.Fatalf("false artifact/fatal decision after prep delay: %s\nstderr=%s", ds, logs)
	}
	if !strings.Contains(ds, "env_upload_failed") || !strings.Contains(ds, "outcome=next") || !strings.Contains(ds, "backend=lease-b") {
		t.Fatalf("expected transient next decision to lease-b: %s\nstderr=%s", ds, logs)
	}
	t.Logf("SMOKE-BINARY-F1-OK backend=lease-a->lease-b sid=sid-smoke-f1 exit=0 decisions=%s", strings.TrimSpace(ds))
}

// Real-binary smoke F3: a dead adapter that never answers initialize must be
// classified queue/spawn_budget_exhausted and must not write a spawn breaker.
func TestSmokeRealBinarySpawnBudgetF3(t *testing.T) {
	bin := spawnBudgetSmokeBinary(t)
	isolateColabState(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	remote := filepath.Join(root, "remote-work")
	for _, d := range []string{home, remote} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	deadAdapter := writeSmokeDeadAdapter(t, root)
	lease := newFakeLease(t, "lease-dead", root)
	cfgPath := writeSmokeBackends(t, root, []map[string]any{
		{"name": "lease-dead", "url": lease.ts.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
	})
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cmd, stdin, _, stderr, _ := startSmokeBinary(t, bin, []string{
		"-config", cfgPath, "-backend", "lease-dead",
		"-cwd", remote, "-sync", "none", "-sync-if-missing=false", "-mcp-tunnel=false",
		"-trace", "smoke-f3-budget-binary", "-tasks", tasksPath, "-log",
		"-adapter", deadAdapter,
	}, []string{
		"HOME=" + home, "BRIDGE_COLDSTART=on", "BRIDGE_COLDSTART_INIT_BUDGET=30ms",
		"BRIDGE_COLDSTART_READY_BUDGET=120ms", "BRIDGE_COLDSTART_PROGRESS_EVERY=30ms",
		"BRIDGE_ABNORMAL_CLOSE_RETRIES=0", "BRIDGE_SPAWN_BREAKER=" + filepath.Join(home, "spawn-breaker.json"),
		"PI_CODING_AGENT_DIR=" + filepath.Join(home, ".pi", "agent"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(home, "sessions"),
		"BRIDGE_SESSION_TMP=", "BRIDGE_DISPATCH_DEFER=off",
	})
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(6 * time.Second):
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		t.Fatalf("dead-adapter binary did not terminate on cold budget: stderr=%s", stderr.String())
	}
	_ = stdin.Close()
	if waitErr == nil {
		t.Fatalf("dead adapter must exit non-zero: stderr=%s", stderr.String())
	}
	decision, err := os.ReadFile(filepath.Join(root, "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("read dispatch-decision.log: %v stderr=%s", err, stderr.String())
	}
	ds := string(decision)
	if !strings.Contains(ds, "outcome=queue") || !strings.Contains(ds, "error_code=spawn_budget_exhausted") || !strings.Contains(ds, "reason=spawn_budget_exhausted") {
		t.Fatalf("dead-adapter decision must be queue/spawn_budget_exhausted: %s\nstderr=%s", ds, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(home, "spawn-breaker.json")); !os.IsNotExist(err) {
		t.Fatalf("dead-adapter budget exhaustion must not write spawn-breaker.json: %v\nstderr=%s", err, stderr.String())
	}
	t.Logf("SMOKE-BINARY-F3-OK exit_nonzero=1 decisions=%s", strings.TrimSpace(ds))
}
