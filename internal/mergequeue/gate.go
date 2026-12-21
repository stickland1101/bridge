package mergequeue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Gate status values.
const (
	GatePass    = "PASS"
	GateRed     = "RED"
	GateUnknown = "UNKNOWN"
)

// Gate class values.
const (
	ClassCode        = "code-red"
	ClassEnvironment = "environment"
	ClassTransient   = "transient"
	ClassConflict    = "needs-rebase"
	ClassDSAnomaly   = "ds-anomaly"
)

// BranchSpec is a branch pinned at the head SHA recorded in the queue.
type BranchSpec struct {
	Entry Entry
	Head  string
}

// MergedBranch records one successfully merged branch and its changed files.
type MergedBranch struct {
	Branch       string   `json:"branch"`
	HeadSHA      string   `json:"head_sha"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	BehindBase   bool     `json:"behind_base,omitempty"`
}

// Conflict records a branch that could not be merged cleanly.
type Conflict struct {
	Branch  string `json:"branch"`
	HeadSHA string `json:"head_sha"`
	Class   string `json:"class"`
	Output  string `json:"output,omitempty"`
}

// Candidate is a temporary combined tree.
type Candidate struct {
	Dir           string
	BaseSHA       string
	Merged        []MergedBranch
	Conflicts     []Conflict
	AlreadyMerged []string
}

// Cleanup removes the worktree and its administrative refs.
func (c *Candidate) Cleanup(ctx context.Context) {
	if c == nil || c.Dir == "" {
		return
	}
	_, _, _ = git(ctx, c.Dir, "worktree", "remove", "--force", c.Dir)
	_ = os.RemoveAll(c.Dir)
}

func gitEnv() []string {
	env := append([]string{}, os.Environ()...)
	return append(env,
		"GIT_AUTHOR_NAME=mergequeue",
		"GIT_AUTHOR_EMAIL=mergequeue@bridge.local",
		"GIT_COMMITTER_NAME=mergequeue",
		"GIT_COMMITTER_EMAIL=mergequeue@bridge.local",
	)
}

func git(ctx context.Context, dir string, args ...string) (string, string, int) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err == nil {
		return out.String(), errb.String(), 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), errb.String(), ee.ExitCode()
	}
	return out.String(), errb.String(), -1
}

func normalizeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "refs/heads/beta"
	}
	if strings.HasPrefix(ref, "refs/") {
		return ref
	}
	return "refs/heads/" + strings.TrimPrefix(ref, "origin/")
}

// LiveRemoteHead resolves a ref on the broker remote without fetching objects.
func LiveRemoteHead(ctx context.Context, dir, remote, ref string) (string, error) {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		remote = "origin"
	}
	out, errb, code := git(ctx, dir, "ls-remote", remote, normalizeRef(ref))
	if code != 0 {
		return "", fmt.Errorf("mergequeue: ls-remote %s %s: rc=%d %s", remote, ref, code, strings.TrimSpace(errb))
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && isHexObjectID(f[0]) {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("mergequeue: %s not advertised by %s", ref, remote)
}

// FetchRef fetches one remote ref into a namespaced local ref (never a shared
// branch ref) and returns its tip. Used by the serial merge queue so the
// candidate tree is built from the exact live objects it just verified.
func FetchRef(ctx context.Context, dir, remote, ref string) (string, error) {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		remote = "origin"
	}
	ref = normalizeRef(ref)
	localRef := "refs/mergequeue/" + strings.ReplaceAll(strings.TrimPrefix(ref, "refs/heads/"), "/", "_")
	_, errb, code := git(ctx, dir, "fetch", "--no-tags", remote, "+"+ref+":"+localRef)
	if code != 0 {
		return "", fmt.Errorf("mergequeue: fetch %s: rc=%d %s", ref, code, strings.TrimSpace(errb))
	}
	out, _, code := git(ctx, dir, "rev-parse", localRef)
	if code != 0 {
		return "", fmt.Errorf("mergequeue: rev-parse %s failed", localRef)
	}
	return strings.TrimSpace(out), nil
}

// FetchBranch is FetchRef for a branch name.
func FetchBranch(ctx context.Context, dir, remote, branch string) (string, error) {
	return FetchRef(ctx, dir, remote, branch)
}

// AddWorktree makes a detached worktree at sha under parent.
func AddWorktree(ctx context.Context, repoDir, parent, sha string) (string, error) {
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, "tree-")
	if err != nil {
		return "", err
	}
	_ = os.Remove(dir) // git worktree add wants a free path
	_, errb, code := git(ctx, repoDir, "worktree", "add", "--detach", "--force", dir, sha)
	if code != 0 {
		return "", fmt.Errorf("mergequeue: worktree add %s: rc=%d %s", sha, code, strings.TrimSpace(errb))
	}
	return dir, nil
}

func changedFiles(ctx context.Context, dir, base, head string) []string {
	out, _, code := git(ctx, dir, "diff", "--name-only", base+"..."+head)
	if code != 0 {
		return nil
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files
}

func isAncestor(ctx context.Context, dir, a, b string) (bool, int) {
	_, _, code := git(ctx, dir, "merge-base", "--is-ancestor", a, b)
	return code == 0, code
}

// BuildCandidate merges the given pinned branches into a temp worktree of base.
// Conflicts are recorded and the offending branch is skipped; already-merged
// branches are recorded separately. It never pushes or mutates shared refs.
func BuildCandidate(ctx context.Context, repoDir, parent, baseSHA string, branches []BranchSpec) (*Candidate, error) {
	dir, err := AddWorktree(ctx, repoDir, parent, baseSHA)
	if err != nil {
		return nil, err
	}
	c := &Candidate{Dir: dir, BaseSHA: baseSHA}
	ok := false
	defer func() {
		if !ok {
			c.Cleanup(ctx)
		}
	}()
	for _, b := range branches {
		head := strings.ToLower(strings.TrimSpace(b.Head))
		if head == "" {
			head = strings.ToLower(b.Entry.HeadSHA)
		}
		if contains, _ := isAncestor(ctx, dir, head, baseSHA); contains {
			c.AlreadyMerged = append(c.AlreadyMerged, b.Entry.Branch)
			continue
		}
		behind := false
		if contains, _ := isAncestor(ctx, dir, baseSHA, head); !contains {
			behind = true
		}
		out, errb, code := git(ctx, dir, "merge", "--no-ff", "--no-edit",
			"-m", fmt.Sprintf("mergequeue: merge %s@%s", b.Entry.Branch, head), head)
		if code != 0 {
			_, _, _ = git(ctx, dir, "merge", "--abort")
			class := ClassConflict
			if _, mbCode := isAncestor(ctx, dir, baseSHA, head); mbCode == 1 {
				// A real merge-base failure (not just "not an ancestor") is a
				// data-source anomaly; git prints "fatal: Not a valid object".
				if !strings.Contains(errb, "Not a valid object") && !strings.Contains(errb, "not our ref") {
					class = ClassConflict
				} else {
					class = ClassDSAnomaly
				}
			}
			c.Conflicts = append(c.Conflicts, Conflict{
				Branch: b.Entry.Branch, HeadSHA: head, Class: class,
				Output: tail(strings.TrimSpace(out+"\n"+errb), 1500),
			})
			continue
		}
		c.Merged = append(c.Merged, MergedBranch{
			Branch: b.Entry.Branch, HeadSHA: head,
			ChangedFiles: changedFiles(ctx, dir, baseSHA, head),
			BehindBase:   behind,
		})
	}
	ok = true
	return c, nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// GateResult is the machine-readable outcome of one whole-tree gate.
type GateResult struct {
	Source     string   `json:"source"` // check.sh | merge-gate.sh | inline
	Status     string   `json:"status"` // PASS | RED | UNKNOWN
	Class      string   `json:"class,omitempty"`
	ExitCode   int      `json:"exit_code"`
	RedPackets []string `json:"red_packets,omitempty"`
	Output     string   `json:"output,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	JSONPath   string   `json:"json_path,omitempty"`
}

