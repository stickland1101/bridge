package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

// isolateOASpawnTest isolates all breaker/state files and shrinks retry waits
// so OA-shape artifact/checkout failures can be exercised deterministically.
func isolateOASpawnTest(t *testing.T) {
	t.Helper()
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_ARTIFACT_BREAKER", filepath.Join(home, "artifact-breaker.json"))
	t.Setenv("BRIDGE_SPAWN_BREAKER", filepath.Join(home, "spawn-breaker.json"))
	t.Setenv("BRIDGE_DISPATCH_RECHECK", "25ms")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	t.Setenv("BRIDGE_DISPATCH_DEFER", "off")
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
}

func writeOAArtifactManifest(t *testing.T, root, adapter, url string) string {
	t.Helper()
	manifest := filepath.Join(root, "artifacts.json")
	raw, err := json.Marshal(map[string]any{
		"version":   1,
		"cache_dir": filepath.Join(root, "artifact-cache"),
		"artifacts": []map[string]any{{
			"name":     "oa-adapter",
			"url":      url,
			"sha256":   strings.Repeat("a", 64),
			"dest":     adapter,
			"kind":     "file",
			"mode":     "0755",
			"provides": []string{adapter},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func newOARunner(t *testing.T, trace, root, remote, adapter, manifest string, withEnsure bool) (*acpRunner, *logRecorder, string, *io.PipeWriter, *streamSink) {
	t.Helper()
	tasksPath := filepath.Join(root, "tasks.jsonl")
	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &acpConfig{
		trace: trace, tasksPath: tasksPath, agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{
		adapter: adapter, syncMode: "none", ensure: withEnsure,
		artifactsPath: manifest, envFile: true,
	}
	r := newAcpRunner(f, cfg, nil, []string{"API_KEY=smoke"}, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	return r, lg, tasksPath, inW, out
}

func decisionLineWith(t *testing.T, raw string, subs ...string) string {
	t.Helper()
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ok := true
		for _, sub := range subs {
			if !strings.Contains(line, sub) {
				ok = false
				break
			}
		}
		if ok {
			return line
		}
	}
	t.Fatalf("no dispatch-decision line containing %v in:\n%s", subs, raw)
	return ""
}

func logText(lg *logRecorder) string {
	return strings.Join(lg.snapshot(), "\n")
}

func waitRunTargets(t *testing.T, r *acpRunner, targets []preflight.Target, ctx context.Context, timeout time.Duration) (int, string) {
	t.Helper()
	r.ctx = ctx
	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets(targets, "")
	}()
	select {
	case <-done:
		return code, fatal
	case <-time.After(timeout):
		_ = r
		t.Fatalf("runTargets did not finish within %s", timeout)
		return -1, ""
	}
}

// Single-candidate artifact ensure exit3 must back off/requeue and never emit
// an artifact fatal or cancel. Before the fix this ended in outcome=fatal.
func TestArtifactSpawnOASingleCandidateExit3BackoffRequeue(t *testing.T) {
	isolateOASpawnTest(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	readyCheckout(t, remote)
	adapter := filepath.Join(root, "bin", "oa-adapter.sh")
	var hits atomic.Int32
	artifactSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "artifact denied", http.StatusForbidden)
	}))
	defer artifactSrv.Close()
	manifest := writeOAArtifactManifest(t, root, adapter, artifactSrv.URL+"/adapter")

	lease := newFakeLease(t, "oa-single", root)
	r, lg, tasksPath, inW, _ := newOARunner(t, "t-oa-artifact-single", root, remote, adapter, manifest, true)
	defer inW.Close()
	r.f.waitMax = 350 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	code, fatal := waitRunTargets(t, r, []preflight.Target{lease.target}, ctx, 6*time.Second)
	if code == 0 {
		t.Fatalf("single candidate artifact exit3 must fail after queue budget, got code=0 fatal=%q", fatal)
	}
	if hits.Load() < 2 {
		t.Fatalf("artifact endpoint hits=%d, want backoff retry >=2", hits.Load())
	}
	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	if strings.Contains(decisions, "outcome=fatal") {
		t.Fatalf("backend-local artifact exit3 must not be artifact fatal:\n%s", decisions)
	}
	line := decisionLineWith(t, decisions, "outcome=queue", "error_code=artifact_failed", "backend=oa-single", "class=permission", "exit=3", "reason=artifact_backoff")
	if !strings.Contains(line, "failures=") || !strings.Contains(line, "wait=") {
		t.Fatalf("queue decision missing failures/wait: %s", line)
	}
	decisionLineWith(t, decisions, "outcome=fail", "error_code=dispatch_queue_exhausted")
	entry, open := artifactBreakerOpen("oa-single", time.Now())
	if !open || entry.Failures < 2 {
		t.Fatalf("artifact breaker want open with failures>=2, got open=%v entry=%+v", open, entry)
	}
	logs := logText(lg)
	for _, want := range []string{"ARTIFACT-FAIL-CLASS", "class=permission", "exit=3", "ARTIFACT-BREAKER-OPEN"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "outcome=fatal") || strings.Contains(logs, "cancelled") {
		t.Fatalf("unexpected fatal/cancelled in single-candidate backoff flow:\n%s", logs)
	}
}

// Dual candidate: first artifact exit3 opens short breaker on first and falls
// over to second, which succeeds.
func TestArtifactSpawnOADualCandidateExit3FallsOverAndBreakersFirst(t *testing.T) {
	isolateOASpawnTest(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	readyCheckout(t, remote)
	adapter := writeSmokeAdapter(t, root, "sid-oa-dual")
	var hits atomic.Int32
	artifactSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "artifact denied", http.StatusForbidden)
	}))
	defer artifactSrv.Close()
	manifest := writeOAArtifactManifest(t, root, adapter, artifactSrv.URL+"/adapter")

	first := newFakeLease(t, "oa-first", root)
	second := newFakeLease(t, "oa-second", root)
	targetFirst, err := url.Parse(first.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/fs/stat" && r.URL.Query().Get("path") == adapter {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"exists":false,"path":%q}`, adapter)
			return
		}
		httputil.NewSingleHostReverseProxy(targetFirst).ServeHTTP(w, r)
	}))
	defer proxy.Close()
	firstTarget := first.target
	firstTarget.Backend.URL = proxy.URL

	r, lg, tasksPath, inW, out := newOARunner(t, "t-oa-artifact-dual", root, remote, adapter, manifest, true)
	defer inW.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	r.ctx = ctx
	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{firstTarget, second.target}, "")
	}()
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`+"\n")
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+remote+`","mcpServers":[]}}`+"\n")
	deadline := time.Now().Add(8 * time.Second)
	for !strings.Contains(out.String(), `"sessionId":"sid-oa-dual"`) {
		if time.Now().After(deadline) {
			_ = inW.Close()
			t.Fatalf("fallback candidate never started session; logs=%s decisions=%s", logText(lg), readDecisionLogForBudgetTest(t, tasksPath))
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatalf("runTargets did not finish after fallback session")
	}
	if code != 0 {
		t.Fatalf("dual candidate fallback should succeed, code=%d fatal=%q logs=%s", code, fatal, logText(lg))
	}
	if hits.Load() == 0 {
		t.Fatalf("first candidate artifact endpoint never hit")
	}
	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	line := decisionLineWith(t, decisions, "outcome=next", "error_code=artifact_failed", "backend=oa-first", "reason=artifact_failover", "class=permission", "exit=3")
	if !strings.Contains(line, "next=oa-second") {
		t.Fatalf("artifact next decision missing next=oa-second: %s", line)
	}
	if strings.Contains(decisions, "outcome=fatal") {
		t.Fatalf("unexpected fatal decision in dual candidate fallback:\n%s", decisions)
	}
	entry, open := artifactBreakerOpen("oa-first", time.Now())
	if !open || entry.Failures < 1 {
		t.Fatalf("first artifact breaker want open failures>=1, got open=%v entry=%+v", open, entry)
	}
	if _, open := artifactBreakerOpen("oa-second", time.Now()); open {
		t.Fatalf("second candidate must not be in artifact breaker")
	}
	logs := logText(lg)
	for _, want := range []string{"ARTIFACT-FAIL-CLASS", "ARTIFACT-BREAKER-OPEN", "backend=oa-first", "backend=oa-second"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q in dual fallback:\n%s", want, logs)
		}
	}
}

