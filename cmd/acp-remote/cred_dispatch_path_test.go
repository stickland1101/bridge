package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func testDispatchAdmin(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	socket := filepath.Join(shortSocketDir(t), "admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: handler}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() { _ = s.Close() })
	return socket
}

func verifiedTestRefresh(broker string) credRefreshReport {
	return credRefreshReport{Result: "ok", DiskVersion: testLaneVersion,
		ShimsOK: true, StagedClean: true, GitConfigOK: true, GitRemoteRewriteOK: true,
		GitRemoteRewrite: 1, GitRewriteProof: credgate.BrokerRewriteProof(broker)}
}

func writeTestExec(w http.ResponseWriter, out []byte) {
	enc := json.NewEncoder(w)
	if len(out) != 0 {
		_ = enc.Encode(client.Event{T: "out", D: base64.StdEncoding.EncodeToString(out)})
	}
	_ = enc.Encode(client.Event{T: "exit"})
}

func TestDispatchProofRequiredBeforeIssuerContact(t *testing.T) {
	const broker = "https://broker.example.invalid/v1/cred"
	for _, route := range []string{"initial", "deferred", "migration"} {
		for _, tc := range []struct {
			name, reason      string
			refreshes, issues int32
		}{
			{"disabled", "requires lane refresh", 0, 0},
			{"missing-broker", "requires a broker URL", 0, 0},
			{"invalid-broker", "cred_url_invalid", 0, 0},
			{"config-error", "needs -env-file", 0, 0},
			{"missing-proof", "gitremote_rewrite_unverified", 1, 0},
			{"wrong-broker", "gitremote_rewrite_unverified", 1, 0},
			{"issuer-denied", "capability issuance failed", 1, 1},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				var issuerCalls, refreshes, sessions, envUploads atomic.Int32
				socket := testDispatchAdmin(t, func(w http.ResponseWriter, req *http.Request) {
					issuerCalls.Add(1)
					if req.URL.Path != "/v1/capability" || refreshes.Load() != 1 {
						t.Error("issuer contacted without successful refresh")
					}
					http.Error(w, "test denial", http.StatusForbidden)
				})
				rep := verifiedTestRefresh(broker)
				if tc.name == "missing-proof" {
					rep.GitRewriteProof = ""
				} else if tc.name == "wrong-broker" {
					rep.GitRewriteProof = credgate.BrokerRewriteProof("https://stale.example.invalid")
				}
				report, err := json.Marshal(rep)
				if err != nil {
					t.Fatal(err)
				}
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					switch req.URL.Path {
					case "/v1/health":
						_ = json.NewEncoder(w).Encode(client.Health{OK: true, RuntimeID: "runtime-1"})
					case "/v1/exec":
						var ex client.ExecReq
						if err := json.NewDecoder(req.Body).Decode(&ex); err != nil {
							t.Error(err)
							http.Error(w, "bad exec", 400)
							return
						}
						switch {
						case len(ex.Argv) >= 3 && ex.Argv[2] == refreshScript:
							refreshes.Add(1)
							writeTestExec(w, report)
						case len(ex.Argv) >= 3 && ex.Argv[2] == checkoutProbeScript:
							writeTestExec(w, []byte("exists=1\ngitdir=1\nhead=1\norigin=https://github.com/owner/demo.git\n"))
						default:
							writeTestExec(w, nil)
						}
					case "/v1/fs/stat":
						_, _ = w.Write([]byte(`{"exists":true,"is_dir":true,"entries":1}`))
					case "/v1/fs/put":
						if req.URL.Query().Get("dest") == credgate.DefaultEnvFileDir {
							envUploads.Add(1)
						}
						w.WriteHeader(http.StatusOK)
					case "/v1/session":
						sessions.Add(1)
						fallthrough
					default:
						http.NotFound(w, req)
					}
				}))
				t.Cleanup(ts.Close)

				r, _ := testRunner(t, &acpFlags{adapter: "/nonexistent/remote-adapter", localAdapter: "/nonexistent/local-adapter", envFile: true, syncMode: "none"})
				t.Cleanup(r.cancelRun)
				// An empty local workspace also avoids unrelated workspace transfers
				// on the migration preparation path.
				r.cfg.localCwd = t.TempDir()
				r.envPairs = []string{"GIT_CONFIG_GLOBAL=/pre-staged/gitconfig"}
				cfg := credDispatchConfig{AdminSocket: socket, BrokerURL: broker,
					Spec: credbroker.DispatchSpec{Repo: "owner/demo.git", Grants: []credbroker.Grant{{Entry: "git/github", Ops: []string{credbroker.OpFetch}}}}}
				r.credRefresh = credRefreshConfig{Enabled: tc.name != "disabled"}
				switch tc.name {
				case "missing-broker":
					cfg.BrokerURL = ""
				case "invalid-broker":
					cfg.BrokerURL += "?"
				}
				r.credDispatch = &credDispatchIssuer{cfg: cfg, client: mustAdminClient(cfg), logf: t.Logf}
				if tc.name == "config-error" {
					r.credDispatch = newCredDispatchIssuer(envMap(map[string]string{
						envCredDispatch: "on", envCredAdminSocket: socket, envCredBrokerURL: broker,
						envCredDeclaration: `{"repo":"owner/demo.git","grants":[{"entry":"git/github","ops":["fetch"]}]}`,
					}), false, t.Logf)
				}
				target := stage7Target("runtime-1")
				target.Backend.URL = ts.URL
				var last tasklog.Record
				r.appendTask = func(rec tasklog.Record) { last = rec }
				switch route {
				case "migration":
					_, argv, envPath, err := r.prepareMigrationLease(context.Background(), target)
					if err == nil || !strings.Contains(err.Error(), tc.reason) || len(argv) != 0 || envPath != "" {
						t.Fatalf("migration did not stop at the credential gate: %v", err)
					}
				default:
					if route == "deferred" {
						r.dh = newDeferredHandshake()
					}
					code, fatal := r.runTargets([]preflight.Target{target}, "")
					if code != 1 || last.Backend == "local" || !strings.Contains(last.Error, tc.reason) {
						t.Fatalf("dispatch did not stop at the credential gate: code=%d class=%s fatal=%s error=%s", code, last.ErrorCode, fatal, last.Error)
					}
					if route == "deferred" && !r.requeueWanted {
						t.Error("deferred refusal did not return to the queue")
					}
				}
				if rc, ic := refreshes.Load(), issuerCalls.Load(); rc != tc.refreshes || ic != tc.issues {
					t.Fatalf("refresh calls=%d issuer calls=%d, want %d/%d", rc, ic, tc.refreshes, tc.issues)
				}
				if sessions.Load() != 0 || envUploads.Load() != 0 {
					t.Fatal("credential failure reached env upload or session creation")
				}
			})
		}
	}
}
