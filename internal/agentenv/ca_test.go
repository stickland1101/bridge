package agentenv

import (
	"strings"
	"testing"
)

func TestFindCABundle(t *testing.T) {
	have := map[string]bool{"/etc/ssl/cert.pem": true}
	got := FindCABundle([]string{"/missing", "/etc/ssl/cert.pem"}, func(p string) bool { return have[p] })
	if got != "/etc/ssl/cert.pem" {
		t.Fatalf("FindCABundle = %q", got)
	}
	if got := FindCABundle([]string{"/missing"}, func(string) bool { return false }); got != "" {
		t.Fatalf("FindCABundle missing = %q", got)
	}
}

func TestCABundleEnv(t *testing.T) {
	env := CABundleEnv("/etc/ssl/certs/ca-certificates.crt")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt") {
		t.Fatalf("NODE_EXTRA_CA_CERTS missing: %s", joined)
	}
	if !strings.Contains(joined, "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt") {
		t.Fatalf("SSL_CERT_FILE missing: %s", joined)
	}
	if len(CABundleEnv("")) != 0 {
		t.Fatal("empty ca should produce no env")
	}
}

func TestWithCABundleEnvDoesNotOverride(t *testing.T) {
	env := []string{"NODE_EXTRA_CA_CERTS=/custom/old.pem", "FOO=bar"}
	got := WithCABundleEnv(env, "/etc/ssl/certs/ca-certificates.crt")
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "NODE_EXTRA_CA_CERTS=/custom/old.pem") {
		t.Fatalf("explicit NODE_EXTRA_CA_CERTS was overridden: %s", joined)
	}
	if !strings.Contains(joined, "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt") {
		t.Fatalf("SSL_CERT_FILE not injected: %s", joined)
	}
	if strings.Count(joined, "NODE_EXTRA_CA_CERTS=") != 1 {
		t.Fatalf("duplicate NODE_EXTRA_CA_CERTS: %s", joined)
	}
}

func TestLocalCABundle(t *testing.T) {
	if LocalCABundle() == "" {
		t.Skip("no system CA bundle on this host")
	}
}
