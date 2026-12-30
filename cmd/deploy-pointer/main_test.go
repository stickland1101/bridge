package main

import (
	"bytes"
	"strings"
	"testing"
)

// Frozen scenarios: internal/deployptr/SCENARIOS.md (trunk-gate-2).
// cmd/deploy-pointer is the production caller of internal/deployptr:
// building never moves the pointer, only a gated flip / rollback does.

func runCase(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	rc := run(args, &out, &errb)
	return rc, out.String(), errb.String()
}

func TestFlipTrains(t *testing.T) {
	rc, out, _ := runCase(t, "-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A",
		"-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok", "-disk-ok")
	if rc != 0 || out != "{\"sha\":\"abc\",\"digest\":\"sha256:deadbeef\",\"train\":\"B\",\"result\":\"flipped\"}\n" {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	// B -> A, explicit mode
	rc, out, _ = runCase(t, "-mode", "flip", "-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "B",
		"-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok", "-disk-ok")
	if rc != 0 || !strings.Contains(out, "\"train\":\"A\"") || !strings.Contains(out, "\"result\":\"flipped\"") {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	// unknown/empty train starts at A
	rc, out, _ = runCase(t, "-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok", "-disk-ok")
	if rc != 0 || !strings.Contains(out, "\"train\":\"A\"") {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
}

func TestFlipGatesDenied(t *testing.T) {
	base := []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A",
		"-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok", "-disk-ok"}
	unchanged := "{\"sha\":\"old\",\"digest\":\"sha256:00\",\"train\":\"A\",\"result\":\""
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing sha", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok", "-disk-ok"}, "missing_sha"},
		{"unpinned digest", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "abc", "-digest", "latest", "-ci-ok", "-traffic-ok", "-disk-ok"}, "missing_digest_pin"},
		{"ci not ok", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "abc", "-digest", "sha256:deadbeef", "-traffic-ok", "-disk-ok"}, "ci_not_ok"},
		{"traffic", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-disk-ok"}, "traffic_budget"},
		{"disk", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "abc", "-digest", "sha256:deadbeef", "-ci-ok", "-traffic-ok"}, "disk_budget"},
		{"noop", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "old", "-digest", "sha256:00", "-ci-ok", "-traffic-ok", "-disk-ok"}, "noop_same_pointer"},
		{"gates default false", []string{"-cur-sha", "old", "-cur-digest", "sha256:00", "-cur-train", "A", "-sha", "abc", "-digest", "sha256:deadbeef"}, "ci_not_ok"},
	}
	_ = base
	for _, tc := range cases {
		rc, out, _ := runCase(t, tc.args...)
		if rc != 1 || out != unchanged+tc.want+"\"}\n" {
			t.Fatalf("%s rc=%d out=%q want result %s", tc.name, rc, out, tc.want)
		}
	}
}

func TestRollback(t *testing.T) {
	rc, out, _ := runCase(t, "-mode", "rollback",
		"-cur-sha", "new", "-cur-digest", "sha256:11", "-cur-train", "B",
		"-prev-sha", "old", "-prev-digest", "sha256:00", "-prev-train", "A")
	if rc != 0 || out != "{\"sha\":\"old\",\"digest\":\"sha256:00\",\"train\":\"A\",\"result\":\"rolled_back\"}\n" {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	// prev unpinned: unchanged, rc=1
	rc, out, _ = runCase(t, "-mode", "rollback",
		"-cur-sha", "new", "-cur-digest", "sha256:11", "-cur-train", "B",
		"-prev-sha", "old", "-prev-digest", "latest", "-prev-train", "A")
	if rc != 1 || out != "{\"sha\":\"new\",\"digest\":\"sha256:11\",\"train\":\"B\",\"result\":\"prev_not_pinned\"}\n" {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	// prev same sha: noop
	rc, out, _ = runCase(t, "-mode", "rollback",
		"-cur-sha", "new", "-cur-digest", "sha256:11", "-cur-train", "B",
		"-prev-sha", "new", "-prev-digest", "sha256:99", "-prev-train", "A")
	if rc != 1 || !strings.Contains(out, "\"result\":\"noop_same_pointer\"") ||
		!strings.Contains(out, "\"sha\":\"new\"") || !strings.Contains(out, "\"train\":\"B\"") {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
}

func TestUsageErrors(t *testing.T) {
	rc, out, errOut := runCase(t, "-mode", "sideways", "-sha", "abc")
	if rc != 2 || out != "" || !strings.Contains(errOut, "sideways") {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, _ = runCase(t, "-no-such-flag")
	if rc != 2 || out != "" {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	rc, out, errOut = runCase(t, "-mode", "")
	if rc != 2 || out != "" || errOut == "" {
		t.Fatalf("empty mode rc=%d out=%q err=%q", rc, out, errOut)
	}
}
