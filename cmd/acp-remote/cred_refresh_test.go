package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

const testRefreshBrokerURL = "https://broker.example.invalid/v1/cred"

func TestParseCredRefreshConfig(t *testing.T) {
	empty := func(string) string { return "" }
	if parseCredRefreshConfig(empty).Enabled {
		t.Fatal("refresh must default off when credential dispatch is off")
	}
	env := map[string]string{
		envCredDispatch:          "on",
		envCredLaneVersion:       "abc123",
		envCredStagedDir:         "/work/stage-x",
		"BRIDGE_CRED_BRIDGE_URL": "https://example.invalid/bridge",
	}
	cfg := parseCredRefreshConfig(func(k string) string { return env[k] })
	if !cfg.Enabled || cfg.RequiredVersion != "abc123" || cfg.StagedDir != "/work/stage-x" {
		t.Fatalf("dispatch-on config wrong: %+v", cfg)
	}
	env[envCredRefreshDisabled] = "on"
	if parseCredRefreshConfig(func(k string) string { return env[k] }).Enabled {
		t.Fatal("kill switch did not disable refresh")
	}
	delete(env, envCredRefreshDisabled)
	env[envCredRefresh] = "off"
	if parseCredRefreshConfig(func(k string) string { return env[k] }).Enabled {
		t.Fatal("explicit off did not disable refresh")
	}
}

// The canary flag travels in the lane env file, so the pre-dispatch
// refresh-lane exec must receive it too; otherwise the refresh rewrites the
// legacy broker insteadOf and the first spawn flips it back.
func TestDirectFetchFlagReachesLaneRefreshEnv(t *testing.T) {
	env := refreshGitEnv([]string{
		"HOME=/home/lane",
		"BRIDGE_CRED_DIRECT_FETCH=1",
		"BRIDGE_CRED_TOKEN=cbt_must_not_forward",
	}, false)
	if env["BRIDGE_CRED_DIRECT_FETCH"] != "1" {
		t.Fatalf("direct flag missing from refresh env: %v", env)
	}
	if _, ok := env["BRIDGE_CRED_TOKEN"]; ok {
		t.Fatalf("credential leaked into refresh env: %v", env)
	}
	if env["HOME"] != "/home/lane" {
		t.Fatalf("home selector missing: %v", env)
	}
}

func TestRunLaneRefreshSuccessAndFailClosed(t *testing.T) {
	target := preflight.Target{
		Backend: client.Backend{Name: "colab-b"},
		Lease:   sched.ColabLease{ID: "lease-b"},
		Health:  client.Health{BridgeVersion: "old-serve"},
	}
	cfg := credRefreshConfig{Enabled: true, BridgePath: "/usr/local/bin/bridge", InstallDir: "/usr/local/bin", RequiredVersion: "newver", StagedDir: "/work/gitcred-stage", BrokerURL: testRefreshBrokerURL}
	called := 0
	execOK := func(ctx context.Context, c *client.Client, req client.ExecReq, on func(client.Event)) (int, error) {
		called++
		if len(req.Argv) != 3 || req.Argv[0] != "/bin/sh" || req.Argv[1] != "-c" {
			t.Fatalf("unexpected argv shape: %v", req.Argv)
		}
		for _, v := range req.Env {
			if strings.Contains(v, "cbt_") || strings.Contains(v, "token") {
				t.Fatalf("credential-like value leaked into refresh env")
			}
		}
		if req.Env[envRefreshBrokerHint] != cfg.BrokerURL || req.Env[envCredBrokerURL] != "" || strings.Contains(strings.Join(req.Argv, " "), cfg.BrokerURL) {
			t.Fatal("expected broker URL only in the non-credential refresh hint")
		}
		on(client.Event{T: "out", D: b64(refreshAuditJSON(cfg.BrokerURL))})
		return 0, nil
	}
	rep, err := runLaneRefresh(context.Background(), nil, cfg, execOK)
	if err != nil || called != 1 || !rep.ok() || rep.DiskVersion != "newver" || rep.ServeRestart != "skipped" {
		t.Fatalf("success refresh wrong: rep=%+v err=%v", rep, err)
	}
	if !applyRefreshedLaneHealth(&target, rep, "newver") {
		t.Fatal("refreshed health not applied")
	}
	if target.Health.BridgeVersion != "newver" || !target.Health.CredHelper || !target.Health.CredLease || len(target.Health.CredPlane) == 0 {
		t.Fatalf("health not updated: %+v", target.Health)
	}

	// Remote script/CLI failure is fail-closed with the reported class.
	execFail := func(ctx context.Context, c *client.Client, req client.ExecReq, on func(client.Event)) (int, error) {
		on(client.Event{T: "out", D: b64(`{"ok":false,"error_class":"version_stale_no_updater"}` + "\n")})
		return 20, nil
	}
	badTarget := target
	badTarget.Health = client.Health{BridgeVersion: "old-serve"}
	rep2, err2 := runLaneRefresh(context.Background(), nil, cfg, execFail)
	if err2 == nil || rep2.ErrorClass != "version_stale_no_updater" || !strings.Contains(err2.Error(), "version_stale_no_updater") {
		t.Fatalf("expected fail-closed error: rep=%+v err=%v", rep2, err2)
	}
	if applyRefreshedLaneHealth(&badTarget, rep2, "newver") {
		t.Fatal("failed refresh must not mark health ready")
	}

	// Transport error also fails closed.
	execErr := func(ctx context.Context, c *client.Client, req client.ExecReq, on func(client.Event)) (int, error) {
		return 0, errors.New("dial refused")
	}
	if _, err := runLaneRefresh(context.Background(), nil, cfg, execErr); err == nil {
		t.Fatal("exec transport error must reject")
	}

	// Missing report is rejected, never treated as success.
	execEmpty := func(ctx context.Context, c *client.Client, req client.ExecReq, on func(client.Event)) (int, error) {
		return 0, nil
	}
	if _, err := runLaneRefresh(context.Background(), nil, cfg, execEmpty); err == nil {
		t.Fatal("empty report must reject")
	}
}