// GateOptions configures the combined-tree gate.
type GateOptions struct {
	Dir              string
	BaseRef          string
	CacheDir         string
	Timeout          time.Duration
	AffectedPackages []string
	Env              []string
}

var envFailurePattern = regexp.MustCompile(`(?i)(dial tcp|i/o timeout|connection refused|no such host|network is unreachable|TLS handshake timeout|context deadline exceeded|no space left on device|cannot allocate memory|permission denied|module lookup disabled|GOPROXY|GOTOOLCHAIN|toolchain not available|go: cannot find main module|go\.mod file not found|requires go >=|command not found|executable file not found|signal: killed)`)

func classify(exit int, timedOut bool, out string) (status, class string) {
	if exit == 0 {
		return GatePass, ""
	}
	if timedOut || exit == 124 {
		return GateUnknown, ClassTransient
	}
	if envFailurePattern.MatchString(out) {
		return GateUnknown, ClassEnvironment
	}
	return GateRed, ClassCode
}

// RunGate runs the repository's single check entry when present, else the
// 7464 whole-tree merge gate, else an inline build+vet+affected-tests fallback.
// Entry points are invoked, never copied into this package.
func RunGate(ctx context.Context, opts GateOptions) GateResult {
	start := time.Now()
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Minute
	}
	if opts.CacheDir == "" {
		opts.CacheDir = filepath.Join(os.TempDir(), "bridge-merge-queue")
	}
	if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
		return GateResult{Source: "inline", Status: GateUnknown, Class: ClassEnvironment,
			Output: "cannot create cache dir: " + err.Error(), DurationMS: time.Since(start).Milliseconds()}
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	env := append(append([]string{}, os.Environ()...), opts.Env...)
	env = append(env,
		"GOCACHE="+filepath.Join(opts.CacheDir, "gocache"),
		"GOTMPDIR="+filepath.Join(opts.CacheDir, "gotmp"),
	)
	_ = os.MkdirAll(filepath.Join(opts.CacheDir, "gocache"), 0o755)
	_ = os.MkdirAll(filepath.Join(opts.CacheDir, "gotmp"), 0o755)

	check := filepath.Join(opts.Dir, "scripts", "check.sh")
	mergeGate := filepath.Join(opts.Dir, "scripts", "merge-gate.sh")
	switch {
	case fileExists(check):
		jsonPath := filepath.Join(opts.CacheDir, "check-report-"+NewID("run")+".json")
		args := []string{check, "--profile", "merge", "--strict", "--json", jsonPath, "-C", opts.Dir}
		if strings.TrimSpace(opts.BaseRef) != "" {
			args = append(args, "--base", opts.BaseRef)
		}
		res := runCmd(ctx, opts.Dir, env, "bash", args...)
		res.Source = "check.sh"
		res.JSONPath = jsonPath
		res.Status, res.Class = classify(res.ExitCode, ctx.Err() == context.DeadlineExceeded, res.Output)
		res.RedPackets = append(redPacketsFromText(res.Output), redPacketsFromJSON(jsonPath)...)
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	case fileExists(mergeGate):
		res := runCmd(ctx, opts.Dir, env, "bash", mergeGate, "-C", opts.Dir)
		res.Source = "merge-gate.sh"
		res.Status, res.Class = classify(res.ExitCode, ctx.Err() == context.DeadlineExceeded, res.Output)
		res.RedPackets = redPacketsFromText(res.Output)
		// merge-gate.sh owns whole-tree build/vet; the queue still adds the
		// affected-package tests the spec requires (check.sh, when present,
		// owns both and is trusted as the single entry point above).
		if res.Status == GatePass {
			if tRes := runAffectedTests(ctx, opts.Dir, env, opts.AffectedPackages); tRes.ExitCode != 0 || tRes.Status != GatePass {
				res.Output += tRes.Output
				res.ExitCode = tRes.ExitCode
				res.Status, res.Class = tRes.Status, tRes.Class
				res.RedPackets = append(res.RedPackets, tRes.RedPackets...)
			} else {
				res.Output += tRes.Output
			}
		}
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}

	// Inline fallback: same whole-tree build+vet contract plus affected tests.
	var allOut strings.Builder
	status, class := GatePass, ""
	exit := 0
	for _, step := range [][]string{{"go", "build", "./..."}, {"go", "vet", "./..."}} {
		res := runCmd(ctx, opts.Dir, env, step[0], step[1:]...)
		allOut.WriteString(res.Output)
		if res.ExitCode != 0 {
			exit = res.ExitCode
			status, class = classify(res.ExitCode, ctx.Err() == context.DeadlineExceeded, res.Output)
			break
		}
	}
	if status == GatePass {
		tRes := runAffectedTests(ctx, opts.Dir, env, opts.AffectedPackages)
		allOut.WriteString(tRes.Output)
		if tRes.ExitCode != 0 || tRes.Status != GatePass {
			exit, status, class = tRes.ExitCode, tRes.Status, tRes.Class
		}
	}
	out := allOut.String()
	return GateResult{Source: "inline", Status: status, Class: class, ExitCode: exit,
		RedPackets: redPacketsFromText(out), Output: tail(out, 8000),
		DurationMS: time.Since(start).Milliseconds()}
}

