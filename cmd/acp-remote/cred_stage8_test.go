package main

import (
	"context"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Stage8 runner-side acceptance: the capability-only switch is default-off and
// fail-closed when on. No test reads a real credential or a real PAT.

func TestCapabilityOnlyConfigDefaultOff(t *testing.T) {
	for _, raw := range []string{"", "off", "0", "false", "no"} {
		env := map[string]string{envCredCapabilityOnly: raw}
		if err := validateCapabilityOnlyEnv(envMap(env)); err != nil {
			t.Fatalf("%q: default/off must be a no-op: %v", raw, err)
		}
		cfg, err := parseCredDispatchConfig(envMap(env))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if cfg.CapabilityOnly {
			t.Fatalf("%q: capability-only turned on", raw)
		}
	}
}

func TestCapabilityOnlyRequiresDispatch(t *testing.T) {
	if err := validateCapabilityOnlyEnv(envMap(map[string]string{envCredCapabilityOnly: "on"})); err == nil {
		t.Fatal("capability-only without dispatch must be refused at startup")
	}
	// With dispatch on but no declaration it is still refused: there is no
	// capability to issue, so starting would silently fall back to a PAT.
	if err := validateCapabilityOnlyEnv(envMap(map[string]string{
		envCredCapabilityOnly: "on",
		envCredDispatch:       "on",
		envCredAdminSocket:    "/tmp/cred-stage8.sock",
		envCredBrokerURL:      "https://cred.example/v1",
	})); err == nil {
		t.Fatal("capability-only without a declaration must be refused")
	}
	if err := validateCapabilityOnlyEnv(envMap(map[string]string{
		envCredCapabilityOnly: "on",
		envCredDispatch:       "on",
		envCredAdminSocket:    "/tmp/cred-stage8.sock",
		envCredBrokerURL:      "https://cred.example/v1",
		envCredDeclaration:    `{"repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`,
	})); err != nil {
		t.Fatalf("a fully configured capability-only runner must start: %v", err)
	}
	if err := validateCapabilityOnlyEnv(envMap(map[string]string{envCredCapabilityOnly: "maybe"})); err == nil {
		t.Fatal("an invalid switch value must be refused")
	}
}

func TestCapabilityOnlyMissingCapabilityFailsClosed(t *testing.T) {
	cfg := credDispatchConfig{
		AdminSocket:    "/nonexistent/cred-stage8.sock",
		BrokerURL:      "https://cred.example/v1",
		Spec:           credbroker.DispatchSpec{Repo: "owner/demo.git"},
		CapabilityOnly: true,
	}
	r := stage7Runner(cfg, "tr-8-fail", "lane-8")
	base := []string{
		"PATH=/usr/bin",
		"GIT_CONFIG_GLOBAL=/work/.gitconfig",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=store --file=/work/gitcred-stage/.git-credentials",
	}
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-8"), base)
	if err == nil {
		t.Fatal("capability-only must fail when no capability can be issued")
	}
	if !strings.Contains(err.Error(), "capability-only") {
		t.Fatalf("error is not the fail-closed refusal: %v", err)
	}
	if env != nil || h != nil {
		t.Fatalf("fail-closed returned an environment or handle: env=%v h=%+v", env, h)
	}
	// The direct wrapper must surface the same error instead of swallowing it.
	if _, err := r.issueDispatchCredential(context.Background(), stage7Target("lease-8"), base); err == nil {
		t.Fatal("issueDispatchCredential swallowed the fail-closed error")
	}
}

func TestCapabilityOnlyStripsStaticPATPointers(t *testing.T) {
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
	}
	base := []string{
		"PATH=/usr/bin",
		"SAFE=1",
		"GIT_CONFIG_GLOBAL=/work/.gitconfig",
		"GIT_CONFIG_SYSTEM=/etc/gitconfig",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=store --file=/work/gitcred-stage/.git-credentials",
		"GIT_ASKPASS=/work/askpass.sh",
		"GIT_CREDENTIAL_HELPER=store --file=/work/gitcred-stage/.git-credentials",
	}
	r := stage7Runner(cfg, "tr-8", "lane-a")
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), base)
	if err != nil {
		t.Fatal(err)
	}
	if h == nil || h.Token == "" {
		t.Fatal("capability-only did not issue a capability")
	}
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "SAFE=1") {
		t.Fatal("non-credential environment was dropped")
	}
	for _, bad := range []string{
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_COUNT",
		"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_", "GIT_ASKPASS",
		"GIT_CREDENTIAL_HELPER", "gitcred-stage", "credential.helper",
	} {
		if strings.Contains(joined, bad) {
			t.Fatalf("static-PAT pointer %q survived capability-only stripping:\n%s", bad, joined)
		}
	}
	keys := map[string]bool{}
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		keys[key] = true
	}
	for _, want := range []string{
		credbroker.LeaseEnvURL, credbroker.LeaseEnvToken, credbroker.LeaseEnvExpires,
		credbroker.LeaseEnvMaxExpires, credbroker.LeaseEnvID, credbroker.LeaseEnvLane,
	} {
		if !keys[want] {
			t.Fatalf("capability env is missing %s: %v", want, env)
		}
	}
}

func TestCapabilityOnlyDefaultOffKeepsBaseEnv(t *testing.T) {
	r := &acpRunner{}
	r.credDispatch = newCredDispatchIssuer(envMap(nil), true, t.Logf)
	if r.credDispatch != nil {
		t.Fatal("default-off configured an issuer")
	}
	base := []string{"PATH=/usr/bin", "GIT_CONFIG_GLOBAL=/work/.gitconfig"}
	env, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-8"), base)
	if err != nil {
		t.Fatal(err)
	}
	if h != nil {
		t.Fatal("default-off issued a capability")
	}
	if strings.Join(env, "\n") != strings.Join(base, "\n") {
		t.Fatalf("default-off changed the environment: %v", env)
	}
}
