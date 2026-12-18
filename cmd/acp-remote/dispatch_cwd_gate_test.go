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
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/pathrewrite"
	"github.com/stickland1101/bridge/internal/preflight"
)

// Production shape for the 2026-12-17 repo-binding outage: codeg starts
// acp-remote with process -cwd "/tmp" (not a task repository), and the real
// workspace only arrives in session/new params.cwd. Before the gate, the
// capability was issued while session cwd was still "", so multi-repo binding
// refused (and the lane cancelled). This test drives the real stdin/stdout
// path through a stage7 broker + fake lease + adapter.
func TestDispatchWaitsForSessionCwdBeforeRepoBinding(t *testing.T) {
	cases := []struct {
		name    string
		folder  string
		repo    string
		gitInit bool
	}{
		// folder74 -> bridge, task workspace is a git checkout.
		{name: "folder74-bridge", folder: "bridge", repo: "stickland1101/bridge.git", gitInit: true},
		// folder91 -> colab-lab; declaration stays bridge, so binding must come
		// from the task cwd, never declaration fallback.
		{name: "folder91-colab", folder: "colab-lab", repo: "stickland1101/colab-lab.git", gitInit: true},
		// folder30 -> newapi; non-git workspace resolved by exact folder map.
		{name: "folder30-newapi", folder: "newapi", repo: "stickland1101/newapi.git", gitInit: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
			t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
			t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
			t.Setenv("BRIDGE_DISPATCH_DEFER", "off")
			t.Setenv("BRIDGE_COLDSTART", "on")

			root := t.TempDir()
			workdir := filepath.Join(root, tc.folder)
			if tc.gitInit {
				initGitRepoWithOrigin(t, workdir, "https://github.com/"+tc.repo)
			} else if err := os.MkdirAll(workdir, 0o755); err != nil {
				t.Fatal(err)
			}
			remote := filepath.Join(root, "remote-work")
			readyCheckout(t, remote)
			adapter := adapterScript(t, root)
			lease := newFakeLease(t, "lease-cwd", root)
			target := lease.target
			target.Lease.ID = "sched-lease-cwd"
			target.Lease.Backend = lease.name
			target.Health = client.Health{
				Name:          lease.name,
				BridgeVersion: testLaneVersion,
				CredPlane:     credtools.Features(),
				CredHelper:    true,
				CredLease:     true,
			}

			_, sock, lc := stage7Broker(t)
			parentSpec := stage7LeaseSpec()
			parentSpec.Trace = "tr-cwd-" + tc.name
			parentSpec.Session = "sess-cwd-" + tc.name
			parentSpec.Lane = "lane-cwd-" + tc.name
			parentSpec.Backend = "backend-cwd-" + tc.name
			parentSpec.Lease = "lease-cwd-" + tc.name
			parentSpec.Repo = tc.repo
			parent, err := lc.Bootstrap(context.Background(), parentSpec)
			if err != nil {
				t.Fatal(err)
			}
			tokenFile := writeLeaseTokenFile(t, parent.Token)
			mapBody, err := json.Marshal(map[string]any{
				"version": 1,
				"tokens":  map[string]string{tc.repo: tokenFile},
			})
			if err != nil {
				t.Fatal(err)
			}
			tokenMap := writeLeaseTokenMap(t, string(mapBody), 0o600)
			// Configured credential dispatch now requires a verified lane refresh.
			// Drive the real refresh script against a fake bridge that emits the
			// exact broker rewrite proof; repo binding remains the subject here.
			probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/v1/git/git/github/"+tc.repo+"/info/refs" ||
					req.URL.Query().Get("service") != "git-upload-pack" ||
					!strings.HasPrefix(req.Header.Get("Authorization"), "Bearer cbt_") {
					http.Error(w, "denied", http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
			}))
			t.Cleanup(probeSrv.Close)
			testBrokerURL := probeSrv.URL
			report, err := json.Marshal(credRefreshReport{
				OK: boolPtr(true), Result: "ok", DiskVersion: testLaneVersion,
				ShimsOK: true, StagedClean: true, GitConfigOK: true,
				GitRemoteRewriteOK: true, GitRemoteRewrite: 1,
				GitRewriteProof: credgate.BrokerRewriteProof(testBrokerURL),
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
				envCredBrokerURL:       testBrokerURL,
				envCredDispatchMode:    credDispatchModeLease,
				envCredCapabilityOnly:  "on",
				envCredDeclaration:     `{"repo":"stickland1101/bridge.git"}`,
				envCredLeaseTokenMap:   tokenMap,
				envCredLaneVersion:     testLaneVersion,
				envCredRefresh:         "on",
				credgate.EnvBridgePath: fakeBridge,
				credgate.EnvInstallDir: filepath.Join(root, "bin"),
			}
			if !tc.gitInit {
				folderBody, err := json.Marshal(map[string]any{
					"version": 1,
					"folders": map[string]string{workdir: tc.repo},
				})
				if err != nil {
					t.Fatal(err)
				}
				envFile[envCredFolderRepoMap] = string(folderBody)
			}

			// Production path map: codeg's local workspace is rewritten to the
			// remote checkout on the way to the adapter. Repo binding runs on
			// the raw session cwd (workdir) before that rewrite.
			pathMap := map[string]string{workdir: remote}
			cfg := &acpConfig{
				trace:     "trace-" + tc.name,
				tasksPath: filepath.Join(root, "tasks.jsonl"),
				agent:     "pi",
				remoteCwd: remote,
				localCwd:  "/tmp",
				estMB:     200,
				fwd:       pathrewrite.New(pathMap, false),
				rev:       pathrewrite.New(pathMap, true),
			}
			f := &acpFlags{
				adapter:     adapter,
				syncMode:    "none",
				envFile:     true,
				fileEnv:     envFile,
				verbose:     false,
				ensure:      false,
				mcpTunnel:   false,
				pathRewrite: true,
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
				t.Fatalf("preBind gate not enabled: %s", strings.Join(lg.snapshot(), "\n"))
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = r.runTargets([]preflight.Target{target}, "")
			}()

			// codeg sends initialize first; the gate must answer it locally so
			// codeg proceeds to session/new without waiting for an adapter that
			// has not been started yet.
			writeLine := func(line string) {
				t.Helper()
				if _, err := io.WriteString(inW, line+"\n"); err != nil {
					t.Fatalf("write stdin: %v", err)
				}
			}
			writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
			if !out.waitFor(t, `"id":1`, 5*time.Second) {
				t.Fatalf("local initialize was not answered: %s", out.String())
			}
			r.credDispatch.mu.Lock()
			premature := r.credDispatch.active
			r.credDispatch.mu.Unlock()
			if premature != nil {
				t.Fatalf("capability issued before session/new cwd arrived (repo=%q)", premature.Repo)
			}

			writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`, workdir))
			if !out.waitFor(t, `"id":2`, 10*time.Second) {
				t.Fatalf("session/new was not answered: %s\nlogs=%s", out.String(), strings.Join(lg.snapshot(), "\n"))
			}
			if !lg.waitFor(t, "DISPATCH-CWD-READY", 5*time.Second) {
				t.Fatalf("gate did not capture session cwd: %s", strings.Join(lg.snapshot(), "\n"))
			}

			var gotRepo string
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				r.credDispatch.mu.Lock()
				if r.credDispatch.active != nil {
					gotRepo = r.credDispatch.active.Repo
				}
				r.credDispatch.mu.Unlock()
				if gotRepo != "" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if gotRepo != tc.repo {
				t.Fatalf("bound repo=%q want %q\nlogs=%s", gotRepo, tc.repo, strings.Join(lg.snapshot(), "\n"))
			}
			// Exactly one initialize response reached codeg: the local one.
			if n := strings.Count(out.String(), `"id":1`); n != 1 {
				t.Fatalf("initialize responses forwarded=%d want 1: %s", n, out.String())
			}
			// No declaration fallback: the selected exact repo is the task cwd.
			if strings.Contains(out.String(), `"error"`) {
				t.Fatalf("unexpected JSON-RPC error: %s\nlogs=%s", out.String(), strings.Join(lg.snapshot(), "\n"))
			}
			if !lg.has("DISPATCH-CWD-INIT-LOCAL") || !lg.has("DISPATCH-CWD-WAIT") {
				t.Fatalf("gate audit logs missing: %s", strings.Join(lg.snapshot(), "\n"))
			}

			_ = inW.Close()
			if r.cancelRun != nil {
				r.cancelRun()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("runTargets did not finish: logs=%s", strings.Join(lg.snapshot(), "\n"))
			}
		})
	}
}

// Unknown workspace/folder in a multi-repo deployment is an explicit refusal
// with an audit log, never a wildcard or declaration fallback.
func TestDispatchUnknownWorkspaceRefusedNoFallback(t *testing.T) {
	root := t.TempDir()
	unknown := filepath.Join(root, "unknown-project")
	if err := os.MkdirAll(unknown, 0o755); err != nil {
		t.Fatal(err)
	}
	_, sock, lc := stage7Broker(t)
	spec := stage7LeaseSpec()
	spec.Repo = "stickland1101/bridge.git"
	parent, err := lc.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := writeLeaseTokenFile(t, parent.Token)
	cfg := credDispatchConfig{
		AdminSocket:    sock,
		BrokerURL:      "https://cred.example/v1",
		Mode:           credDispatchModeLease,
		Spec:           credbroker.DispatchSpec{Repo: "stickland1101/bridge.git"},
		CapabilityOnly: true,
		LeaseTokenFile: tokenFile,
		FolderRepos: map[string]string{
			filepath.Join(root, "newapi"): "stickland1101/newapi.git",
		},
	}
	r := stage7Runner(cfg, "tr-unknown", "lane-unknown")
	lg := &logRecorder{}
	r.logf = lg.logf
	r.credDispatch.logf = lg.logf
	r.noteSessionCwd(unknown)

	_, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("sched-unknown"), nil)
	if err == nil {
		t.Fatalf("unknown workspace resolved to handle repo=%v", h)
	}
	if h != nil {
		t.Fatalf("refusal returned a handle: %+v", h)
	}
	for _, want := range []string{"cannot resolve task target repository", "refusing to fall back to declaration", "stickland1101/bridge.git"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal missing %q: %v", want, err)
		}
	}
	if !lg.has("CRED-DISPATCH-BINDING-ERR") || !lg.has("cannot resolve task target repository") {
		t.Fatalf("refusal was not logged: %s", strings.Join(lg.snapshot(), "\n"))
	}
}
