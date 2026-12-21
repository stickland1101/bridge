package a2a_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/stickland1101/bridge/test/a2a/harness"
	"github.com/stickland1101/bridge/test/a2a/stubserver"
)

const (
	testFileFind    = "return a - b"
	testFileReplace = "return a + b"
	testCmd         = "go test ./..."
	expectedFile    = "calc/calc.go"
	notesFind       = "status: draft"
	notesReplace    = "status: done"
	notesFile       = "docs/notes.md"
)

func fixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "goldenfix"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatalf("fixture missing: %v", err)
	}
	return dir
}

// newWorkspace copies the fixture into a scratch dir under base.
func newWorkspace(t *testing.T, base, name string) string {
	t.Helper()
	dst := filepath.Join(base, name)
	if err := copyTree(fixtureDir(t), dst); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return dst
}

func startStub(t *testing.T, baseDir string) *stubserver.Server {
	t.Helper()
	srv, err := stubserver.Start(stubserver.Config{BaseDir: baseDir})
	if err != nil {
		t.Fatalf("start stub: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func dial(t *testing.T, srv *stubserver.Server) *a2aclient.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := harness.Dial(ctx, srv.CardURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Destroy() })
	return client
}

func goldenMeta(ws, file, find, replace string, testCmd string, approval bool) map[string]any {
	return map[string]any{
		stubserver.MetadataKey: map[string]any{
			"op":              "edit_and_test",
			"workspace":       ws,
			"file":            file,
			"find":            find,
			"replace":         replace,
			"testCmd":         testCmd,
			"requireApproval": approval,
		},
	}
}

func sendTask(t *testing.T, ctx context.Context, client *a2aclient.Client, msg *a2a.Message, meta map[string]any) *a2a.Task {
	t.Helper()
	res, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg, Metadata: meta})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	task, ok := res.(*a2a.Task)
	if !ok {
		t.Fatalf("expected *a2a.Task, got %T", res)
	}
	return task
}

func decodeGolden(t *testing.T, task *a2a.Task) (*harness.GoldenResult, *harness.Manifest, string) {
	t.Helper()
	resArt, ok := harness.FindArtifact(task, harness.ArtifactResult)
	if !ok {
		t.Fatalf("golden-result artifact missing (state=%s)", task.Status.State)
	}
	var result harness.GoldenResult
	if err := harness.DecodeDataPart(resArt, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	manArt, ok := harness.FindArtifact(task, harness.ArtifactManifest)
	if !ok {
		t.Fatalf("manifest artifact missing")
	}
	var manifest harness.Manifest
	if err := harness.DecodeDataPart(manArt, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	patchArt, ok := harness.FindArtifact(task, harness.ArtifactPatch)
	if !ok {
		t.Fatalf("patch artifact missing")
	}
	return &result, &manifest, harness.ArtifactText(patchArt)
}

func logVerdict(t *testing.T, v *harness.Verdict) {
	t.Helper()
	for _, c := range v.Checks {
		if c.OK {
			t.Logf("PASS %-28s %s", c.Name, c.Detail)
		} else {
			t.Errorf("FAIL %-28s %s", c.Name, c.Detail)
		}
	}
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, info.Mode())
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

// applyPatches copies pristine into a temp dir, applies each patch in order
// and returns the temp dir. Used by the rotation test to replay both turns.
func applyPatches(t *testing.T, patches ...string) string {
	t.Helper()
	tmp := t.TempDir()
	if err := copyTree(fixtureDir(t), tmp); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	for i, p := range patches {
		name := filepath.Join(tmp, "turn.patch")
		if err := os.WriteFile(name, []byte(p), 0o644); err != nil {
			t.Fatal(err)
		}
		cmdOut, err := runGitApply(tmp, "turn.patch")
		if err != nil {
			t.Fatalf("apply patch %d: %v: %s", i+1, err, cmdOut)
		}
		_ = os.Remove(name)
	}
	return tmp
}

func dump(t *testing.T, r io.Reader) string {
	t.Helper()
	b, _ := io.ReadAll(r)
	return string(b)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func runGitApply(dir, patchFile string) (string, error) {
	cmd := execCommand("git", "apply", "-p1", patchFile)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var execCommand = exec.Command
