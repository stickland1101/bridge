package main

// Fail-first acceptance coverage for the 45s spawn-budget incident.
//
// F1: a slow first candidate during pre-session preparation must not spend the
//     adapter cold-start budget; after its transient 503 the next candidate must
//     get its own budget and succeed (no false artifact_failed/burn).
// F2: once the spawn budget is exhausted, a late 503/context cancellation must
//     be classified queue/spawn_budget_exhausted, never stepNext or breaker burn.
// F3: a genuinely dead adapter that exhausts its session-entry budget must end
//     as queue/spawn_budget_exhausted without writing a spawn breaker.

import (
	"bytes"
	"context"
	"errors"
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

func readDecisionLogForBudgetTest(t *testing.T, tasksPath string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(tasksPath), "dispatch-decision.log"))
	if err != nil {
		t.Fatalf("read dispatch-decision.log: %v", err)
	}
	return string(raw)
}

func delayedPrepProxy(t *testing.T, upstream string, statDelay time.Duration) *httptest.Server {
	t.Helper()
	u, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	var putCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/fs/stat") {
			select {
			case <-time.After(statDelay):
			case <-r.Context().Done():
				return
			}
			rp.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/fs/put") {
			putCalls.Add(1)
			http.Error(w, "service unavailable: busy", http.StatusServiceUnavailable)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSpawnBudgetF1PrepDelayDoesNotConsumeReadyBudget(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "20ms")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "150ms")
	t.Setenv("BRIDGE_COLDSTART_PROGRESS_EVERY", "20ms")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_ARTIFACT_BREAKER", filepath.Join(home, "artifact-breaker.json"))
	t.Setenv("BRIDGE_SPAWN_BREAKER", filepath.Join(home, "spawn-breaker.json"))
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))

	root := t.TempDir()
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)
	proxy := delayedPrepProxy(t, leaseA.ts.URL, 300*time.Millisecond)
	leaseA.target.Backend.URL = proxy.URL
	adapter := writeSmokeAdapter(t, root, "sid-f1-test")
	remote := filepath.Join(root, "remote-work")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}

	tasksPath := filepath.Join(root, "tasks.jsonl")
	cfg := &acpConfig{
		trace: "t-45s-f1", tasksPath: tasksPath, agent: "pi",
		remoteCwd: remote, localCwd: remote, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none", ensure: true, envFile: true}
	r := newAcpRunner(f, cfg, nil, []string{"API_KEY=smoke"}, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	r.enableColdStart()
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}

	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{leaseA.target, leaseB.target}, "")
	}()
	_, _ = io.WriteString(inW, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":1}}\n")
	_, _ = io.WriteString(inW, "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"session/new\",\"params\":{\"cwd\":\""+remote+"\",\"mcpServers\":[]}}\n")
	waitDeadline := time.Now().Add(8 * time.Second)
	for !strings.Contains(out.String(), `"sessionId":"sid-f1-test"`) {
		if time.Now().After(waitDeadline) {
			_ = inW.Close()
			t.Fatalf("healthy lease-b never returned sessionId; logs=%v out=%s", lg.snapshot(), out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatalf("runTargets did not finish; logs=%v out=%s", lg.snapshot(), out.String())
	}

	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	if code != 0 {
		t.Fatalf("want failover to healthy lease-b and exit 0, got code=%d fatal=%q decisions=\n%s", code, fatal, decisions)
	}
	if strings.Contains(decisions, "artifact_failed") || strings.Contains(decisions, "outcome=fatal") {
		t.Fatalf("a pre-session coldstart cancellation must not be recorded as false fatal artifact:\n%s", decisions)
	}
	if !strings.Contains(decisions, "outcome=next") || !strings.Contains(decisions, "backend=lease-b") {
		t.Fatalf("lease-b was not selected after lease-a transient prep failure:\n%s", decisions)
	}
}

func TestSpawnBudgetF2CanceledContextNeverNextOrBreaker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SPAWN_BREAKER", filepath.Join(home, "spawn-breaker.json"))
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	r.cfg.tasksPath = filepath.Join(home, "tasks.jsonl")
	r.decision = openDispatchDecisionLog(r.cfg.tasksPath, r.cfg.trace)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.ctx = ctx
	r.cold = newColdStart(r, coldStartConfig{initBudget: time.Hour, readyBudget: time.Hour})
	r.cold.mu.Lock()
	r.cold.expired = true
	r.cold.expireMsg = "spawn budget exhausted"
	r.cold.mu.Unlock()

	err := errors.New("executor HTTP 503 service unavailable while preparing MCP tunnel")
	s := r.handleStepError(stepTarget("lease-a"), err, "mcp_tunnel_failed", 0, 2, mcpTunnelStep)
	if s.action != stepFatal {
		t.Fatalf("canceled/budget-exhausted context must terminate, not select another candidate: %+v", s)
	}
	decisions := readDecisionLogForBudgetTest(t, r.cfg.tasksPath)
	if !strings.Contains(decisions, "outcome=queue") || !strings.Contains(decisions, "error_code=spawn_budget_exhausted") ||
		!strings.Contains(decisions, "reason=spawn_budget_exhausted") {
		t.Fatalf("decision must classify budget exhaustion as queue/spawn_budget_exhausted:\n%s", decisions)
	}
	if _, open := spawnBreakerOpen("lease-a", time.Now()); open {
		t.Fatalf("budget-exhausted cancellation must not burn spawn breaker:\n%s", decisions)
	}
	for _, rec := range *recs {
		if rec.ErrorCode == "mcp_tunnel_failed" || strings.Contains(rec.Error, "MCP tunnel prepare failed") {
			t.Fatalf("budget exhaustion must not be recorded as an artifact/cred/MCP fatal attempt: %+v", *recs)
		}
	}
}

