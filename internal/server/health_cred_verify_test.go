package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/credtools"
)

// Audit-true-verify: /v1/health advertised cred_helper/cred_lease from
// FindTool()!= "" (existence only). A stale generated shim on PATH must report
// false; valid generated shims pointing at an executable bridge report true.
func TestHealthCredFieldsReadShimContent(t *testing.T) {
	readHealth := func(t *testing.T, pathDir string) map[string]any {
		t.Helper()
		t.Setenv("PATH", pathDir)
		srv := New(Config{Token: "0123456789abcdef0123456789abcdef", MaxJobs: 1, BridgeVersion: "vtest"})
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		resp, err := http.Get(ts.URL + "/v1/health")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	t.Run("stale shim is false", func(t *testing.T) {
		dir := t.TempDir()
		old := filepath.Join(dir, "old-bridge")
		if err := os.WriteFile(old, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, credtools.HelperName), []byte(credtools.ShimContent(filepath.Join(dir, "missing-bridge"), "cred git-helper")), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, credtools.LeaseName), []byte(credtools.ShimContent(filepath.Join(dir, "missing-bridge"), "cred lease")), 0o755); err != nil {
			t.Fatal(err)
		}
		m := readHealth(t, dir)
		if m["cred_helper"] == true || m["cred_lease"] == true {
			t.Fatalf("stale shims advertised ready: helper=%v lease=%v", m["cred_helper"], m["cred_lease"])
		}
		if m["ok"] != false {
			t.Fatalf("deployed executor with stale shims reported ok=%v (fake OK)", m["ok"])
		}
		if m["cred_status"] != "missing_or_stale" {
			t.Fatalf("cred_status = %v, want missing_or_stale", m["cred_status"])
		}
		assertHealthProvenance(t, m)
	})

	t.Run("valid shim is true", func(t *testing.T) {
		dir := t.TempDir()
		bridge := filepath.Join(dir, "bridge")
		if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, credtools.HelperName), []byte(credtools.ShimContent(bridge, "cred git-helper")), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, credtools.LeaseName), []byte(credtools.ShimContent(bridge, "cred lease")), 0o755); err != nil {
			t.Fatal(err)
		}
		m := readHealth(t, dir)
		if m["cred_helper"] != true || m["cred_lease"] != true {
			t.Fatalf("valid shims not advertised: helper=%v lease=%v", m["cred_helper"], m["cred_lease"])
		}
		if m["ok"] != true || m["cred_status"] != "ok" {
			t.Fatalf("valid shims not ready: ok=%v status=%v detail=%v", m["ok"], m["cred_status"], m["cred_detail"])
		}
		if m["cred_checked_at"] == nil || m["cred_checked_at_ms"] == nil || m["cred_data_source"] != "read_file+stat" {
			t.Fatalf("cred provenance missing: %v", m)
		}
		assertHealthProvenance(t, m)
	})
}

// assertHealthProvenance checks the health envelope tells readers how and when
// the answer was produced so a stale/liveness-only OK cannot pass as fresh.
func assertHealthProvenance(t *testing.T, m map[string]any) {
	t.Helper()
	if m["data_source"] != "live_probe" {
		t.Fatalf("data_source = %v, want live_probe", m["data_source"])
	}
	for _, k := range []string{"checked_at", "checked_at_ms", "age_s", "fresh_for_s"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("health missing provenance field %q", k)
		}
	}
	if m["fresh_for_s"] != float64(30) {
		t.Fatalf("fresh_for_s = %v, want 30", m["fresh_for_s"])
	}
}
