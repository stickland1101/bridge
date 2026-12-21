package credtools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func leaseSpecJSON(repo, refAllow string) string {
	return `{"trace":"lane-trace","session":"session-id","lane":"lane-id","backend":"colab","lease":"lease-id","repo":"` + repo + `","ttl_s":900,"max_ttl_s":28800,"renew_interval_s":300,"max_renews":48,"grants":[{"entry":"github","ops":["fetch","push"],"ref_allow":[` + refAllow + `],"allow_integration":true}]}`
}

// TestParseLeaseSpecExactRepoAndSubset pins the generation-side declaration
// contract: the production shape (exact single repo + fix/feat/beta/crawl
// ref_allow with integration enabled) parses, while wildcard repo bindings and
// full ref wildcards fail loud with readable errors.
func TestParseLeaseSpecExactRepoAndSubset(t *testing.T) {
	exact := leaseSpecJSON("stickland1101/bridge.git",
		`"refs/heads/fix/*","refs/heads/feat/*","refs/heads/beta","refs/heads/crawl/*"`)
	spec, err := ParseLeaseSpec([]byte(exact))
	if err != nil {
		t.Fatalf("exact lease declaration rejected: %v", err)
	}
	if spec.Repo != "stickland1101/bridge.git" {
		t.Fatalf("repo = %q", spec.Repo)
	}

	wildcard := leaseSpecJSON("stickland1101/*.git", `"refs/heads/fix/*"`)
	if _, err := ParseLeaseSpec([]byte(wildcard)); err == nil ||
		!strings.Contains(err.Error(), "wildcard") ||
		!strings.Contains(err.Error(), "exact single repo") {
		t.Fatalf("wildcard repo err = %v, want readable exact single repo error", err)
	}

	fullWildcard := strings.Replace(leaseSpecJSON("stickland1101/bridge.git", `"refs/heads/*"`),
		`"allow_integration":true`, `"allow_integration":false`, 1)
	if _, err := ParseLeaseSpec([]byte(fullWildcard)); err == nil ||
		!strings.Contains(err.Error(), "full wildcard") {
		t.Fatalf("full wildcard ref_allow err = %v, want full wildcard", err)
	}
}

// TestRunLeaseBootstrapWildcardRepoFailsBeforeBroker proves the bootstrap
// generation path exits 2 with the readable exact-single-repo error and writes
// no env file: it fails on the declaration before even touching the socket.
func TestRunLeaseBootstrapWildcardRepoFailsBeforeBroker(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "cred-lease.json")
	wildcard := leaseSpecJSON("stickland1101/*.git", `"refs/heads/fix/*"`)
	if err := os.WriteFile(specPath, []byte(wildcard), 0o600); err != nil {
		t.Fatal(err)
	}
	envOut := filepath.Join(dir, "lane.env")
	env := map[string]string{
		"BRIDGE_CRED_LEASE_BOOTSTRAP": "on",
		"BRIDGE_CRED_ADMIN_SOCKET":    filepath.Join(dir, "never-created.sock"),
		"BRIDGE_CRED_URL":             "https://cred.example/v1",
		"BRIDGE_CRED_LEASE_ENV_FILE":  envOut,
	}
	getenv := func(k string) string { return env[k] }
	var stdout, stderr bytes.Buffer
	code := RunLease(context.Background(), []string{"bootstrap", "-spec", specPath}, getenv, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	out := stderr.String()
	if !strings.Contains(out, "wildcard") || !strings.Contains(out, "exact single repo") {
		t.Fatalf("stderr = %q, want readable wildcard/exact single repo error", out)
	}
	if _, err := os.Stat(envOut); !os.IsNotExist(err) {
		t.Fatalf("refused bootstrap left env file behind: err=%v", err)
	}
}
