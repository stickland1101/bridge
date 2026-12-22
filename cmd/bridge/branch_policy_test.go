package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

type policyJSON struct {
	Now      int64                        `json:"now"`
	Remote   string                       `json:"remote"`
	Classes  []branchcleanup.NameClass    `json:"classes"`
	Policy   []branchcleanup.SLARuleEntry `json:"policy"`
	Summary  branchcleanup.SLASummary     `json:"summary"`
	Branches []struct {
		Branch     string                  `json:"branch"`
		Class      branchcleanup.NameClass `json:"class"`
		NamingOK   bool                    `json:"naming_ok"`
		HasAge     bool                    `json:"has_age"`
		AgeSeconds int64                   `json:"age_seconds"`
		Status     branchcleanup.SLAState  `json:"sla_status"`
		Action     string                  `json:"action"`
		Reason     string                  `json:"reason"`
	} `json:"branches"`
	Error string `json:"error"`
}

func writePolicyInventory(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "inventory.tsv")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBranchPolicyCLIUsageErrors(t *testing.T) {
	cases := [][]string{
		{"policy", "extra"},
		{"policy", "-now", "not-a-time", "-branch", "fix/x"},
		{"policy", "-branch", "bad..name"},
	}
	for _, args := range cases {
		var out, errb bytes.Buffer
		if code := branchMain(args, &out, &errb); code != 1 && code != 2 {
			t.Fatalf("args=%v code=%d want 1/2 stdout=%q stderr=%q", args, code, out.String(), errb.String())
		}
	}
}

