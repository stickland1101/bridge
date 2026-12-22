package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

// cmdBranch implements the merge branch toolchain:
//
//	bridge branch cleanup  -dir DIR -source BRANCH [-merged-into REF]
//	                        [-remote origin] [-keep PATTERNS] [-json]
//	bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
//	                        [-remote origin] [-record PATH] [-json]
//
// cleanup never force-pushes and never deletes protected refs. precheck is the
// read-only pre-dispatch gate: a source branch absent from the remote blocks
// the merge lane and is recorded. Exit codes for cleanup: 0 deleted/verified
// absent, 2 refused (protected/not merged), 4 delete denied fail-closed by
// broker policy (reportable pending cleanup), 1 hard failure. precheck: 0 all
// sources exist, 3 blocked (do not dispatch), 1 ls-remote/record failure.
func cmdBranch(args []string) {
	os.Exit(branchMain(args, os.Stdout, os.Stderr))
}

func branchMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		branchUsage(stderr)
		return 2
	}
	switch args[0] {
	case "cleanup":
		return branchCleanupMain(args[1:], stdout, stderr)
	case "precheck":
		return branchPrecheckMain(args[1:], stdout, stderr)
	case "event":
		return branchEventMain(args[1:], stdout, stderr)
	case "poll":
		return branchPollMain(args[1:], stdout, stderr)
	case "shadow":
		return branchShadowMain(args[1:], stdout, stderr)
	default:
		branchUsage(stderr)
		return 2
	}
}

func branchCleanupMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	source := fs.String("source", "", "source branch to delete after merge (name or refs/heads/...)")
	mergedInto := fs.String("merged-into", branchcleanup.DefaultIntegrationRef, "integration ref that must contain the source branch")
	keep := fs.String("keep", "", "extra protected branch names/globs, comma-separated")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if strings.TrimSpace(*source) == "" {
		fmt.Fprintln(stderr, "branch cleanup requires -source BRANCH")
		branchUsage(stderr)
		return 2
	}
	var keepPatterns []string
	if strings.TrimSpace(*keep) != "" {
		for _, p := range strings.Split(*keep, ",") {
			if p = strings.TrimSpace(p); p != "" {
				keepPatterns = append(keepPatterns, p)
			}
		}
	}

	res, err := branchcleanup.Cleanup(context.Background(), branchcleanup.Options{
		Dir: *dir, Remote: *remote, SourceBranch: *source,
		IntegrationRef: *mergedInto, KeepPatterns: keepPatterns,
	})
	if err != nil {
		if res.Status == "" {
			res.Status = branchcleanup.StatusError
		}
		if *jsonOut {
			type errorResult struct {
				branchcleanup.Result
				Error string `json:"error"`
			}
			writeJSON(stdout, errorResult{Result: res, Error: err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch cleanup: %v\n", err)
			if res.ReportMarker != "" {
				fmt.Fprintf(stderr, "report_marker: %s\n", res.ReportMarker)
			}
			if res.ReportAction != "" {
				fmt.Fprintf(stderr, "report_action: %s\n", res.ReportAction)
			}
			if res.DeleteOutput != "" {
				fmt.Fprintf(stderr, "delete_output: %s\n", res.DeleteOutput)
			}
		}
		if res.Status != "" && res.ExitCode() != 0 {
			return res.ExitCode()
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchCleanup(stdout, res)
	}
	return res.ExitCode()
}

func branchPrecheckMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch precheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	var sources csvFlag
	fs.Var(&sources, "source", "source branch to verify (repeatable, comma-separated; refs/heads/... accepted)")
	record := fs.String("record", "", "append blocked/error entries to this JSONL ledger")
	dispatchID := fs.String("dispatch-id", "", "dispatch id written to the accounting record")
	laneID := fs.String("lane-id", "", "lane id written to the accounting record")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if len(sources) == 0 {
		fmt.Fprintln(stderr, "branch precheck requires -source BRANCH")
		branchUsage(stderr)
		return 2
	}
	res, err := branchcleanup.Precheck(context.Background(), branchcleanup.PrecheckOptions{
		Dir: *dir, Remote: *remote, SourceBranches: []string(sources),
	})
	if err != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "status": branchcleanup.StatusPrecheckError, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch precheck: %v\n", err)
		}
		return branchcleanup.ExitError
	}
	res.RecordPath = strings.TrimSpace(*record)
	if rerr := branchcleanup.RecordPrecheck(res.RecordPath, branchcleanup.RecordsFor(res, *dispatchID, *laneID)); rerr != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "status": branchcleanup.StatusPrecheckError, "precheck": res, "error": rerr.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch precheck: %v\n", rerr)
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchPrecheck(stdout, res)
	}
	return res.ExitCode()
}

