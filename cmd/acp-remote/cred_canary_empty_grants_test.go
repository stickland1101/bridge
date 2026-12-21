package main

// Canary-gate regression tests for the 2026-12-15 empty-grant cutover.
//
// A lease declaration with `"grants":[]` must mean "inherit the parent lease",
// and the dispatch path must really mint a child (not silently keep the stale
// static environment). In issue mode the same declaration has no parent to
// inherit from, so it must be refused explicitly instead of starting a lane
// with no credential.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func TestCredCanaryGateEmptyGrants(t *testing.T) {
	t.Run("derives", func(t *testing.T) {
		srv, sock, lc := stage7Broker(t)

		parent, err := lc.Bootstrap(context.Background(), stage7LeaseSpec())
		if err != nil {
			t.Fatal(err)
		}
		tokenFile := writeLeaseTokenFile(t, parent.Token)

		// The production declaration shape after an empty-grant regression:
		// repo binding, no grants at all.
		decl := `{"repo":"owner/demo.git","grants":[]}`
		cfg, err := parseCredDispatchConfig(envMap(map[string]string{
			envCredDispatch:       "on",
			envCredDispatchMode:   credDispatchModeLease,
			envCredAdminSocket:    sock,
			envCredBrokerURL:      "https://cred.example/v1",
			envCredDeclaration:    decl,
			envCredLeaseTokenFile: tokenFile,
		}))
		if err != nil {
			t.Fatalf("lease mode must accept empty grants (they inherit): %v", err)
		}
		if len(cfg.Spec.Grants) != 0 {
			t.Fatalf("declaration was not empty: %+v", cfg.Spec.Grants)
		}

		var logs []string
		r := stage7Runner(cfg, "tr-canary-empty", "lane-canary")
		r.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		r.credDispatch.logf = r.logf

		env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), []string{"PATH=/usr/bin"})
		if err != nil {
			t.Fatalf("empty-grant lease dispatch was refused instead of deriving: %v", err)
		}
		if h == nil {
			t.Fatal("empty-grant lease dispatch silently returned no handle")
		}
		if h.Shared || h.DerivedFrom == "" {
			t.Fatalf("other-lane dispatch did not derive a child: %+v", h)
		}
		if h.DerivedFrom != parent.Cap.ID {
			t.Fatalf("child bound to %q, want parent %q", h.DerivedFrom, parent.Cap.ID)
		}
		if h.Lane != "lane-canary" || h.Lease != "lease-7" {
			t.Fatalf("child bindings changed: %+v", h)
		}

		// The broker, not the client, resolves empty grants to the parent set.
		var child *credbroker.Capability
		for _, cap := range srv.Store.List() {
			if cap.ID == h.ID {
				child = cap
				break
			}
		}
		if child == nil {
			t.Fatal("derived child was not stored")
		}
		if len(child.Grants) != 1 || child.Grants[0].Entry != "git/test" {
			t.Fatalf("empty grants were not inherited from the lease: %+v", child.Grants)
		}
		if !containsString(child.Grants[0].Ops, credbroker.OpFetch) {
			t.Fatalf("inherited grants lost fetch: %+v", child.Grants[0])
		}

		// Seven-key contract and an explicit non-silent audit line.
		joined := strings.Join(env, "\n")
		for _, key := range []string{
			"BRIDGE_CRED_TOKEN=", "BRIDGE_CRED_EXPIRES=", "BRIDGE_CRED_MAX_EXPIRES=",
			"BRIDGE_CRED_ID=", "BRIDGE_CRED_LANE=", "BRIDGE_CRED_URL=", "BRIDGE_CRED_LEASE=",
		} {
			if !strings.Contains(joined, key) {
				t.Fatalf("dispatch env missing %s: %v", key, env)
			}
		}
		if !strings.Contains(strings.Join(logs, "\n"), "CRED-DISPATCH-LEASE") {
			t.Fatalf("empty-grant derive was silent; logs=%v", logs)
		}
		if err := h.Settle("canary-done"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		_, err := parseCredDispatchConfig(envMap(map[string]string{
			envCredDispatch:    "on",
			envCredAdminSocket: "/tmp/canary-admin.sock",
			envCredBrokerURL:   "https://cred.example/v1",
			envCredDeclaration: `{"repo":"owner/demo.git","grants":[]}`,
		}))
		if err == nil {
			t.Fatal("issue mode started with an empty grant set")
		}
		if !strings.Contains(err.Error(), "no grants declared") {
			t.Fatalf("empty-grant refusal is not explicit: %v", err)
		}
	})
}

func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}
