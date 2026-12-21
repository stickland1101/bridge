package credbroker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Large-repo / many-heads fast-forward proofs (5276) and second-parent
// merge tips (5277).
//
// The 5276 failure was a plain fast-forward update on an existing ref of a
// large repo timing out at 90s inside checkAncestry: the old code fetched
// a depth-1 snapshot (trees+blobs) of the tip and, on any hiccup, every
// head's snapshot. These tests build a many-head upstream carrying large
// blobs and use a wrapper git binary that logs every git invocation the
// broker makes, so "no snapshot fetch happened" is asserted from the
// broker's own command log, not from wall-clock luck:
//
//   - existing-ref FF: zero fetch commands (tip OID via ls-remote + the
//     pack's own parent edges are the whole proof);
//   - divergent (force-shaped) update: denied, with fetches limited to
//     single-OID / single-ref commit-only forms — never refs/heads/*
//     and never a depth-1 snapshot;
//   - merge whose tip is the second parent, with the first parent object
//     absent from the mirror: proven by OID, still zero fetches;
//   - ref creation: no pack indexing and no fetch at all (there is no
//     upstream tip to be fast-forward *of*; upstream receive-pack still
//     validates the pack), which is the path 5276's new-branch push took
//     before it succeeded slowly and the FF update timed out.
// ---------------------------------------------------------------------------

type ffFixture struct {
	t      testing.TB
	bin    string
	env    []string
	root   string
	bare   string
	seed   string
	rootID string // R
	betaID string // Bt
	ffID   string // child of Bt
	divID  string // child of R only (Bt is not its ancestor)
}

func ffBigContent(style, marker string, lines int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		if style == "a" {
			fmt.Fprintf(&b, "line %06d: payload payload payload payload\n", i)
		} else {
			fmt.Fprintf(&b, "row %06d: COMPLETELY-DIFFERENT zzzzzzzzzzzz\n", i)
		}
	}
	b.WriteString("MARKER=" + marker + "\n")
	return b.String()
}

