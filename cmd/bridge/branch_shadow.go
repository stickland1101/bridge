package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

// branchShadowMain implements `bridge branch shadow`: a read-only proposal
// that fetches refs into a throwaway mirror, self-verifies ancestry, locks
// expected_head and persists manifests/events/dash metrics into bridge.db.
// It never pushes, deletes or force-updates any ref.
func branchShadowMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch shadow", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", "origin", "git remote name")
	repo := fs.String("repo", "", "canonical repo name for DB rows (default remote URL)")
	target := fs.String("target", "beta", "target integration branch")
	dbPath := fs.String("db", "", "bridge.db path (default BRIDGE_DB)")
	jsonOut := fs.Bool("json", false, "output JSON")
	keep := fs.Bool("keep", false, "keep the temporary mirror")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if !branchdelete.Enabled(os.Getenv) {
		fmt.Fprintf(stderr, "branch shadow: %s is off (default); no classification written\n", branchdelete.EnvEnabled)
		return 4
	}
	path := strings.TrimSpace(*dbPath)
	if path == "" {
		path = strings.TrimSpace(os.Getenv("BRIDGE_DB"))
	}
	if path == "" {
		fmt.Fprintln(stderr, "branch shadow: -db or BRIDGE_DB is required")
		return 2
	}
	ctx := context.Background()
	workDir := *dir
	remoteName := *remote
	remoteURL, err := shadowGitOutput(ctx, workDir, "remote", "get-url", remoteName)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: resolve remote %s: %v\n", remoteName, err)
		return 1
	}
	remoteURL = strings.TrimSpace(remoteURL)
	repoName := strings.TrimSpace(*repo)
	if repoName == "" {
		repoName = remoteURL
	}
	targetRef := shadowNormalizeRef(*target)
	targetBranch := strings.TrimPrefix(targetRef, "refs/heads/")

	lsOut, err := shadowGitOutput(ctx, workDir, "ls-remote", "--heads", remoteURL)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: ls-remote: %v\n", err)
		return 1
	}
	live := map[string]string{}
	for _, line := range strings.Split(lsOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[1], "refs/heads/") {
			continue
		}
		live[fields[1]] = fields[0]
	}
	mirror, err := os.MkdirTemp("", "bridge-shadow-mirror-*")
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: temp mirror: %v\n", err)
		return 1
	}
	if *keep {
		fmt.Fprintf(stderr, "branch shadow: mirror=%s\n", mirror)
	} else {
		defer os.RemoveAll(mirror)
	}
	if _, err := shadowGitOutput(ctx, "", "init", "--bare", "-q", mirror); err != nil {
		fmt.Fprintf(stderr, "branch shadow: init mirror: %v\n", err)
		return 1
	}
	if err := shadowFetchHeads(ctx, mirror, remoteURL); err != nil {
		fmt.Fprintf(stderr, "branch shadow: fetch mirror: %v\n", err)
		return 1
	}
	headRef := map[string]string{}
	branches := make([]string, 0, len(live))
	for ref := range live {
		branches = append(branches, strings.TrimPrefix(ref, "refs/heads/"))
	}
	sort.Strings(branches)
	inputs := make([]branchdelete.CandidateInput, 0, len(branches))
	for _, branch := range branches {
		ref := "refs/heads/" + branch
		head := live[ref]
		inputs = append(inputs, branchdelete.CandidateInput{
			Branch: branch, ExpectedHead: head, LiveHead: head,
		})
		if _, ok := headRef[head]; !ok {
			headRef[head] = branch
		}
	}
	targetHead := live[targetRef]
	compare := func(_ string, candidateHead string) (int, int, error) {
		if targetHead == "" {
			return 0, 0, fmt.Errorf("target %s unavailable upstream", targetRef)
		}
		candidateBranch := headRef[candidateHead]
		if candidateBranch == "" {
			return 0, 0, fmt.Errorf("candidate head %s has no branch", candidateHead)
		}
		out, err := shadowGitOutput(ctx, mirror, "rev-list", "--left-right", "--count",
			"refs/shadow/"+targetBranch+"...refs/shadow/"+candidateBranch)
		if err != nil {
			return 0, 0, err
		}
		var behind, ahead int
		if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d\t%d", &behind, &ahead); err != nil {
			return 0, 0, fmt.Errorf("parse ancestry counts: %w", err)
		}
		return ahead, behind, nil
	}
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Role: "branch-shadow-cli"})
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: open db: %v\n", err)
		return 1
	}
	defer db.Close()
	store := branchdelete.NewSQLStore(db.SQL())
	events, err := store.LatestEvents(ctx, repoName)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: read events: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	manifest := branchdelete.BuildManifest(branchdelete.Options{
		Repo: repoName, TargetRef: targetRef, TargetHead: targetHead,
		Now: now, Events: events, Compare: compare,
	}, inputs)
	if err := store.SaveManifest(ctx, manifest); err != nil {
		fmt.Fprintf(stderr, "branch shadow: persist manifest: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, manifest)
		return 0
	}
	fmt.Fprintf(stdout, "manifest=%s repo=%s target=%s@%s candidates=%d deletable=%d held=%d unknown=%d\n",
		manifest.ManifestID, manifest.Repo, manifest.TargetRef,
		shortShadowOID(manifest.TargetHead), manifest.Total, manifest.Deletable, manifest.Held, manifest.Unknown)
	for _, c := range manifest.Candidates {
		fmt.Fprintf(stdout, "  %s\t%s\t%s\texpected=%s\tlive=%s\t%s\n",
			c.Tier, c.TierLabel, c.Branch, shortShadowOID(c.ExpectedHead),
			shortShadowOID(c.LiveHead), c.Classification)
	}
	fmt.Fprintf(stdout, "shadow-only: execute=false kill_switch_default_off=true expires=%s\n",
		manifest.ExpiresAt.Format(time.RFC3339))
	return 0
}

func shadowNormalizeRef(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "refs/heads/beta"
	}
	if strings.HasPrefix(s, "refs/") {
		return s
	}
	return "refs/heads/" + strings.TrimPrefix(s, "refs/heads/")
}

func shortShadowOID(s string) string {
	if s == "" {
		return "-"
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func shadowGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		if msg != "" {
			return string(out), fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return string(out), fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

func shadowFetchHeads(ctx context.Context, mirror, remoteURL string) error {
	refspec := "+refs/heads/*:refs/shadow/*"
	variants := [][]string{
		{"fetch", "-q", "--no-tags", "--filter=tree:0", remoteURL, refspec},
		{"fetch", "-q", "--no-tags", "--filter=blob:none", remoteURL, refspec},
		{"fetch", "-q", "--no-tags", remoteURL, refspec},
	}
	var lastErr error
	for _, args := range variants {
		if _, err := shadowGitOutput(ctx, mirror, args...); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no fetch variant succeeded")
	}
	return lastErr
}
