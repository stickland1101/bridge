package branchmetrics

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// Observer supplies one repo observation. GitObserver is the production
// implementation; tests inject deterministic fakes.
type Observer interface {
	Observe(ctx context.Context, spec RepoSpec, now time.Time) RepoObservation
}

// GitObserver reads branch heads with git ls-remote and enriches them with
// local commit timestamps/ancestry proof when the objects are already present.
// It never runs --no-filter, --unshallow, --find-object or bulk blob compares.
type GitObserver struct {
	Runner branchcleanup.Runner
	// IntegrationRef is the merge target. Default refs/heads/beta.
	IntegrationRef string
	// MaxAncestryChecks bounds per-branch merge-base calls. 0 means unlimited.
	MaxAncestryChecks int
	// FetchIntegration permits one exact-tip fetch when the integration tip
	// is not in the local object database. It never fetches the whole repo.
	FetchIntegration bool
}

func (g GitObserver) runner() branchcleanup.Runner {
	if g.Runner != nil {
		return g.Runner
	}
	return branchcleanup.GitRunner{}
}

func (g GitObserver) integrationRef() string {
	ref := strings.TrimSpace(g.IntegrationRef)
	if ref == "" {
		ref = "refs/heads/beta"
	}
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + strings.TrimPrefix(ref, "origin/")
	}
	return ref
}

func cmdErrText(r branchcleanup.CmdResult) string {
	parts := []string{}
	for _, s := range []string{r.Stderr, r.Stdout, r.Err} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("git exited %d", r.ExitCode)
	}
	return branchcleanup.SanitizeOutput(strings.Join(parts, "\n"))
}

func parseRemoteHeads(stdout string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasPrefix(f[1], "refs/heads/") {
			continue
		}
		out[strings.TrimPrefix(f[1], "refs/heads/")] = f[0]
	}
	return out
}

// Observe implements Observer.
func (g GitObserver) Observe(ctx context.Context, spec RepoSpec, now time.Time) RepoObservation {
	obs := RepoObservation{
		Repo: spec.Name, Source: "ls-remote", ObservedAtMS: now.UnixMilli(),
		IntegrationRef: g.integrationRef(),
	}
	r := g.runner()
	ls := r.Run(ctx, spec.Dir, "ls-remote", "--heads", "origin")
	if ls.ExitCode != 0 {
		obs.Err = cmdErrText(ls)
		return obs
	}
	heads := parseRemoteHeads(ls.Stdout)
	names := make([]string, 0, len(heads))
	for name := range heads {
		names = append(names, name)
	}
	sort.Strings(names)
	obs.Present = true
	obs.IntegrationSHA = heads[strings.TrimPrefix(obs.IntegrationRef, "refs/heads/")]

	commitAt := map[string]int64{}
	if fr := r.Run(ctx, spec.Dir, "for-each-ref",
		"--format=%(objectname) %(committerdate:unix)", "refs/remotes/origin", "refs/heads"); fr.ExitCode == 0 {
		for _, line := range strings.Split(fr.Stdout, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			var unix int64
			if _, err := fmt.Sscanf(f[1], "%d", &unix); err == nil && unix > 0 {
				commitAt[f[0]] = unix * 1000
			}
		}
	}
	if g.FetchIntegration && obs.IntegrationSHA != "" {
		if have := r.Run(ctx, spec.Dir, "cat-file", "-e", obs.IntegrationSHA+"^{commit}"); have.ExitCode != 0 {
			_ = r.Run(ctx, spec.Dir, "fetch", "--no-tags", "origin", obs.IntegrationRef)
		}
	}
	checks := 0
	for _, name := range names {
		b := Branch{Name: name, HeadSHA: heads[name]}
		if ms, ok := commitAt[b.HeadSHA]; ok {
			v := ms
			b.CommitAtMS = &v
		}
		if obs.IntegrationSHA != "" && (g.MaxAncestryChecks <= 0 || checks < g.MaxAncestryChecks) {
			checks++
			mb := r.Run(ctx, spec.Dir, "merge-base", "--is-ancestor", b.HeadSHA, obs.IntegrationSHA)
			switch mb.ExitCode {
			case 0:
				v := true
				b.MergedIntoIntegration = &v
			case 1:
				v := false
				b.MergedIntoIntegration = &v
			}
		}
		obs.Branches = append(obs.Branches, b)
	}
	return obs
}
