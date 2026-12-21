package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/pathrewrite"
	"github.com/stickland1101/bridge/internal/preflight"
)

// probeLoggingAdapterScript is adapterScript plus a per-executor input log, so
// retry tests can prove a transient probe failure never forwards the setup
// frames (initialize/session/new) twice or to the rejected lease.
func probeLoggingAdapterScript(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$HOME/received.log"
  case "$line" in
    *'"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}\n' ;;
    *'"session/new"'*)
      echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
      printf '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sid-int"}}\n' ;;
  esac
done
`
	path := filepath.Join(dir, "probe-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type probeRetryFixture struct {
	root     string
	home     string
	workdir  string
	remote   string
	leases   []*fakeLease
	targets  []preflight.Target
	cfg      *acpConfig
	r        *acpRunner
	out      *streamSink
	inW      *io.PipeWriter
	logs     *logRecorder
	probeSeq func(n int) (int, string)
	mu       sync.Mutex
	count    int
}

func newProbeRetryFixture(t *testing.T, leaseCount int, retries string, seq func(n int) (int, string)) *probeRetryFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_DISPATCH_DEFER", "off")
	t.Setenv("BRIDGE_COLDSTART", "on")
	t.Setenv("BRIDGE_LANE_ID", "lane-repo-probe-retry-test")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "5ms")
	if retries != "" {
		t.Setenv("BRIDGE_SESSION_MIGRATE_LEASE_RETRIES", retries)
	}

	const repo = "stickland1101/colab-lab.git"
	root := t.TempDir()
	workdir := filepath.Join(root, "colab-lab")
	initGitRepoWithOrigin(t, workdir, "https://github.com/"+repo)
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	adapter := probeLoggingAdapterScript(t, root)

	fx := &probeRetryFixture{
		root: root, home: home, workdir: workdir, remote: remote,
		logs: &logRecorder{}, probeSeq: seq,
	}
	names := []string{"lease-probe-a", "lease-probe-b", "lease-probe-c", "lease-probe-d"}
	for i := 0; i < leaseCount; i++ {
		l := newFakeLease(t, names[i], root)
		target := l.target
		target.Lease.ID = "sched-" + names[i]
		target.Lease.Backend = l.name
		target.Health = client.Health{
			Name: l.name, BridgeVersion: testLaneVersion,
			CredPlane: credtools.Features(), CredHelper: true, CredLease: true,
		}
		fx.leases = append(fx.leases, l)
		fx.targets = append(fx.targets, target)
	}

	_, sock, lc := stage7Broker(t)
	parentSpec := stage7LeaseSpec()
	parentSpec.Trace = "tr-probe-retry"
	parentSpec.Session = "sess-probe-retry"
	parentSpec.Lane = "lane-probe-retry"
	parentSpec.Backend = "backend-probe"
	parentSpec.Lease = "lease-probe"
	parentSpec.Repo = repo
	parent, err := lc.Bootstrap(context.Background(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := writeLeaseTokenFile(t, parent.Token)
	mapBody, err := json.Marshal(map[string]any{
		"version": 1,
		"tokens":  map[string]string{repo: tokenFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokenMap := writeLeaseTokenMap(t, string(mapBody), 0o600)

	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fx.mu.Lock()
		fx.count++
		n := fx.count
		fx.mu.Unlock()
		if req.URL.Path != "/v1/git/git/github/"+repo+"/info/refs" ||
			req.URL.Query().Get("service") != "git-upload-pack" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "bad probe request", http.StatusBadRequest)
			return
		}
		status, body := fx.probeSeq(n)
		if status == 0 {
			// Simulate a slow broker/transport: hold the request until the
			// probe's context deadline cancels it.
			<-req.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(probeSrv.Close)

	report, err := json.Marshal(credRefreshReport{
		OK: boolPtr(true), Result: "ok", DiskVersion: testLaneVersion,
		ShimsOK: true, StagedClean: true, GitConfigOK: true,
		GitRemoteRewriteOK: true, GitRemoteRewrite: 1,
		GitRewriteProof: credgate.BrokerRewriteProof(probeSrv.URL),
		UpdateMode:      "none", ServeRestart: "skipped",
	})
	if err != nil {
		t.Fatal(err)
	}
	fakeBridge := filepath.Join(root, "fake-bridge")
	fakeScript := "#!/bin/sh\ncase \"$*\" in\n  --version) echo \"bridge " + testLaneVersion + "\" ;;\n  \"cred refresh-lane -h\") exit 0 ;;\n  *) printf '%s\\n' '" + string(report) + "' ;;\nesac\n"
	if err := os.WriteFile(fakeBridge, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := map[string]string{
		envCredDispatch:        "on",
		envCredAdminSocket:     sock,
		envCredBrokerURL:       probeSrv.URL,
		envCredDispatchMode:    credDispatchModeLease,
		envCredCapabilityOnly:  "on",
		envCredDeclaration:     `{"repo":"stickland1101/bridge.git"}`,
		envCredLeaseTokenMap:   tokenMap,
		envCredLaneVersion:     testLaneVersion,
		envCredRefresh:         "on",
		credgate.EnvBridgePath: fakeBridge,
		credgate.EnvInstallDir: filepath.Join(root, "bin"),
	}
	pathMap := map[string]string{workdir: remote}
	fx.cfg = &acpConfig{
		trace: "trace-probe-retry", tasksPath: filepath.Join(root, "tasks.jsonl"),
		agent: "pi", remoteCwd: remote, localCwd: "/tmp", estMB: 200,
		fwd: pathrewrite.New(pathMap, false), rev: pathrewrite.New(pathMap, true),
	}
	f := &acpFlags{
		adapter: adapter, syncMode: "none", envFile: true, fileEnv: envFile,
		verbose: false, ensure: false, mcpTunnel: false, pathRewrite: true,
	}
	fx.r = newAcpRunner(f, fx.cfg, nil, nil, time.Time{}, nil)
	fx.r.logf = fx.logs.logf
	if fx.r.credDispatch == nil {
		t.Fatalf("cred dispatch issuer not built")
	}
	fx.r.credDispatch.logf = fx.logs.logf
	fx.r.enableColdStart()
	fx.out = &streamSink{}
	inR, inW := io.Pipe()
	fx.inW = inW
	fx.r.setupIO(inR, fx.out)
	return fx
}

func (fx *probeRetryFixture) start(t *testing.T) (done <-chan struct{}, code *int, fatal *string) {
	t.Helper()
	d := make(chan struct{})
	c, f := new(int), new(string)
	go func() {
		defer close(d)
		*c, *f = fx.r.runTargets(fx.targets, "")
	}()
	return d, c, f
}

func (fx *probeRetryFixture) sendSetup(t *testing.T) {
	t.Helper()
	write := func(line string) {
		t.Helper()
		if _, err := io.WriteString(fx.inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"id":1`, 5*time.Second) {
		t.Fatalf("initialize not answered: %s", fx.out.String())
	}
	write(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`, fx.workdir))
}

func (fx *probeRetryFixture) probeCount() int {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.count
}

func (fx *probeRetryFixture) finish(t *testing.T, done <-chan struct{}, code *int, fatal *string) {
	t.Helper()
	_ = fx.inW.Close()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		for _, l := range fx.leases {
			l.kill()
		}
		t.Fatalf("runTargets did not finish: out=%s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
	}
	if *code != 0 && *fatal == "" {
		t.Fatalf("nonzero exit without fatal message: code=%d", *code)
	}
}

func TestDispatchRepoProbeTransientSwitchesLeaseAndRetries(t *testing.T) {
	fx := newProbeRetryFixture(t, 2, "3", func(n int) (int, string) {
		if n == 1 {
			return http.StatusServiceUnavailable, `{"code":"upstream-error","hint":"temporary upstream 503"}`
		}
		return http.StatusOK, "001e# service=git-upload-pack\n0000"
	})
	done, code, fatal := fx.start(t)
	fx.sendSetup(t)
	if !fx.out.waitFor(t, `"sessionId":"sid-int"`, 15*time.Second) {
		t.Fatalf("retry never established session: out=%s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
	}
	fx.finish(t, done, code, fatal)
	out := fx.out.String()
	if strings.Contains(out, "dispatch_repo_probe_failed") || strings.Contains(out, "auth_required") {
		t.Fatalf("transient probe failure surfaced terminal/denied: %s", out)
	}
	if got := fx.probeCount(); got != 2 {
		t.Fatalf("want 2 probes (one transient + one success), got %d logs=%s", got, strings.Join(fx.logs.snapshot(), "\n"))
	}
	logs := strings.Join(fx.logs.snapshot(), "\n")
	for _, want := range []string{"CRED-DISPATCH-PROBE-TRANSIENT", "CRED-DISPATCH-PROBE-SWITCH", "attempt=2/32", "budget=3m0s", "CRED-DISPATCH-PROBE trace=trace-probe-retry", "ok=true status=200"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q: %s", want, logs)
		}
	}
	if strings.Contains(logs, "CRED-DISPATCH-TERMINAL") || strings.Contains(logs, "CRED-DISPATCH-PROBE-BLOCKED") {
		t.Fatalf("transient retry logged terminal blocked: %s", logs)
	}
	// The rejected lease must never receive protocol frames; the accepted lease
	// must receive session/new exactly once (no duplicate dispatch/replay).
	if raw, err := os.ReadFile(filepath.Join(fx.leases[0].home, "received.log")); err == nil && strings.Contains(string(raw), "session/new") {
		t.Fatalf("rejected lease received session/new: %s", raw)
	}
	raw, err := os.ReadFile(filepath.Join(fx.leases[1].home, "received.log"))
	if err != nil {
		t.Fatalf("accepted lease received.log missing: %v", err)
	}
	if got := strings.Count(string(raw), `"session/new"`); got != 1 {
		t.Fatalf("accepted lease got session/new %d times, want 1: %s", got, raw)
	}
	if got := strings.Count(string(raw), `"initialize"`); got != 1 {
		t.Fatalf("accepted lease got initialize %d times, want 1: %s", got, raw)
	}
}

func TestDispatchRepoProbeTransientRetryBounded(t *testing.T) {
	fx := newProbeRetryFixture(t, 2, "3", func(n int) (int, string) {
		return http.StatusBadGateway, `{"code":"upstream-error","hint":"still unreachable"}`
	})
	t.Setenv("BRIDGE_REPO_PROBE_RETRY_ATTEMPTS", "2")
	done, code, fatal := fx.start(t)
	fx.sendSetup(t)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("bounded probe retry did not terminate: logs=%s", strings.Join(fx.logs.snapshot(), "\n"))
	}
	_ = fx.inW.Close()
	if *code == 0 || !strings.Contains(*fatal, "repo probe failed") {
		t.Fatalf("want blocked failure after retry budget, code=%d fatal=%q", *code, *fatal)
	}
	if got := fx.probeCount(); got != 2 {
		t.Fatalf("BRIDGE_REPO_PROBE_RETRY_ATTEMPTS=2 must bound total probes to 2, got %d", got)
	}
	logs := strings.Join(fx.logs.snapshot(), "\n")
	if !strings.Contains(logs, "CRED-DISPATCH-PROBE-EXHAUSTED") || !strings.Contains(logs, "attempts=2") {
		t.Fatalf("missing bounded exhaustion log: %s", logs)
	}
	if !strings.Contains(fx.out.String(), `"error_code":"dispatch_repo_probe_failed"`) {
		t.Fatalf("missing terminal error_code: %s", fx.out.String())
	}
	for i, l := range fx.leases {
		if raw, err := os.ReadFile(filepath.Join(l.home, "received.log")); err == nil && strings.Contains(string(raw), "session/new") {
			t.Fatalf("lease %d received setup frames despite failed probe: %s", i, raw)
		}
	}
}

func TestDispatchRepoProbeTransientTimeoutReusesCandidatesWithinBudget(t *testing.T) {
	fx := newProbeRetryFixture(t, 4, "3", func(n int) (int, string) {
		if n <= 4 {
			return 0, ""
		}
		return http.StatusOK, "001e# service=git-upload-pack\n0000"
	})
	t.Setenv("BRIDGE_REPO_PROBE_RETRY_BUDGET", "3s")
	// Make each probe mimic the trace's transport deadline with a short
	// context timeout, so the fixture fails on timeout rather than HTTP status.
	fx.r.repoProbeFn = func(ctx context.Context, brokerURL, token, repo string) credRepoProbeResult {
		pctx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer cancel()
		return probeDispatchRepoInfoRefs(pctx, brokerURL, token, repo)
	}
	done, code, fatal := fx.start(t)
	fx.sendSetup(t)
	if !fx.out.waitFor(t, `"sessionId":"sid-int"`, 15*time.Second) {
		t.Fatalf("timeout retry never established session: out=%s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
	}
	fx.finish(t, done, code, fatal)
	if strings.Contains(fx.out.String(), "dispatch_repo_probe_failed") {
		t.Fatalf("timeout retry surfaced terminal failure: %s", fx.out.String())
	}
	if got := fx.probeCount(); got != 5 {
		t.Fatalf("want 5 probes across reused candidates (4 transient + success), got %d logs=%s", got, strings.Join(fx.logs.snapshot(), "\n"))
	}
	logs := strings.Join(fx.logs.snapshot(), "\n")
	for _, want := range []string{"class=transient", "attempt=5/32", "CRED-DISPATCH-PROBE-SWITCH", "ok=true status=200"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing log %q: %s", want, logs)
		}
	}
}

func TestRepoProbeRetryBudgetStopsBackoff(t *testing.T) {
	t.Setenv("BRIDGE_REPO_PROBE_RETRY_BUDGET", "25ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "5ms")
	r := &acpRunner{cfg: &acpConfig{trace: "trace-budget"}}
	r.logf = (&logRecorder{}).logf
	pf := &credRepoProbeFailure{Backend: "b", Lease: "l", Repo: "o/r.git", FailureClass: credRepoProbeClassTransient, StatusCode: 504}
	if _, _, wait, ok := r.beginRepoProbeRetry(pf, "b"); !ok || wait != 5*time.Millisecond {
		t.Fatalf("first retry should be allowed: ok=%v wait=%s", ok, wait)
	}
	time.Sleep(8 * time.Millisecond)
	if _, _, wait, ok := r.beginRepoProbeRetry(pf, "b"); !ok || wait != 10*time.Millisecond {
		t.Fatalf("second retry should fit budget: ok=%v wait=%s", ok, wait)
	}
	time.Sleep(30 * time.Millisecond)
	if _, _, _, ok := r.beginRepoProbeRetry(pf, "b"); ok {
		t.Fatal("busy-backoff retry must stop once wall-clock budget is exhausted")
	}
}

func TestDispatchRepoProbeMissingFailsClosedWithoutRetry(t *testing.T) {
	fx := newProbeRetryFixture(t, 1, "3", func(n int) (int, string) {
		return http.StatusNotFound, `{"code":"not-found","hint":"repository does not exist"}`
	})
	done, code, fatal := fx.start(t)
	fx.sendSetup(t)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("deterministic probe failure did not fail closed: logs=%s", strings.Join(fx.logs.snapshot(), "\n"))
	}
	_ = fx.inW.Close()
	if *code == 0 || !strings.Contains(*fatal, "repo probe failed") || !strings.Contains(*fatal, "repo=stickland1101/colab-lab.git") ||
		!strings.Contains(*fatal, "backend=lease-probe-a") {
		t.Fatalf("fatal lacks readable target detail: code=%d fatal=%q", *code, *fatal)
	}
	if got := fx.probeCount(); got != 1 {
		t.Fatalf("deterministic missing failure must not retry, probes=%d", got)
	}
	logs := strings.Join(fx.logs.snapshot(), "\n")
	if !strings.Contains(logs, "class=missing") || !strings.Contains(logs, "CRED-DISPATCH-PROBE-BLOCKED") {
		t.Fatalf("deterministic missing failure not classified/logged blocked: %s", logs)
	}
	if strings.Contains(logs, "CRED-DISPATCH-PROBE-SWITCH") || strings.Contains(logs, "CRED-DISPATCH-PROBE-EXHAUSTED") {
		t.Fatalf("deterministic missing failure was retried: %s", logs)
	}
	out := fx.out.String()
	if !strings.Contains(out, `"error_code":"dispatch_repo_probe_failed"`) ||
		!strings.Contains(out, `"stop_reason":"dispatch_repo_probe_failed_blocked"`) {
		t.Fatalf("missing structured blocked frame: %s", out)
	}
}
