package smallfam

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Frozen Then: SCENARIOS.md (then_hash in ../../then_hash.txt). Do not edit Then to fit impl.

func TestFamilyOf(t *testing.T) {
	cases := map[string]string{
		"branchmgmt": "branch", "branch": "", "executor": "exec", "execqueue": "exec",
		"sessiongit": "session", "session": "", "relayzstd": "relay", "relay": "",
		"credstore": "", "": "", "executorlink": "exec",
	}
	for in, want := range cases {
		if got := FamilyOf(in); got != want {
			t.Errorf("FamilyOf(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPlanDeterministicAndAccounting(t *testing.T) {
	pkgs := []Pkg{
		{Path: "internal/relayzstd", Exports: []string{"ZstdRelay"}},
		{Path: "internal/branchmgmt", Exports: []string{"ListBranches"}},
		{Path: "internal/branchmgmt", Exports: []string{"ListBranches"}}, // dup input
		{Path: "internal/sessiongit", Exports: []string{"GitSession"}},
		{Path: "internal/session", Exports: []string{"Session"}}, // target exists
		{Path: "internal/credstore", Exports: []string{"Cred"}},  // non-family
		{Path: "internal/relay", Exports: []string{"Relay"}},     // target exists
	}
	p := Plan(pkgs)
	var srcs []string
	for _, m := range p.Mergeable {
		srcs = append(srcs, m.Src+"->"+m.Dst)
	}
	want := []string{
		"internal/branchmgmt->internal/branch",
		"internal/relayzstd->internal/relay",
		"internal/sessiongit->internal/session",
	}
	if !reflect.DeepEqual(srcs, want) {
		t.Fatalf("mergeable=%v want %v", srcs, want)
	}
	// -3 sources +1 new target (branch; session/relay exist) = -2, shortfall 18.
	if p.NetDelta != -2 || p.Reached20 || p.Shortfall != 18 {
		t.Fatalf("delta=%d reached=%v shortfall=%d", p.NetDelta, p.Reached20, p.Shortfall)
	}
	if got := Plan(nil); got.NetDelta != 0 || len(got.Mergeable) != 0 {
		t.Fatalf("empty plan=%+v", got)
	}
}

func TestPlanReached20(t *testing.T) {
	var pkgs []Pkg
	for _, fam := range []string{"branch", "exec", "session", "relay"} {
		pkgs = append(pkgs, Pkg{Path: "internal/" + fam}) // all targets exist
		for i := 0; i < 5; i++ {
			pkgs = append(pkgs, Pkg{Path: "internal/" + fam + string(rune('a'+i)),
				Exports: []string{fam + string(rune('A'+i))}})
		}
	}
	p := Plan(pkgs) // 20 sources, 0 new targets
	if p.NetDelta != -20 || !p.Reached20 || p.Shortfall != 0 {
		t.Fatalf("delta=%d reached=%v shortfall=%d", p.NetDelta, p.Reached20, p.Shortfall)
	}
}

func TestPlanBlockersAndRename(t *testing.T) {
	pkgs := []Pkg{
		{Path: "internal/branchinventory", Exports: []string{"Options"}},
		{Path: "internal/branchsla", Exports: []string{"Options"}}, // collision
		{Path: "internal/relayembed", Exports: []string{"Blob"}, Embed: true},
		{Path: "internal/sessioninit", Exports: []string{"Init"}, Init: true},
		{Path: "internal/execmain", Exports: []string{"X"}, Main: true},
		{Path: "internal/execcycle", Exports: []string{"Y"}, Imports: []string{"internal/exec"}},
		{Path: "internal/branchtestdata", Exports: []string{"Z"}, Testdata: true},
		{Path: "internal/branchpolicy", Exports: []string{"Allow"}},
	}
	p := Plan(pkgs)
	if len(p.Mergeable) != 1 || p.Mergeable[0].Src != "internal/branchpolicy" {
		t.Fatalf("mergeable=%+v blocked=%+v", p.Mergeable, p.Blocked)
	}
	reasons := map[string][]string{}
	renames := map[string]string{}
	for _, b := range p.Blocked {
		reasons[b.Src] = b.Reasons
		for k, v := range b.Renames {
			renames[b.Src+"."+k] = v
		}
	}
	for src, want := range map[string]string{
		"internal/relayembed": "embed", "internal/sessioninit": "init",
		"internal/execmain": "main", "internal/execcycle": "cycle",
		"internal/branchtestdata": "testdata",
		"internal/branchinventory": "export-collision", "internal/branchsla": "export-collision",
	} {
		if !strings.Contains(strings.Join(reasons[src], ","), want) {
			t.Errorf("%s reasons=%v want %s", src, reasons[src], want)
		}
	}
	if renames["internal/branchinventory.Options"] != "InventoryOptions" {
		t.Errorf("rename=%v", renames)
	}
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestApplyMergesAndPreserves(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/branchmgmt/x.go", "package branchmgmt\nfunc ListBranches() {}\n")
	write(t, root, "internal/branchmgmt/helper.go", "package branchmgmt\nfunc helper() {}\n")
	write(t, root, "internal/branchpolicy/x.go", "package branchpolicy\nfunc Allow() {}\n")
	write(t, root, "internal/branchpolicy/helper.go", "package branchpolicy\nfunc helper() {}\n")
	write(t, root, "internal/relayembed/x.go", "package relayembed\nfunc Blob() {}\n")
	write(t, root, "internal/app/app.go", "package app\nimport (\n\t\"example/bridge/internal/branchmgmt\"\n\t\"example/bridge/internal/branchpolicy\"\n)\nvar _, _ = branchmgmt.ListBranches, branchpolicy.Allow\n")

	plan := Plan([]Pkg{
		{Path: "internal/branchmgmt", Exports: []string{"ListBranches"}},
		{Path: "internal/branchpolicy", Exports: []string{"Allow"}},
		{Path: "internal/relayembed", Exports: []string{"Blob"}, Embed: true},
	})
	st, err := Apply(root, "example/bridge", plan)
	if err != nil {
		t.Fatal(err)
	}
	if st.RemovedPkgs != 2 || st.Deduped != 1 || st.CallersRewritten != 1 {
		t.Fatalf("stats=%+v", st)
	}
	for _, gone := range []string{"internal/branchmgmt", "internal/branchpolicy"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("source still present %s", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "internal/relayembed/x.go")); err != nil {
		t.Errorf("blocked pkg must stay: %v", err)
	}
	app, _ := os.ReadFile(filepath.Join(root, "internal/app/app.go"))
	if strings.Count(string(app), `"example/bridge/internal/branch"`) != 1 ||
		strings.Contains(string(app), "branchmgmt.") || !strings.Contains(string(app), "branch.ListBranches") {
		t.Errorf("caller not rewritten/deduped:\n%s", app)
	}
	// Regression: re-plan of merged tree yields no mergeable for merged sources.
	again := Plan([]Pkg{{Path: "internal/branch", Exports: []string{"ListBranches", "Allow"}}})
	if len(again.Mergeable) != 0 {
		t.Fatalf("re-plan mergeable=%+v", again.Mergeable)
	}
}

func TestPlanCollisionVsTargetAndSameSrcDup(t *testing.T) {
	p := Plan([]Pkg{
		{Path: "internal/branch", Exports: []string{"Options"}},
		{Path: "internal/branchinventory", Exports: []string{"Options", "Options"}},
		{Path: "internal/relayzstd", Exports: []string{"Options", "Options"}},
	})
	if len(p.Mergeable) != 1 || p.Mergeable[0].Src != "internal/relayzstd" {
		t.Fatalf("mergeable=%+v blocked=%+v", p.Mergeable, p.Blocked)
	}
	if len(p.Blocked) != 1 || p.Blocked[0].Renames["Options"] != "InventoryOptions" ||
		!reflect.DeepEqual(p.Blocked[0].Reasons, []string{"export-collision"}) {
		t.Fatalf("blocked=%+v", p.Blocked)
	}
	if p.NetDelta != 0 || p.Shortfall != 20 { // -1 mergeable +1 new relay target
		t.Fatalf("delta=%d shortfall=%d", p.NetDelta, p.Shortfall)
	}
}

func TestPlanAccountingBoundaries(t *testing.T) {
	// Two sources, same new target: -2+1=-1.
	p := Plan([]Pkg{{Path: "internal/brancha"}, {Path: "internal/branchb"}})
	if p.NetDelta != -1 || p.Shortfall != 19 || p.Reached20 {
		t.Fatalf("same-target %+v", p)
	}
	// Two families, two new targets: -2+2=0.
	p = Plan([]Pkg{{Path: "internal/brancha"}, {Path: "internal/relaya"}})
	if p.NetDelta != 0 || p.Shortfall != 20 {
		t.Fatalf("two-target %+v", p)
	}
	// Blocked source creates no target and does not reduce count.
	p = Plan([]Pkg{{Path: "internal/brancha", Main: true}})
	if p.NetDelta != 0 || len(p.Blocked) != 1 || len(p.Mergeable) != 0 {
		t.Fatalf("blocked-only %+v", p)
	}
	// Exactly -19: shortfall 1, not reached. Exactly -21: reached, shortfall 0.
	for n, want := range map[int][3]int{19: {-19, 0, 1}, 21: {-21, 1, 0}} {
		var pkgs []Pkg
		pkgs = append(pkgs, Pkg{Path: "internal/branch"})
		for i := 0; i < n; i++ {
			pkgs = append(pkgs, Pkg{Path: "internal/branch" + strings.Repeat("x", i+1)})
		}
		got := Plan(pkgs)
		reached := 0
		if got.Reached20 {
			reached = 1
		}
		if [3]int{got.NetDelta, reached, got.Shortfall} != want {
			t.Fatalf("n=%d got delta=%d reached=%v shortfall=%d want %v", n, got.NetDelta, got.Reached20, got.Shortfall, want)
		}
	}
}

func TestHardGatesExactAndSorted(t *testing.T) {
	p := Plan([]Pkg{{Path: "internal/testdata/branchx", Main: true, Embed: true, Init: true,
		Imports: []string{"internal/testdata/branch", "internal/other"}}})
	if len(p.Blocked) != 1 {
		t.Fatalf("%+v", p)
	}
	want := []string{"cycle", "embed", "init", "main", "testdata"}
	if !reflect.DeepEqual(p.Blocked[0].Reasons, want) || p.Blocked[0].Dst != "internal/testdata/branch" {
		t.Fatalf("blocked=%+v want reasons %v", p.Blocked[0], want)
	}
	if got := hardGateReasons("internal/branchx", "internal/branch", Pkg{}, false); len(got) != 0 {
		t.Fatalf("no gates=%v", got)
	}
	// Imports of a different path is not a cycle.
	if got := hardGateReasons("internal/branchx", "internal/branch",
		Pkg{Imports: []string{"internal/branchx", "internal/branch/sub"}}, false); len(got) != 0 {
		t.Fatalf("non-cycle imports=%v", got)
	}
}

func TestRenameAndTargetHelpers(t *testing.T) {
	for _, c := range []struct{ src, fam, exp, want string }{
		{"internal/branch", "branch", "Options", "Options"},
		{"internal/brancha", "branch", "Options", "AOptions"},
		{"internal/execqueue", "exec", "Run", "QueueRun"},
		{"internal/sessiongit", "session", "Open", "GitOpen"},
	} {
		if got := renameSuggestion(c.src, c.fam, c.exp); got != c.want {
			t.Errorf("renameSuggestion(%q)=%q want %q", c.src, got, c.want)
		}
	}
	if dst, fam := targetOf("internal/credstore"); dst != "" || fam != "" {
		t.Errorf("non-family target=%q %q", dst, fam)
	}
	if dst, fam := targetOf("a/b/relayzstd"); dst != "a/b/relay" || fam != "relay" {
		t.Errorf("nested target=%q %q", dst, fam)
	}
	if FamilyOf("bran") != "" || FamilyOf("execution") != "exec" || FamilyOf("sessions") != "session" {
		t.Errorf("prefix edges wrong")
	}
}

func TestApplyStatsRenamedDedupedMoved(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/branchmgmt/x.go", "package branchmgmt\nfunc A() {}\n")
	write(t, root, "internal/branchmgmt/note.txt", "keep?\n")
	write(t, root, "internal/branchmgmt/sub/y.go", "package sub\n")
	write(t, root, "internal/branchpolicy/x.go", "package branchpolicy\nfunc B() {}\n")
	write(t, root, "internal/branchpolicy/same.go", "package branchpolicy\nfunc S() {}\n")
	write(t, root, "internal/branchmgmt/same.go", "package branchmgmt\nfunc S() {}\n")
	plan := Plan([]Pkg{{Path: "internal/branchmgmt"}, {Path: "internal/branchpolicy"}})
	st, err := Apply(root, "example/bridge", plan)
	if err != nil {
		t.Fatal(err)
	}
	// x.go (mgmt) + same.go + renamed policy x.go = 3 moved, 1 deduped, 1 renamed.
	if st.Moved != 3 || st.Deduped != 1 || st.Renamed != 1 || st.RemovedPkgs != 2 || st.CallersRewritten != 0 {
		t.Fatalf("stats=%+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "internal/branch/branchpolicy_x.go")); !strings.Contains(string(b), "package branch\nfunc B()") {
		t.Errorf("renamed body=%s", b)
	}
	if _, err := os.Stat(filepath.Join(root, "internal/branch/note.txt")); !os.IsNotExist(err) {
		t.Errorf("non-go file must not move")
	}
}

func TestApplyErrorsAndEmpty(t *testing.T) {
	root := t.TempDir()
	if st, err := Apply(root, "m", Result{}); err != nil || st != (Stats{}) {
		t.Fatalf("empty apply st=%+v err=%v", st, err)
	}
	// Missing source dir.
	plan := Result{Mergeable: []Move{{Src: "internal/branchmgmt", Dst: "internal/branch"}}}
	if _, err := Apply(root, "m", plan); err == nil {
		t.Fatal("missing src must error")
	}
	// Destination file path is a directory: write must error, nothing moved.
	write(t, root, "internal/branchmgmt/x.go", "package branchmgmt\n")
	if err := os.MkdirAll(filepath.Join(root, "internal/branch/x.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Apply(root, "m", plan)
	if err == nil || st.Moved != 0 || st.RemovedPkgs != 0 {
		t.Fatalf("dst-dir st=%+v err=%v", st, err)
	}
	// Root is a file: MkdirAll dst fails.
	f := filepath.Join(root, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(f, "m", plan); err == nil {
		t.Fatal("file root must error")
	}
	if _, err := rewriteCallers(filepath.Join(root, "nope"), "m", plan.Mergeable); err == nil {
		t.Fatal("walk missing root must error")
	}
	if n, err := rewriteCallers(root, "m", nil); n != 0 || err != nil {
		t.Fatalf("no moves n=%d err=%v", n, err)
	}
}

func TestRewriteHelpers(t *testing.T) {
	if got := rewritePackage("func A() {}\n", "branch"); got != "func A() {}\n" {
		t.Errorf("no package clause changed: %q", got)
	}
	if got := rewritePackage("// c\npackage old\npackage other\n", "relay"); got != "// c\npackage relay\npackage other\n" {
		t.Errorf("only first package clause: %q", got)
	}
	in := "import (\n\t\"a/b\"\n\t\"a/b\"\n\t\"a/c\"\n)\nvar x = 1\nvar x = 1\n"
	want := "import (\n\t\"a/b\"\n\t\"a/c\"\n)\nvar x = 1\nvar x = 1\n"
	if got := dedupImportLines(in); got != want {
		t.Errorf("dedup=%q want %q", got, want)
	}
	if got := dedupImportLines(""); got != "" {
		t.Errorf("empty dedup=%q", got)
	}
}

func TestApplyCallerRewriteOnlyGoAndCounts(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/branchmgmt/x.go", "package branchmgmt\nfunc A() {}\n")
	write(t, root, "internal/app/a.go", "package app\nimport \"example/bridge/internal/branchmgmt\"\nvar _ = branchmgmt.A\n")
	write(t, root, "internal/app/b.go", "package app\nvar _ = 1\n")
	write(t, root, "internal/app/c.txt", "branchmgmt.A \"example/bridge/internal/branchmgmt\"\n")
	plan := Plan([]Pkg{{Path: "internal/branchmgmt"}})
	st, err := Apply(root, "example/bridge", plan)
	if err != nil {
		t.Fatal(err)
	}
	if st.CallersRewritten != 1 || st.Moved != 1 {
		t.Fatalf("stats=%+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "internal/app/c.txt")); !strings.Contains(string(b), "branchmgmt.A") {
		t.Errorf("non-go caller rewritten: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "internal/app/b.go")); string(b) != "package app\nvar _ = 1\n" {
		t.Errorf("unchanged caller modified: %s", b)
	}
}
