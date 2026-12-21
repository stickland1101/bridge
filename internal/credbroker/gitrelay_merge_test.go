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
// Regression: a merge commit whose fast-forward proof walks through a commit
// that the ancestry mirror grafted (depth-1 fetch of all heads, used to
// resolve thin-pack bases) must not be misjudged non-fast-forward.
//
// Topology (all dates fixed so the walk order is deterministic):
//
//	H (big.txt v1) ── Bo (local old-beta commit)
//	 │                 \
//	Bt (big.txt v2, upstream beta tip) \
//	 │                                   M (merge Bo + F2)
//	F1 (big.txt reverted to v1)        /
//	F2 (upstream fix/feat tip) ───────
//
// HEAD2 (child of M, big.txt v3 = v1-derived) is pushed to beta. Bt IS an
// ancestor of HEAD2 (via F2→F1→Bt), so the push is a true fast-forward.
// The thin pack deltas HEAD2's big.txt against the v1 blob, which is absent
// from the depth-1 beta snapshot: index-pack fails first, the depth-1
// fetch-all-heads fallback grafts F2 (and every other head tip) at the
// shallow boundary, and in that grafted mirror `merge-base --is-ancestor`
// can no longer walk F2→F1→Bt while Bo's parent H is absent. Before the
// fix this was denied CodeNonFastForward; the broker must re-verify in a
// complete mirror before refusing.
// ---------------------------------------------------------------------------

func mergeFixtureContent(style, marker string) string {
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		if style == "a" {
			fmt.Fprintf(&b, "line %05d: payload payload payload payload\n", i)
		} else {
			fmt.Fprintf(&b, "row %05d: COMPLETELY-DIFFERENT zzzzzzzzzzzz\n", i)
		}
	}
	b.WriteString("MARKER=" + marker + "\n")
	return b.String()
}

type mergeFixtureGit struct {
	t    *testing.T
	bin  string
	env  []string
	root string // upstream project root (contains owner/demo.git)
	bare string
	seed string // full local clone holding every object (pack source)
}

