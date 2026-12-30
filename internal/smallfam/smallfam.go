// Package smallfam plans and applies the merge of the branch/exec/session/
// relay small-package families into one target package per family
// (internal/branch, internal/exec, internal/session, internal/relay).
//
// It is deliberately conservative: a source package is mergeable only when
// every hard gate passes (not main, no go:embed, no init side effects, no
// import cycle with the target, no exported-name collision inside the
// family batch or with the target, not testdata). Blocked packages stay put
// and carry reasons plus rename suggestions for a later batch; nothing is
// force-merged to hit the -20 package target, and the shortfall is reported.
package smallfam

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// families is the single source of truth (blue: one table, no per-family
// switch/map copies to drift).
var families = []string{"branch", "exec", "session", "relay"}

// Pkg is the scanner's view of one package. Path is slash-separated and
// module-relative (e.g. "internal/branchmgmt").
type Pkg struct {
	Path     string
	Exports  []string
	Imports  []string // module-relative import paths
	Main     bool
	Embed    bool
	Init     bool
	Testdata bool
}

// Move is one mergeable source -> target pair.
type Move struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// Blocked is a family member held for a later batch.
type Blocked struct {
	Src     string            `json:"src"`
	Dst     string            `json:"dst"`
	Reasons []string          `json:"reasons"`
	Renames map[string]string `json:"renames,omitempty"` // export -> suggested name
}

// Result is a deterministic merge plan with package-count accounting.
type Result struct {
	Mergeable []Move    `json:"mergeable"`
	Blocked   []Blocked `json:"blocked"`
	NetDelta  int       `json:"net_delta"` // -sources + newly created targets
	Reached20 bool      `json:"reached_20"`
	Shortfall int       `json:"shortfall"` // packages still needed for -20
}

// FamilyOf returns the family for a package basename, or "" when the
// basename is a family target itself or belongs to no family.
func FamilyOf(base string) string {
	for _, fam := range families {
		if base != fam && strings.HasPrefix(base, fam) {
			return fam
		}
	}
	return ""
}

func targetOf(p string) (dst, fam string) {
	fam = FamilyOf(path.Base(p))
	if fam == "" {
		return "", ""
	}
	return path.Join(path.Dir(p), fam), fam
}

// Plan classifies family members into mergeable/blocked and accounts the
// net package delta. Input order and duplicates do not affect the result.
func Plan(pkgs []Pkg) Result {
	byPath := map[string]Pkg{}
	existing := map[string]bool{}
	for _, p := range pkgs {
		byPath[p.Path] = p
		existing[p.Path] = true
	}
	// Export owners per target, seeded with the target's own exports.
	owners := map[string]map[string]string{}
	owner := func(dst, exp string) string {
		if owners[dst] == nil {
			owners[dst] = map[string]string{}
			if t, ok := byPath[dst]; ok {
				for _, e := range t.Exports {
					owners[dst][e] = dst
				}
			}
		}
		return owners[dst][exp]
	}

	var srcs []string
	for p := range byPath {
		if dst, _ := targetOf(p); dst != "" {
			srcs = append(srcs, p)
		}
	}
	slices.Sort(srcs)

	// First pass: collisions (same export from two sources, or vs target).
	collide := map[string]map[string]string{} // src -> export -> rename
	for _, src := range srcs {
		dst, fam := targetOf(src)
		for _, exp := range byPath[src].Exports {
			if o := owner(dst, exp); o != "" && o != src {
				if collide[src] == nil {
					collide[src] = map[string]string{}
				}
				collide[src][exp] = renameSuggestion(src, fam, exp)
				if o != dst { // the earlier source is blocked too
					if collide[o] == nil {
						collide[o] = map[string]string{}
					}
					collide[o][exp] = renameSuggestion(o, fam, exp)
				}
			} else {
				owners[dst][exp] = src
			}
		}
	}

	var res Result
	newTargets := map[string]bool{}
	for _, src := range srcs {
		dst, _ := targetOf(src)
		p := byPath[src]
		reasons := hardGateReasons(src, dst, p, len(collide[src]) > 0)
		if len(reasons) > 0 {
			slices.Sort(reasons)
			res.Blocked = append(res.Blocked, Blocked{Src: src, Dst: dst, Reasons: reasons, Renames: collide[src]})
			continue
		}
		res.Mergeable = append(res.Mergeable, Move{Src: src, Dst: dst})
		if !existing[dst] {
			newTargets[dst] = true
		}
	}
	res.NetDelta = -len(res.Mergeable) + len(newTargets)
	res.Reached20 = res.NetDelta <= -20
	if !res.Reached20 {
		res.Shortfall = 20 + res.NetDelta
	}
	return res
}


