package main

// MIGRATION-PROBE-TRANSIENT-20261221 acceptance fixture.
//
// 7340 fixed the spawn path: a transient post-spawn repo probe is retried
// within the shared wall-clock budget instead of ending the lane. The
// migration/resume path arms the same probe on the replacement lease, but it
// used to turn a still-transient probe into a terminal blocked result as soon
// as the retry budget was exhausted. This fixture drives the real migration
// resume path (two execution servers, real session/load, real probe HTTP
// transport) and pins three states:
//
//   1. transient probe recovers after the retry budget: migration must
//      suspend/backoff and retry, then resume the session;
//   2. persistent transient probe with a known-repo cache hit: migration must
//      degrade explicitly (degraded=true reason=...) and resume, not cancel;
//   3. deterministic 401: terminal blocked, exactly one probe, no retry.
//
// The probe server is a real httptest broker transport; the session itself is
// a real server.Server + adapter process. Nothing here fakes the migration
// resume call path.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

const migProbeRepo = "stickland1101/bridge.git"

func migBoolPtr(v bool) *bool { return &v }

// migProbeDispatchEnv builds a real stage7 broker + lease token map + fake
// `bridge cred refresh-lane` report, exactly like the spawn-path fixture, so
// the migration issues a real dispatch capability and arms the probe.
func migProbeDispatchEnv(t *testing.T, root, probeURL string) map[string]string {
	t.Helper()
	_, sock, lc := stage7Broker(t)
	parentSpec := stage7LeaseSpec()
	parentSpec.Trace = "tr-mig-probe"
	parentSpec.Session = "sess-mig-probe"
	parentSpec.Lane = "lane-mig-probe"
	parentSpec.Backend = "backend-mig"
	parentSpec.Lease = "lease-mig"
	parentSpec.Repo = migProbeRepo
	parent, err := lc.Bootstrap(t.Context(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := writeLeaseTokenFile(t, parent.Token)
	mapBody, err := json.Marshal(map[string]any{
		"version": 1,
		"tokens":  map[string]string{migProbeRepo: tokenFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokenMap := writeLeaseTokenMap(t, string(mapBody), 0o600)

	report, err := json.Marshal(credRefreshReport{
		OK: migBoolPtr(true), Result: "ok", DiskVersion: testLaneVersion,
		ShimsOK: true, StagedClean: true, GitConfigOK: true,
		GitRemoteRewriteOK: true, GitRemoteRewrite: 1,
		GitRewriteProof: credgate.BrokerRewriteProof(probeURL),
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
	return map[string]string{
		envCredDispatch:        "on",
		envCredAdminSocket:     sock,
		envCredBrokerURL:       probeURL,
		envCredDispatchMode:    credDispatchModeLease,
		envCredCapabilityOnly:  "on",
		envCredDeclaration:     `{"repo":"stickland1101/bridge.git"}`,
		envCredLeaseTokenMap:   tokenMap,
		envCredLaneVersion:     testLaneVersion,
		envCredRefresh:         "on",
		credgate.EnvBridgePath: fakeBridge,
		credgate.EnvInstallDir: filepath.Join(root, "bin"),
	}
}

type migProbeFixture struct {
	root     string
	remote   string
	local    string
	leaseA   *fakeLease
	leaseB   *fakeLease
	r        *acpRunner
	out      *streamSink
	logs     *logRecorder
	inW      *io.PipeWriter
	probes   atomic.Int32
	probeMu  sync.Mutex
	probeFn  func(n int) (int, string)
	degraded atomic.Int32
	preKill  func()
}

func (fx *migProbeFixture) probeCount() int { return int(fx.probes.Load()) }

func newMigProbeFixture(t *testing.T, probeFn func(n int) (int, string)) *migProbeFixture {
	t.Helper()
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "20ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "1ms")
	t.Setenv("BRIDGE_REPO_PROBE_RETRY_BUDGET", "60ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "8s")
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	// The dispatch binding resolves the exact repo from the workspace origin;
	// point it at the declared repo instead of the local bare fixture origin.
	if out, err := exec.Command("git", "-C", remote, "remote", "set-url", "origin", "https://github.com/"+migProbeRepo).CombinedOutput(); err != nil {
		t.Fatalf("set workspace origin: %v\n%s", err, out)
	}
	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)

	fx := &migProbeFixture{root: root, remote: remote, local: local, probeFn: probeFn,
		out: &streamSink{}, logs: &logRecorder{}}
	fx.leaseA = newFakeLease(t, "lease-a", root)
	fx.leaseB = newFakeLease(t, "lease-b", root)
	for i, l := range []*fakeLease{fx.leaseA, fx.leaseB} {
		l.target.Lease.ID = fmt.Sprintf("sched-lease-%c", 'a'+i)
		l.target.Lease.Backend = l.name
		l.target.Health = client.Health{
			Name: l.name, BridgeVersion: testLaneVersion,
			CredPlane: credtools.Features(), CredHelper: true, CredLease: true,
		}
	}

	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/git/git/github/"+migProbeRepo+"/info/refs" ||
			req.URL.Query().Get("service") != "git-upload-pack" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "bad probe request", http.StatusBadRequest)
			return
		}
		n := int(fx.probes.Add(1))
		fx.probeMu.Lock()
		fn := fx.probeFn
		fx.probeMu.Unlock()
		status, body := fn(n)
		if status == 0 {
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

	envFile := migProbeDispatchEnv(t, root, probeSrv.URL)
	cfg := &acpConfig{
		trace: "t-mig-probe", tasksPath: filepath.Join(root, "tasks.jsonl"),
		agent: "pi", remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{
		adapter: adapter, syncMode: "none", envFile: true, fileEnv: envFile,
	}
	fx.r = newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	fx.r.logf = fx.logs.logf
	if fx.r.credDispatch == nil {
		t.Fatalf("cred dispatch issuer not built")
	}
	fx.r.credDispatch.logf = fx.logs.logf
	inR, inW := io.Pipe()
	fx.inW = inW
	fx.r.setupIO(inR, fx.out)
	// Bound the probe transport so the migration retry/suspend path is
	// exercised deterministically instead of waiting the production 10s.
	fx.r.repoProbeFn = func(ctx context.Context, brokerURL, token, repo string) credRepoProbeResult {
		pctx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
		defer cancel()
		return probeDispatchRepoInfoRefs(pctx, brokerURL, token, repo)
	}
	fx.r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	fx.r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{fx.leaseB.target}
	}
	return fx
}

// killLeaseAUnreachable kills lease-a so that its executor HTTP API is
// unreachable BEFORE the session death can start migration. fakeLease.kill
// destroys sessions first (srv.Close only kills sessions, the HTTP handler
// keeps serving /v1/exec) and closes the httptest listener second, so the
// migration harvest races the listener close: when the runner wins, harvest
// succeeds against the still-listening source and no
// MIGRATE-PRESERVE-ISO-UNREACHABLE / harvest_unreachable=true is ever logged
// (the flake this fixture used to hit). Closing the listener first and
// waiting until dials are refused makes the unreachable harvest ledger
// deterministic; only then is the session destroyed to trigger migration.
func (fx *migProbeFixture) killLeaseAUnreachable(t *testing.T) {
	t.Helper()
	l := fx.leaseA
	u, err := url.Parse(l.ts.URL)
	if err != nil {
		t.Fatalf("parse lease-a url: %v", err)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		l.ts.CloseClientConnections()
		l.ts.Close()
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, derr := net.DialTimeout("tcp", u.Host, 200*time.Millisecond)
		if derr != nil {
			break
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatalf("lease-a listener still accepting after Close: %s", u.Host)
		}
		time.Sleep(5 * time.Millisecond)
	}
	l.srv.Close()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Logf("lease-a httptest Close still draining after session destroy")
	}
}

func (fx *migProbeFixture) write(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(fx.inW, line+"\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
}

type migRunResult struct {
	resumed bool
	code    int
	fatal   string
	out     string
	logs    string
}

func (fx *migProbeFixture) runMigration(t *testing.T) migRunResult {
	t.Helper()
	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = fx.r.runTargets([]preflight.Target{fx.leaseA.target}, "")
	}()

	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new not answered: %s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
	}
	sid := "sid-int"
	syncer := fx.r.currentSyncer()
	if syncer == nil {
		t.Fatal("no session syncer")
	}
	seed := filepath.Join(fx.local, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	content := "{\"type\":\"session\",\"id\":\"" + sid + "\",\"cwd\":\"" + fx.remote + "\",\"timestamp\":\"2026-12-02T00:00:00Z\"}\n" +
		"{\"type\":\"message\",\"id\":\"m1\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(seed, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer.mu.Lock()
	syncer.localPath = seed
	syncer.puller.LocalPath = seed
	syncer.mu.Unlock()
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"one"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("lease-a produced no output: %s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
	}
	if !fx.logs.waitFor(t, "SESSION-SYNC-START", 10*time.Second) {
		t.Fatalf("session sync did not start: %v", fx.logs.snapshot())
	}

	// The initial spawn probe succeeded, so the repo is known. Tests that need
	// to exercise the retry path clear this cache explicitly.
	if fx.preKill != nil {
		fx.preKill()
	}
	fx.killLeaseAUnreachable(t)
	if !fx.logs.waitFor(t, "MIGRATE-START", 20*time.Second) {
		t.Fatalf("transport death did not start migration: %v", fx.logs.snapshot())
	}

	// Either the migration resumes (fixed code) or it terminates (pre-fix).
	deadline := time.After(30 * time.Second)
	for !strings.Contains(fx.out.String(), "from-home-lease-b") {
		select {
		case <-done:
			return migRunResult{code: code, fatal: fatal, out: fx.out.String(), logs: strings.Join(fx.logs.snapshot(), "\n")}
		case <-deadline:
			t.Fatalf("migration did not resume or terminate: out=%s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Migration resumed: the same session keeps serving on lease-b. The
	// takeover may already have replayed the in-flight prompt, so require one
	// NEW occurrence after prompt two instead of matching the replay.
	before := strings.Count(fx.out.String(), "from-home-lease-b")
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"two"}]}}`)
	deadlineB := time.Now().Add(20 * time.Second)
	for strings.Count(fx.out.String(), "from-home-lease-b") <= before {
		if time.Now().After(deadlineB) {
			t.Fatalf("lease-b did not continue the session: %s logs=%s", fx.out.String(), strings.Join(fx.logs.snapshot(), "\n"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	_ = fx.inW.Close()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("runTargets did not finish: %v", fx.logs.snapshot())
	}
	return migRunResult{resumed: true, code: code, fatal: fatal, out: fx.out.String(), logs: strings.Join(fx.logs.snapshot(), "\n")}
}

// logProbeSmoke prints the verbatim key lines for the acceptance record.
func logProbeSmoke(t *testing.T, state string, res migRunResult) {
	t.Helper()
	t.Logf("SMOKE-STATE %s resumed=%v rc=%d", state, res.resumed, res.code)
	for _, line := range strings.Split(res.logs, "\n") {
		if strings.Contains(line, "CRED-DISPATCH-PROBE") || strings.Contains(line, "MIGRATE-OK") {
			t.Logf("SMOKE-LOG %s", line)
		}
	}
}

// State 1: transient probe outlives the retry budget, then recovers. Migration
// must suspend/backoff and retry instead of ending the lane as cancelled.
func TestMigrationProbeTransientThenRecovers(t *testing.T) {
	fx := newMigProbeFixture(t, func(n int) (int, string) {
		if n == 1 || n >= 5 {
			return http.StatusOK, "001e# service=git-upload-pack\n0000"
		}
		return 0, ""
	})
	// Disable degradation for this state so the retry/suspend path is the only
	// way out; the next state exercises degradation explicitly.
	t.Setenv("BRIDGE_REPO_PROBE_DEGRADE", "off")

	res := fx.runMigration(t)
	if !res.resumed {
		t.Fatalf("transient probe ended the migration: rc=%d fatal=%q\nout=%s\nlogs=%s",
			res.code, res.fatal, res.out, res.logs)
	}
	if strings.Contains(res.out, "dispatch_repo_probe_failed") || strings.Contains(res.logs, "CRED-DISPATCH-PROBE-BLOCKED") {
		t.Fatalf("transient probe surfaced terminal/blocked: out=%s logs=%s", res.out, res.logs)
	}
	for _, want := range []string{
		"CRED-DISPATCH-PROBE-TRANSIENT",
		"CRED-DISPATCH-PROBE-SUSPEND",
		"CRED-DISPATCH-PROBE-RETRY",
		// Harvest failure is a separate ledger: it is reported to the user
		// but never reclassified as a probe failure.
		"MIGRATE-PRESERVE-ISO-UNREACHABLE",
		"harvest_unreachable=true",
	} {
		if !strings.Contains(res.logs, want) {
			t.Fatalf("missing log %q: %s", want, res.logs)
		}
	}
	logProbeSmoke(t, "transient-then-recovers", res)
}

// State 2: persistent transient probe, but the same broker+repo was already
// verified earlier in this dispatch (known-repo cache). Migration must log an
// explicit degraded pass and resume, never a silent OK or a cancel.
func TestMigrationProbePersistentTransientCacheDegrades(t *testing.T) {
	fx := newMigProbeFixture(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, "001e# service=git-upload-pack\n0000"
		}
		return 0, ""
	})
	res := fx.runMigration(t)
	if !res.resumed {
		t.Fatalf("cached known repo did not degrade: rc=%d fatal=%q\nout=%s\nlogs=%s",
			res.code, res.fatal, res.out, res.logs)
	}
	for _, want := range []string{
		"CRED-DISPATCH-PROBE-DEGRADED",
		"degraded=true",
		"reason=known_repo_cache_hit",
	} {
		if !strings.Contains(res.logs, want) {
			t.Fatalf("missing degraded evidence %q: %s", want, res.logs)
		}
	}
	if strings.Contains(res.logs, "CRED-DISPATCH-PROBE-BLOCKED") {
		t.Fatalf("transient probe was blocked despite cache: %s", res.logs)
	}
	logProbeSmoke(t, "persistent-transient-cache-degrade", res)
}

// Existing-checkout evidence: with no known-repo cache entry, a matching
// workspace origin+HEAD is enough to degrade a transient probe explicitly.
func TestMigrationProbeExistingCheckoutDegrades(t *testing.T) {
	fx := newMigProbeFixture(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, "001e# service=git-upload-pack\n0000"
		}
		return 0, ""
	})
	fx.preKill = func() {
		fx.r.credRepoProbeMu.Lock()
		fx.r.credRepoProbeKnown = nil
		fx.r.credRepoProbeMu.Unlock()
	}
	res := fx.runMigration(t)
	if !res.resumed {
		t.Fatalf("existing checkout did not degrade: rc=%d fatal=%q\nlogs=%s", res.code, res.fatal, res.logs)
	}
	for _, want := range []string{"CRED-DISPATCH-PROBE-DEGRADED", "degraded=true", "reason=existing_checkout"} {
		if !strings.Contains(res.logs, want) {
			t.Fatalf("missing existing-checkout evidence %q: %s", want, res.logs)
		}
	}
	logProbeSmoke(t, "existing-checkout-degrade", res)
}

// State 3: deterministic 401 is still terminal and must not consume retries.
func TestMigrationProbeDeterministic401Terminal(t *testing.T) {
	fx := newMigProbeFixture(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, "001e# service=git-upload-pack\n0000"
		}
		return http.StatusUnauthorized, `{"code":"capability-revoked","hint":"token revoked"}`
	})
	res := fx.runMigrationExpectingTerminal(t)
	if res.code == 0 || !strings.Contains(res.fatal, "repo probe failed") {
		t.Fatalf("deterministic 401 was not terminal: rc=%d fatal=%q logs=%s", res.code, res.fatal, res.logs)
	}
	if strings.Contains(res.logs, "CRED-DISPATCH-PROBE-RETRY") || strings.Contains(res.logs, "CRED-DISPATCH-PROBE-SUSPEND") {
		t.Fatalf("deterministic 401 burned retry budget: %s", res.logs)
	}
	if got := fx.probeCount(); got != 2 {
		t.Fatalf("want exactly 2 probes (initial spawn + one migration probe), got %d logs=%s", got, res.logs)
	}
	t.Logf("SMOKE-STATE deterministic-401-terminal rc=%d fatal=%q probes=%d", res.code, res.fatal, fx.probeCount())
	for _, line := range strings.Split(res.logs, "\n") {
		if strings.Contains(line, "CRED-DISPATCH-PROBE") {
			t.Logf("SMOKE-LOG %s", line)
		}
	}
}

// runMigrationExpectingTerminal is runMigration's setup half without the
// "must resume" wait: it returns as soon as the migration terminal is written.
func (fx *migProbeFixture) runMigrationExpectingTerminal(t *testing.T) migRunResult {
	t.Helper()
	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = fx.r.runTargets([]preflight.Target{fx.leaseA.target}, "")
	}()
	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new not answered: %s", fx.out.String())
	}
	sid := "sid-int"
	syncer := fx.r.currentSyncer()
	if syncer == nil {
		t.Fatal("no session syncer")
	}
	seed := filepath.Join(fx.local, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	content := "{\"type\":\"session\",\"id\":\"" + sid + "\",\"cwd\":\"" + fx.remote + "\",\"timestamp\":\"2026-12-02T00:00:00Z\"}\n" +
		"{\"type\":\"message\",\"id\":\"m1\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(seed, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer.mu.Lock()
	syncer.localPath = seed
	syncer.puller.LocalPath = seed
	syncer.mu.Unlock()
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"one"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("lease-a produced no output: %s", fx.out.String())
	}
	fx.killLeaseAUnreachable(t)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("deterministic probe did not terminate: %v", fx.logs.snapshot())
	}
	return migRunResult{code: code, fatal: fatal, out: fx.out.String(), logs: strings.Join(fx.logs.snapshot(), "\n")}
}

func TestResumableProbeSuspendNeverBareCancelled(t *testing.T) {
	pf := &credRepoProbeFailure{Repo: migProbeRepo, FailureClass: credRepoProbeClassTransient}
	res := resumableProbeSuspend(sessionclient.Result{Code: 1, Exited: true}, pf)
	if !res.Migratable || res.Exited {
		t.Fatalf("probe suspend not resumable: %+v", res)
	}
	if res.ErrorCode != "repo_probe_transient" || !strings.Contains(res.Reason, migProbeRepo) {
		t.Fatalf("probe suspend not settled explicitly: %+v", res)
	}
	if got := exhaustedCode("repo_probe_transient"); got != "repo_probe_transient" {
		t.Fatalf("exhausted code=%q", got)
	}
}