func refreshAuditJSON(broker string) string {
	data, _ := json.Marshal(credRefreshReport{
		Result: "ok", DiskVersion: "newver", ShimsOK: true, StagedClean: true, ServeRestart: "skipped",
		GitConfigOK: true, GitRemoteRewriteOK: true, GitRemoteRewrite: 1, GitRewriteProof: credgate.BrokerRewriteProof(broker),
	})
	return string(data) + "\n"
}

func TestRunLaneRefreshRejectsUnverifiedRewrite(t *testing.T) {
	for _, tc := range []struct {
		name, json string
	}{
		{"legacy", `{"result":"ok","gitconfig_ok":true,"git_remote_rewrite_ok":true,"git_remote_rewrite":1}`},
		{"zero-count", strings.Replace(refreshAuditJSON(testRefreshBrokerURL), `"git_remote_rewrite":1`, `"git_remote_rewrite":0`, 1)},
		{"unverified", strings.Replace(refreshAuditJSON(testRefreshBrokerURL), `"git_remote_rewrite_ok":true`, `"git_remote_rewrite_ok":false`, 1)},
		{"wrong-broker", refreshAuditJSON("https://other.example.invalid/v1/cred")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := runLaneRefresh(context.Background(), nil, credRefreshConfig{Enabled: true, BrokerURL: testRefreshBrokerURL},
				func(_ context.Context, _ *client.Client, _ client.ExecReq, on func(client.Event)) (int, error) {
					on(client.Event{T: "out", D: b64(tc.json)})
					return 0, nil
				})
			if err == nil || rep.ok() || rep.ErrorClass != "gitremote_rewrite_unverified" {
				t.Fatalf("unverified audit accepted: rep=%+v err=%v", rep, err)
			}
		})
	}
}

func TestDispatchCannotSkipLaneRefresh(t *testing.T) {
	for _, tc := range []struct {
		enabled       bool
		broker, class string
	}{
		{false, testRefreshBrokerURL, "cred_refresh_disabled"},
		{true, "", "cred_url_missing"},
		{true, testRefreshBrokerURL + "?", "cred_url_invalid"},
	} {
		t.Run(tc.class, func(t *testing.T) {
			r := acpRunner{credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{BrokerURL: tc.broker}}, credRefresh: credRefreshConfig{Enabled: tc.enabled, BrokerURL: testRefreshBrokerURL}}
			// A nil client also ensures no remote call happens for invalid input.
			rep, err := r.refreshLaneForDispatch(context.Background(), nil)
			if err == nil || rep.ErrorClass != tc.class {
				t.Fatalf("invalid refresh accepted: rep=%+v err=%v", rep, err)
			}
		})
	}
}

func TestRefreshScriptPassesBrokerHintAndPreservesExit(t *testing.T) {
	t.Setenv(envCredBrokerURL, "https://stale.example.invalid")
	t.Setenv(envRefreshBrokerHint, testRefreshBrokerURL)
	path := filepath.Join(t.TempDir(), "bridge")
	t.Setenv(credgate.EnvBridgePath, path)
	t.Setenv(credgate.EnvRequiredVersion, "newver")
	if err := os.WriteFile(path, []byte(`#!/bin/sh
if [ "$1" = --version ]; then echo 'bridge newver'; exit 0; fi
if [ "$3" = -h ]; then exit 0; fi
[ -z "${BRIDGE_CRED_REFRESH_BROKER_URL+x}" ] || exit 21
[ "$BRIDGE_CRED_URL" = 'https://broker.example.invalid/v1/cred' ] || exit 22
printf '{"result":"reject","error_class":"gitremote_rewrite_failed"}\n'
exit 7
`), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", refreshScript).Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || !strings.Contains(string(out), "gitremote_rewrite_failed") {
		t.Fatalf("shell did not preserve child exit/audit: %v %q", err, out)
	}
}

func b64(s string) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	for i := 0; i < len(s); i += 3 {
		var n uint32
		rem := len(s) - i
		n = uint32(s[i]) << 16
		if rem > 1 {
			n |= uint32(s[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(s[i+2])
		}
		b.WriteByte(enc[(n>>18)&63])
		b.WriteByte(enc[(n>>12)&63])
		if rem > 1 {
			b.WriteByte(enc[(n>>6)&63])
		} else {
			b.WriteByte('=')
		}
		if rem > 2 {
			b.WriteByte(enc[n&63])
		} else {
			b.WriteByte('=')
		}
	}
	return b.String()
}