// hardGateReasons is the single hard-gate table (blue: extracted from Plan,
// tests unchanged); any hit holds the package for a later batch.
func hardGateReasons(src, dst string, p Pkg, collision bool) []string {
	var reasons []string
	for _, g := range []struct {
		hit  bool
		name string
	}{
		{p.Main, "main"}, {p.Embed, "embed"}, {p.Init, "init"},
		{p.Testdata || strings.Contains(src, "/testdata"), "testdata"},
		{slices.Contains(p.Imports, dst), "cycle"},
		{collision, "export-collision"},
	} {
		if g.hit {
			reasons = append(reasons, g.name)
		}
	}
	return reasons
}

// renameSuggestion: branchinventory.Options -> InventoryOptions.
func renameSuggestion(src, fam, exp string) string {
	suffix := strings.TrimPrefix(path.Base(src), fam)
	if suffix == "" {
		return exp
	}
	return strings.ToUpper(suffix[:1]) + suffix[1:] + exp
}

// Stats reports what Apply actually did.
type Stats struct {
	Moved            int `json:"moved"`
	Deduped          int `json:"deduped"` // identical same-name files kept once (blue)
	Renamed          int `json:"renamed"` // same-name different-body files prefixed
	CallersRewritten int `json:"callers_rewritten"`
	RemovedPkgs      int `json:"removed_pkgs"`
}

// Apply executes the mergeable moves under root (module = module path for
// import rewriting). Blocked packages are untouched. Function bodies are
// never edited: only the package clause, file location/name, and caller
// import paths/qualifiers change.
func Apply(root, module string, plan Result) (Stats, error) {
	var st Stats
	for _, mv := range plan.Mergeable {
		srcDir := filepath.Join(root, filepath.FromSlash(mv.Src))
		dstDir := filepath.Join(root, filepath.FromSlash(mv.Dst))
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return st, err
		}
		entries, err := os.ReadDir(srcDir)
		if err != nil {
			return st, err
		}
		fam := path.Base(mv.Dst)
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
			if err != nil {
				return st, err
			}
			body := rewritePackage(string(raw), fam)
			dstFile := filepath.Join(dstDir, e.Name())
			if old, err := os.ReadFile(dstFile); err == nil {
				if string(old) == body {
					st.Deduped++
					continue
				}
				dstFile = filepath.Join(dstDir, path.Base(mv.Src)+"_"+e.Name())
				st.Renamed++
			}
			if err := os.WriteFile(dstFile, []byte(body), 0o644); err != nil {
				return st, err
			}
			st.Moved++
		}
		if err := os.RemoveAll(srcDir); err != nil {
			return st, err
		}
		st.RemovedPkgs++
	}
	n, err := rewriteCallers(root, module, plan.Mergeable)
	st.CallersRewritten = n
	return st, err
}

func rewritePackage(body, fam string) string {
	lines := strings.SplitAfter(body, "\n")
	for i, ln := range lines {
		if _, ok := strings.CutPrefix(ln, "package "); ok {
			lines[i] = "package " + fam + "\n"
			break
		}
	}
	return strings.Join(lines, "")
}

func rewriteCallers(root, module string, moves []Move) (int, error) {
	if len(moves) == 0 {
		return 0, nil
	}
	changed := 0
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		body := string(raw)
		for _, mv := range moves {
			body = strings.ReplaceAll(body, `"`+module+"/"+mv.Src+`"`, `"`+module+"/"+mv.Dst+`"`)
			body = strings.ReplaceAll(body, path.Base(mv.Src)+".", path.Base(mv.Dst)+".")
		}
		body = dedupImportLines(body)
		if body != string(raw) {
			changed++
			return os.WriteFile(p, []byte(body), 0o644)
		}
		return nil
	})
	return changed, err
}

// dedupImportLines drops exact duplicate quoted import lines (two sources
// of one family collapse to a single target import).
func dedupImportLines(body string) string {
	seen := map[string]bool{}
	var out []string
	for _, ln := range strings.SplitAfter(body, "\n") {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, `"`) && strings.HasSuffix(trim, `"`) {
			if seen[trim] {
				continue
			}
			seen[trim] = true
		}
		out = append(out, ln)
	}
	return strings.Join(out, "")
}
