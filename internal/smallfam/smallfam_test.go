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
