package main

// S6 regression (plan-bb4cd5cb回红 run 52546225751): internal/smallfam
// TestDecouple5Batch1PackagesMerged failed deterministically because
// internal/sessionguard still existed after its guard was merged into
// internal/session (guard.go there is semantically identical), and
// cmd/audit-redact still imported the leftover package. Then: the leftover
// package is gone, audit-redact imports internal/session (not
// sessionguard), and session.Redact still redacts credential values.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/session"
)

func TestSessionguardMergedIntoSession(t *testing.T) {
	if _, err := os.Stat(filepath.Join("..", "..", "internal", "sessionguard")); !os.IsNotExist(err) {
		t.Errorf("internal/sessionguard still exists, want merged into internal/session")
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "internal/sessionguard") {
		t.Errorf("cmd/audit-redact still imports internal/sessionguard")
	}
	if !strings.Contains(string(src), `"github.com/stickland1101/bridge/internal/session"`) {
		t.Errorf("cmd/audit-redact does not import internal/session")
	}
	if out := session.Redact("token=abc123"); strings.Contains(out, "abc123") {
		t.Errorf("session.Redact leaked credential value: %s", out)
	}
}
