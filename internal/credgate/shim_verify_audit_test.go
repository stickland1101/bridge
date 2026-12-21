package credgate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/credtools"
)

// Audit-true-verify: refreshLeaseLocked set ShimsOK=true as soon as FindTool
// returned any non-empty path. A stale/mismatched generated shim must fail
// closed instead of marking the lane refreshed.
func TestRefreshShimContentMismatchFailsClosed(t *testing.T) {
	g, host, _ := newFakeGate(t, "missing")
	dir := t.TempDir()
	oldBridge := filepath.Join(dir, "old-bridge")
	if err := os.WriteFile(oldBridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, credtools.HelperName)
	lease := filepath.Join(dir, credtools.LeaseName)
	if err := os.WriteFile(helper, []byte(credtools.ShimContent(oldBridge, "cred git-helper")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lease, []byte(credtools.ShimContent(oldBridge, "cred lease")), 0o755); err != nil {
		t.Fatal(err)
	}
	host.tools[credtools.HelperName] = helper
	host.tools[credtools.LeaseName] = lease
	g.cfg.GitConfigPaths = []string{tmpGitconfig(t)}
	audit, err := g.RefreshLocal(context.Background())
	if err == nil {
		t.Fatalf("stale shim reported refreshed OK: audit=%+v", audit)
	}
	if audit.ShimsOK || audit.Reason != "shim_content_mismatch" {
		t.Fatalf("mismatch audit wrong: %+v err=%v", audit, err)
	}
}

func TestRefreshValidGeneratedShimsPass(t *testing.T) {
	g, host, _ := newFakeGate(t, "missing")
	dir := t.TempDir()
	bridge := filepath.Join(dir, "bridge")
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.cfg.BridgePath = bridge
	helper := filepath.Join(dir, credtools.HelperName)
	lease := filepath.Join(dir, credtools.LeaseName)
	if err := os.WriteFile(helper, []byte(credtools.ShimContent(bridge, "cred git-helper")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lease, []byte(credtools.ShimContent(bridge, "cred lease")), 0o755); err != nil {
		t.Fatal(err)
	}
	host.tools[credtools.HelperName] = helper
	host.tools[credtools.LeaseName] = lease
	g.cfg.GitConfigPaths = []string{tmpGitconfig(t)}
	audit, err := g.RefreshLocal(context.Background())
	if err != nil || !audit.ShimsOK {
		t.Fatalf("valid shims rejected: audit=%+v err=%v", audit, err)
	}
}