// fetchShadowHeads fetches every head commit-only into an isolated bare mirror.
// Only filtered variants are attempted: a bulk unfiltered fetch (all blobs) is
// never an acceptable fallback for a metadata classification run.
func fetchShadowHeads(dir, remote string) error {
	var last error
	for _, filter := range []string{"--filter=tree:0", "--filter=blob:none"} {
		cmd := exec.Command("git", "-C", dir, "fetch", "-q", "--no-tags", filter, remote, "+refs/heads/*:refs/shadow/*")
		if out, err := cmd.CombinedOutput(); err == nil {
			return nil
		} else {
			last = fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return fmt.Errorf("filtered fetch failed (no unfiltered fallback): %w", last)
}

func gitShadowOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// branchShadowMain classifies all live heads A-H into a shadow manifest. It is
// read-only with respect to refs: one filtered fetch into a temp mirror, then
// local ancestry walks. It never pushes or deletes.
func branchShadowMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch shadow", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory (used only to reach the configured remote)")
	remote := fs.String("remote", "origin", "git remote name")
	repo := fs.String("repo", "", "repository identity (default: remote URL)")
	target := fs.String("target", "beta", "integration target branch")
	dbPath := fs.String("db", "", "unified bridge.db path (default BRIDGE_DB)")
	jsonOut := fs.Bool("json", false, "output the full manifest JSON")
	keep := fs.Bool("keep", false, "keep the temp mirror and print its path for independent sampling")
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
	remoteURLOut, err := exec.Command("git", "-C", *dir, "remote", "get-url", *remote).Output()
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: cannot resolve remote %s: %v\n", *remote, err)
		return 1
	}
	remoteURL := strings.TrimSpace(string(remoteURLOut))
	repoName := strings.TrimSpace(*repo)
	if repoName == "" {
		repoName = remoteURL
	}
	out, err := exec.Command("git", "-C", *dir, "ls-remote", "--heads", *remote).Output()
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: ls-remote failed (UNKNOWN, not empty): %v\n", err)
		return 1
	}
	live := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			live[f[1]] = f[0]
		}
	}
	targetRef := branchdelete.BranchRef(*target)
	targetHead := live[targetRef]
	if targetHead == "" {
		fmt.Fprintf(stderr, "branch shadow: target %s is not advertised; cannot classify (UNKNOWN)\n", targetRef)
		return 1
	}
	mirror, err := os.MkdirTemp("", "bridge-shadow-mirror-*")
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: %v\n", err)
		return 1
	}
	if !*keep {
		defer os.RemoveAll(mirror)
	}
	if _, err := gitShadowOut(mirror, "init", "--bare", "-q"); err != nil {
		fmt.Fprintf(stderr, "branch shadow: mirror init: %v\n", err)
		return 1
	}
	if err := fetchShadowHeads(mirror, remoteURL); err != nil {
		fmt.Fprintf(stderr, "branch shadow: %v\n", err)
		return 1
	}
	// One ancestry walk of the target gives the merged set; unmerged heads
	// only need their divergence counts.
	targetLocal := "refs/shadow/" + branchdelete.ShortBranch(targetRef)
	anc, err := gitShadowOut(mirror, "rev-list", targetLocal)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: rev-list target: %v\n", err)
		return 1
	}
	merged := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(anc), "\n") {
		if line != "" {
			merged[line] = true
		}
	}
	compare := func(_, candidate string) (int, int, error) {
		if merged[candidate] {
			return 0, 0, nil
		}
		aheadOut, err := gitShadowOut(mirror, "rev-list", "--count", targetLocal+".."+candidate)
		if err != nil {
			return 0, 0, fmt.Errorf("rev-list ahead %s: %v", candidate, err)
		}
		behindOut, err := gitShadowOut(mirror, "rev-list", "--count", candidate+".."+targetLocal)
		if err != nil {
			return 0, 0, fmt.Errorf("rev-list behind %s: %v", candidate, err)
		}
		var ahead, behind int
		if _, err := fmt.Sscanf(strings.TrimSpace(aheadOut), "%d", &ahead); err != nil {
			return 0, 0, err
		}
		if _, err := fmt.Sscanf(strings.TrimSpace(behindOut), "%d", &behind); err != nil {
			return 0, 0, err
		}
		return ahead, behind, nil
	}
	var branches []string
	for ref := range live {
		branches = append(branches, branchdelete.ShortBranch(ref))
	}
	sortStringsCLI(branches)
	inputs := make([]branchdelete.CandidateInput, 0, len(branches))
	for _, branch := range branches {
		head := live[branchdelete.BranchRef(branch)]
		inputs = append(inputs, branchdelete.CandidateInput{Branch: branch, ExpectedHead: head, LiveHead: head})
	}
	store, closeStore, err := openBranchDeleteStore(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: %v\n", err)
		return 1
	}
	defer closeStore()
	ctx := context.Background()
	events, err := store.LatestEvents(ctx, repoName)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow: latest events: %v\n", err)
		return 1
	}
	m := branchdelete.BuildManifest(branchdelete.Options{
		Repo: repoName, TargetRef: targetRef, TargetHead: targetHead,
		Remote: *remote, Now: time.Now().UTC(), Events: events, Compare: compare,
	}, inputs)
	if err := store.SaveManifest(ctx, m); err != nil {
		fmt.Fprintf(stderr, "branch shadow: save manifest: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, m)
	} else {
		fmt.Fprintf(stdout, "manifest: %s\nrepo: %s\ntarget: %s %s\nls_remote_heads: %d\nclassified: %d\ndeletable: %d\nheld: %d\nunknown: %d\n",
			m.ManifestID, repoName, targetRef, targetHead, len(live), len(m.Candidates), m.Deletable, m.Held, m.Unknown)
		for _, tier := range branchdelete.AllTiers {
			fmt.Fprintf(stdout, "tier_%s: %d\n", tier, m.Tiers[tier])
		}
	}
	if *keep {
		fmt.Fprintf(stderr, "mirror_kept: %s\n", mirror)
	}
	return 0
}

