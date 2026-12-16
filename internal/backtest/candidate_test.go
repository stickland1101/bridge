package backtest

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func samplePlanInput() PlanInput {
	return PlanInput{
		ChangedPaths: []string{"internal/api/handler.go"},
		Candidates: []Candidate{
			{ID: "check:go", Type: TypeCheck, Selectors: []string{"**/*.go"}, Priority: 10, EstMB: 256, PromptRef: "taskbooks/check-go.md"},
			{ID: "check:docs", Type: TypeCheck, Selectors: []string{"docs/**"}},
			{ID: "check:lint", Type: TypeCheck, Selectors: []string{"internal/**"}, DependsOn: []string{"check:go"}, Priority: 5},
			{ID: "gate:api", Type: TypeGate, Selectors: []string{"internal/api/**"}, DependsOn: []string{"check:lint"}, Priority: 50, Model: "gate-model"},
			{ID: "post:smoke", Type: TypePost, Selectors: []string{"**/*.go"}, DependsOn: []string{"gate:api"}, AgentType: "post-agent"},
		},
	}
}

func TestBuildTreeSelectionCanonicalOrderAndDeterminism(t *testing.T) {
	in := samplePlanInput()
	tree, err := BuildTree(in)
	if err != nil {
		t.Fatalf("BuildTree: %v", err)
	}
	if !tree.VerifyDigest() {
		t.Fatal("fresh tree digest does not verify")
	}
	if tree.Version != TreeVersion || tree.RootID != RootNodeID {
		t.Fatalf("version/root = %q/%q", tree.Version, tree.RootID)
	}
	wantOrder := []string{"check:go", "check:lint", "gate:api", "post:smoke"}
	var gotOrder []string
	for _, n := range tree.Candidates() {
		gotOrder = append(gotOrder, n.ID)
	}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("candidate order = %v, want %v", gotOrder, wantOrder)
	}
	if _, ok := tree.Node("check:docs"); ok {
		t.Fatal("unselected check:docs present in tree")
	}
	if got := tree.Nodes[0].Children; !reflect.DeepEqual(got, []string{StageNodeID(TypeCheck), StageNodeID(TypeGate), StageNodeID(TypePost)}) {
		t.Fatalf("root children = %v", got)
	}
	checkStage, ok := tree.Node(StageNodeID(TypeCheck))
	if !ok || checkStage.Kind != NodeKindStage || !reflect.DeepEqual(checkStage.Children, []string{"check:go", "check:lint"}) {
		t.Fatalf("check stage = %+v, ok=%v", checkStage, ok)
	}
	gateNode, _ := tree.Node("gate:api")
	if gateNode.Kind != NodeKindCandidate || gateNode.Parent != StageNodeID(TypeGate) ||
		gateNode.TaskClass != TaskClassGate || !reflect.DeepEqual(gateNode.DependsOn, []string{"check:lint"}) {
		t.Fatalf("gate node = %+v", gateNode)
	}
	postNode, _ := tree.Node("post:smoke")
	if postNode.TaskClass != TaskClassPost || postNode.AgentType != "post-agent" {
		t.Fatalf("post node = %+v", postNode)
	}

	// Input order must not affect the tree or digest.
	rev := samplePlanInput()
	for i, j := 0, len(rev.Candidates)-1; i < j; i, j = i+1, j-1 {
		rev.Candidates[i], rev.Candidates[j] = rev.Candidates[j], rev.Candidates[i]
	}
	rev.ChangedPaths = []string{"internal/api/handler.go", "internal/api/handler.go"}
	tree2, err := BuildTree(rev)
	if err != nil {
		t.Fatalf("BuildTree reversed: %v", err)
	}
	if tree2.Digest != tree.Digest || !reflect.DeepEqual(tree2.Nodes, tree.Nodes) {
		t.Fatalf("tree changed with input order: %s vs %s", tree.Digest, tree2.Digest)
	}
	b1, _ := json.Marshal(tree)
	b2, _ := json.Marshal(tree2)
	if string(b1) != string(b2) {
		t.Fatal("canonical JSON differs across input order")
	}

	// Changed paths are not part of the digest; selecting the same candidates
	// from another path keeps the same work tree.
	sameSelection := samplePlanInput()
	sameSelection.ChangedPaths = []string{"internal/api/other.go"}
	treeSame, err := BuildTree(sameSelection)
	if err != nil {
		t.Fatal(err)
	}
	if treeSame.Digest != tree.Digest {
		t.Fatalf("digest changed for same selected candidates: %s vs %s", treeSame.Digest, tree.Digest)
	}

	// A different selection produces a different digest.
	docsOnly := samplePlanInput()
	docsOnly.ChangedPaths = []string{"docs/guide.md"}
	treeDocs, err := BuildTree(docsOnly)
	if err != nil {
		t.Fatal(err)
	}
	if treeDocs.Digest == tree.Digest {
		t.Fatal("digest unchanged when selected candidates differ")
	}
	gotDocs := treeDocs.Candidates()
	if len(gotDocs) != 1 || gotDocs[0].ID != "check:docs" {
		t.Fatalf("docs candidates = %+v", gotDocs)
	}
}

