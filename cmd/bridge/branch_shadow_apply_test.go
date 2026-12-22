package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

type shadowApplyCLIResult struct {
	branchdelete.ShadowApplyDecision
	AppliedMetrics int `json:"applied_metrics"`
}

func runShadowApplyCLI(t *testing.T, args ...string) (int, shadowApplyCLIResult, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rc := branchMain(append([]string{"shadow-apply"}, args...), &stdout, &stderr)
	var got shadowApplyCLIResult
	if stdout.Len() > 0 && strings.Contains(strings.Join(args, " "), "-json") {
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("shadow-apply JSON: %v: %s", err, stdout.String())
		}
	}
	return rc, got, stdout.String(), stderr.String()
}

func TestBranchShadowApplySwitchDefaultOff(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "")
	rc, _, stdout, stderr := runShadowApplyCLI(t, "-input", filepath.Join(t.TempDir(), "never.json"))
	if rc != 4 {
		t.Fatalf("shadow-apply with switch off rc=%d want 4 stderr=%s", rc, stderr)
	}
	if !strings.Contains(stderr, branchdelete.EnvEnabled) {
		t.Fatalf("stderr does not name kill switch: %s", stderr)
	}
	if stdout != "" {
		t.Fatalf("switch off wrote stdout: %s", stdout)
	}
}

func TestBranchShadowApplyEligiblePlanWithTrueSwitchOff(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "")
	rc, got, _, stderr := runShadowApplyCLI(t, "-input", writeGateInput(t, gateCLIFixture(t)), "-json")
	if rc != 0 {
		t.Fatalf("shadow-apply rc=%d want 0 stderr=%s", rc, stderr)
	}
	if !got.Shadow || got.Execute || got.TrueSwitch || !got.Eligible || got.WouldDelete != 1 {
		t.Fatalf("unexpected apply plan: %+v", got)
	}
}

func TestBranchShadowApplyDenied403StillNeverExecutes(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "1")
	in := gateCLIFixture(t)
	in.Denied = []branchdelete.DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
	rc, got, _, stderr := runShadowApplyCLI(t, "-input", writeGateInput(t, in), "-json")
	if rc != 3 {
		t.Fatalf("denied shadow-apply rc=%d want 3 stderr=%s", rc, stderr)
	}
	if got.Execute || got.WouldDelete != 0 || len(got.Denied403) != 1 {
		t.Fatalf("denied plan wrong: %+v", got)
	}
	found := false
	for _, it := range got.Items {
		if it.Branch == "fix/merged" && it.BlockedBy == branchdelete.GateDenied403 {
			found = true
		}
	}
	if !found {
		t.Fatalf("denied branch not held by the 403 gate: %+v", got.Items)
	}
}

func TestBranchShadowApplyPersistsMetricsOnly(t *testing.T) {
	t.Setenv(branchdelete.EnvEnabled, "1")
	t.Setenv(branchdelete.EnvTrueSwitch, "")
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	input := writeGateInput(t, gateCLIFixture(t))
	rc, got, _, stderr := runShadowApplyCLI(t, "-input", input, "-db", dbPath, "-apply", "-json")
	if rc != 0 {
		t.Fatalf("shadow-apply -apply rc=%d want 0 stderr=%s", rc, stderr)
	}
	if got.AppliedMetrics == 0 {
		t.Fatalf("no metrics persisted: %+v", got)
	}
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var metrics, events, manifests int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM metrics_samples WHERE source=?`,
		branchdelete.ShadowApplyMetricSource).Scan(&metrics); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM branch_delete_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM branch_delete_manifests`).Scan(&manifests); err != nil {
		t.Fatal(err)
	}
	if metrics != got.AppliedMetrics {
		t.Fatalf("metrics=%d applied=%d", metrics, got.AppliedMetrics)
	}
	if events != 0 || manifests != 0 {
		t.Fatalf("shadow-apply wrote events=%d manifests=%d, want metrics only", events, manifests)
	}
	// Same input again is idempotent: no new metric rows.
	rc, got, _, stderr = runShadowApplyCLI(t, "-input", input, "-db", dbPath, "-apply", "-json")
	if rc != 0 || got.AppliedMetrics != 0 {
		t.Fatalf("second apply rc=%d applied=%d want rc0/0 stderr=%s", rc, got.AppliedMetrics, stderr)
	}
}