func (f *mergeFixtureGit) run(dir string, extra []string, stdin []byte, args ...string) ([]byte, error) {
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

func (f *mergeFixtureGit) must(dir string, extra []string, args ...string) string {
	f.t.Helper()
	out, err := f.run(dir, extra, nil, args...)
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	return string(out)
}

func (f *mergeFixtureGit) commitAt(dir, file, content, msg, date string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.must(dir, nil, "add", file)
	f.must(dir, []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit", "-q", "-m", msg)
	return strings.TrimSpace(f.must(dir, nil, "rev-parse", "HEAD"))
}

func dateAt(sec string) string { return "2026-01-01T00:00:" + sec + "Z" }

// buildMergeFixture seeds upstream beta=Bt and fix/feat=F2 and returns a
// fixture whose seed clone also holds Bo, M and HEAD2 as described above,
// plus a divergent commit D (parent H only) for the true-non-FF case.
func buildMergeFixture(t *testing.T) *mergeFixtureGit {
	t.Helper()
	bin := requireGit(t)
	tmp := t.TempDir()
	f := &mergeFixtureGit{t: t, bin: bin}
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
		"GIT_AUTHOR_NAME=merge-test",
		"GIT_AUTHOR_EMAIL=merge-test@controller.invalid",
		"GIT_COMMITTER_NAME=merge-test",
		"GIT_COMMITTER_EMAIL=merge-test@controller.invalid",
	}
	_ = os.MkdirAll(filepath.Join(tmp, "home"), 0o755)
	f.must("", nil, "init", "--bare", "-q", f.bare)
	f.seed = filepath.Join(tmp, "seed")
	f.must("", nil, "clone", "-q", f.bare, f.seed)

	v1 := mergeFixtureContent("a", "v1")
	v2 := mergeFixtureContent("b", "v2")
	v3 := mergeFixtureContent("a", "v3")

	f.must(f.seed, nil, "checkout", "-q", "-b", "beta")
	h := f.commitAt(f.seed, "big.txt", v1, "H", dateAt("01"))
	bt := f.commitAt(f.seed, "big.txt", v2, "Bt", dateAt("02"))
	f.must(f.seed, nil, "push", "-q", "origin", "HEAD:refs/heads/beta")

	f.must(f.seed, nil, "checkout", "-q", "-b", "fix/feat", bt)
	f.commitAt(f.seed, "big.txt", v1, "F1 revert big to v1", dateAt("10"))
	f2 := f.commitAt(f.seed, "F2.md", "f2\n", "F2", dateAt("11"))
	f.must(f.seed, nil, "push", "-q", "origin", "HEAD:refs/heads/fix/feat")

	// Divergent commit: child of H only. Bt is NOT its ancestor.
	f.must(f.seed, nil, "checkout", "-q", "-b", "divergent", h)
	div := f.commitAt(f.seed, "DIV.md", "div\n", "D divergent", dateAt("03"))

	// Local merge on an old-beta side branch: Bo (child of H), merged with F2.
	f.must(f.seed, nil, "checkout", "-q", "-B", "localbeta", h)
	bo := f.commitAt(f.seed, "BO.md", "bo\n", "Bo", dateAt("05"))
	mergeEnv := []string{"GIT_AUTHOR_DATE=" + dateAt("20"), "GIT_COMMITTER_DATE=" + dateAt("20")}
	f.must(f.seed, mergeEnv, "merge", "-q", "--no-edit", f2)
	head2 := f.commitAt(f.seed, "big.txt", v3, "V3", dateAt("21"))

	// Sanity: HEAD2 is feature-divergent history containing Bt; D does not.
	if err := func() error { _, e := f.run(f.seed, nil, nil, "merge-base", "--is-ancestor", bt, head2); return e }(); err != nil {
		t.Fatalf("fixture premise broken: Bt must be ancestor of HEAD2 in full graph: %v", err)
	}
	if _, e := f.run(f.seed, nil, nil, "merge-base", "--is-ancestor", bt, div); e == nil {
		t.Fatalf("fixture premise broken: Bt must NOT be ancestor of divergent commit")
	}
	_ = bo
	t.Logf("fixture H=%s Bt=%s F2=%s HEAD2=%s DIV=%s", h, bt, f2, head2, div)
	// Stash ids on the fixture via well-known files in seed/.merge-ids.
	ids := map[string]string{"H": h, "Bt": bt, "F2": f2, "HEAD2": head2, "DIV": div, "Bo": bo}
	var sb strings.Builder
	for _, k := range []string{"H", "Bt", "F2", "HEAD2", "DIV", "Bo"} {
		fmt.Fprintf(&sb, "%s=%s\n", k, ids[k])
	}
	if err := os.WriteFile(filepath.Join(f.seed, ".merge-ids"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *mergeFixtureGit) ids() map[string]string {
	raw, err := os.ReadFile(filepath.Join(f.seed, ".merge-ids"))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		out[k] = v
	}
	return out
}

func (f *mergeFixtureGit) thinPack(newOID, exclude string) []byte {
	f.t.Helper()
	in := newOID + "\n^" + exclude + "\n"
	out, err := f.run(f.seed, nil, []byte(in), "pack-objects", "--stdout", "--thin", "--revs")
	if err != nil {
		f.t.Fatalf("pack-objects: %v", err)
	}
	return out
}

func mergeTestRelay(t *testing.T, f *mergeFixtureGit) (*GitRelay, *gitRoute) {
	t.Helper()
	const secret = "merge-fixture-upstream-secret"
	t.Setenv("CREDBROKER_TEST_MERGE_TOKEN", secret)
	entry := Entry{
		Name:     "git/test",
		Upstream: f.root, // local path root; checkAncestry appends /owner/demo.git
		Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_MERGE_TOKEN",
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
	if g.gitBin == "" {
		t.Skip("git binary not available")
	}
	rt := &gitRoute{entryName: "git/test", entry: entry, repo: "owner/demo.git", repoEsc: "owner/demo.git", op: OpPush}
	return g, rt
}

// TestCheckAncestryMergeViaFeatureChainThinPack is the regression test for
// the colab/OA single-merge false deny: the fast-forward proof must survive
// thin-pack base resolution grafting the feature tip in the depth-1 mirror.
func TestCheckAncestryMergeViaFeatureChainThinPack(t *testing.T) {
	f := buildMergeFixture(t)
	ids := f.ids()
	g, rt := mergeTestRelay(t, f)

	pack := f.thinPack(ids["HEAD2"], ids["Bt"])
	cmds := []pushCommand{{Old: ids["Bt"], New: ids["HEAD2"], Ref: "refs/heads/beta"}}
	if d := g.checkAncestry(context.Background(), rt, cmds, pack); d != nil {
		t.Fatalf("valid merge fast-forward misjudged: code=%s hint=%q", d.Code, d.Hint)
	}
}

// TestCheckAncestryTrueNonFastForwardStillDenied proves the deepen-and-retry
// path does not weaken the gate: a divergent head (the force-push shape)
// is still refused as non-fast-forward after verification in a complete
// mirror.
func TestCheckAncestryTrueNonFastForwardStillDenied(t *testing.T) {
	f := buildMergeFixture(t)
	ids := f.ids()
	g, rt := mergeTestRelay(t, f)

	pack := f.thinPack(ids["DIV"], ids["Bt"])
	cmds := []pushCommand{{Old: ids["Bt"], New: ids["DIV"], Ref: "refs/heads/beta"}}
	d := g.checkAncestry(context.Background(), rt, cmds, pack)
	if d == nil {
		t.Fatalf("true non-fast-forward must be denied")
	}
	if d.Code != CodeNonFastForward {
		t.Fatalf("want non-fast-forward deny, got code=%s hint=%q", d.Code, d.Hint)
	}
}

// ---------------------------------------------------------------------------
// End-to-end through the relay: single merge and multi-merge pushes to the
// merge-bound beta ref. (Force, delete, direct main/beta without a merge
// grant remain covered by TestE2EDenyMatrix / TestE2EThinPackPushAncestry.)
// ---------------------------------------------------------------------------

func mergeBetaGrants() []Grant {
	return []Grant{{
		Entry: "git/test", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"}, MergeRef: MergeRefBeta,
	}}
}

func authFetchMerge(t *testing.T, e *e2e, work string, extra ...string) {
	t.Helper()
	args := append(authArgs(e.token), "fetch", "-q")
	args = append(args, extra...)
	e.mustRun(work, args...)
}

func seedBetaAndFeatures(t *testing.T, e *e2e) (betaTip string) {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "seed-merge")
	e.mustRun("", "clone", "-q", e.bare, seed)
	e.mustRun(seed, "checkout", "-q", "-b", "beta")
	e.commit(seed, "B1.md", "b1\n", "B1")
	b1 := strings.TrimSpace(mustStdout(t, seed, e, "rev-parse", "HEAD"))
	e.commit(seed, "B2.md", "b2\n", "B2")
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/beta")
	for i, feat := range []struct{ branch, file string }{
		{"fix/feat1", "FEAT1.md"}, {"fix/feat2", "FEAT2.md"}, {"fix/feat3", "FEAT3.md"},
	} {
		e.mustRun(seed, "checkout", "-q", "-b", feat.branch, b1)
		e.commit(seed, feat.file, fmt.Sprintf("feat%d\n", i+1), feat.branch)
		e.mustRun(seed, "push", "-q", "origin", "HEAD:"+"refs/heads/"+feat.branch)
	}
	return e.bareRev("refs/heads/beta")
}

func TestE2EMergeCommitPushToBeta(t *testing.T) {
	e := newE2E(t, mergeBetaGrants())
	seedBetaAndFeatures(t, e)

	work := e.clone("merge-work")
	authFetchMerge(t, e, work, "origin",
		"beta:refs/remotes/origin/beta",
		"fix/feat1:refs/remotes/origin/fix/feat1",
		"fix/feat2:refs/remotes/origin/fix/feat2",
		"fix/feat3:refs/remotes/origin/fix/feat3")

	pushBeta := func(stage string) string {
		t.Helper()
		head := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
		if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/beta")...); err != nil {
			if ev := e.lastDeny(); ev != nil {
				t.Logf("%s deny code=%s scope=%s detail=%s", stage, ev.Code, ev.Scope, ev.Detail)
			}
			t.Fatalf("%s: merge push to beta must succeed: %v\n%s", stage, err, out)
		}
		if got := e.bareRev("refs/heads/beta"); got != head {
			t.Fatalf("%s: upstream beta=%s want %s", stage, got, head)
		}
		return head
	}

	// Single merge: local merge of fix/feat1 into beta, push the merge commit.
	e.mustRun(work, "checkout", "-q", "-B", "beta", "origin/beta")
	e.mustRun(work, "merge", "-q", "--no-edit", "origin/fix/feat1")
	if parents := strings.Fields(strings.TrimSpace(mustStdout(t, work, e, "rev-list", "--parents", "-n", "1", "HEAD"))); len(parents) != 3 {
		t.Fatalf("single-merge stage: want merge commit with 2 parents, got %v", parents)
	}
	pushBeta("single merge")

	// Multi-merge: two further sequential merges on top, one push of the
	// resulting head (a chain of merge commits) to beta.
	e.mustRun(work, "merge", "-q", "--no-edit", "origin/fix/feat2")
	e.mustRun(work, "merge", "-q", "--no-edit", "origin/fix/feat3")
	pushBeta("multi merge")

	// The merge-bound ref must not widen into a direct protected-ref push:
	// main stays protected (no merge grant can name it).
	e.commit(work, "MAIN.md", "main\n", "would-be main")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/main")...); err == nil {
		t.Fatalf("direct push to main must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) || ev.Scope != "refs/heads/main" {
		t.Fatalf("want protected-ref deny on main, got %+v", ev)
	}
}
