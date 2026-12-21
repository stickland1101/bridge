package a2a_test

import (
	"context"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/stickland1101/bridge/test/a2a/harness"
	"github.com/stickland1101/bridge/test/a2a/stubserver"
)

// TestInputRequiredApproval checks the approval loop: the task parks in
// INPUT_REQUIRED, a follow-up message on the same taskId carries the approval,
// and the same task completes with valid artifacts.
func TestInputRequiredApproval(t *testing.T) {
	base := t.TempDir()
	ws := newWorkspace(t, base, "ws-approval")
	srv := startStub(t, base)
	client := dial(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	first := sendTask(t, ctx, client,
		a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("needs approval")),
		goldenMeta(ws, expectedFile, testFileFind, testFileReplace, testCmd, true))

	if first.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("first state = %s, want INPUT_REQUIRED", first.Status.State)
	}
	firstID := first.ID
	contextID := first.ContextID
	if contextID == "" {
		t.Fatal("task contextId is empty")
	}

	approve := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("approve"))
	approve.TaskID = firstID
	approve.ContextID = contextID
	second := sendTask(t, ctx, client, approve, map[string]any{stubserver.ApprovalKey: true})

	if second.ID != firstID {
		t.Errorf("task id changed: %s -> %s", firstID, second.ID)
	}
	if second.ContextID != contextID {
		t.Errorf("context id changed: %s -> %s", contextID, second.ContextID)
	}
	if second.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("second state = %s, want COMPLETED (msg=%v)", second.Status.State, second.Status.Message)
	}

	result, manifest, patch := decodeGolden(t, second)
	verdict := harness.VerifyGolden(harness.Opts{
		PristineDir:  fixtureDir(t),
		TestCmd:      testCmd,
		ExpectedFile: expectedFile,
	}, result, manifest, patch)
	logVerdict(t, verdict)
	if !verdict.OK {
		t.Fatalf("golden verdict failed after approval")
	}
}
