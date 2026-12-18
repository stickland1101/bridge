package main

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
)

// CRED-DISPATCH-LANE-ENV acceptance, runner side.
//
// The failure this covers: a lease that was never refreshed keeps serving with
// a pre-fix executor. That executor has no credential helper and reports no
// plane, so a dispatched capability is unspendable and the session quietly
// falls back to whatever stale git credential the host still has. The gate
// must refuse such a lane before a token is minted, and the dispatched env must
// carry exactly the seven documented keys.
//
// Nothing here reads or prints a credential value.

func healthyLane() client.Health {
	return client.Health{
		Name:          "colab-9",
		BridgeVersion: testLaneVersion,
		CredPlane:     credtools.Features(),
		CredHelper:    true,
		CredLease:     true,
		CredStatus:    "ok",
	}
}

func TestLaneGateMatrix(t *testing.T) {
	cases := []struct {
		name     string
		health   client.Health
		pin      string
		wantErr  string
		wantPass bool
	}{
		{
			name:    "pre-fix executor reports nothing",
			health:  client.Health{Name: "old"},
			wantErr: "no bridge_version",
		},
		{
			name:    "version but no plane",
			health:  client.Health{BridgeVersion: "31f1eb0"},
			wantErr: "does not report the dispatch-env feature",
		},
		{
			name: "plane but no helper on PATH",
			health: client.Health{
				BridgeVersion: testLaneVersion,
				CredPlane:     credtools.Features(),
			},
			wantErr: "cred-git-helper",
		},
		{
			name: "stale credential plane status",
			health: func() client.Health {
				h := healthyLane()
				h.CredStatus = "missing_or_stale"
				return h
			}(),
			wantErr: "credential plane missing_or_stale",
		},
		{
			name:    "pin mismatch",
			health:  healthyLane(),
			pin:     "some-other-build",
			wantErr: "!= required",
		},
		{
			name:     "pin match",
			health:   healthyLane(),
			pin:      testLaneVersion,
			wantPass: true,
		},
		{
			name:     "no pin, current lane",
			health:   healthyLane(),
			wantPass: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkLaneCredPlane(tc.health, tc.pin)
			if tc.wantPass {
				if err != nil {
					t.Fatalf("healthy lane refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("stale lane was accepted")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestCapabilityOnlyRefusesStaleLaneBeforeIssue(t *testing.T) {
	// No broker socket: if the gate did not run first, the caller would fail
	// with a dial error instead of the stale-lane refusal, and the test would
	// catch it.
	cfg := credDispatchConfig{
		AdminSocket:    "/nonexistent/cred-lane-env.sock",
		BrokerURL:      "https://cred.example/v1",
		Spec:           credbroker.DispatchSpec{Repo: "owner/demo.git"},
		CapabilityOnly: true,
	}
	r := stage7Runner(cfg, "tr-lane-env", "lane-env")
	target := stage7Target("lease-lane-env")
	target.Health = client.Health{} // pre-fix executor
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), target, []string{"PATH=/usr/bin"})
	if err == nil {
		t.Fatal("capability-only dispatched to a pre-fix lane")
	}
	if !strings.Contains(err.Error(), "capability-only") || !strings.Contains(err.Error(), "no bridge_version") {
		t.Fatalf("unexpected refusal: %v", err)
	}
	if env != nil || h != nil {
		t.Fatalf("refusal leaked an env or handle: env=%v h=%+v", env, h)
	}
	// The same lane with the plane reported is accepted (reaches the broker
	// and fails there, which is a different error).
	target.Health = healthyLane()
	_, _, err = r.issueDispatchCredentialHandle(context.Background(), target, []string{"PATH=/usr/bin"})
	if err == nil || strings.Contains(err.Error(), "no bridge_version") {
		t.Fatalf("healthy lane still refused by the stale gate: %v", err)
	}
}

func TestLaneVersionPinParsed(t *testing.T) {
	base := map[string]string{
		envCredDispatch:       "on",
		envCredAdminSocket:    "/tmp/cred-lane-env.sock",
		envCredBrokerURL:      "https://cred.example/v1",
		envCredDeclaration:    `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`,
		envCredCapabilityOnly: "on",
	}
	cfg, err := parseCredDispatchConfig(envMap(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LaneVersion != "" {
		t.Fatalf("pin must default to empty, got %q", cfg.LaneVersion)
	}
	withPin := map[string]string{envCredLaneVersion: "  31f1eb0 "}
	for k, v := range base {
		withPin[k] = v
	}
	cfg, err = parseCredDispatchConfig(envMap(withPin))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LaneVersion != "31f1eb0" {
		t.Fatalf("pin not parsed: %q", cfg.LaneVersion)
	}
	bad := map[string]string{envCredLaneVersion: "31f1 eb0"}
	for k, v := range base {
		bad[k] = v
	}
	if _, err := parseCredDispatchConfig(envMap(bad)); err == nil {
		t.Fatal("a pin with whitespace must be refused")
	}
}

// TestDispatchEnvCarriesSevenKeys is the primary contract test: a
// capability-only dispatch hands the lane exactly the seven documented keys,
// all non-empty, and no other BRIDGE_CRED_* key.
func TestDispatchEnvCarriesSevenKeys(t *testing.T) {
	_, sock, lc := stage7Broker(t)
	parent, err := lc.Bootstrap(context.Background(), stage7LeaseSpec())
	if err != nil {
		t.Fatal(err)
	}
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec:           credbroker.DispatchSpec{Repo: "owner/demo.git"},
		Mode:           credDispatchModeLease,
		LeaseTokenFile: writeLeaseTokenFile(t, parent.Token),
		CapabilityOnly: true,
		LaneVersion:    testLaneVersion,
	}
	r := stage7Runner(cfg, "tr-seven", "lane-seven")
	// The lane env also carries a stale static-PAT pointer: it must be
	// stripped, not merged with the capability.
	base := []string{
		"PATH=/usr/bin",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=store --file=/work/gitcred-stage/.git-credentials",
		"GITHUB_TOKEN=ghp_thisisnotarealtoken",
	}
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target(parent.Cap.Lease), base)
	if err != nil {
		t.Fatalf("capability-only dispatch failed on a healthy lane: %v", err)
	}
	if h == nil {
		t.Fatal("no handle returned")
	}

	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, "BRIDGE_CRED_") {
			continue
		}
		got[k] = v
	}
	want := credtools.CredKeys()
	sort.Strings(want)
	var gotKeys []string
	for k := range got {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	if strings.Join(gotKeys, ",") != strings.Join(want, ",") {
		t.Fatalf("BRIDGE_CRED_* keys = %v, want exactly %v", gotKeys, want)
	}
	for _, k := range want {
		if strings.TrimSpace(got[k]) == "" {
			t.Fatalf("%s is empty", k)
		}
	}

	// The seven keys are exactly the ones the lease client and the git helper
	// consume, so the lane needs no other channel.
	if got[credbroker.EnvCredURL] != cfg.BrokerURL {
		t.Fatalf("%s does not carry the broker URL", credbroker.EnvCredURL)
	}
	if got[credbroker.EnvCredLane] != "lane-seven" {
		t.Fatalf("%s = %q, want the lane id", credbroker.EnvCredLane, got[credbroker.EnvCredLane])
	}
	if got[credbroker.EnvCredLease] == "" {
		t.Fatalf("%s missing: the lane cannot re-derive or report its lease", credbroker.EnvCredLease)
	}

	// No git pointer to a pre-staged static credential survived. (Plain
	// token-name variables such as GITHUB_TOKEN are deliberately left alone:
	// git never reads them and stripping unrelated tooling env is out of
	// scope. `bridge cred doctor` reports them as a warning instead.)
	for _, kv := range env {
		if strings.Contains(kv, "gitcred-stage") {
			t.Fatalf("staged credential store pointer leaked: %s", kv)
		}
		if strings.HasPrefix(kv, "GIT_CONFIG_KEY_") || strings.HasPrefix(kv, "GIT_ASKPASS=") {
			t.Fatalf("static git credential pointer leaked: %s", kv)
		}
	}

	// Settle/revoke path stays intact: the capability is single-use for the
	// session and must be revoked when it ends.
	if err := h.Cancel("test-end"); err != nil {
		t.Fatalf("revoke failed: %v", err)
	}
}