// runAffectedTests runs one `go test` per affected package in sorted order and
// stops at the first red so attribution keeps a single clear culprit.
func runAffectedTests(ctx context.Context, dir string, env []string, packages []string) GateResult {
	var out strings.Builder
	res := GateResult{Status: GatePass}
	for _, pkg := range dedupPackages(packages) {
		r := runCmd(ctx, dir, env, "go", "test", "./"+pkg)
		out.WriteString(r.Output)
		if r.ExitCode != 0 {
			res.ExitCode = r.ExitCode
			res.Status, res.Class = classify(r.ExitCode, ctx.Err() == context.DeadlineExceeded, r.Output)
			res.RedPackets = redPacketsFromText(r.Output)
			break
		}
	}
	res.Output = out.String()
	return res
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func runCmd(ctx context.Context, dir string, env []string, name string, args ...string) GateResult {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return GateResult{ExitCode: code, Output: out.String()}
}

func dedupPackages(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = strings.Trim(strings.TrimSpace(p), "/")
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

var vetFilePattern = regexp.MustCompile(`(?m)^vet: (?:\./)?([^ :]+\.go):`)

func redPacketsFromText(out string) []string {
	set := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			set[strings.TrimSpace(strings.TrimPrefix(line, "# "))] = true
		}
		if strings.HasPrefix(line, "RED_PACKET: ") {
			set[strings.TrimSpace(strings.TrimPrefix(line, "RED_PACKET: "))] = true
		}
	}
	for _, m := range vetFilePattern.FindAllStringSubmatch(out, -1) {
		dir := filepath.Dir(m[1])
		if dir == "." {
			dir = "."
		}
		set[dir] = true
	}
	var list []string
	for p := range set {
		list = append(list, p)
	}
	sort.Strings(list)
	return list
}

// redPacketsFromJSON accepts the check report shape generically: any object
// with a FAIL/RED status and a name/module/package field becomes a packet.
func redPacketsFromJSON(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	set := map[string]bool{}
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			status := strings.ToUpper(fmt.Sprint(firstField(t, "conclusion", "status", "result")))
			if status == "FAIL" || status == "FAILED" || status == "RED" {
				if name := firstField(t, "module", "package", "name", "case_name"); name != nil {
					if s := strings.TrimSpace(fmt.Sprint(name)); s != "" && s != "<nil>" {
						set[s] = true
					}
				}
			}
			for _, vv := range t {
				walk(vv)
			}
		case []any:
			for _, vv := range t {
				walk(vv)
			}
		}
	}
	walk(v)
	var list []string
	for p := range set {
		list = append(list, p)
	}
	sort.Strings(list)
	return list
}

func firstField(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}
