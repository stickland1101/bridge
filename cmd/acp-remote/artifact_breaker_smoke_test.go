package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSmokeRealBinaryArtifact403Switch 是真二进制冒烟：用 SMOKE_ACP_BIN
// 指向已构建的 cmd/acp-remote，起两个真实 HTTP 执行端与一个返回 403 的
// 工件源，跑 initialize/session/new，断言 unicorn 工件 403 后打开短熔断、
// 切到 fallback 并完成会话，且无 cancelled。
func TestSmokeRealBinaryArtifact403Switch(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("SMOKE_ACP_BIN"))
	if bin == "" {
		t.Skip("set SMOKE_ACP_BIN")
	}
	isolateColabState(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "remote-work")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(root, "bin", "smoke-adapter.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$HOME/received.log"
  case "$line" in
    *'"initialize"'*) printf '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}\n' ;;
    *'"session/new"'*) printf '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sid-smoke-binary"}}\n' ;;
  esac
done
`
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	unicorn := newFakeLease(t, "unicorn", root)
	fallback := newFakeLease(t, "fallback", root)
	var hits atomic.Int32
	artifactSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "artifact denied", http.StatusForbidden)
	}))
	defer artifactSrv.Close()
	targetU, err := url.Parse(unicorn.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/fs/stat" && r.URL.Query().Get("path") == adapter {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"exists":false,"path":%q}`, adapter)
			return
		}
		httputil.NewSingleHostReverseProxy(targetU).ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfgPath := filepath.Join(root, "backends.json")
	cfgRaw, _ := json.Marshal(map[string]any{"health_ttl_s": 1, "backends": []map[string]any{
		{"name": "unicorn", "url": proxy.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "fallback", "url": fallback.ts.URL, "kind": "resident", "token": "tok", "priority": 50, "session": true, "exec": true, "max_concurrent": 4},
	}})
	if err := os.WriteFile(cfgPath, cfgRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "artifacts.json")
	manifestRaw, _ := json.Marshal(map[string]any{"version": 1, "cache_dir": filepath.Join(root, "artifact-cache"),
		"artifacts": []map[string]any{{
			"name": "smoke-artifact", "url": artifactSrv.URL + "/adapter", "sha256": strings.Repeat("b", 64),
			"dest": adapter, "kind": "file", "mode": "0755", "provides": []string{adapter},
		}}})
	if err := os.WriteFile(manifestPath, manifestRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin,
		"-config", cfgPath, "-backend", "unicorn", "-adapter", adapter,
		"-cwd", remote, "-sync", "none", "-ensure=true", "-artifacts", manifestPath,
		"-trace", "smoke-artifact403-binary", "-mcp-tunnel=false", "-tasks", "off", "-log")
	env := os.Environ()
	for k, v := range map[string]string{
		"HOME": home, "BRIDGE_ARTIFACT_BREAKER": filepath.Join(home, "artifact-breaker.json"),
		"BRIDGE_DISPATCH_DEFER": "off", "BRIDGE_COLDSTART": "on", "BRIDGE_LANE_ID": "smoke-lane-artifact403",
		"PI_CODING_AGENT_DIR": filepath.Join(home, ".pi", "agent"), "PI_CODING_AGENT_SESSION_DIR": filepath.Join(home, "sessions"),
		"BRIDGE_SESSION_TMP": "", "BRIDGE_LANE": "smoke-lane-artifact403",
	} {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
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
	var outBuf bytes.Buffer
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				mu.Lock()
				outBuf.Write(buf[:n])
				mu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	time.Sleep(1200 * time.Millisecond)
	fmt.Fprintf(stdin, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`+"\n", remote)
	deadline := time.Now().Add(15 * time.Second)
	for {
		mu.Lock()
		outNow := outBuf.String()
		mu.Unlock()
		logs := stderr.String()
		if strings.Contains(outNow, `"sessionId":"sid-smoke-binary"`) && strings.Contains(logs, "ARTIFACT-BREAKER-SWITCH") {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("binary did not switch/start session: stdout=%s stderr=%s", outNow, logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("binary did not exit after stdin close: stderr=%s", stderr.String())
	}
	mu.Lock()
	out := outBuf.String()
	mu.Unlock()
	logs := stderr.String()
	if waitErr != nil {
		t.Fatalf("binary exit err=%v stdout=%s stderr=%s", waitErr, out, logs)
	}
	if hits.Load() == 0 {
		t.Fatalf("artifact 403 endpoint never hit")
	}
	for _, want := range []string{"ARTIFACT-BREAKER-OPEN", "ARTIFACT-BREAKER-SWITCH", "from=unicorn to=fallback", "backend=fallback"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q: %s", want, logs)
		}
	}
	if strings.Contains(logs+out, "cancelled") {
		t.Fatalf("unexpected cancelled in smoke: out=%s err=%s", out, logs)
	}
	for i, l := range []*fakeLease{unicorn, fallback} {
		raw, _ := os.ReadFile(filepath.Join(l.home, "received.log"))
		got := strings.Count(string(raw), `"session/new"`)
		want := 0
		if i == 1 {
			want = 1
		}
		if got != want {
			t.Fatalf("lease %d session/new=%d want %d", i, got, want)
		}
	}
	t.Logf("SMOKE-BINARY-OK artifact403_hits=%d switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0", hits.Load())
}

// TestSmokeRealBinaryArtifactSingleCandidateBackoff 是真二进制冒烟：单候选
// 工件下载 403（ensure exit=3）在修复后必须走短熔断+退避排队重试，最终按
// dispatch_queue_exhausted 非零退出；绝不能是 artifact_failed fatal 或
// cancelled 空壳。
func TestSmokeRealBinaryArtifactSingleCandidateBackoff(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("SMOKE_ACP_BIN"))
	if bin == "" {
		t.Skip("set SMOKE_ACP_BIN")
	}
	isolateColabState(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	remote := filepath.Join(root, "remote-work")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	readyCheckout(t, remote)
	adapter := filepath.Join(root, "bin", "smoke-single-adapter.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile IFS= read -r line; do :; done\n"
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	lease := newFakeLease(t, "smoke-single", root)
	var hits atomic.Int32
	artifactSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "artifact denied", http.StatusForbidden)
	}))
	defer artifactSrv.Close()
	targetURL, err := url.Parse(lease.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/fs/stat" && r.URL.Query().Get("path") == adapter {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"exists":false,"path":%q}`, adapter)
			return
		}
		httputil.NewSingleHostReverseProxy(targetURL).ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfgPath := writeSmokeBackends(t, root, []map[string]any{
		{"name": "smoke-single", "url": proxy.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
	})
	manifestPath := filepath.Join(root, "artifacts.json")
	manifestRaw, _ := json.Marshal(map[string]any{"version": 1, "cache_dir": filepath.Join(root, "artifact-cache"),
		"artifacts": []map[string]any{{
			"name": "smoke-single-artifact", "url": artifactSrv.URL + "/adapter", "sha256": strings.Repeat("b", 64),
			"dest": adapter, "kind": "file", "mode": "0755", "provides": []string{adapter},
		}}})
	if err := os.WriteFile(manifestPath, manifestRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cmd, stdin, _, stderr, _ := startSmokeBinary(t, bin, []string{
		"-config", cfgPath, "-backend", "smoke-single", "-adapter", adapter,
		"-cwd", remote, "-sync", "none", "-ensure=true", "-artifacts", manifestPath,
		"-wait", "1s", "-trace", "smoke-artifact-single-binary", "-mcp-tunnel=false",
		"-tasks", tasksPath, "-log",
	}, []string{
		"HOME=" + home, "BRIDGE_ARTIFACT_BREAKER=" + filepath.Join(home, "artifact-breaker.json"),
		"BRIDGE_DISPATCH_DEFER=off", "BRIDGE_DISPATCH_RECHECK=120ms", "BRIDGE_COLDSTART=off",
		"BRIDGE_ABNORMAL_CLOSE_RETRIES=0", "BRIDGE_SESSION_MIGRATE=0",
		"PI_CODING_AGENT_DIR=" + filepath.Join(home, ".pi", "agent"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(home, "sessions"),
		"BRIDGE_SESSION_TMP=", "BRIDGE_LANE=smoke-lane-artifact-single",
		"BRIDGE_LANE_ID=smoke-lane-artifact-single",
	})
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		t.Fatalf("single-candidate artifact binary did not terminate on wait budget: stderr=%s", stderr.String())
	}
	_ = stdin.Close()
	if waitErr == nil {
		t.Fatalf("single-candidate artifact failure must exit non-zero: stderr=%s", stderr.String())
	}
	decisionsRaw, err := os.ReadFile(filepath.Join(root, "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("read dispatch-decision.log: %v stderr=%s", err, stderr.String())
	}
	ds := string(decisionsRaw)
	logs := stderr.String()
	if strings.Contains(ds, "outcome=fatal") {
		t.Fatalf("single-candidate artifact exit3 must not be fatal: %s\nstderr=%s", ds, logs)
	}
	for _, want := range []string{
		"outcome=queue", "error_code=artifact_failed", "class=permission", "exit=3",
		"reason=artifact_backoff", "outcome=fail", "error_code=dispatch_queue_exhausted",
	} {
		if !strings.Contains(ds, want) {
			t.Fatalf("missing decision %q: %s\nstderr=%s", want, ds, logs)
		}
	}
	for _, want := range []string{"ARTIFACT-FAIL-CLASS", "class=permission", "exit=3", "ARTIFACT-BREAKER-OPEN"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q: stderr=%s", want, logs)
		}
	}
	if hits.Load() < 2 {
		t.Fatalf("artifact 403 hits=%d, want >=2 backoff retries", hits.Load())
	}
	if strings.Contains(logs, "cancelled") {
		t.Fatalf("unexpected cancelled in single artifact flow: stderr=%s", logs)
	}
	t.Logf("SMOKE-BINARY-OK artifact-single 403_hits=%d backoff=on fatal=0 cancelled=0 exit_nonzero=1 decisions=%s",
		hits.Load(), strings.TrimSpace(ds))
}

// TestSmokeRealBinaryCheckoutNotReadyBackoff 是真二进制冒烟：OA 形状的
// checkout_not_ready（远端工作区目录非 git checkout）必须同款走短熔断+
// 退避排队重试，最终 dispatch_queue_exhausted，不允许 fatal/cancel。
func TestSmokeRealBinaryCheckoutNotReadyBackoff(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("SMOKE_ACP_BIN"))
	if bin == "" {
		t.Skip("set SMOKE_ACP_BIN")
	}
	isolateColabState(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-not-git")
	for _, d := range []string{home, local, remote} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(remote, "dirty.txt"), []byte("not a checkout\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(root, "bin", "smoke-checkout-adapter.sh")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lease := newFakeLease(t, "smoke-checkout", root)
	cfgPath := filepath.Join(root, "backends.json")
	cfgRaw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"path_map":     map[string]string{local: remote},
		"backends": []map[string]any{
			{"name": "smoke-checkout", "url": lease.ts.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		},
	})
	if err := os.WriteFile(cfgPath, cfgRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cmd, stdin, _, stderr, _ := startSmokeBinary(t, bin, []string{
		"-config", cfgPath, "-backend", "smoke-checkout", "-adapter", adapter,
		"-cwd", local, "-sync", "none", "-sync-if-missing=false", "-ensure=false",
		"-wait", "1s", "-trace", "smoke-checkout-binary", "-mcp-tunnel=false",
		"-tasks", tasksPath, "-log",
	}, []string{
		"HOME=" + home, "BRIDGE_SPAWN_BREAKER=" + filepath.Join(home, "spawn-breaker.json"),
		"BRIDGE_ARTIFACT_BREAKER=" + filepath.Join(home, "artifact-breaker.json"),
		"BRIDGE_DISPATCH_DEFER=off", "BRIDGE_DISPATCH_RECHECK=120ms", "BRIDGE_COLDSTART=off",
		"BRIDGE_ABNORMAL_CLOSE_RETRIES=0", "BRIDGE_SESSION_MIGRATE=0",
		"PI_CODING_AGENT_DIR=" + filepath.Join(home, ".pi", "agent"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(home, "sessions"),
		"BRIDGE_SESSION_TMP=", "BRIDGE_LANE=smoke-lane-checkout",
		"BRIDGE_LANE_ID=smoke-lane-checkout",
	})
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		t.Fatalf("checkout-not-ready binary did not terminate on wait budget: stderr=%s", stderr.String())
	}
	_ = stdin.Close()
	if waitErr == nil {
		t.Fatalf("checkout_not_ready must exit non-zero after wait budget: stderr=%s", stderr.String())
	}
	decisionsRaw, err := os.ReadFile(filepath.Join(root, "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("read dispatch-decision.log: %v stderr=%s", err, stderr.String())
	}
	ds := string(decisionsRaw)
	logs := stderr.String()
	if strings.Contains(ds, "outcome=fatal") {
		t.Fatalf("checkout_not_ready must not be fatal: %s\nstderr=%s", ds, logs)
	}
	for _, want := range []string{
		"stage=checkout", "outcome=queue", "error_code=checkout_not_ready",
		"reason=checkout_backoff", "outcome=fail", "error_code=dispatch_queue_exhausted",
	} {
		if !strings.Contains(ds, want) {
			t.Fatalf("missing decision %q: %s\nstderr=%s", want, ds, logs)
		}
	}
	for _, want := range []string{"DISPATCH-CHECKOUT-QUARANTINE", "DISPATCH-CHECKOUT-BACKOFF", "SPAWN-BREAKER-OPEN", "code=checkout_not_ready"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q: stderr=%s", want, logs)
		}
	}
	if strings.Contains(logs, "cancelled") {
		t.Fatalf("unexpected cancelled in checkout flow: stderr=%s", logs)
	}
	t.Logf("SMOKE-BINARY-OK checkout-notready backoff=on fatal=0 cancelled=0 exit_nonzero=1 decisions=%s",
		strings.TrimSpace(ds))
}
