package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestCredDispatchConfigDefaultOff(t *testing.T) {
	for _, raw := range []string{"", "0", "off", "false", "no"} {
		cfg, err := parseCredDispatchConfig(envMap(map[string]string{envCredDispatch: raw}))
		if err != nil {
			t.Fatalf("%q: default/off must not error: %v", raw, err)
		}
		if cfg.AdminSocket != "" || cfg.BrokerURL != "" || len(cfg.Spec.Grants) != 0 {
			t.Fatalf("%q: default/off parsed a live config: %+v", raw, cfg)
		}
	}
	if got := newCredDispatchIssuer(func(string) string { return "" }, true, func(string, ...any) {}); got != nil {
		t.Fatalf("default-off must not create an issuer: %+v", got)
	}
}

func TestCredDispatchDefaultOffIsNoop(t *testing.T) {
	r := &acpRunner{}
	base := []string{"A=1", "B=two"}
	got, err := r.issueDispatchCredential(context.Background(), preflight.Target{}, base)
	if err != nil {
		t.Fatalf("default-off must not error: %v", err)
	}
	if strings.Join(got, "\n") != strings.Join(base, "\n") {
		t.Fatalf("default-off changed env: got %v want %v", got, base)
	}
	r.revokeDispatchCred("session-settled", false) // nil issuer: must not panic
}

func TestCredDispatchConfigParsesDeclaration(t *testing.T) {
	cfg, err := parseCredDispatchConfig(envMap(map[string]string{
		envCredDispatch:      "on",
		envCredAdminSocket:   "/tmp/cred-admin.sock",
		envCredBrokerURL:     "https://cred.example/v1",
		envCredTTLSeconds:    "900",
		envCredDeclaration:   `{"repo":"owner/demo.git","ttl_s":1800,"max_ttl_s":7200,"grants":[{"entry":"git/github","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"],"ref_deny":["refs/heads/beta","refs/heads/main"]}]}`,
		envCredMaxTTLSeconds: "3600",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminSocket != "/tmp/cred-admin.sock" || cfg.BrokerURL != "https://cred.example/v1" {
		t.Fatalf("bindings: %+v", cfg)
	}
	if cfg.Spec.TTL != 15*time.Minute || cfg.Spec.MaxTTL != time.Hour {
		t.Fatalf("ttl overrides: ttl=%s max=%s", cfg.Spec.TTL, cfg.Spec.MaxTTL)
	}
	if cfg.Spec.Repo != "owner/demo.git" || len(cfg.Spec.Grants) != 1 {
		t.Fatalf("declaration: %+v", cfg.Spec)
	}
}

func TestCredDispatchConfigRejectsWidening(t *testing.T) {
	base := map[string]string{
		envCredDispatch:    "on",
		envCredAdminSocket: "/tmp/cred-admin.sock",
		envCredBrokerURL:   "https://cred.example/v1",
	}
	cases := map[string]string{
		"force":        `{"repo":"o/r","grants":[{"entry":"git/github","ops":["push"],"ref_allow":["refs/heads/fix/*"],"force":true}]}`,
		"delete":       `{"repo":"o/r","grants":[{"entry":"git/github","ops":["push"],"ref_allow":["refs/heads/fix/*"],"delete":true}]}`,
		"protected":    `{"repo":"o/r","grants":[{"entry":"git/github","ops":["push"],"ref_allow":["refs/heads/beta"]}]}`,
		"24h cap":      `{"repo":"o/r","max_ttl_s":86400,"grants":[{"entry":"git/github","ops":["fetch"]}]}`,
		"no ref allow": `{"repo":"o/r","grants":[{"entry":"git/github","ops":["push"]}]}`,
	}
	for name, decl := range cases {
		env := map[string]string{envCredDeclaration: decl}
		for k, v := range base {
			env[k] = v
		}
		if _, err := parseCredDispatchConfig(envMap(env)); err == nil {
			t.Errorf("%s: expected config error", name)
		}
	}
}

func TestCredDispatchNeedsEnvFile(t *testing.T) {
	iss := newCredDispatchIssuer(envMap(map[string]string{
		envCredDispatch:    "on",
		envCredAdminSocket: "/tmp/cred-admin.sock",
		envCredBrokerURL:   "https://cred.example/v1",
		envCredDeclaration: `{"repo":"o/r","grants":[{"entry":"git/github","ops":["fetch"]}]}`,
	}), false, func(string, ...any) {})
	if iss == nil || iss.err == nil {
		t.Fatalf("enabled dispatch without -env-file must refuse injection, got %+v", iss)
	}
	if !strings.Contains(iss.err.Error(), "env-file") {
		t.Fatalf("unexpected error: %v", iss.err)
	}
}
