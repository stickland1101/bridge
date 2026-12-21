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

func TestProbeDispatchRepoInfoRefsExactBinding(t *testing.T) {
	const repo = "stickland1101/bridge.git"
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
	}))
	defer srv.Close()
	res := probeDispatchRepoInfoRefs(context.Background(), srv.URL+"/v1", "cbt_secret_probe_token", repo)
	if !res.OK || res.StatusCode != 200 {
		t.Fatalf("probe failed: %+v", res)
	}
	if gotPath != "/v1/v1/git/git/github/"+repo+"/info/refs" {
		t.Fatalf("probe path=%q", gotPath)
	}
	if gotQuery != "service=git-upload-pack" {
		t.Fatalf("probe query=%q", gotQuery)
	}
	if gotAuth != "Bearer cbt_secret_probe_token" {
		t.Fatalf("probe auth header=%q", gotAuth)
	}
	if strings.Contains(res.URL, "cbt_secret") || strings.Contains(res.Detail, "cbt_secret") {
		t.Fatalf("probe leaked token: %+v", res)
	}
}

func TestProbeDispatchRepoInfoRefsDenialAndTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"repo-not-allowed","hint":"capability is bound to another repository"}`))
	}))
	defer srv.Close()
	res := probeDispatchRepoInfoRefs(context.Background(), srv.URL, "cbt_token", "stickland1101/bridge.git")
	if res.OK || res.StatusCode != 403 || res.DenialCode != "repo-not-allowed" {
		t.Fatalf("want 403 repo-not-allowed, got %+v", res)
	}
	if !strings.Contains(res.Detail, "repo-not-allowed") || strings.Contains(res.Detail, "cbt_token") {
		t.Fatalf("bad denial detail: %q", res.Detail)
	}
	// A transport failure is a probe failure too, never a silent allow.
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := closed.URL
	closed.Close()
	tr := probeDispatchRepoInfoRefs(context.Background(), url, "cbt_token", "stickland1101/bridge.git")
	if tr.OK || tr.Detail == "" {
		t.Fatalf("want transport failure, got %+v", tr)
	}
	// Malformed bindings are refused before any HTTP request.
	for _, bad := range []string{"", "stickland1101/*.git", "https://user:pass@example/x.git"} {
		if r := probeDispatchRepoInfoRefs(context.Background(), srv.URL, "cbt_token", bad); r.OK {
			t.Fatalf("bad repo %q unexpectedly passed: %+v", bad, r)
		}
	}
}

// TestDispatchRepoProbeFailureMarksBlocked drives the production stdin/stdout
// dispatch path through a stage7 broker and a local broker relay that answers
// the post-spawn info/refs probe with the real cross-repo denial. The terminal
// output must be structured blocked, not turn_end stopReason=auth_required.
func TestDispatchRepoProbeFailureMarksBlocked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_DISPATCH_DEFER", "off")
	t.Setenv("BRIDGE_COLDSTART", "on")
	t.Setenv("BRIDGE_LANE_ID", "lane-repo-probe-test")

	const repo = "stickland1101/colab-lab.git"
	root := t.TempDir()
	workdir := filepath.Join(root, "colab-lab")
	initGitRepoWithOrigin(t, workdir, "https://github.com/"+repo)
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	adapter := adapterScript(t, root)
	lease := newFakeLease(t, "lease-probe", root)
	target := lease.target
	target.Lease.ID = "sched-lease-probe"
	target.Lease.Backend = lease.name
	target.Health = client.Health{
		Name: lease.name, BridgeVersion: testLaneVersion,
		CredPlane: credtools.Features(), CredHelper: true, CredLease: true,
	}

	_, sock, lc := stage7Broker(t)
	parentSpec := stage7LeaseSpec()
	parentSpec.Trace = "tr-probe"
	parentSpec.Session = "sess-probe"
	parentSpec.Lane = "lane-probe"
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

	var mu sync.Mutex
	var probePath, probeAuth string
	probeCount := 0
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		probePath, probeAuth = req.URL.Path, req.Header.Get("Authorization")
		probeCount++
		mu.Unlock()
		if req.URL.Path != "/v1/git/git/github/"+repo+"/info/refs" ||
			req.URL.Query().Get("service") != "git-upload-pack" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "bad probe request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"repo-not-allowed","hint":"capability is bound to another repository"}`))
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
	cfg := &acpConfig{
		trace: "trace-probe", tasksPath: filepath.Join(root, "tasks.jsonl"),
		agent: "pi", remoteCwd: remote, localCwd: "/tmp", estMB: 200,
		fwd: pathrewrite.New(pathMap, false), rev: pathrewrite.New(pathMap, true),
	}
	f := &acpFlags{
		adapter: adapter, syncMode: "none", envFile: true, fileEnv: envFile,
		verbose: false, ensure: false, mcpTunnel: false, pathRewrite: true,
	}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	if r.credDispatch == nil {
		t.Fatalf("cred dispatch issuer not built")
	}
	r.credDispatch.logf = lg.logf
	r.enableColdStart()
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	if r.preBind == nil {
		t.Fatalf("preBind gate not enabled")
	}
	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{target}, "")
	}()
	writeLine := func(line string) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !out.waitFor(t, `"id":1`, 5*time.Second) {
		t.Fatalf("initialize not answered: %s", out.String())
	}
	writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`, workdir))
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = inW.Close()
		t.Fatalf("runTargets did not finish: out=%s logs=%s", out.String(), strings.Join(lg.snapshot(), "\n"))
	}
	_ = inW.Close()
	_ = r.cancelRun
	output := out.String()
	if code == 0 || !strings.Contains(fatal, "repo probe failed") {
		t.Fatalf("want blocked failure, code=%d fatal=%q out=%s logs=%s", code, fatal, output, strings.Join(lg.snapshot(), "\n"))
	}
	if !strings.Contains(output, `"error_code":"dispatch_repo_probe_failed"`) ||
		!strings.Contains(output, `"stop_reason":"dispatch_repo_probe_failed_blocked"`) {
		t.Fatalf("missing structured blocked error frame: %s", output)
	}
	if strings.Contains(output, "auth_required") {
		t.Fatalf("probe failure surfaced as auth_required: %s", output)
	}
	if !lg.has("CRED-DISPATCH-PROBE-BLOCKED") || !lg.has("stop_reason=dispatch_repo_probe_failed_blocked") {
		t.Fatalf("probe blocked logs missing: %s", strings.Join(lg.snapshot(), "\n"))
	}
	mu.Lock()
	gotCount, gotPath, gotAuth := probeCount, probePath, probeAuth
	mu.Unlock()
	if gotCount < 1 || gotPath != "/v1/git/git/github/"+repo+"/info/refs" || !strings.HasPrefix(gotAuth, "Bearer ") {
		t.Fatalf("probe request missing: count=%d path=%q auth_prefix_ok=%v", gotCount, gotPath, strings.HasPrefix(gotAuth, "Bearer "))
	}
	rawTask, err := os.ReadFile(cfg.tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	taskText := string(rawTask)
	if !strings.Contains(taskText, `"error_code":"dispatch_repo_probe_failed"`) {
		t.Fatalf("tasks.jsonl missing blocked error_code: %s", taskText)
	}
	if strings.Contains(taskText, strings.TrimPrefix(gotAuth, "Bearer ")) {
		t.Fatalf("tasks.jsonl leaked probe capability token")
	}
	if strings.Contains(output, strings.TrimPrefix(gotAuth, "Bearer ")) {
		t.Fatalf("output leaked probe capability token")
	}
	// The failed dispatch must leave a structured blocked lane-inbox event
	// (marker + error_code), not a generic or silent-length marker.
	files, _ := filepath.Glob(filepath.Join(home, ".local", "state", "bridge", "lane-inbox", "lane-repo-probe-test", "*blocked*.json"))
	if len(files) == 0 {
		t.Fatalf("no lane-inbox blocked event recorded: %s", strings.Join(lg.snapshot(), "\n"))
	}
	evRaw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := json.Unmarshal(evRaw, &ev); err != nil {
		t.Fatalf("bad lane-inbox blocked event json: %v", err)
	}
	if ev["marker"] != "dispatch_repo_probe_failed_blocked" {
		t.Fatalf("lane-inbox marker=%v want dispatch_repo_probe_failed_blocked payload=%s", ev["marker"], evRaw)
	}
	if ev["error_code"] != "dispatch_repo_probe_failed" {
		t.Fatalf("lane-inbox error_code=%v want dispatch_repo_probe_failed payload=%s", ev["error_code"], evRaw)
	}
	if ev["kind"] != "blocked" || ev["trace"] == "" {
		t.Fatalf("lane-inbox event missing kind/trace: %s", evRaw)
	}
	if strings.Contains(string(evRaw), strings.TrimPrefix(gotAuth, "Bearer ")) {
		t.Fatalf("lane-inbox leaked capability token")
	}
}

func TestRepoProbeDegradeScopedToMigrationEvidence(t *testing.T) {
	t.Setenv("BRIDGE_REPO_PROBE_DEGRADE", "on")
	r := &acpRunner{}
	target := &credRepoProbeTarget{
		BrokerURL: "https://broker.example/v1",
		Repo:      "stickland1101/bridge.git",
	}
	r.rememberRepoProbeSuccess(target)

	// Spawn must not degrade on a cache hit: its semantics stay strict.
	if got := r.repoProbeDegradeReason(context.Background(), target); got != "" {
		t.Fatalf("spawn degraded unexpectedly: %q", got)
	}

	r.setRepoProbeMigration(true)
	if got := r.repoProbeDegradeReason(context.Background(), target); got != "known_repo_cache_hit" {
		t.Fatalf("migration cache degrade=%q", got)
	}

	// Checkout evidence is consulted only when the cache has no entry.
	r.credRepoProbeMu.Lock()
	r.credRepoProbeKnown = nil
	r.credRepoProbeMu.Unlock()
	r.setRepoProbeEvidence(func(context.Context, string) (bool, string) {
		return true, "origin_matches head_ok=true"
	})
	if got := r.repoProbeDegradeReason(context.Background(), target); got != "existing_checkout:origin_matches head_ok=true" {
		t.Fatalf("migration checkout degrade=%q", got)
	}
	r.setRepoProbeEvidence(func(context.Context, string) (bool, string) { return false, "" })
	if got := r.repoProbeDegradeReason(context.Background(), target); got != "" {
		t.Fatalf("non-matching evidence degraded: %q", got)
	}

	// The operator switch disables evidence degrade but keeps the probe.
	t.Setenv("BRIDGE_REPO_PROBE_DEGRADE", "off")
	if got := r.repoProbeDegradeReason(context.Background(), target); got != "" {
		t.Fatalf("degrade switch ignored: %q", got)
	}
}