func TestBranchPolicyCLIInventoryOnlyJSON(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	inv := writePolicyInventory(t,
		"# branch\tlast-commit-unix",
		"fix/warn\t"+itoa(now.Add(-8*24*time.Hour).Unix()),
		"fix/breach\t"+itoa(now.Add(-20*24*time.Hour).Unix()),
		"beta\t"+itoa(now.Add(-999*24*time.Hour).Unix()),
		"wip/ckpt\t"+itoa(now.Add(-48*time.Hour).Unix()),
		"release/x\t"+itoa(now.Add(-8*24*time.Hour).Unix()),
		"fix/no-time",
	)
	var out, errb bytes.Buffer
	code := branchMain([]string{
		"policy", "-dir", "/nonexistent", "-inventory", inv,
		"-branch", "fix/warn,fix/breach,beta,wip/ckpt,release/x,fix/no-time",
		"-now", itoa(now.Unix()), "-json",
	}, &out, &errb)
	if code != 3 {
		t.Fatalf("code=%d want 3 (breach+unknown) stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	var body policyJSON
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body.Now != now.Unix() || len(body.Branches) != 6 || len(body.Policy) != len(branchcleanup.NameClasses()) {
		t.Fatalf("unexpected body shape: %+v", body)
	}
	want := map[string]branchcleanup.SLAState{
		"fix/warn": branchcleanup.SLAWarn, "fix/breach": branchcleanup.SLABreach,
		"beta": branchcleanup.SLAExempt, "wip/ckpt": branchcleanup.SLAWarn,
		"release/x": branchcleanup.SLAWarn, "fix/no-time": branchcleanup.SLAUnknown,
	}
	for _, b := range body.Branches {
		if b.Status != want[b.Branch] {
			t.Fatalf("%s status=%s want %s (%+v)", b.Branch, b.Status, want[b.Branch], b)
		}
		if b.Branch == "release/x" && b.NamingOK {
			t.Fatalf("release/x must be a naming violation: %+v", b)
		}
		if b.Branch == "fix/no-time" && (b.HasAge || b.Reason == "") {
			t.Fatalf("missing timestamp must stay unknown with a reason: %+v", b)
		}
	}
	w := body.Summary
	if w.Total != 6 || w.Exempt != 1 || w.Warn != 3 || w.Breach != 1 || w.Unknown != 1 || w.NamingViolations != 1 {
		t.Fatalf("summary=%+v", w)
	}
}

func TestBranchPolicyCLIWarnIsNotABreach(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	inv := writePolicyInventory(t, "fix/warn\t"+itoa(now.Add(-8*24*time.Hour).Unix()), "beta\t"+itoa(now.Unix()))
	var out, errb bytes.Buffer
	code := branchMain([]string{"policy", "-inventory", inv, "-branch", "fix/warn,beta", "-now", itoa(now.Unix()), "-json"}, &out, &errb)
	if code != 0 {
		t.Fatalf("warn/exempt must exit 0, got %d stdout=%s stderr=%s", code, out.String(), errb.String())
	}
}

func TestBranchPolicyCLIUnknownAndMissingAreNotPass(t *testing.T) {
	inv := writePolicyInventory(t, "fix/no-time")
	var out, errb bytes.Buffer
	code := branchMain([]string{"policy", "-inventory", inv, "-branch", "fix/no-time", "-now", "1800000000", "-json"}, &out, &errb)
	if code != 3 {
		t.Fatalf("unknown must exit 3 (not pass), got %d stdout=%s stderr=%s", code, out.String(), errb.String())
	}
}

func TestBranchPolicyCLIInvalidInventoryFailsClosed(t *testing.T) {
	for _, line := range []string{"fix/x\tnot-a-number", "bad..name\t1800000000", "fix/x\t-5"} {
		inv := writePolicyInventory(t, line)
		var out, errb bytes.Buffer
		code := branchMain([]string{"policy", "-inventory", inv, "-branch", "fix/x", "-now", "1800000000", "-json"}, &out, &errb)
		if code != 1 {
			t.Fatalf("line=%q code=%d want 1 stdout=%s stderr=%s", line, code, out.String(), errb.String())
		}
		var body policyJSON
		if err := json.Unmarshal(out.Bytes(), &body); err != nil || body.Error == "" {
			t.Fatalf("line=%q error JSON missing: err=%v body=%+v", line, err, body)
		}
	}
}

func TestBranchPolicyCLIClockFormatsAgree(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	inv := writePolicyInventory(t, "fix/x\t"+itoa(now.Add(-8*24*time.Hour).Unix()))
	run := func(clock string) string {
		var out, errb bytes.Buffer
		if code := branchMain([]string{"policy", "-inventory", inv, "-branch", "fix/x", "-now", clock, "-json"}, &out, &errb); code != 0 {
			t.Fatalf("clock=%q code=%d stderr=%s", clock, code, errb.String())
		}
		return out.String()
	}
	if a, b := run(itoa(now.Unix())), run(now.Format(time.RFC3339)); a != b {
		t.Fatalf("unix and RFC3339 clocks disagree:\n%s\n%s", a, b)
	}
}

func TestBranchPolicyCLIRealGitRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	for _, d := range []string{remote, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGitPrecheckCLI(t, remote, "init", "--bare", "-q")
	runGitPrecheckCLI(t, work, "init", "-q")
	runGitPrecheckCLI(t, work, "config", "user.name", "policy-cli")
	runGitPrecheckCLI(t, work, "config", "user.email", "policy-cli@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitPrecheckCLI(t, work, "add", "base.txt")
	runGitPrecheckCLI(t, work, "commit", "-q", "-m", "base")
	runGitPrecheckCLI(t, work, "branch", "-M", "beta")
	runGitPrecheckCLI(t, work, "remote", "add", "origin", remote)
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "beta")
	runGitPrecheckCLI(t, work, "checkout", "-q", "-b", "fix/topic")
	runGitPrecheckCLI(t, work, "commit", "-q", "--allow-empty", "-m", "topic")
	runGitPrecheckCLI(t, work, "push", "-q", "origin", "fix/topic")

	var out, errb bytes.Buffer
	now := time.Now().Add(time.Hour).Unix()
	code := branchMain([]string{"policy", "-dir", work, "-remote", "origin", "-now", itoa(now), "-json"}, &out, &errb)
	if code != 0 {
		t.Fatalf("fresh branches must pass, code=%d stdout=%s stderr=%s", code, out.String(), errb.String())
	}
	var body policyJSON
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if len(body.Branches) != 2 {
		t.Fatalf("want beta + fix/topic, got %+v", body.Branches)
	}
	for _, b := range body.Branches {
		if b.Branch == "beta" && b.Status != branchcleanup.SLAExempt {
			t.Fatalf("beta must be exempt: %+v", b)
		}
		if b.Branch == "fix/topic" && (b.Status != branchcleanup.SLAOK || !b.HasAge) {
			t.Fatalf("fresh fix/topic must be ok with age: %+v", b)
		}
	}
}

func TestBranchPolicyCLIHumanOutput(t *testing.T) {
	inv := writePolicyInventory(t, "fix/x\t1800000000")
	var out, errb bytes.Buffer
	code := branchMain([]string{"policy", "-inventory", inv, "-branch", "fix/x", "-now", "1800000000"}, &out, &errb)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"branch: fix/x", "class=fix", "sla=ok", "summary:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