// OA-shape checkout_not_ready on a single candidate must back off/requeue
// instead of fatal, and keep the short spawn breaker open with failure count.
func TestCheckoutNotReadySpawnOANonFatalBackoffRequeue(t *testing.T) {
	isolateOASpawnTest(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote-not-git")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remote, "dirty.txt"), []byte("not a checkout\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(root, "bin", "oa-checkout-adapter.sh")
	manifest := filepath.Join(root, "artifacts.json")
	lease := newFakeLease(t, "oa-checkout", root)
	r, lg, tasksPath, inW, _ := newOARunner(t, "t-oa-checkout-single", root, remote, adapter, manifest, false)
	defer inW.Close()
	r.cfg.localCwd = filepath.Join(root, "local-missing")
	r.f.waitMax = 350 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	code, fatal := waitRunTargets(t, r, []preflight.Target{lease.target}, ctx, 6*time.Second)
	if code == 0 {
		t.Fatalf("checkout_not_ready single candidate must fail after queue budget, got code=0 fatal=%q", fatal)
	}
	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	if strings.Contains(decisions, "outcome=fatal") {
		t.Fatalf("checkout_not_ready must not be fatal:\n%s", decisions)
	}
	line := decisionLineWith(t, decisions, "stage=checkout", "outcome=queue", "error_code=checkout_not_ready", "backend=oa-checkout", "reason=checkout_backoff")
	if !strings.Contains(line, "failures=") || !strings.Contains(line, "wait=") {
		t.Fatalf("checkout queue decision missing failures/wait: %s", line)
	}
	decisionLineWith(t, decisions, "outcome=fail", "error_code=dispatch_queue_exhausted")
	logs := logText(lg)
	for _, want := range []string{"DISPATCH-CHECKOUT-QUARANTINE", "DISPATCH-CHECKOUT-BACKOFF", "SPAWN-BREAKER-OPEN", "code=checkout_not_ready"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q:\n%s", want, logs)
		}
	}
	entry, open := spawnBreakerOpen("oa-checkout", time.Now())
	if !open || entry.Failures < 2 {
		t.Fatalf("checkout breaker want open with failures>=2 after backoff retry, got open=%v entry=%+v", open, entry)
	}
	if strings.Contains(logs, "cancelled") {
		t.Fatalf("unexpected cancelled in checkout backoff flow:\n%s", logs)
	}
}

