package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeQCLIRefusesLegacyPathBeforeFilesystem(t *testing.T) {
	dir := t.TempDir()
	legacyDir := filepath.Join(dir, "legacy")
	legacy := filepath.Join(legacyDir, "lane-queue.db")
	var out, errBuf bytes.Buffer
	rc := mergeqMain([]string{"status", "-db", legacy, "-repo", "r", "-json"}, &out, &errBuf)
	if rc == 0 {
		t.Fatalf("mergeq accepted legacy path: stdout=%q", out.String())
	}
	if !strings.Contains(errBuf.String(), "lane-queue.db") {
		t.Fatalf("legacy refusal did not name lane-queue.db: %q", errBuf.String())
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy refusal touched filesystem: stat err=%v", err)
	}
}

func TestMergeQCLIDefaultUsesBridgeDBNotLegacyEnv(t *testing.T) {
	dir := t.TempDir()
	unified := filepath.Join(dir, "bridge.db")
	legacy := filepath.Join(dir, "lane-queue.db")
	t.Setenv("BRIDGE_DB", unified)
	t.Setenv("BRIDGE_STATE_DIR", "")
	t.Setenv("BRIDGE_MERGE_QUEUE_DB", filepath.Join(dir, "separate-queue.db"))
	t.Setenv("BRIDGE_LANE_QUEUE", legacy)
	var out, errBuf bytes.Buffer
	if rc := mergeqMain([]string{"status", "-repo", "r", "-json"}, &out, &errBuf); rc != 0 {
		t.Fatalf("mergeq status default rc=%d stderr=%q", rc, errBuf.String())
	}
	if _, err := os.Stat(unified); err != nil {
		t.Fatalf("default mergeq did not use BRIDGE_DB %s: %v", unified, err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("default mergeq touched legacy lane-queue.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "separate-queue.db")); !os.IsNotExist(err) {
		t.Fatalf("default mergeq honored legacy BRIDGE_MERGE_QUEUE_DB: %v", err)
	}
}
