package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchmetrics"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

func branchMetricsMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法: bridge branch metrics <reconcile|show> [flags]")
		return 2
	}
	switch args[0] {
	case "reconcile":
		return branchMetricsReconcileMain(args[1:], stdout, stderr)
	case "show":
		return branchMetricsShowMain(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown branch metrics command %q\n", args[0])
		return 2
	}
}

func branchDeletionsMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法: bridge branch deletions <append|list> [flags]")
		return 2
	}
	switch args[0] {
	case "append":
		return branchDeletionsAppendMain(args[1:], stdout, stderr)
	case "list":
		return branchDeletionsListMain(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown branch deletions command %q\n", args[0])
		return 2
	}
}

func openBranchDB(path string) (*bridgedb.Store, error) {
	if strings.TrimSpace(path) == "" {
		path = bridgedb.DefaultPath()
	}
	return bridgedb.Open(context.Background(), bridgedb.Options{Path: path, Role: "branch-metrics-cli", Source: bridgedb.SourceBridge})
}

func openBranchDBReadOnly(path string) (*bridgedb.Store, error) {
	if strings.TrimSpace(path) == "" {
		path = bridgedb.DefaultPath()
	}
	return bridgedb.OpenPassiveReadOnly(context.Background(), path)
}

func branchMetricsReconcileMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch metrics reconcile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path (default BRIDGE_DB or state dir)")
	repos := fs.String("repos", "", "comma list name or name=dir (default "+branchmetrics.DefaultRepoList+")")
	root := fs.String("root", branchmetrics.DefaultRepoRoot, "checkout root for bare repo names")
	every := fs.Duration("every", branchmetrics.DefaultEvery, "skip repos observed more recently than this (0 = always)")
	force := fs.Bool("force", false, "ignore the throttle")
	maxAge := fs.Duration("max-age", branchmetrics.DefaultMaxAge, "freshness horizon")
	sla := fs.Duration("sla", branchmetrics.DefaultSLA, "branch age counted as over SLA")
	orphanAge := fs.Duration("orphan-age", branchmetrics.DefaultOrphanAge, "open branch age counted as orphan")
	integrationRef := fs.String("integration-ref", "refs/heads/beta", "merge target ref")
	maxAncestry := fs.Int("max-ancestry", 200, "max merge-base checks per repo (0 = unlimited)")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall git timeout")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	specs, err := branchmetrics.ParseRepoSpecs(*repos, *root)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics reconcile: %v\n", err)
		return 2
	}
	store, err := openBranchDB(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics reconcile: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	res, err := branchmetrics.Reconcile(ctx, store, branchmetrics.Options{
		Repos:    specs,
		Observer: branchmetrics.GitObserver{IntegrationRef: *integrationRef, MaxAncestryChecks: *maxAncestry, FetchIntegration: true},
		Every:    *every, Force: *force, MaxAge: *maxAge, SLA: *sla, OrphanAge: *orphanAge,
		Logf: func(format string, a ...any) {
			if !*jsonOut {
				fmt.Fprintf(stderr, format+"\n", a...)
			}
		},
	})
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics reconcile: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		fmt.Fprintf(stdout, "repos=%d written=%d skipped=%d errors=%d\n", res.Repos, res.Written, res.Skipped, len(res.Errors))
		for _, e := range res.Errors {
			fmt.Fprintf(stdout, "error: %s\n", e)
		}
	}
	if len(res.Errors) > 0 && res.Written == 0 {
		return 1
	}
	return 0
}

func branchMetricsShowMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch metrics show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path")
	repos := fs.String("repos", branchmetrics.DefaultRepoList, "repo names to display")
	maxAge := fs.Duration("max-age", branchmetrics.DefaultMaxAge, "freshness horizon")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	specs, err := branchmetrics.ParseRepoSpecs(*repos, branchmetrics.DefaultRepoRoot)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics show: %v\n", err)
		return 2
	}
	store, err := openBranchDBReadOnly(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics show: %v\n", err)
		return 1
	}
	defer store.Close()
	now := time.Now().UTC()
	rows, err := store.ListBranchMetrics(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch metrics show: %v\n", err)
		return 1
	}
	byRepo := map[string]branchmetrics.Metrics{}
	for _, r := range rows {
		byRepo[r.Repo] = branchmetrics.Refresh(branchmetrics.MetricsFromRow(r), now, *maxAge)
	}
	missing := branchmetrics.Metrics{}
	out := make([]branchmetrics.Metrics, 0, len(specs))
	for _, spec := range specs {
		m, ok := byRepo[spec.Name]
		if !ok {
			m = missing
			m.Repo = spec.Name
			m = branchmetrics.Refresh(m, now, *maxAge)
		}
		out = append(out, m)
	}
	if *jsonOut {
		writeJSON(stdout, map[string]any{"at_ms": now.UnixMilli(), "repos": out})
		return 0
	}
	for _, m := range out {
		fmt.Fprintf(stdout, "%s remote=%s manifest=%s total=%s in_flight=%s pending_merge=%s oldest=%s merged_not_deleted=%s orphans=%s over_sla=%s recreate=%s keeper=%q pointer=%q\n",
			m.Repo, m.RemoteFreshness.Status, m.ManifestFreshness.Status,
			metricText(m.Total), metricText(m.InFlight), metricText(m.PendingMerge), metricAge(m.OldestAgeS),
			metricText(m.MergedNotDeleted), metricText(m.Orphans), metricText(m.OverSLA),
			metricText(m.DeleteRecreateEvents), m.KeeperAlert, m.KeeperPointer)
	}
	return 0
}

func metricText(v *int64) string {
	if v == nil {
		return "UNKNOWN"
	}
	return fmt.Sprintf("%d", *v)
}

func metricAge(v *int64) string {
	if v == nil {
		return "UNKNOWN"
	}
	return (time.Duration(*v) * time.Second).String()
}

func branchDeletionsAppendMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch deletions append", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path")
	repo := fs.String("repo", "", "repository name (required)")
	branch := fs.String("branch", "", "deleted branch (required)")
	reason := fs.String("reason", "", "reason code (required)")
	manifest := fs.String("manifest", "", "deletion manifest reference")
	head := fs.String("head", "", "deleted head sha")
	targetRef := fs.String("target-ref", "", "merge target ref")
	targetSHA := fs.String("target-sha", "", "merge target sha at deletion")
	tier := fs.String("tier", bridgedb.BranchTierUnknown, "branch tier")
	requester := fs.String("requester", "", "requesting lane/session")
	restore := fs.String("restore-ref", "", "restore pointer")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*repo) == "" || strings.TrimSpace(*branch) == "" || strings.TrimSpace(*reason) == "" {
		fmt.Fprintln(stderr, "branch deletions append requires -repo, -branch and -reason")
		return 2
	}
	store, err := openBranchDB(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch deletions append: %v\n", err)
		return 1
	}
	defer store.Close()
	row, err := store.AppendBranchDeletion(context.Background(), bridgedb.BranchDeletion{
		Repo: *repo, Branch: *branch, ReasonCode: *reason, Manifest: *manifest,
		HeadSHA: *head, TargetRef: *targetRef, TargetSHA: *targetSHA, Tier: *tier,
		Requester: *requester, RestoreRef: *restore,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch deletions append: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, row)
	} else {
		fmt.Fprintf(stdout, "deletion_id=%d repo=%s branch=%s head=%s restore=%s\n",
			row.DeletionID, row.Repo, row.Branch, row.HeadSHA, row.RestoreRef)
	}
	return 0
}

func branchDeletionsListMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch deletions list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "unified bridge.db path")
	repo := fs.String("repo", "", "repository name (empty = all)")
	limit := fs.Int("limit", 100, "maximum rows (0 = all)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store, err := openBranchDBReadOnly(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch deletions list: %v\n", err)
		return 1
	}
	defer store.Close()
	rows, err := store.ListBranchDeletions(context.Background(), *repo, *limit)
	if err != nil {
		fmt.Fprintf(stderr, "bridge branch deletions list: %v\n", err)
		return 1
	}
	if *jsonOut {
		writeJSON(stdout, rows)
		return 0
	}
	for _, r := range rows {
		fmt.Fprintf(stdout, "id=%d repo=%s branch=%s head=%s target=%s tier=%s reason=%s requester=%s restore=%s at=%d\n",
			r.DeletionID, r.Repo, r.Branch, r.HeadSHA, r.TargetRef, r.Tier, r.ReasonCode,
			r.Requester, r.RestoreRef, r.DeletedAtMS)
	}
	return 0
}