func TestClassifyArtifactFailureClasses(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantClass  string
		wantExit   int
		wantGlobal bool
		wantCode   string
	}{
		{"permission", errors.New("artifact ensure 失败 (exit=3): curl: (22) The requested URL returned error: 403; artifact download failed (curl exit=22)"), "permission", 3, false, "artifact_failed"},
		{"version", errors.New("artifact ensure 失败 (exit=3): sha256 mismatch: expected aaa got bbb"), "version", 3, false, "artifact_failed"},
		{"disk", errors.New("artifact ensure 失败 (exit=4): No space left on device"), "disk", 4, false, "artifact_failed"},
		{"network", errors.New("artifact ensure 失败 (exit=3): artifact download failed (curl exit=28); curl: (28) Operation timed out"), "network", 3, false, "artifact_failed"},
		{"missing", errors.New("artifact ensure 失败 (exit=4): missing after unpack: /work/bin/pi"), "missing", 4, false, "artifact_failed"},
		{"config", errors.New("artifact config invalid: 清单 /tmp/artifacts.json 不存在"), "config", 0, true, "artifact_config_invalid"},
	}
	for _, tc := range cases {
		got := classifyArtifactFailure(tc.err)
		if got.Class != tc.wantClass || got.Exit != tc.wantExit || got.Global != tc.wantGlobal || got.Code != tc.wantCode {
			t.Fatalf("%s: got %+v, want class=%s exit=%d global=%v code=%s", tc.name, got, tc.wantClass, tc.wantExit, tc.wantGlobal, tc.wantCode)
		}
	}
	// Detail extraction must redact URLs and stay capped.
	red := classifyArtifactFailure(errors.New("artifact ensure 失败 (exit=3): fetch https://secret.example/a?token=xyz failed"))
	if strings.Contains(red.Detail, "secret.example") || strings.Contains(red.Detail, "token=xyz") {
		t.Fatalf("detail leaked URL: %q", red.Detail)
	}
	if len([]rune(red.Detail)) > 241 {
		t.Fatalf("detail not capped: %d runes", len([]rune(red.Detail)))
	}
}

// Global config/manifest errors remain a named fatal and never burn backend
// health or open artifact/spawn breakers.
func TestArtifactSpawnOAConfigInvalidFatalNamed(t *testing.T) {
	isolateOASpawnTest(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	readyCheckout(t, remote)
	adapter := filepath.Join(root, "bin", "oa-config-adapter.sh")
	lease := newFakeLease(t, "oa-config", root)
	missingManifest := filepath.Join(root, "does-not-exist.json")
	r, lg, tasksPath, inW, _ := newOARunner(t, "t-oa-config", root, remote, adapter, missingManifest, true)
	defer inW.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	code, _ := waitRunTargets(t, r, []preflight.Target{lease.target}, ctx, 5*time.Second)
	if code == 0 {
		t.Fatalf("missing manifest must be fatal")
	}
	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	line := decisionLineWith(t, decisions, "outcome=fatal", "error_code=artifact_config_invalid", "backend=oa-config")
	if !strings.Contains(line, "class=config") || !strings.Contains(line, "exit=0") {
		t.Fatalf("config fatal decision missing class/exit: %s", line)
	}
	if _, open := artifactBreakerOpen("oa-config", time.Now()); open {
		t.Fatalf("config fatal must not open artifact breaker")
	}
	if _, open := spawnBreakerOpen("oa-config", time.Now()); open {
		t.Fatalf("config fatal must not open spawn breaker")
	}
	logs := logText(lg)
	for _, want := range []string{"ARTIFACT-FAIL-CLASS", "class=config", "ARTIFACT-CONFIG-FATAL", "artifact_config_invalid"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q:\n%s", want, logs)
		}
	}
}