func (f *ffFixture) run(dir string, extra []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.Command(f.bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(append([]string{}, f.env...), extra...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s: %w\n%s", strings.Join(args, " "), err, errb.String())
	}
	return out.Bytes(), nil
}

func (f *ffFixture) must(dir string, extra []string, args ...string) string {
	f.t.Helper()
	out, err := f.run(dir, extra, nil, args...)
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	return string(out)
}

func (f *ffFixture) commitAt(dir, file, content, msg, date string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.must(dir, nil, "add", file)
	f.must(dir, []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit", "-q", "-m", msg)
	return strings.TrimSpace(f.must(dir, nil, "rev-parse", "HEAD"))
}

// buildFFFixture seeds upstream beta=Bt plus `heads` many/head-* branches
// (each carrying its own large blob), a local FF child of Bt, and a local
// divergent commit whose only parent is the root R.
func buildFFFixture(t testing.TB, heads int) *ffFixture {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	tmp := t.TempDir()
	f := &ffFixture{t: t, bin: bin}
	f.root = filepath.Join(tmp, "uproot")
	f.bare = filepath.Join(f.root, "owner", "demo.git")
	if err := os.MkdirAll(filepath.Dir(f.bare), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = []string{
		"HOME=" + filepath.Join(tmp, "home"),
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=ff-test",
		"GIT_AUTHOR_EMAIL=ff-test@controller.invalid",
		"GIT_COMMITTER_NAME=ff-test",
		"GIT_COMMITTER_EMAIL=ff-test@controller.invalid",
	}
	_ = os.MkdirAll(filepath.Join(tmp, "home"), 0o755)
	f.must("", nil, "init", "--bare", "-q", f.bare)
	f.seed = filepath.Join(tmp, "seed")
	f.must("", nil, "clone", "-q", f.bare, f.seed)

	f.must(f.seed, nil, "checkout", "-q", "-b", "beta")
	f.rootID = f.commitAt(f.seed, "README.md", "root\n", "R", dateAt("01"))
	f.betaID = f.commitAt(f.seed, "big.txt", ffBigContent("b", "beta", 12000), "Bt", dateAt("02"))
	f.must(f.seed, nil, "push", "-q", "origin", "HEAD:refs/heads/beta")

	for i := 0; i < heads; i++ {
		branch := fmt.Sprintf("many/head-%d", i)
		f.must(f.seed, nil, "checkout", "-q", "-b", branch, f.betaID)
		style := "a"
		if i%2 == 1 {
			style = "b"
		}
		f.commitAt(f.seed, fmt.Sprintf("big-%d.txt", i), ffBigContent(style, fmt.Sprint(i), 12000),
			fmt.Sprintf("head-%d", i), dateAt(fmt.Sprintf("1%d", i)))
		f.must(f.seed, nil, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	}

	f.must(f.seed, nil, "checkout", "-q", "beta")
	f.ffID = f.commitAt(f.seed, "small.txt", "ff\n", "FF child of Bt", dateAt("30"))
	f.must(f.seed, nil, "checkout", "-q", "-b", "divergent", f.rootID)
	f.divID = f.commitAt(f.seed, "DIV.md", "div\n", "D divergent", dateAt("03"))
	f.must(f.seed, nil, "checkout", "-q", "beta")
	return f
}

// packFF builds a self-contained (non-thin) pack of newOID excluding the
// given commits, the shape a normal push sends after thin-pack is dropped
// from the advertisement.
func (f *ffFixture) packFF(newOID string, exclude ...string) []byte {
	f.t.Helper()
	var in strings.Builder
	in.WriteString(newOID + "\n")
	for _, e := range exclude {
		in.WriteString("^" + e + "\n")
	}
	out, err := f.run(f.seed, nil, []byte(in.String()), "pack-objects", "--stdout", "--revs")
	if err != nil {
		f.t.Fatalf("pack-objects: %v", err)
	}
	return out
}

// ffTestRelay builds a GitRelay whose upstream is the fixture's local root.
// If logPath is non-empty, gitBin is replaced by a wrapper that appends
// every invocation's arguments to that file before exec'ing real git.
func ffTestRelay(t testing.TB, f *ffFixture, logPath string) (*GitRelay, *gitRoute) {
	t.Helper()
	const secret = "ff-fixture-upstream-secret"
	_ = os.Setenv("CREDBROKER_TEST_FF_TOKEN", secret)
	entry := Entry{
		Name:     "git/test",
		Upstream: f.root,
		Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_FF_TOKEN",
	}
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	g := NewGitRelay(store, audit, map[string]Entry{"git/test": entry})
	if logPath != "" {
		script := filepath.Join(t.TempDir(), "gitwrap.sh")
		content := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logPath + "\nexec " + f.bin + " \"$@\"\n"
		if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		g.gitBin = script
	}
	rt := &gitRoute{entryName: "git/test", entry: entry, repo: "owner/demo.git", repoEsc: "owner/demo.git", op: OpPush}
	return g, rt
}

func readBrokerGitLog(t testing.TB, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read broker git log: %v", err)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func assertNoFetchSnapshot(t testing.TB, lines []string) {
	t.Helper()
	for _, l := range lines {
		if strings.Contains(l, "refs/heads/*") {
			t.Fatalf("broker fetched all heads at once: %q", l)
		}
		if strings.Contains(l, "--depth=1") || strings.Contains(l, "--depth 1") {
			t.Fatalf("broker fetched a depth-1 snapshot: %q", l)
		}
	}
}

func countFetches(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "fetch ") {
			n++
		}
	}
	return n
}

// TestCheckAncestryExistingRefFFManyHeads proves a fast-forward on an
// existing ref of a many-head, large-blob repo with zero object fetches:
// ls-remote for the tip OID plus the pack's parent edge (FF's parent is
// Bt itself) is the entire proof.
func TestCheckAncestryExistingRefFFManyHeads(t *testing.T) {
	f := buildFFFixture(t, 8)
	logPath := filepath.Join(t.TempDir(), "broker-git.log")
	g, rt := ffTestRelay(t, f, logPath)

	pack := f.packFF(f.ffID, f.betaID)
	cmds := []pushCommand{{Old: f.betaID, New: f.ffID, Ref: "refs/heads/beta"}}
	if d := g.checkAncestry(context.Background(), rt, cmds, pack); d != nil {
		t.Fatalf("existing-ref FF on many-head repo must be allowed: code=%s hint=%q", d.Code, d.Hint)
	}
	lines := readBrokerGitLog(t, logPath)
	assertNoFetchSnapshot(t, lines)
	if n := countFetches(lines); n != 0 {
		t.Fatalf("FF proof must not fetch any objects, saw %d fetch lines: %v", n, lines)
	}
}

// TestCheckAncestryDivergentManyHeadsStillDenied proves the force-push
// shape is still refused (after walking to the root with the tip never
// reached), and that the expansion fetches stay single-target: no
// all-heads refspec, no depth-1 snapshots.
func TestCheckAncestryDivergentManyHeadsStillDenied(t *testing.T) {
	f := buildFFFixture(t, 8)
	logPath := filepath.Join(t.TempDir(), "broker-git.log")
	g, rt := ffTestRelay(t, f, logPath)

	pack := f.packFF(f.divID, f.betaID)
	cmds := []pushCommand{{Old: f.betaID, New: f.divID, Ref: "refs/heads/beta"}}
	d := g.checkAncestry(context.Background(), rt, cmds, pack)
	if d == nil {
		t.Fatalf("divergent (force-shaped) update must be denied")
	}
	if d.Code != CodeNonFastForward || d.Scope != "refs/heads/beta" {
		t.Fatalf("want non-fast-forward deny on beta, got code=%s scope=%s hint=%q", d.Code, d.Scope, d.Hint)
	}
	lines := readBrokerGitLog(t, logPath)
	assertNoFetchSnapshot(t, lines)
}

// TestCheckAncestrySecondParentTipByID is the 5277 shape: the upstream tip
// Bt is the *second* parent of a merge on the pushed history, and the
// first parent's object is not in the pack/mirror at all (both parents'
// histories were excluded as haves). merge-base --is-ancestor cannot
// decide this with a missing object in the graph; the OID walker proves
// it the moment Bt is reached by ID — with zero fetches.
func TestCheckAncestrySecondParentTipByID(t *testing.T) {
	f := buildFFFixture(t, 2)

	// X on its own branch out of R; upstream knows it as a head.
	f.must(f.seed, nil, "checkout", "-q", "-b", "sideout", f.rootID)
	x := f.commitAt(f.seed, "SIDE.md", "side\n", "X", dateAt("04"))
	f.must(f.seed, nil, "push", "-q", "origin", "HEAD:refs/heads/sideout")

	// M merges Bt into sideout: parents [X, Bt]; Bt is second parent.
	f.must(f.seed, []string{"GIT_AUTHOR_DATE=" + dateAt("20"), "GIT_COMMITTER_DATE=" + dateAt("20")}, "merge", "-q", "--no-edit", f.betaID)
	mergeID := strings.TrimSpace(f.must(f.seed, nil, "rev-parse", "HEAD"))
	if parents := strings.Fields(strings.TrimSpace(f.must(f.seed, nil, "rev-list", "--parents", "-n", "1", "HEAD"))); len(parents) != 3 || parents[1] != x || parents[2] != f.betaID {
		t.Fatalf("fixture premise: want parents [M X Bt], got %v", parents)
	}
	child := f.commitAt(f.seed, "CHILD.md", "child\n", "child of merge", dateAt("21"))

	logPath := filepath.Join(t.TempDir(), "broker-git.log")
	g, rt := ffTestRelay(t, f, logPath)

	// Pack excludes both parents' histories: X and Bt objects are absent.
	pack := f.packFF(child, f.betaID, x)
	_ = mergeID
	cmds := []pushCommand{{Old: f.betaID, New: child, Ref: "refs/heads/beta"}}
	if d := g.checkAncestry(context.Background(), rt, cmds, pack); d != nil {
		t.Fatalf("second-parent tip FF must be allowed: code=%s hint=%q", d.Code, d.Hint)
	}
	lines := readBrokerGitLog(t, logPath)
	assertNoFetchSnapshot(t, lines)
	if n := countFetches(lines); n != 0 {
		t.Fatalf("second-parent proof must not fetch any objects, saw %d fetch lines: %v", n, lines)
	}
}

// TestCheckAncestryNewRefSkipsPackIndexing: for a ref that does not exist
// upstream there is no tip to be a fast-forward of, so the broker must not
// index the pack or fetch anything — even a garbage pack is left for
// upstream receive-pack to judge. (5276's new-branch push succeeded only
// after the old code paid for indexing + fetch-all-heads fallbacks.)
func TestCheckAncestryNewRefSkipsPackIndexing(t *testing.T) {
	f := buildFFFixture(t, 3)
	logPath := filepath.Join(t.TempDir(), "broker-git.log")
	g, rt := ffTestRelay(t, f, logPath)

	cmds := []pushCommand{{Old: strings.Repeat("0", 40), New: strings.Repeat("a", 40), Ref: "refs/heads/fix/brand-new"}}
	if d := g.checkAncestry(context.Background(), rt, cmds, []byte("not a packfile")); d != nil {
		t.Fatalf("ref creation must not be ancestry-denied: code=%s hint=%q", d.Code, d.Hint)
	}
	lines := readBrokerGitLog(t, logPath)
	for _, l := range lines {
		if strings.HasPrefix(l, "fetch ") || strings.HasPrefix(l, "index-pack ") {
			t.Fatalf("ref creation must not fetch or index, saw: %q (all: %v)", l, lines)
		}
	}
}

// TestScanPackRefDeltaBases exercises the thin-pack base scanner on a
// real thin pack (merge fixture): it must recover at least one 40-hex
// REF_DELTA base, and reject garbage.
func TestScanPackRefDeltaBases(t *testing.T) {
	f := buildMergeFixture(t)
	ids := f.ids()
	pack := f.thinPack(ids["HEAD2"], ids["Bt"])

	bases, err := scanPackRefDeltaBases(pack)
	if err != nil {
		t.Fatalf("scan thin pack: %v", err)
	}
	if len(bases) == 0 {
		t.Fatalf("thin pack must yield at least one REF_DELTA base")
	}
	for _, b := range bases {
		if !isHexOID(b) {
			t.Fatalf("base %q is not a hex OID", b)
		}
	}
	if _, err := scanPackRefDeltaBases([]byte("not a pack")); err == nil {
		t.Fatalf("garbage pack must be rejected by the scanner")
	}
	t.Logf("thin pack REF_DELTA bases=%d first=%s", len(bases), bases[0])
}

// BenchmarkCheckAncestryExistingRefFFManyHeads measures the existing-ref
// FF proof on a many-head repo with large blobs: ls-remote + local index
// + walker, with no object fetches (see TestCheckAncestryExistingRefFFManyHeads).
func BenchmarkCheckAncestryExistingRefFFManyHeads(b *testing.B) {
	f := buildFFFixture(b, 8)
	g, rt := ffTestRelay(b, f, "")
	pack := f.packFF(f.ffID, f.betaID)
	cmds := []pushCommand{{Old: f.betaID, New: f.ffID, Ref: "refs/heads/beta"}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if d := g.checkAncestry(context.Background(), rt, cmds, pack); d != nil {
			b.Fatalf("FF proof denied: code=%s hint=%q", d.Code, d.Hint)
		}
	}
}