func sortStringsCLI(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// openBranchDeleteStore opens the unified DB for branch_events. An explicit
// -db wins; otherwise BRIDGE_DB must point at the database. No schema is
// created outside bridgedb migrations.
func openBranchDeleteStore(dbPath string) (*branchdelete.SQLStore, func(), error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		dbPath = strings.TrimSpace(os.Getenv("BRIDGE_DB"))
	}
	if dbPath == "" {
		return nil, nil, fmt.Errorf("branch events need -db PATH or BRIDGE_DB")
	}
	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: dbPath, Role: "branch-delete"})
	if err != nil {
		return nil, nil, err
	}
	return branchdelete.NewSQLStore(store.SQL()), func() { _ = store.Close() }, nil
}

func branchEventMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch event", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path (default BRIDGE_DB)")
	repo := fs.String("repo", "", "repository identity, e.g. owner/repo.git")
	branch := fs.String("branch", "", "branch name or refs/heads/...")
	head := fs.String("head", "", "observed head object id")
	kind := fs.String("kind", "", "create|delete|recreate|propose")
	source := fs.String("source", "", "webhook|poll|broker")
	externalID := fs.String("external-id", "", "provider delivery id for exactly-once retries")
	observed := fs.String("observed-at", "", "RFC3339 observation time (default now)")
	payload := fs.String("payload", "", "small JSON payload to retain")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || strings.TrimSpace(*repo) == "" || strings.TrimSpace(*branch) == "" {
		fmt.Fprintln(stderr, "branch event requires -repo REPO -branch BRANCH [-kind ...]")
		branchUsage(stderr)
		return 2
	}
	if strings.TrimSpace(*kind) == "" || strings.TrimSpace(*source) == "" {
		fmt.Fprintln(stderr, "branch event requires -kind and -source")
		return 2
	}
	when := time.Now().UTC()
	if *observed != "" {
		parsed, err := time.Parse(time.RFC3339, *observed)
		if err != nil {
			fmt.Fprintf(stderr, "branch event: bad -observed-at: %v\n", err)
			return 2
		}
		when = parsed.UTC()
	}
	store, closeStore, err := openBranchDeleteStore(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "branch event: %v\n", err)
		return 1
	}
	defer closeStore()
	rec, err := store.RecordEvent(context.Background(), branchdelete.BranchEvent{
		Repo: *repo, Branch: *branch, Head: *head, Kind: *kind, Source: *source,
		ExternalID: *externalID, ObservedAt: when, PayloadJSON: *payload,
	})
	if err != nil {
		fmt.Fprintf(stderr, "branch event: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, rec)
	} else {
		fmt.Fprintf(stdout, "inserted: %v\nkind: %s\nbranch: %s\nhead: %s\ninvalidated_manifests: %d\n",
			rec.Inserted, rec.Event.Kind, rec.Event.Branch, rec.Event.Head, rec.InvalidatedManifests)
	}
	return 0
}

func branchPollMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch poll", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path (default BRIDGE_DB)")
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", "origin", "git remote name (never a hard-coded github URL)")
	repo := fs.String("repo", "", "repository identity (default: remote URL)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	repoName := strings.TrimSpace(*repo)
	if repoName == "" {
		out, err := exec.Command("git", "-C", *dir, "remote", "get-url", *remote).Output()
		if err != nil {
			fmt.Fprintf(stderr, "branch poll: cannot resolve -repo from remote %s: %v\n", *remote, err)
			return 1
		}
		repoName = strings.TrimSpace(string(out))
	}
	out, err := exec.Command("git", "-C", *dir, "ls-remote", "--heads", *remote).Output()
	if err != nil {
		fmt.Fprintf(stderr, "branch poll: ls-remote failed (UNKNOWN, not empty): %v\n", err)
		return 1
	}
	live := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			live[f[1]] = f[0]
		}
	}
	store, closeStore, err := openBranchDeleteStore(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "branch poll: %v\n", err)
		return 1
	}
	defer closeStore()
	ctx := context.Background()
	latest, err := store.LatestEvents(ctx, repoName)
	if err != nil {
		fmt.Fprintf(stderr, "branch poll: %v\n", err)
		return 1
	}
	events := branchdelete.DiffLiveHeads(repoName, live, latest, time.Now().UTC())
	inserted := 0
	var invalidated int64
	for _, ev := range events {
		rec, err := store.RecordEvent(ctx, ev)
		if err != nil {
			fmt.Fprintf(stderr, "branch poll: record %s: %v\n", ev.Branch, err)
			return 1
		}
		if rec.Inserted {
			inserted++
		}
		invalidated += rec.InvalidatedManifests
	}
	if *jsonOut {
		writeJSON(stdout, map[string]any{
			"repo": repoName, "live_branches": len(live), "diff_events": len(events),
			"inserted": inserted, "invalidated_manifests": invalidated,
		})
	} else {
		fmt.Fprintf(stdout, "repo: %s\nlive_branches: %d\ndiff_events: %d\ninserted: %d\ninvalidated_manifests: %d\n",
			repoName, len(live), len(events), inserted, invalidated)
	}
	return 0
}

func printBranchPrecheck(w io.Writer, res branchcleanup.PrecheckResult) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "remote: %s\n", res.Remote)
	fmt.Fprintf(w, "dispatchable: %v\n", res.Dispatchable)
	for _, src := range res.Sources {
		fmt.Fprintf(w, "source_ref: %s exists=%v status=%s", src.SourceRef, src.Exists, src.Status)
		if src.Head != "" {
			fmt.Fprintf(w, " head=%s", src.Head)
		}
		fmt.Fprintln(w)
		if src.Output != "" {
			fmt.Fprintf(w, "  output: %s\n", src.Output)
		}
	}
	for _, ref := range res.Blocked {
		fmt.Fprintf(w, "blocked: %s\n", ref)
	}
	if res.RecordPath != "" {
		fmt.Fprintf(w, "record: %s\n", res.RecordPath)
	}
}