func TestSpawnBudgetF3DeadAdapterQueueClassified(t *testing.T) {
	t.Setenv("BRIDGE_COLDSTART_INIT_BUDGET", "30ms")
	t.Setenv("BRIDGE_COLDSTART_READY_BUDGET", "120ms")
	t.Setenv("BRIDGE_COLDSTART_PROGRESS_EVERY", "30ms")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SPAWN_BREAKER", filepath.Join(home, "spawn-breaker.json"))
	t.Setenv("BRIDGE_ARTIFACT_BREAKER", filepath.Join(home, "artifact-breaker.json"))
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))

	root := t.TempDir()
	lease := newFakeLease(t, "lease-dead", root)
	tasksPath := filepath.Join(root, "tasks.jsonl")
	cfg := &acpConfig{
		trace: "t-45s-f3", tasksPath: tasksPath, agent: "pi",
		remoteCwd: "/tmp", localCwd: "/tmp", estMB: 200,
	}
	f := &acpFlags{adapter: "/bin/sleep", adapterArgs: []string{"30"}, syncMode: "none"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	r.enableColdStart()
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}

	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{lease.target}, "")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = inW.Close()
		t.Fatalf("runTargets did not finish; logs=%v out=%s", lg.snapshot(), out.String())
	}
	_ = inW.Close()
	if code == 0 {
		t.Fatalf("dead adapter must fail, got code=0 fatal=%q", fatal)
	}
	decisions := readDecisionLogForBudgetTest(t, tasksPath)
	if !strings.Contains(decisions, "outcome=queue") || !strings.Contains(decisions, "error_code=spawn_budget_exhausted") ||
		!strings.Contains(decisions, "reason=spawn_budget_exhausted") {
		t.Fatalf("dead-adapter budget exhaustion decision must be queue/spawn_budget_exhausted:\n%s", decisions)
	}
	if _, err := os.Stat(filepath.Join(home, "spawn-breaker.json")); !os.IsNotExist(err) {
		t.Fatalf("dead-adapter budget exhaustion must not write spawn-breaker.json: %v\nlogs=%v", err, lg.snapshot())
	}
}
