package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S10 caller wiring: missing/malformed evidence -> rc2 UNVERIFIED;
// NO_GO evidence -> rc1; READY_FOR_G0 evidence -> rc0. The caller only
// judges; it never enables unicom or counts it as supply.

func writeEvidence(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "evidence.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunExitCodes(t *testing.T) {
	if rc := run([]string{filepath.Join(t.TempDir(), "missing.json")}); rc != 2 {
		t.Fatalf("missing evidence rc=%d want 2", rc)
	}
	if rc := run([]string{writeEvidence(t, `{"bogus":1}`)}); rc != 2 {
		t.Fatalf("malformed evidence rc=%d want 2", rc)
	}
	if rc := run([]string{writeEvidence(t, `{}`)}); rc != 1 {
		t.Fatalf("empty evidence (NO_GO) rc=%d want 1", rc)
	}
	ready := `{
		"artifact_name":"bridge-windows-amd64.exe","artifact_size_bytes":123,
		"expected_sha256":"` + strings.Repeat("a", 64) + `",
		"actual_sha256":"` + strings.Repeat("a", 64) + `",
		"expected_version":"bdb10c2","reported_version":"bdb10c2",
		"install_dry_run_ok":true,"install_dry_run_no_write":true,
		"g1_capability_status":"pass","g2_wrapper_status":"pass",
		"g6_rollback_status":"pass"
	}`
	if rc := run([]string{writeEvidence(t, ready)}); rc != 0 {
		t.Fatalf("READY_FOR_G0 rc=%d want 0", rc)
	}
	if rc := run([]string{"a", "b"}); rc != 2 {
		t.Fatalf("usage rc=%d want 2", rc)
	}
}

func TestRunDirectoryEvidence(t *testing.T) {
	if rc := run([]string{t.TempDir()}); rc != 2 {
		t.Fatalf("directory evidence rc=%d want 2", rc)
	}
	if rc := run(nil); rc != 2 {
		t.Fatalf("no args rc=%d want 2", rc)
	}
}
