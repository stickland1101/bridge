package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/smallfam"
)

// Scenario table (frozen, change_kind=code; unit+regression+wiring):
// S1 happy: mergeable family members -> report counts + net_delta.
// S2 boundary: empty input -> all zero, shortfall=20, reached_20=false.
// S3 error: blocked (embed/collision) counted blocked, never mergeable.
// S4 wiring: scanSmallfamPkgs on a real tree feeds Plan via report.
// S5 regression: duplicate input rows do not double-count (Plan dedup).
func TestSmallfamPlanReport(t *testing.T) {
	pkgs := []smallfam.Pkg{
		{Path: "internal/branchmgmt", Exports: []string{"Open"}},
		{Path: "internal/branchinventory", Exports: []string{"List"}},
		{Path: "internal/execrun", Exports: []string{"Run"}, Embed: true},
		{Path: "internal/sessionstore", Exports: []string{"Get"}},
		{Path: "internal/sessioncache", Exports: []string{"Get"}},
		{Path: "internal/unrelated", Exports: []string{"X"}},
	}
	out := smallfamPlanReport(pkgs)
	for _, want := range []string{
		"smallfam-plan mergeable=2 blocked=3 net_delta=-1",
		"reached_20=false shortfall=19",
		"move internal/branchinventory -> internal/branch",
		"move internal/branchmgmt -> internal/branch",
		"blocked internal/execrun -> internal/exec reasons=embed",
		"blocked internal/sessioncache -> internal/session reasons=export-collision",
		"blocked internal/sessionstore -> internal/session reasons=export-collision",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
}

func TestSmallfamPlanReportEmptyAndDup(t *testing.T) {
	out := smallfamPlanReport(nil)
	if !strings.Contains(out, "mergeable=0 blocked=0 net_delta=0") ||
		!strings.Contains(out, "reached_20=false shortfall=20") {
		t.Fatalf("empty report:\n%s", out)
	}
	dup := []smallfam.Pkg{
		{Path: "internal/relaygate", Exports: []string{"Check"}},
		{Path: "internal/relaygate", Exports: []string{"Check"}},
	}
	out = smallfamPlanReport(dup)
	if !strings.Contains(out, "mergeable=1 blocked=0 net_delta=0") {
		t.Fatalf("dup report:\n%s", out)
	}
}

func TestScanSmallfamPkgsWiring(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/branchmgmt/mgmt.go",
		"package branchmgmt\n\nimport _ \"github.com/stickland1101/bridge/internal/branch\"\n\nfunc Open() {}\nvar hidden int\n")
	write("internal/branchmgmt/mgmt_test.go", "package branchmgmt\n")
	write("internal/branch/branch.go", "package branch\n\ntype Store struct{}\n")
	write("internal/execrun/run.go",
		"package execrun\n\nimport _ \"embed\"\n\n//go:embed x.txt\nvar X string\nfunc init() {}\n")
	pkgs, err := scanSmallfamPkgs(root)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]smallfam.Pkg{}
	for _, p := range pkgs {
		byPath[p.Path] = p
	}
	mgmt, ok := byPath["internal/branchmgmt"]
	if !ok || len(mgmt.Exports) != 1 || mgmt.Exports[0] != "Open" {
		t.Fatalf("branchmgmt scan: %+v", mgmt)
	}
	if len(mgmt.Imports) != 1 || mgmt.Imports[0] != "internal/branch" {
		t.Fatalf("branchmgmt imports: %+v", mgmt.Imports)
	}
	if er := byPath["internal/execrun"]; !er.Embed || !er.Init {
		t.Fatalf("execrun gates: %+v", er)
	}
	out := smallfamPlanReport(pkgs)
	// branchmgmt imports its target -> cycle blocked; execrun embed+init.
	for _, want := range []string{"mergeable=0 blocked=2",
		"blocked internal/branchmgmt -> internal/branch reasons=cycle",
		"blocked internal/execrun -> internal/exec reasons=embed,init"} {
		if !strings.Contains(out, want) {
			t.Fatalf("wiring report missing %q:\n%s", want, out)
		}
	}
	if _, err := scanSmallfamPkgs(filepath.Join(root, "nope")); err == nil {
		t.Fatal("missing root must error")
	}
}
