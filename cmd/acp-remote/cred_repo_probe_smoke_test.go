package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// TestSmokeRealBrokerRepoProbe is the mandated non-unit smoke: it starts the
// real cred-broker binary, issues a real dispatch capability over the admin
// unix socket, and runs the production post-spawn probe (probeDispatchRepoInfoRefs
// + acpRunner.verifyDispatchRepoAccess log path) against the real git relay.
//
//	Gated on BRIDGE_SMOKE_BROKER_BIN so normal unit runs skip it.
func TestSmokeRealBrokerRepoProbe(t *testing.T) {
	brokerBin := strings.TrimSpace(os.Getenv("BRIDGE_SMOKE_BROKER_BIN"))
	if brokerBin == "" {
		t.Skip("set BRIDGE_SMOKE_BROKER_BIN to built cmd/cred-broker binary")
	}
	const repo = "stickland1101/colab-lab.git"
	const otherRepo = "stickland1101/bridge.git"

	// Real loopback git smart-HTTP upstream (the broker injects Basic auth).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		user, pass, ok := req.BasicAuth()
		if !ok || user != "x-access-token" || pass != "smoke-upstream-secret" {
			http.Error(w, "upstream auth missing", http.StatusUnauthorized)
			return
		}
		if !strings.HasSuffix(req.URL.Path, "/"+repo+"/info/refs") {
			http.Error(w, "wrong upstream repo path: "+req.URL.Path, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dataAddr := ln.Addr().String()
	_ = ln.Close()
	sock := filepath.Join(dir, "admin.sock")
	cfgPath := filepath.Join(dir, "broker.json")
	cfg := map[string]any{
		"data_addr":    dataAddr,
		"admin_socket": sock,
		"state_dir":    filepath.Join(dir, "state"),
		"entries": []map[string]any{{
			"name":      "git/github",
			"upstream":  upstream.URL,
			"username":  "x-access-token",
			"token_env": "BRIDGE_SMOKE_UPSTREAM_TOKEN",
		}},
	}
	rawCfg, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(brokerBin, "-config", cfgPath)
	cmd.Env = append(os.Environ(), "BRIDGE_SMOKE_UPSTREAM_TOKEN=smoke-upstream-secret")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, derr := net.DialTimeout("tcp", dataAddr, 200*time.Millisecond)
		if derr == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cred-broker did not listen on %s: %v", dataAddr, derr)
		}
		time.Sleep(50 * time.Millisecond)
	}

	admin := credbroker.NewAdminClient(sock)
	spec := credbroker.DispatchSpec{
		Trace: "smoke-trace", Session: "smoke-session", Lane: "smoke-lane",
		Backend: "smoke-backend", Lease: "smoke-lease", Repo: repo,
		Kind: "git", TTL: 2 * time.Minute, MaxTTL: 4 * time.Minute,
		Grants: []credbroker.Grant{{Entry: "git/github", Ops: []string{"fetch"}}},
	}
	handle, err := admin.Issue(context.Background(), spec)
	if err != nil {
		t.Fatalf("issue real capability: %v", err)
	}
	brokerURL := "http://" + dataAddr

	// 1) Success path through the exact production probe.
	res := probeDispatchRepoInfoRefs(context.Background(), brokerURL, handle.Token, repo)
	if !res.OK || res.StatusCode != 200 {
		t.Fatalf("real probe failed: %+v", res)
	}
	var logs []string
	r := &acpRunner{
		cfg: &acpConfig{trace: "smoke-trace"},
		logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{BrokerURL: brokerURL}},
	}
	r.armDispatchRepoProbe(handle, "smoke-backend")
	r.verifyDispatchRepoAccess(context.Background(), "smoke-backend")
	if got := strings.Join(logs, "\n"); !strings.Contains(got, "CRED-DISPATCH-PROBE") || !strings.Contains(got, "ok=true status=200") {
		t.Fatalf("production probe log missing success: %s", got)
	}
	t.Logf("SMOKE-SUCCESS %s", strings.Join(logs, " | "))

	// 2) Real cross-repo denial: capability bound to bridge.git probed at
	// colab-lab.git must fail 403 repo-not-allowed (not be treated as allowed).
	other := spec
	other.Repo = otherRepo
	otherHandle, err := admin.Issue(context.Background(), other)
	if err != nil {
		t.Fatalf("issue wrong-repo capability: %v", err)
	}
	otherHandle.Repo = repo // force the probe to ask for the target repo
	logs = nil
	r2 := &acpRunner{
		cfg: &acpConfig{trace: "smoke-mismatch"},
		logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{BrokerURL: brokerURL}},
	}
	r2.armDispatchRepoProbe(otherHandle, "smoke-backend")
	r2.verifyDispatchRepoAccess(context.Background(), "smoke-backend")
	got := strings.Join(logs, "\n")
	if !strings.Contains(got, "ok=false status=403") || !strings.Contains(got, "repo-not-allowed") ||
		!strings.Contains(got, "CRED-DISPATCH-PROBE-BLOCKED") {
		t.Fatalf("production mismatch probe log missing denial: %s", got)
	}
	if strings.Contains(got, handle.Token) || strings.Contains(got, otherHandle.Token) || strings.Contains(got, "smoke-upstream-secret") {
		t.Fatalf("smoke log leaked a credential value: %s", got)
	}
	t.Logf("SMOKE-MISMATCH %s", got)
}
