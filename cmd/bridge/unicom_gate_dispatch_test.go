package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S1 happy: full probe JSON -> unicom_enable_ok=true rc0.
func TestUnicomGateDispatchHappy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "probe.json")
	body := `{"os":"windows","arch":"amd64","env":"native","shell_ok":true,"paths_ok":true,"process_ok":true,"service_ok":true,"whitelist_ok":true,"canary_ok":true,"owner":"ops","handle":"h","deadline_unix":2000,"now_unix":1000}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rc := runUnicomGate([]string{"--input", p}, &out)
	if rc != 0 || !strings.Contains(out.String(), "unicom_enable_ok=true") {
		t.Fatalf("rc=%d out=%s", rc, out.String())
	}
}

// S2 boundary + S4 wiring: no args = empty probe (disabled state)
// -> unicom_enable_ok=false rc1, never enables by default.
func TestUnicomGateDispatchEmptyProbeDisabled(t *testing.T) {
	var out bytes.Buffer
	rc := runUnicomGate(nil, &out)
	if rc != 1 || !strings.Contains(out.String(), "unicom_enable_ok=false") {
		t.Fatalf("rc=%d out=%s", rc, out.String())
	}
}

// S3 error: unreadable / malformed input and unknown flags -> rc2.
func TestUnicomGateDispatchErrors(t *testing.T) {
	var out bytes.Buffer
	if rc := runUnicomGate([]string{"--input", filepath.Join(t.TempDir(), "nope.json")}, &out); rc != 2 {
		t.Fatalf("missing file rc=%d", rc)
	}
	p := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := runUnicomGate([]string{"--input", p}, &out); rc != 2 {
		t.Fatalf("bad json rc=%d", rc)
	}
	if rc := runUnicomGate([]string{"--bogus"}, &out); rc != 2 {
		t.Fatalf("unknown flag rc=%d", rc)
	}
	if rc := runUnicomGate([]string{"--input"}, &out); rc != 2 {
		t.Fatalf("dangling --input rc=%d", rc)
	}
}

// S5 regression: non-Windows probe stays blocked with named blocker.
func TestUnicomGateDispatchNonWindowsBlocked(t *testing.T) {
	p := filepath.Join(t.TempDir(), "probe.json")
	body := `{"os":"linux","arch":"amd64","env":"native","shell_ok":true,"paths_ok":true,"process_ok":true,"service_ok":true,"whitelist_ok":true,"canary_ok":true,"owner":"ops","handle":"h","deadline_unix":2000,"now_unix":1000}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rc := runUnicomGate([]string{"--input", p}, &out)
	if rc != 1 || !strings.Contains(out.String(), "unicom_enable_ok=false") ||
		!strings.Contains(out.String(), "os_not_windows") {
		t.Fatalf("rc=%d out=%s", rc, out.String())
	}
}
