package branchmetrics

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

type fakeRunner struct {
	calls   [][]string
	results map[string]branchcleanup.CmdResult
	onMerge func(args []string) branchcleanup.CmdResult
}

func (f *fakeRunner) Run(_ context.Context, _ string, args ...string) branchcleanup.CmdResult {
	f.calls = append(f.calls, args)
	if len(args) > 0 && args[0] == "merge-base" && f.onMerge != nil {
		return f.onMerge(args)
	}
	if len(args) >= 2 {
		if r, ok := f.results[args[0]+" "+args[1]]; ok {
			return r
		}
	}
	if len(args) >= 1 {
		if r, ok := f.results[args[0]]; ok {
			return r
		}
	}
	return branchcleanup.CmdResult{ExitCode: 1, Stderr: "unexpected command: " + strings.Join(args, " ")}
}

func TestGitObserverLsRemoteAndUnknownObjects(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	f := &fakeRunner{results: map[string]branchcleanup.CmdResult{
		"ls-remote --heads": {Stdout: "aaa111\trefs/heads/beta\nbbb222\trefs/heads/fix/merged\nccc333\trefs/heads/fix/open\n"},
		"for-each-ref --format=%(objectname) %(committerdate:unix)": {
			Stdout: "aaa111 1700000000\nbbb222 1700000100\n",
		},
		"cat-file": {ExitCode: 0},
	}, onMerge: func(args []string) branchcleanup.CmdResult {
		if len(args) >= 3 && args[2] == "bbb222" {
			return branchcleanup.CmdResult{ExitCode: 0}
		}
		return branchcleanup.CmdResult{ExitCode: 1}
	}}
	obs := GitObserver{Runner: f}.Observe(context.Background(), RepoSpec{Name: "bridge", Dir: "/work/bridge"}, now)
	if !obs.Present || obs.IntegrationSHA != "aaa111" || obs.IntegrationRef != "refs/heads/beta" {
		t.Fatalf("observation = %+v", obs)
	}
	if len(obs.Branches) != 3 {
		t.Fatalf("branches = %+v", obs.Branches)
	}
	if obs.Branches[0].Name != "beta" || obs.Branches[0].CommitAtMS == nil || *obs.Branches[0].CommitAtMS != 1700000000000 {
		t.Fatalf("beta branch = %+v", obs.Branches[0])
	}
	if obs.Branches[1].MergedIntoIntegration == nil || !*obs.Branches[1].MergedIntoIntegration {
		t.Fatalf("merged flag = %+v", obs.Branches[1])
	}
	if obs.Branches[2].MergedIntoIntegration == nil || *obs.Branches[2].MergedIntoIntegration {
		t.Fatalf("open flag = %+v", obs.Branches[2])
	}
	if obs.Branches[2].CommitAtMS != nil {
		t.Fatalf("missing commit time must stay unknown, got %v", *obs.Branches[2].CommitAtMS)
	}
	for _, call := range f.calls {
		joined := strings.Join(call, " ")
		for _, forbidden := range []string{"--no-filter", "--unshallow", "--find-object"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("forbidden git argument used: %s", joined)
			}
		}
	}
}

func TestGitObserverFailureIsUnknownAndRedacted(t *testing.T) {
	f := &fakeRunner{results: map[string]branchcleanup.CmdResult{
		"ls-remote --heads": {ExitCode: 128, Stderr: "fatal: could not read from https://user:secret@example/x ghp_abcdef"},
	}}
	obs := GitObserver{Runner: f}.Observe(context.Background(), RepoSpec{Name: "bridge", Dir: "/work/bridge"},
		time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	if obs.Present {
		t.Fatalf("failed ls-remote must be absent/unknown: %+v", obs)
	}
	if strings.Contains(obs.Err, "secret") || strings.Contains(obs.Err, "ghp_abcdef") {
		t.Fatalf("credential leaked into error: %s", obs.Err)
	}
}
