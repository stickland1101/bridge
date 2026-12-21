// Command golden runs the golden task against any A2A 1.0 backend and applies
// the harness verdict. It is backend-agnostic: it only relies on the artifact
// contract documented in test/a2a/README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/stickland1101/bridge/test/a2a/harness"
)

func main() {
	var (
		cardURL   = flag.String("card", "", "agent card URL (e.g. http://host:port/.well-known/agent-card.json)")
		pristine  = flag.String("fixture", "testdata/goldenfix", "pristine tree used for verification")
		workspace = flag.String("workspace", "", "server-side workspace path (stub-only; real servers derive it)")
		file      = flag.String("file", "calc/calc.go", "workspace-relative file to edit")
		find      = flag.String("find", "return a - b", "text to replace")
		replace   = flag.String("replace", "return a + b", "replacement text")
		testCmd   = flag.String("test-cmd", "go test ./...", "test command that must pass on the patched tree")
		approve   = flag.Bool("approve", false, "answer INPUT_REQUIRED with an approval")
		timeout   = flag.Duration("timeout", 5*time.Minute, "overall timeout")
	)
	flag.Parse()

	if *cardURL == "" {
		fmt.Fprintln(os.Stderr, "-card is required")
		os.Exit(2)
	}
	absFixture, err := filepath.Abs(*pristine)
	if err != nil {
		fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	client, err := harness.Dial(ctx, *cardURL)
	if err != nil {
		fatal(err)
	}
	defer client.Destroy()

	meta := map[string]any{
		"x-bridge-golden": map[string]any{
			"op":        "edit_and_test",
			"workspace": *workspace,
			"file":      *file,
			"find":      *find,
			"replace":   *replace,
			"testCmd":   *testCmd,
		},
	}

	task := send(ctx, client, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("golden task")), meta)
	if task.Status.State == a2a.TaskStateInputRequired {
		if !*approve {
			fatal(fmt.Errorf("task %s needs approval; rerun with -approve", task.ID))
		}
		msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("approve"))
		msg.TaskID = task.ID
		msg.ContextID = task.ContextID
		task = send(ctx, client, msg, map[string]any{"x-bridge-approval": true})
	}
	if task.Status.State != a2a.TaskStateCompleted {
		fatal(fmt.Errorf("task %s ended %s: %s", task.ID, task.Status.State, messageText(task.Status.Message)))
	}

	result, manifest, patch, err := decode(task)
	if err != nil {
		fatal(err)
	}
	verdict := harness.VerifyGolden(harness.Opts{
		PristineDir:  absFixture,
		TestCmd:      *testCmd,
		ExpectedFile: *file,
	}, result, manifest, patch)

	out, _ := json.MarshalIndent(verdict, "", "  ")
	fmt.Println(string(out))

	// A rotation of the same context can be exercised by rerunning against the
	// restored lease with the same workspace; the resume fields above must then
	// report priorManifestIntact=true.
	if result.Resumed {
		fmt.Printf("resume: priorManifestPresent=%v priorManifestIntact=%v\n",
			result.PriorManifestPresent, result.PriorManifestIntact)
	}
	if !verdict.OK {
		os.Exit(1)
	}
}

func send(ctx context.Context, client *a2aclient.Client, msg *a2a.Message, meta map[string]any) *a2a.Task {
	res, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg, Metadata: meta})
	if err != nil {
		fatal(err)
	}
	task, ok := res.(*a2a.Task)
	if !ok {
		fatal(fmt.Errorf("expected task result, got %T", res))
	}
	return task
}

func decode(task *a2a.Task) (*harness.GoldenResult, *harness.Manifest, string, error) {
	resArt, ok := harness.FindArtifact(task, harness.ArtifactResult)
	if !ok {
		return nil, nil, "", fmt.Errorf("golden-result artifact missing")
	}
	var result harness.GoldenResult
	if err := harness.DecodeDataPart(resArt, &result); err != nil {
		return nil, nil, "", err
	}
	manArt, ok := harness.FindArtifact(task, harness.ArtifactManifest)
	if !ok {
		return nil, nil, "", fmt.Errorf("manifest artifact missing")
	}
	var manifest harness.Manifest
	if err := harness.DecodeDataPart(manArt, &manifest); err != nil {
		return nil, nil, "", err
	}
	patchArt, ok := harness.FindArtifact(task, harness.ArtifactPatch)
	if !ok {
		return nil, nil, "", fmt.Errorf("patch artifact missing")
	}
	return &result, &manifest, harness.ArtifactText(patchArt), nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "golden:", err)
	os.Exit(1)
}

func messageText(m *a2a.Message) string {
	if m == nil {
		return "<no message>"
	}
	var b strings.Builder
	for _, p := range m.Parts {
		b.WriteString(p.Text())
	}
	return b.String()
}
