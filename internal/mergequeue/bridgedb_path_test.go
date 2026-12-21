package mergequeue

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance-first red test: the merge queue must no longer open or create the
// legacy lane-queue.db path. It must refuse it before touching the filesystem.
func TestOpenRejectsLegacyLaneQueueDBPath(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "lane-queue.db")
	_, err := Open(legacy)
	if err == nil {
		t.Fatalf("Open(%q) succeeded; legacy lane-queue.db must be rejected", legacy)
	}
	if !errors.Is(err, ErrLegacyDBPath) {
		t.Fatalf("Open(%q) err=%v; want ErrLegacyDBPath", legacy, err)
	}
	if !strings.Contains(err.Error(), "lane-queue.db") {
		t.Fatalf("Open(%q) err=%v; must name the rejected legacy DB path", legacy, err)
	}
	if _, statErr := os.Stat(legacy); !os.IsNotExist(statErr) {
		t.Fatalf("legacy path was created despite refusal (stat err=%v)", statErr)
	}
}

// The default path is the unified bridge.db (BRIDGE_DB), never lane-queue.db
// and never the legacy BRIDGE_LANE_QUEUE override.
func TestDefaultPathUsesUnifiedBridgeDB(t *testing.T) {
	dir := t.TempDir()
	unified := filepath.Join(dir, "bridge.db")
	legacy := filepath.Join(dir, "lane-queue.db")
	t.Setenv("BRIDGE_DB", unified)
	t.Setenv("BRIDGE_STATE_DIR", "")
	t.Setenv("BRIDGE_MERGE_QUEUE_DB", filepath.Join(dir, "separate-queue.db"))
	t.Setenv("BRIDGE_LANE_QUEUE", legacy)
	if got := DefaultPath(); got != unified {
		t.Fatalf("DefaultPath()=%q want unified BRIDGE_DB %q", got, unified)
	}
}
