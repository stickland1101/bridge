package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/artifact"
)

// Scenario table (plan-df391f85 caller wiring, then_hash 460e4961):
// dry-run ready (source==embedded)      -> ready_to_delete, file kept, ensure not called
// apply ready                           -> ready_to_delete, file removed, backup kept, ensure called
// keep (source==override old sha)       -> keep_override, file kept even with apply
// unknown source sha                    -> unknown, file kept even with apply
// no override file                      -> no_override, no error
// invalid override JSON                 -> unknown + error, file kept
// apply ready but ensureVerify fails    -> error, override restored

func writeOverrideExitFixture(t *testing.T) (path, embeddedSHA, oldSHA string) {
	t.Helper()
	emb, err := artifact.DefaultAgents()
	if err != nil {
		t.Fatalf("embedded manifest: %v", err)
	}
	override := *emb
	override.Artifacts = append([]artifact.Spec(nil), emb.Artifacts...)
	for i := range override.Artifacts {
		if override.Artifacts[i].Name != artifact.OverrideArtifactName {
			continue
		}
		embeddedSHA = override.Artifacts[i].SHA256
		flip := byte('0')
		if embeddedSHA[0] == '0' {
			flip = '1'
		}
		oldSHA = string(flip) + embeddedSHA[1:]
		override.Artifacts[i].SHA256 = oldSHA
	}
	if embeddedSHA == "" || oldSHA == "" || oldSHA == embeddedSHA {
		t.Fatalf("embedded %s spec missing/invalid sha %q", artifact.OverrideArtifactName, embeddedSHA)
	}
	raw, err := json.Marshal(override)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "artifacts.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, embeddedSHA, oldSHA
}

