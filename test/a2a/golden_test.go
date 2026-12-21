package a2a_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/stickland1101/bridge/test/a2a/harness"
)

// TestGoldenTask proves the full golden path on the stub: edit a file, run the
// test command, return a patch + manifest, and let the harness verdict confirm
// the patch reproduces the declared state and the tests pass.
func TestGoldenTask(t *testing.T) {
	base := t.TempDir()
	ws := newWorkspace(t, base, "ws-golden")
	srv := startStub(t, base)
	client := dial(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("make the test pass"))
	task := sendTask(t, ctx, client, msg, goldenMeta(ws, expectedFile, testFileFind, testFileReplace, testCmd, false))

	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("task state = %s, want COMPLETED", task.Status.State)
	}
	result, manifest, patch := decodeGolden(t, task)

	if !strings.Contains(mustRead(t, filepath.Join(ws, expectedFile)), testFileReplace) {
		t.Errorf("server workspace file was not edited")
	}

	verdict := harness.VerifyGolden(harness.Opts{
		PristineDir:  fixtureDir(t),
		TestCmd:      testCmd,
		ExpectedFile: expectedFile,
	}, result, manifest, patch)
	logVerdict(t, verdict)
	if !verdict.OK {
		t.Fatalf("golden verdict failed")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}
