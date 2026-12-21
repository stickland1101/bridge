package a2a_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/stickland1101/bridge/test/a2a/harness"
)

// TestRotationResume covers acceptance item 2: rotate the lease, continue on a
// new server with the same contextId, verify the restored manifest before
// extending it, and prove both turns' patches reproduce the final state.
func TestRotationResume(t *testing.T) {
	base := t.TempDir()
	ws1 := newWorkspace(t, base, "lease-1")

	srv1 := startStub(t, base)
	client1 := dial(t, srv1)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	contextID := "ctx-rotation-golden-1"
	msg1 := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("turn one"))
	msg1.ContextID = contextID
	task1 := sendTask(t, ctx, client1, msg1,
		goldenMeta(ws1, expectedFile, testFileFind, testFileReplace, testCmd, false))
	if task1.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("turn1 state = %s, want COMPLETED", task1.Status.State)
	}
	result1, manifest1, patch1 := decodeGolden(t, task1)
	if v := harness.VerifyGolden(harness.Opts{PristineDir: fixtureDir(t), TestCmd: testCmd, ExpectedFile: expectedFile}, result1, manifest1, patch1); !v.OK {
		logVerdict(t, v)
		t.Fatal("turn1 verdict failed")
	}

	// Rotate: the new lease restores the workspace, including .a2a/manifest.json.
	ws2 := filepath.Join(base, "lease-2")
	if err := copyTree(ws1, ws2); err != nil {
		t.Fatalf("restore workspace: %v", err)
	}

	srv2 := startStub(t, base)
	client2 := dial(t, srv2)

	msg2 := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("turn two on the new lease"))
	msg2.ContextID = contextID
	task2 := sendTask(t, ctx, client2, msg2,
		goldenMeta(ws2, notesFile, notesFind, notesReplace, testCmd, false))
	if task2.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("turn2 state = %s, want COMPLETED (msg=%v)", task2.Status.State, task2.Status.Message)
	}
	if task2.ContextID != contextID {
		t.Errorf("turn2 contextId = %q, want %q", task2.ContextID, contextID)
	}

	result2, manifest2, patch2 := decodeGolden(t, task2)
	if !result2.Resumed {
		t.Error("turn2 did not report resuming from a prior manifest")
	}
	if !result2.PriorManifestPresent || !result2.PriorManifestIntact {
		t.Errorf("prior manifest not intact: present=%v intact=%v missing=%v",
			result2.PriorManifestPresent, result2.PriorManifestIntact, result2.PriorMissing)
	}
	if len(manifest2.Files) != 2 {
		t.Errorf("manifest2 has %d files, want 2: %v", len(manifest2.Files), manifest2.Files)
	}

	hash1 := entryHash(t, manifest1, expectedFile)
	hash2 := entryHash(t, manifest2, expectedFile)
	if hash1 == "" || hash1 != hash2 {
		t.Errorf("prior file hash not preserved across rotation: %s -> %s", hash1, hash2)
	}

	// Replay both turns onto a pristine tree: the final state must match the
	// restored manifest and the tests must pass.
	final := applyPatches(t, patch1, patch2)
	for _, e := range manifest2.Files {
		got := hashOf(t, filepath.Join(final, filepath.FromSlash(e.Path)))
		if got != e.SHA256 {
			t.Errorf("final hash mismatch for %s: got %s want %s", e.Path, shortHash(got), shortHash(e.SHA256))
		}
	}
	if !fileContains(t, filepath.Join(final, expectedFile), testFileReplace) {
		t.Error("replayed calc.go is missing the turn1 edit")
	}
	if !fileContains(t, filepath.Join(final, notesFile), notesReplace) {
		t.Error("replayed notes.md is missing the turn2 edit")
	}
	if out, err := runGitApplyTestCmd(final); err != nil {
		t.Errorf("tests failed on replayed tree: %v\n%s", err, out)
	}
}

func runGitApplyTestCmd(dir string) (string, error) {
	cmd := execCommand("sh", "-c", testCmd)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func entryHash(t *testing.T, m *harness.Manifest, path string) string {
	t.Helper()
	for _, e := range m.Files {
		if e.Path == path {
			return e.SHA256
		}
	}
	t.Fatalf("manifest has no entry for %s", path)
	return ""
}

func hashOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func shortHash(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func fileContains(t *testing.T, path, want string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(data), want)
}
