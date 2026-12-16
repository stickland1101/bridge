package backtest

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

func TestEnqueueRequestsMapsTaskClassAndDependsOn(t *testing.T) {
	tree, err := BuildTree(samplePlanInput())
	if err != nil {
		t.Fatal(err)
	}
	opts := EnqueueOptions{
		DispatchPrefix: "bt-test", AgentType: "pi", WorkingDir: "/work/repo",
		PromptRefPrefix: "taskbooks/", TTL: time.Minute,
	}
	reqs, err := tree.EnqueueRequests(opts)
	if err != nil {
		t.Fatalf("EnqueueRequests: %v", err)
	}
	if len(reqs) != 4 {
		t.Fatalf("got %d requests, want 4", len(reqs))
	}
	want := []struct {
		dispatchID string
		taskClass  string
		deps       []string
		agent      string
		promptRef  string
	}{
		{"bt-test-check:go", TaskClassCheck, nil, "pi", "taskbooks/check-go.md"},
		{"bt-test-check:lint", TaskClassCheck, []string{"bt-test-check:go"}, "pi", "taskbooks/check:lint"},
		{"bt-test-gate:api", TaskClassGate, []string{"bt-test-check:lint"}, "pi", "taskbooks/gate:api"},
		{"bt-test-post:smoke", TaskClassPost, []string{"bt-test-gate:api"}, "post-agent", "taskbooks/post:smoke"},
	}
	for i, w := range want {
		got := reqs[i]
		if got.DispatchID != w.dispatchID || got.TaskClass != w.taskClass || got.AgentType != w.agent ||
			got.PromptRef != w.promptRef || got.WorkingDir != "/work/repo" || got.TTL != time.Minute {
			t.Fatalf("request[%d] = %+v, want %+v", i, got, w)
		}
		if !reflect.DeepEqual(got.DependsOn, w.deps) {
			t.Fatalf("request[%d] deps = %v, want %v", i, got.DependsOn, w.deps)
		}
	}
	if reqs[0].Priority != 10 || reqs[0].EstMB != 256 || reqs[2].Model != "gate-model" {
		t.Fatalf("metadata not copied: %+v %+v", reqs[0], reqs[2])
	}

	// The generated requests must satisfy lanequeue's own validation and
	// round-trip through the queue store.
	dir := t.TempDir()
	store, err := lanequeue.Open(lanequeue.Options{
		Path: filepath.Join(dir, "q.db"), LedgerPath: filepath.Join(dir, "ledger.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, req := range reqs {
		if _, err := store.Enqueue(ctx, req); err != nil {
			t.Fatalf("Enqueue(%s): %v", req.DispatchID, err)
		}
	}
	got, err := store.Get(ctx, "bt-test-check:lint")
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskClass != TaskClassCheck || !reflect.DeepEqual(got.DependsOn, []string{"bt-test-check:go"}) {
		t.Fatalf("persisted ticket = %+v", got)
	}
	gate, err := store.Get(ctx, "bt-test-gate:api")
	if err != nil {
		t.Fatal(err)
	}
	if gate.TaskClass != TaskClassGate || !reflect.DeepEqual(gate.DependsOn, []string{"bt-test-check:lint"}) {
		t.Fatalf("persisted gate = %+v", gate)
	}
}

func TestEnqueueRequestsDefaultPrefixIsDeterministic(t *testing.T) {
	tree, err := BuildTree(samplePlanInput())
	if err != nil {
		t.Fatal(err)
	}
	opts := EnqueueOptions{AgentType: "pi", WorkingDir: "/work/repo"}
	a, err := tree.EnqueueRequests(opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := tree.EnqueueRequests(opts)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := "bt-" + tree.Digest[:12]
	if len(a) == 0 || !strings.HasPrefix(a[0].DispatchID, wantPrefix+"-") {
		t.Fatalf("default dispatch prefix missing: %q, want prefix %q", a[0].DispatchID, wantPrefix)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("default requests are not deterministic")
	}
}

func TestEnqueueRequestsValidation(t *testing.T) {
	tree, err := BuildTree(samplePlanInput())
	if err != nil {
		t.Fatal(err)
	}
	valid := EnqueueOptions{AgentType: "pi", WorkingDir: "/work/repo"}
	if _, err := tree.EnqueueRequests(EnqueueOptions{AgentType: "pi"}); err == nil {
		t.Fatal("missing working_dir accepted")
	}
	badPrefix := valid
	badPrefix.DispatchPrefix = "bad prefix"
	if _, err := tree.EnqueueRequests(badPrefix); err == nil {
		t.Fatal("invalid dispatch prefix accepted")
	}
	longPrefix := valid
	longPrefix.DispatchPrefix = "a" + strings.Repeat("b", 63)
	if _, err := tree.EnqueueRequests(longPrefix); err == nil {
		t.Fatal("overlong dispatch prefix accepted")
	}

	noAgentTree, err := BuildTree(PlanInput{
		Candidates: []Candidate{{ID: "check:a", Type: TypeCheck}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noAgentTree.EnqueueRequests(EnqueueOptions{WorkingDir: "/work/repo"}); err == nil {
		t.Fatal("missing agent accepted")
	}

	tampered := *tree
	tampered.Digest = strings.Repeat("0", len(tree.Digest))
	if _, err := tampered.EnqueueRequests(valid); err == nil {
		t.Fatal("tampered tree accepted")
	}
	var nilTree *Tree
	if _, err := nilTree.EnqueueRequests(valid); err == nil {
		t.Fatal("nil tree accepted")
	}

	// A tree whose digest is valid but whose task_class contradicts its type
	// must still fail closed.
	badClass := *tree
	badClass.Nodes = append([]Node(nil), tree.Nodes...)
	for i := range badClass.Nodes {
		if badClass.Nodes[i].ID == "gate:api" {
			badClass.Nodes[i].TaskClass = TaskClassCheck
		}
	}
	digest, err := treeDigest(badClass.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	badClass.Digest = digest
	if _, err := badClass.EnqueueRequests(valid); err == nil {
		t.Fatal("task_class/type mismatch accepted")
	}

	empty, err := BuildTree(PlanInput{})
	if err != nil {
		t.Fatal(err)
	}
	reqs, err := empty.EnqueueRequests(valid)
	if err != nil || len(reqs) != 0 {
		t.Fatalf("empty tree requests = %v, %v", reqs, err)
	}
}