func TestBuildTreeDependencyClosureAndAlwaysSelected(t *testing.T) {
	in := PlanInput{
		ChangedPaths: []string{"internal/api/handler.go"},
		Candidates: []Candidate{
			{ID: "check:base", Type: TypeCheck, Selectors: []string{"never/**"}},
			{ID: "check:mid", Type: TypeCheck, Selectors: []string{"never/**"}, DependsOn: []string{"check:base"}},
			{ID: "gate:api", Type: TypeGate, Selectors: []string{"internal/api/**"}, DependsOn: []string{"check:mid"}},
			{ID: "check:unused", Type: TypeCheck, Selectors: []string{"other/**"}},
			{ID: "post:always", Type: TypePost, DependsOn: []string{"gate:api"}},
		},
	}
	tree, err := BuildTree(in)
	if err != nil {
		t.Fatalf("BuildTree: %v", err)
	}
	var ids []string
	for _, n := range tree.Candidates() {
		ids = append(ids, n.ID)
	}
	want := []string{"check:base", "check:mid", "gate:api", "post:always"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("closure order = %v, want %v", ids, want)
	}
	if _, ok := tree.Node("check:unused"); ok {
		t.Fatal("unrelated candidate was selected")
	}
}

func TestBuildTreeDigestCoversSemanticFields(t *testing.T) {
	baseInput := func() PlanInput {
		return PlanInput{
			ChangedPaths: []string{"src/x.go"},
			Candidates: []Candidate{
				{ID: "check:a", Type: TypeCheck, Selectors: []string{"src/**"}, Priority: 1, EstMB: 128,
					AgentType: "pi", PromptRef: "p1", Model: "m1"},
				{ID: "gate:b", Type: TypeGate, Selectors: []string{"src/**"}, DependsOn: []string{"check:a"}},
			},
		}
	}
	base, err := BuildTree(baseInput())
	if err != nil {
		t.Fatalf("base BuildTree: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*PlanInput)
	}{
		{"type", func(in *PlanInput) { in.Candidates[1].Type = TypePost }},
		{"selector", func(in *PlanInput) { in.Candidates[0].Selectors = []string{"src/x.go"} }},
		{"depends_on", func(in *PlanInput) { in.Candidates[1].DependsOn = nil }},
		{"priority", func(in *PlanInput) { in.Candidates[0].Priority = 2 }},
		{"est_mb", func(in *PlanInput) { in.Candidates[0].EstMB = 256 }},
		{"agent_type", func(in *PlanInput) { in.Candidates[0].AgentType = "claude_code" }},
		{"prompt_ref", func(in *PlanInput) { in.Candidates[0].PromptRef = "p2" }},
		{"model", func(in *PlanInput) { in.Candidates[0].Model = "m2" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			tree, err := BuildTree(in)
			if err != nil {
				t.Fatalf("BuildTree: %v", err)
			}
			if tree.Digest == base.Digest {
				t.Fatalf("digest did not change when %s changed", tc.name)
			}
		})
	}

	// An unselected catalog entry is not part of the selected work tree.
	withUnused := baseInput()
	withUnused.Candidates = append(withUnused.Candidates, Candidate{
		ID: "check:unused", Type: TypeCheck, Selectors: []string{"never/**"},
	})
	treeUnused, err := BuildTree(withUnused)
	if err != nil {
		t.Fatal(err)
	}
	if treeUnused.Digest != base.Digest {
		t.Fatalf("unselected candidate changed digest: %s vs %s", treeUnused.Digest, base.Digest)
	}
}

func TestBuildTreeValidation(t *testing.T) {
	cases := []struct {
		name  string
		input PlanInput
	}{
		{"duplicate id", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck}, {ID: "check:a", Type: TypeCheck},
		}}},
		{"invalid id", PlanInput{Candidates: []Candidate{{ID: "bad id", Type: TypeCheck}}}},
		{"id whitespace", PlanInput{Candidates: []Candidate{{ID: " check:a", Type: TypeCheck}}}},
		{"invalid type", PlanInput{Candidates: []Candidate{{ID: "check:a", Type: "other"}}}},
		{"unknown dependency", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, DependsOn: []string{"check:missing"}},
		}}},
		{"self dependency", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, DependsOn: []string{"check:a"}},
		}}},
		{"duplicate dependency", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck},
			{ID: "check:b", Type: TypeCheck, DependsOn: []string{"check:a", "check:a"}},
		}}},
		{"empty dependency", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, DependsOn: []string{" "}},
		}}},
		{"cycle", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, DependsOn: []string{"check:b"}},
			{ID: "check:b", Type: TypeCheck, DependsOn: []string{"check:a"}},
		}}},
		{"stage inversion", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, DependsOn: []string{"gate:b"}},
			{ID: "gate:b", Type: TypeGate},
		}}},
		{"bad selector pattern", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, Selectors: []string{"["}},
		}}},
		{"absolute selector", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, Selectors: []string{"/etc/**"}},
		}}},
		{"escaping selector", PlanInput{Candidates: []Candidate{
			{ID: "check:a", Type: TypeCheck, Selectors: []string{"../secret"}},
		}}},
		{"empty changed path", PlanInput{ChangedPaths: []string{" "}, Candidates: []Candidate{{ID: "check:a", Type: TypeCheck}}}},
		{"absolute changed path", PlanInput{ChangedPaths: []string{"/a.go"}, Candidates: []Candidate{{ID: "check:a", Type: TypeCheck}}}},
		{"escaping changed path", PlanInput{ChangedPaths: []string{"../a.go"}, Candidates: []Candidate{{ID: "check:a", Type: TypeCheck}}}},
		{"dot changed path", PlanInput{ChangedPaths: []string{"."}, Candidates: []Candidate{{ID: "check:a", Type: TypeCheck}}}},
		{"negative est", PlanInput{Candidates: []Candidate{{ID: "check:a", Type: TypeCheck, EstMB: -1}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildTree(tc.input); err == nil {
				t.Fatal("BuildTree succeeded, want validation error")
			}
		})
	}
}

