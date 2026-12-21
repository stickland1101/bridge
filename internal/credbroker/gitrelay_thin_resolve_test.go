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

// thinResolveFixture builds an upstream with two branches:
//
//	H -- Bt (beta, big.txt v1)
//	 \-- F2 (fix/feat, big.txt v2, large delta-friendly blob)
//
// plus a local merge commit N (child of merge(Bt, F2)) whose big.txt v3 is
// delta-compressed against F2's v2 blob. Pushing N to beta therefore sends a
// thin pack whose REF_DELTA base is a blob on the tip of the non-updated
// fix/feat branch.
type thinResolveFixture struct {
	t        *testing.T
	gitBin   string
	env      []string
	root     string
	bare     string
	seed     string
	betaTip  string
	featTip  string
	newTip   string
	baseBlob string
}

func (f *thinResolveFixture) run(dir string, stdin []byte, args ...string) (string, error) {
	cmd := exec.Command(f.gitBin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append([]string{}, f.env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s: %w\n%s", strings.Join(args, " "), err, errb.String())
	}
	return out.String(), nil
}

func (f *thinResolveFixture) must(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.run(dir, nil, args...)
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	return out
}

func (f *thinResolveFixture) commit(dir, file, content, msg string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.must(dir, "add", file)
	f.must(dir, "commit", "-q", "-m", msg)
	return strings.TrimSpace(f.must(dir, "rev-parse", "HEAD"))
}

func buildThinResolveFixture(t *testing.T) *thinResolveFixture {
	t.Helper()
	gitBin := requireGit(t)
	tmp := t.TempDir()
	f := &thinResolveFixture{t: t, gitBin: gitBin, root: filepath.Join(tmp, "uproot")}
	f.bare = filepath.Join(f.root, "owner", "demo.git")
	if err := os.MkdirAll(filepath.Dir(f.bare), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=thin-resolve-test",
		"GIT_AUTHOR_EMAIL=thin-resolve-test@controller.invalid",
		"GIT_COMMITTER_NAME=thin-resolve-test",
		"GIT_COMMITTER_EMAIL=thin-resolve-test@controller.invalid",
	}
	f.must("", "init", "--bare", "-q", f.bare)
	f.seed = filepath.Join(tmp, "seed")
	f.must("", "clone", "-q", f.bare, f.seed)

	f.must(f.seed, "checkout", "-q", "-b", "beta")
	var other strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&other, "unrelated initial row %05d abcdefghijklmnopqrstuvwxyz\n", i)
	}
	f.commit(f.seed, "big.txt", other.String(), "H")
	f.betaTip = f.commit(f.seed, "beta.txt", "beta\n", "Bt")
	f.must(f.seed, "push", "-q", "origin", "HEAD:refs/heads/beta")

	f.must(f.seed, "checkout", "-q", "-b", "fix/feat", f.betaTip+"^")
	f.featTip = f.commit(f.seed, "big.txt", thinTestContent("feature-tip"), "F2")
	f.baseBlob = strings.TrimSpace(f.must(f.seed, "rev-parse", "refs/heads/fix/feat:big.txt"))
	f.must(f.seed, "push", "-q", "origin", "HEAD:refs/heads/fix/feat")

	// Merge F2 into beta locally, then advance big.txt to v3 (delta base v2).
	f.must(f.seed, "checkout", "-q", "beta")
	f.must(f.seed, "merge", "-q", "--no-ff", "--no-edit", f.featTip)
	f.newTip = f.commit(f.seed, "big.txt", thinTestContent("merge-new"), "N")
	return f
}

func (f *thinResolveFixture) thinPack() []byte {
	f.t.Helper()
	in := f.newTip + "\n^" + f.betaTip + "\n^" + f.featTip + "\n"
	out, err := f.run(f.seed, []byte(in), "pack-objects", "--stdout", "--thin", "--revs")
	if err != nil {
		f.t.Fatalf("pack-objects: %v", err)
	}
	return []byte(out)
}

// TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob reproduces the merge
// batch failure where a thin pack's REF_DELTA base is a tree/blob on the tip
// of a branch that is not being updated, and the upstream refuses raw OID
// wants (the GitHub behavior). The shared cache already holds that branch's
// tip commit from an earlier commit-only ancestry fetch (tree/blob omitted),
// so a depth-1 refetch into the cache does not transfer the missing blob:
// the broker must resolve the base from a clean snapshot instead of denying
// the valid fast-forward with "received pack cannot be verified".
func TestCheckAncestryThinPackBaseOnNonUpdatedBranchTipBlob(t *testing.T) {
	f := buildThinResolveFixture(t)
	pack := f.thinPack()
	bases, err := scanPackRefDeltaBases(pack)
	if err != nil {
		t.Fatalf("scan thin pack: %v", err)
	}
	found := false
	for _, b := range bases {
		if strings.EqualFold(b, f.baseBlob) {
			found = true
		}
	}
	if !found {
		t.Fatalf("fixture premise: thin pack REF_DELTA bases %v must include non-updated branch tip blob %s", bases, f.baseBlob)
	}

	// Reject raw OID wants like an upstream without allowAnySHA1InWant.
	wrapper := filepath.Join(t.TempDir(), "git-no-oid-want.sh")
	script := `#!/bin/sh
if [ "$1" = "fetch" ]; then
  for a in "$@"; do
    if [ ${#a} -eq 40 ]; then
      case "$a" in
        *[!0-9a-f]*) ;;
        *) echo "fatal: not our ref $a" >&2; exit 128 ;;
      esac
    fi
  done
fi
exec ` + f.gitBin + ` "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	g, rt := mergeTestRelay(t, &mergeFixtureGit{t: t, bin: f.gitBin, env: f.env, root: f.root, bare: f.bare, seed: f.seed})
	g.gitBin = wrapper
	// Simulate a prior ancestry walk that fetched fix/feat commit-only:
	// its tip commit is in the cache (referenced by a cred ref), tree/blob
	// are absent.
	cache := g.cacheRepo(context.Background(), f.bare)
	if cache == "" {
		t.Fatal("cacheRepo returned empty")
	}
	raw := f.must(f.seed, "cat-file", "commit", f.featTip)
	cmd := exec.Command(f.gitBin, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir = cache
	cmd.Env = f.env
	cmd.Stdin = strings.NewReader(raw)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed cache commit object: %v\n%s", err, out)
	}
	if _, err := f.run(cache, nil, "update-ref", "refs/cred/head0", f.featTip); err != nil {
		t.Fatalf("seed cache commit ref: %v", err)
	}
	if out, err := f.run(cache, nil, "cat-file", "-e", f.featTip+"^{tree}"); err == nil {
		t.Fatalf("fixture premise: cache tree must be absent, got present: %s", out)
	}

	cmds := []pushCommand{{Old: f.betaTip, New: f.newTip, Ref: "refs/heads/beta"}}
	if d := g.checkAncestry(context.Background(), rt, cmds, pack); d != nil {
		t.Fatalf("valid fast-forward with base on non-updated branch tip must be allowed: code=%s hint=%q", d.Code, d.Hint)
	}
}
