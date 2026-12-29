package dash

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Scenario: Given an authoritative writer earned applied=true, When another
// armed process whose evidence gate has not passed yet (evidence_* reason,
// e.g. its ledger path is unconfigured) syncs applied=false, Then the earned
// marker must survive byte-identical. Only rollback_disabled and
// post_cutover_freshness_* may clear an applied marker.
func TestSyncDBReadAppliedMarkerEvidenceFailDoesNotClobber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dash-db-read-applied.json")
	if err := syncDBReadAppliedMarker(path, true, "enabled_evidence_30f_1800s", time.UnixMilli(1700000000000)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before, _ := os.ReadFile(path)
	for _, reason := range []string{"evidence_ledger_unconfigured", "evidence_ledger_missing", "evidence_frame_stale"} {
		if err := syncDBReadAppliedMarker(path, false, reason, time.UnixMilli(1700000060000)); err != nil {
			t.Fatalf("%s sync: %v", reason, err)
		}
		after, _ := os.ReadFile(path)
		if string(after) != string(before) {
			t.Fatalf("%s clobbered marker:\nbefore=%s\nafter =%s", reason, before, after)
		}
	}
	// Authoritative clears still work.
	if err := syncDBReadAppliedMarker(path, false, "post_cutover_freshness_stale", time.UnixMilli(1700000120000)); err != nil {
		t.Fatalf("freshness sync: %v", err)
	}
	marker, err := readDBReadAppliedMarker(path)
	if err != nil || marker.Applied {
		t.Fatalf("marker=%+v err=%v, want applied=false", marker, err)
	}
}