func printBranchCleanup(w io.Writer, res branchcleanup.Result) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "remote: %s\n", res.Remote)
	fmt.Fprintf(w, "source_ref: %s\n", res.SourceRef)
	if res.IntegrationRef != "" {
		fmt.Fprintf(w, "integration_ref: %s\n", res.IntegrationRef)
	}
	fmt.Fprintf(w, "deleted: %v\n", res.Deleted)
	fmt.Fprintf(w, "verified_absent: %v\n", res.VerifiedAbsent)
	if res.IntegrationTip != "" {
		fmt.Fprintf(w, "integration_tip: %s\n", res.IntegrationTip)
	}
	if res.PreDeleteTip != "" {
		fmt.Fprintf(w, "pre_delete_tip: %s\n", res.PreDeleteTip)
	}
	if res.PostDeleteTip != "" {
		fmt.Fprintf(w, "post_delete_tip: %s\n", res.PostDeleteTip)
	}
	if res.DenialCode != "" {
		fmt.Fprintf(w, "denial_code: %s\n", res.DenialCode)
	}
	if res.ReportMarker != "" {
		fmt.Fprintf(w, "report_marker: %s\n", res.ReportMarker)
	}
	if res.ReportAction != "" {
		fmt.Fprintf(w, "report_action: %s\n", res.ReportAction)
	}
	if res.DeleteOutput != "" {
		fmt.Fprintf(w, "delete_output: %s\n", res.DeleteOutput)
	}
}

func branchUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge branch <cleanup|precheck|event|poll|shadow> [flags]

precheck（派发 merge lane 前，只读 ls-remote 核源支是否存在）:
  bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
                        [-remote origin] [-record PATH] [-dispatch-id ID]
                        [-lane-id ID] [-json]
  源支不存在时不派 merge lane，并把 blocked 记录追加到 -record JSONL；
  远端缺失时会只读核本地 ref：本地存在则判定为 unpushed（记录 local_head），
  本地也不存在则为 missing；两种都拒绝派发。
  ls-remote 失败按 error（不是 missing）处理，绝不猜测。
  退出码: 0 全部存在可派发；3 被拦（不得派发）；1 ls-remote/记账失败。

cleanup（合入后删源分支并复核）：
  1. 保护分支（main/master/beta/backup*/*-backup*/live* 及 -keep）永不删除；
  2. ls-remote 预检源分支，已不存在则视为已清理；
  3. ls-remote 读取目标分支实时 tip，必要时 fetch 缺失对象，
     merge-base --is-ancestor 要求源分支已合入该实时 tip（不信任陈旧本地 ref）；
  4. git push <remote> --delete <refs/heads/...>（绝不 force）；
  5. 删除后 ls-remote 复核不存在；失败/仍存在必须显式上报。

flags:
  -dir DIR             git checkout 目录（默认 .）
  -remote NAME         git remote（默认 origin）
  -source BRANCH       合入后要删除的源分支（必填，可写 refs/heads/...）
  -merged-into REF     合入目标（默认 refs/heads/beta，可写 beta / origin/beta）
  -keep PATTERNS       额外保护分支（逗号分隔的名字/glob）
  -json                输出 JSON

event（把 webhook/poll/broker 观测写入统一 DB 的 branch_events）:
  bridge branch event -repo REPO -branch BRANCH -kind create|delete|recreate|propose
                       -source webhook|poll|broker [-head SHA] [-external-id ID]
                       [-observed-at RFC3339] [-payload JSON] [-db PATH] [-json]
  幂等键由 (repo, branch, kind, head, source, external-id) 决定；同名 delete 后再
  create 归一为 recreate，并把该支旧 shadow manifest 置为 invalid。

poll（一次 ls-remote 快照 -> diff -> branch_events）:
  bridge branch poll [-dir DIR] [-remote origin] [-repo REPO] [-db PATH] [-json]
  只读 ls-remote；ls-remote 失败按 UNKNOWN 退出 1，绝不当作“所有支已删除”。

shadow（全支 A-H 分档，只写 shadow manifest，零删除）:
  BRANCH_DELETE_ENABLED=on bridge branch shadow [-dir DIR] [-remote origin]
                       [-repo REPO] [-target beta] [-db PATH] [-json] [-keep]
  一次 ls-remote 快照 + 隔离 bare mirror 的 commit-only filtered fetch；
  target 祖先集合一次算出，未合支再算 ahead/behind。绝不 push/delete。
  只尝试 --filter=tree:0 / --filter=blob:none，绝不回退到无过滤整仓 fetch。
  -keep 保留 mirror 供独立抽样复核（stderr 打印路径）。

退出码:
  0  已删除或本来就不存在，ls-remote 复核通过
  2  拒绝（受保护分支 / 未合入 / 参数错误）
  4  删除被 capability 拒绝（delete-denied/protected-ref/403）：
     分支保留，按 report_marker 写报告并 lane_notify，交控制面清理
  1  硬失败（删除失败、ls-remote 复核仍存在或无法执行）：
     立即 lane_notify blocked，不得标记 done
`)
}
