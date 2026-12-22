package dashcollect

// Branch metrics turn the local git ref inventory into non-negative counters
// for the unified DB. The scan is read-only and local: no fetch, no network, no
// credentials. A missing/unreadable repo is an unobserved source (no
// watermark), never a zero-valued metric set.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// DefaultBranchStaleAfter is the age after which a branch tip is stale.
const DefaultBranchStaleAfter = 30 * 24 * time.Hour

// BranchRef is one local or remote-tracking ref tip.
type BranchRef struct {
	Name          string
	SHA           string
	CommittedAtMS int64
}

// BranchRefsFunc reads refs from a repository. Tests inject a deterministic
// implementation; production uses GitBranchRefs.
type BranchRefsFunc func(ctx context.Context, repo string) ([]BranchRef, error)

// ParseBranchRefs parses `git for-each-ref --format=%(refname)%00%(objectname)%00%(committerdate:unix)`.
func ParseBranchRefs(raw string) ([]BranchRef, error) {
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	out := make([]BranchRef, 0, len(lines))
	for i, line := range lines {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\x00")
		if len(fields) != 3 {
			return nil, fmt.Errorf("branch refs line %d: got %d fields want 3", i+1, len(fields))
		}
		name := strings.TrimSpace(fields[0])
		if !strings.HasPrefix(name, "refs/") || strings.TrimSpace(fields[1]) == "" {
			return nil, fmt.Errorf("branch refs line %d: malformed ref %q", i+1, name)
		}
		var committedAtMS int64
		if ts := strings.TrimSpace(fields[2]); ts != "" {
			sec, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("branch refs line %d: committerdate %q: %w", i+1, ts, err)
			}
			if sec > 0 {
				committedAtMS = sec * 1000
			}
		}
		out = append(out, BranchRef{Name: name, SHA: strings.TrimSpace(fields[1]), CommittedAtMS: committedAtMS})
	}
	return out, nil
}

// GitBranchRefs runs one bounded local git query. It deliberately does not
// fetch or contact a remote, so it cannot leak credentials or mutate refs.
func GitBranchRefs(ctx context.Context, repo string) ([]BranchRef, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:unix)",
		"refs/heads", "refs/remotes")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git for-each-ref %s: %w: %s", repo, err, strings.TrimSpace(stderr.String()))
	}
	return ParseBranchRefs(string(raw))
}

// SummarizeBranchRefs returns a stable, closed metric set. Every category is
// emitted, including observed zeros; callers only get this after a successful
// scan, so a zero here means "the observed inventory has none", not "unknown".
func SummarizeBranchRefs(refs []BranchRef, nowMS int64, staleAfter time.Duration) []bridgedb.DashBranchMetric {
	if staleAfter <= 0 {
		staleAfter = DefaultBranchStaleAfter
	}
	counts := map[string]int64{
		"branches_local":       0,
		"branches_remote":      0,
		"branches_total":       0,
		"branches_protected":   0,
		"branches_stale":       0,
		"branches_age_unknown": 0,
		"branches_type_fix":    0,
		"branches_type_feat":   0,
		"branches_type_merge":  0,
		"branches_type_wip":    0,
		"branches_type_trunk":  0,
		"branches_type_other":  0,
	}
	staleMS := staleAfter.Milliseconds()
	for _, ref := range refs {
		short, kind, ok := branchRefShortName(ref.Name)
		if !ok {
			continue
		}
		switch kind {
		case "local":
			counts["branches_local"]++
		case "remote":
			counts["branches_remote"]++
		}
		counts["branches_total"]++
		if isProtectedBranch(short) {
			counts["branches_protected"]++
		}
		switch {
		case ref.CommittedAtMS <= 0:
			counts["branches_age_unknown"]++
		case nowMS-ref.CommittedAtMS > staleMS:
			counts["branches_stale"]++
		}
		counts["branches_type_"+classifyBranch(short)]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]bridgedb.DashBranchMetric, 0, len(keys))
	for _, k := range keys {
		out = append(out, bridgedb.DashBranchMetric{Metric: k, Value: counts[k]})
	}
	return out
}

func branchRefShortName(name string) (string, string, bool) {
	switch {
	case strings.HasPrefix(name, "refs/heads/"):
		return strings.TrimPrefix(name, "refs/heads/"), "local", true
	case strings.HasPrefix(name, "refs/remotes/"):
		rest := strings.TrimPrefix(name, "refs/remotes/")
		if strings.HasSuffix(rest, "/HEAD") {
			return "", "", false
		}
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			rest = rest[i+1:]
		}
		return rest, "remote", true
	}
	return "", "", false
}

func isProtectedBranch(short string) bool {
	switch short {
	case "main", "master", "beta":
		return true
	}
	return false
}

func classifyBranch(short string) string {
	if isProtectedBranch(short) {
		return "trunk"
	}
	first := short
	if i := strings.IndexByte(short, '/'); i >= 0 {
		first = short[:i]
	}
	switch strings.ToLower(first) {
	case "fix", "bugfix", "hotfix":
		return "fix"
	case "feat", "feature":
		return "feat"
	case "merge":
		return "merge"
	case "wip", "tmp", "temp", "chore", "docs", "test", "refactor":
		return "wip"
	}
	return "other"
}

// ReadBranchMetrics scans the configured repo. present=false means the source
// was not observed (disabled, missing, or unreadable), so no watermark may be
// written. A successful scan of an empty repo is present=true with counters.
func ReadBranchMetrics(ctx context.Context, opts Options, now time.Time) (bool, []bridgedb.DashBranchMetric, error) {
	repo := strings.TrimSpace(opts.BranchRepo)
	if repo == "" {
		return false, nil, nil
	}
	fi, err := os.Stat(repo)
	if err != nil {
		return false, nil, err
	}
	if !fi.IsDir() {
		return false, nil, fmt.Errorf("branch repo %s is not a directory", repo)
	}
	reader := opts.BranchRefs
	if reader == nil {
		reader = GitBranchRefs
	}
	refs, err := reader(ctx, repo)
	if err != nil {
		return false, nil, err
	}
	return true, SummarizeBranchRefs(refs, now.UnixMilli(), opts.BranchStaleAfter), nil
}