func TestRunArtifactOverrideExitDryRunReadyKeepsFile(t *testing.T) {
	path, embeddedSHA, _ := writeOverrideExitFixture(t)
	called := false
	v, err := runArtifactOverrideExit(path, embeddedSHA, false, func() error { called = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if v.State != artifact.OverrideReadyToDelete || !v.CanDelete {
		t.Fatalf("verdict=%+v want ready_to_delete can_delete", v)
	}
	if called {
		t.Fatal("dry-run must not call ensureVerify")
	}
	if v.BackupPath != "" {
		t.Fatalf("dry-run must not create backup, got %q", v.BackupPath)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dry-run must keep override file: %v", err)
	}
}

func TestRunArtifactOverrideExitApplyReadyDeletesAndBacksUp(t *testing.T) {
	path, embeddedSHA, oldSHA := writeOverrideExitFixture(t)
	called := false
	v, err := runArtifactOverrideExit(path, embeddedSHA, true, func() error { called = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if v.State != artifact.OverrideReadyToDelete || !called {
		t.Fatalf("verdict=%+v ensureCalled=%v want ready + ensure called", v, called)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("apply ready must remove override, stat err=%v", err)
	}
	if v.BackupPath == "" {
		t.Fatal("apply ready must report backup path")
	}
	raw, err := os.ReadFile(v.BackupPath)
	if err != nil {
		t.Fatalf("backup must exist: %v", err)
	}
	if !strings.Contains(string(raw), oldSHA) {
		t.Fatal("backup must retain original override content")
	}
}

func TestRunArtifactOverrideExitKeepDoesNotTouch(t *testing.T) {
	path, _, oldSHA := writeOverrideExitFixture(t)
	called := false
	v, err := runArtifactOverrideExit(path, oldSHA, true, func() error { called = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if v.State != artifact.OverrideKeep || v.CanDelete || called {
		t.Fatalf("verdict=%+v ensureCalled=%v want keep_override untouched", v, called)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("keep must retain override file: %v", err)
	}
}

func TestRunArtifactOverrideExitUnknownSourceDoesNotTouch(t *testing.T) {
	path, _, _ := writeOverrideExitFixture(t)
	for _, source := range []string{"", "not-a-sha"} {
		called := false
		v, err := runArtifactOverrideExit(path, source, true, func() error { called = true; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if v.State != artifact.OverrideUnknown || v.CanDelete || called {
			t.Fatalf("source=%q verdict=%+v ensureCalled=%v want unknown untouched", source, v, called)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unknown source must retain override file: %v", err)
		}
	}
}

func TestRunArtifactOverrideExitMissingAndInvalid(t *testing.T) {
	dir := t.TempDir()
	called := false
	v, err := runArtifactOverrideExit(filepath.Join(dir, "artifacts.json"), strings.Repeat("a", 64), true,
		func() error { called = true; return nil })
	if err != nil || v.State != artifact.OverrideNone || called {
		t.Fatalf("missing: verdict=%+v err=%v ensureCalled=%v want no_override", v, err, called)
	}

	path := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err = runArtifactOverrideExit(path, strings.Repeat("a", 64), false, nil)
	if err == nil || v.State != artifact.OverrideUnknown {
		t.Fatalf("invalid: verdict=%+v err=%v want unknown + error", v, err)
	}
	if _, serr := os.Stat(path); serr != nil {
		t.Fatalf("invalid override must be kept: %v", serr)
	}
}

func TestRunArtifactOverrideExitEnsureFailureRollsBack(t *testing.T) {
	path, embeddedSHA, _ := writeOverrideExitFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := runArtifactOverrideExit(path, embeddedSHA, true, func() error {
		return errors.New("ensure boom")
	})
	if err == nil || !strings.Contains(err.Error(), "ensure boom") {
		t.Fatalf("verdict=%+v err=%v want ensure failure surfaced", v, err)
	}
	after, rerr := os.ReadFile(path)
	if rerr != nil || string(after) != string(before) {
		t.Fatalf("rollback must restore override: err=%v equal=%v", rerr, string(after) == string(before))
	}
}

func TestParseOverrideExitArgs(t *testing.T) {
	t.Setenv("BRIDGE_ARTIFACTS", "/tmp/override-exit/artifacts.json")
	sha := strings.Repeat("b", 64)
	opts, err := parseOverrideExitArgs([]string{"-source-sha256", sha})
	if err != nil {
		t.Fatal(err)
	}
	if opts.SourceSHA != sha || opts.Apply || opts.JSON || opts.ManifestPath != "/tmp/override-exit/artifacts.json" {
		t.Fatalf("defaults opts=%+v want dry-run, text, DefaultManifestPath", opts)
	}
	opts, err = parseOverrideExitArgs([]string{"-source-sha256", sha, "-apply", "-json", "-manifest", "/x/y.json"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Apply || !opts.JSON || opts.ManifestPath != "/x/y.json" {
		t.Fatalf("explicit opts=%+v want apply+json+manifest", opts)
	}
	if _, err := parseOverrideExitArgs(nil); err == nil {
		t.Fatal("missing -source-sha256 must error")
	}
	if _, err := parseOverrideExitArgs([]string{"-source-sha256", "  "}); err == nil {
		t.Fatal("blank -source-sha256 must error")
	}
	if _, err := parseOverrideExitArgs([]string{"-nope"}); err == nil {
		t.Fatal("unknown flag must error")
	}
}

func TestFormatOverrideExitVerdict(t *testing.T) {
	v := artifact.OverrideExitVerdict{
		State: artifact.OverrideReadyToDelete, CanDelete: true,
		Reasons: []string{"source matches embedded"}, BackupPath: "/x/artifacts.json.bak",
	}
	text, err := formatOverrideExitVerdict(v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ready_to_delete", "can_delete=true", "apply=false", "/x/artifacts.json.bak", "source matches embedded"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text %q missing %q", text, want)
		}
	}
	js, err := formatOverrideExitVerdict(v, true, true)
	if err != nil {
		t.Fatal(err)
	}
	var decoded artifact.OverrideExitVerdict
	if err := json.Unmarshal([]byte(js), &decoded); err != nil {
		t.Fatalf("json output must decode: %v (%s)", err, js)
	}
	if decoded.State != v.State || !decoded.CanDelete || decoded.BackupPath != v.BackupPath {
		t.Fatalf("decoded=%+v want %+v", decoded, v)
	}
}

func TestVerifyEmbeddedOverrideArtifact(t *testing.T) {
	if err := verifyEmbeddedOverrideArtifact(); err != nil {
		t.Fatalf("embedded manifest must carry %s spec: %v", artifact.OverrideArtifactName, err)
	}
}

func TestVerifyOverrideArtifactSpec(t *testing.T) {
	sha := strings.Repeat("c", 64)
	if err := verifyOverrideArtifactSpec(nil); err == nil {
		t.Fatal("nil manifest must error")
	}
	onlyOther := &artifact.Manifest{Artifacts: []artifact.Spec{{Name: "other", SHA256: sha}}}
	if err := verifyOverrideArtifactSpec(onlyOther); err == nil {
		t.Fatal("manifest without pi-acp-pkg must error even if other specs carry sha")
	}
	piNoSHA := &artifact.Manifest{Artifacts: []artifact.Spec{
		{Name: artifact.OverrideArtifactName, SHA256: ""},
		{Name: "other", SHA256: sha},
	}}
	if err := verifyOverrideArtifactSpec(piNoSHA); err == nil {
		t.Fatal("pi-acp-pkg without sha must error")
	}
	piOK := &artifact.Manifest{Artifacts: []artifact.Spec{
		{Name: "other", SHA256: ""},
		{Name: artifact.OverrideArtifactName, SHA256: sha},
	}}
	if err := verifyOverrideArtifactSpec(piOK); err != nil {
		t.Fatalf("pi-acp-pkg with sha must pass: %v", err)
	}
}

func TestRunOverrideExitCLI(t *testing.T) {
	path, embeddedSHA, _ := writeOverrideExitFixture(t)
	var stdout, stderr bytes.Buffer
	code := runOverrideExitCLI([]string{"-source-sha256", embeddedSHA, "-manifest", path}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "ready_to_delete") || !strings.Contains(stdout.String(), "apply=false") {
		t.Fatalf("dry-run code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("CLI dry-run must keep override: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := runOverrideExitCLI(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "-source-sha256") {
		t.Fatalf("missing source code=%d stderr=%q want 2 + usage", code, stderr.String())
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runOverrideExitCLI([]string{"-source-sha256", embeddedSHA, "-manifest", bad, "-json"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), `"state": "unknown"`) || stderr.Len() == 0 {
		t.Fatalf("invalid code=%d stdout=%q stderr=%q want 1 + unknown json", code, stdout.String(), stderr.String())
	}
}