func TestBuildTreeEmptyAndAlwaysSelected(t *testing.T) {
	empty, err := BuildTree(PlanInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !empty.VerifyDigest() || len(empty.Candidates()) != 0 || len(empty.Nodes) != 1 || empty.Nodes[0].ID != RootNodeID {
		t.Fatalf("empty tree = %+v", empty)
	}
	tree, err := BuildTree(PlanInput{
		Candidates: []Candidate{
			{ID: "check:always", Type: TypeCheck},
			{ID: "check:scoped", Type: TypeCheck, Selectors: []string{"docs/**"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cands := tree.Candidates()
	if len(cands) != 1 || cands[0].ID != "check:always" {
		t.Fatalf("always-selected candidates = %+v", cands)
	}
}

func TestMatchSelector(t *testing.T) {
	cases := []struct {
		pattern, target string
		want            bool
	}{
		{"**/*.go", "main.go", true},
		{"**/*.go", "a/b/main.go", true},
		{"**/*.go", "a/b/main.js", false},
		{"docs/**", "docs/a/b.md", true},
		{"docs/**", "docs", true},
		{"pkg/*.go", "pkg/a.go", true},
		{"pkg/*.go", "pkg/sub/a.go", false},
		{"pkg/?", "pkg/a", true},
		{"pkg/?", "pkg/ab", false},
		{"internal/**/x.go", "internal/x.go", true},
		{"internal/**/x.go", "internal/a/b/x.go", true},
		{"internal/**/x.go", "internal/a/y.go", false},
		{"exact/file.go", "exact/file.go", true},
		{"exact/file.go", "exact/other.go", false},
	}
	for _, tc := range cases {
		if got := matchSelector(tc.pattern, tc.target); got != tc.want {
			t.Errorf("matchSelector(%q, %q) = %v, want %v", tc.pattern, tc.target, got, tc.want)
		}
	}
}

func TestVerifyDigestRejectsTampering(t *testing.T) {
	tree, err := BuildTree(samplePlanInput())
	if err != nil {
		t.Fatal(err)
	}
	tampered := *tree
	tampered.Nodes = append([]Node(nil), tree.Nodes...)
	for i := range tampered.Nodes {
		if tampered.Nodes[i].ID == "gate:api" {
			tampered.Nodes[i].Priority++
		}
	}
	if tampered.VerifyDigest() {
		t.Fatal("tampered node still verifies")
	}
	wrongVersion := *tree
	wrongVersion.Version = "v0"
	if wrongVersion.VerifyDigest() {
		t.Fatal("wrong version still verifies")
	}
	wrongDigest := *tree
	wrongDigest.Digest = strings.Repeat("0", len(tree.Digest))
	if wrongDigest.VerifyDigest() {
		t.Fatal("wrong digest still verifies")
	}
	var nilTree *Tree
	if nilTree.VerifyDigest() {
		t.Fatal("nil tree verifies")
	}
}
