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
