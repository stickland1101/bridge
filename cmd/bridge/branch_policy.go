package main

// bridge branch classify / sla
//
// classify is a pure name check (no git, no deletion). sla reads a branch
// event journal (JSONL), applies the 2h/6h/24h policy with an injected clock,
// and can append the evidence plus the determination to the shadow DB tables.
// Neither subcommand deletes a branch or changes broker/keeper behavior.

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	branchpolicy "github.com/stickland1101/bridge/internal/branch"
	"github.com/stickland1101/bridge/internal/branchsla"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

// SLA exit codes are a stable machine contract:
//
//	0 ok/pending, 10 warn, 11 p0, 12 overdue, 13 zombie-candidate,
//	14 UNKNOWN, 1 IO/DB failure, 2 usage.
func branchSLAExitCode(state branchsla.State) int {
	switch state {
	case branchsla.StateOK, branchsla.StatePending:
		return 0
	case branchsla.StateWarn:
		return 10
	case branchsla.StateP0:
		return 11
	case branchsla.StateOverdue:
		return 12
	case branchsla.StateZombieCandidate:
		return 13
	case branchsla.StateUnknown:
		return 14
	default:
		return 2
	}
}

type branchClassifyResult struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Slug   string `json:"slug"`
	Date   string `json:"date"`
	Valid  bool   `json:"valid"`
	Legacy bool   `json:"legacy"`
	Reason string `json:"reason"`
}

func branchClassifyMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch classify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "repo scope for repo-specific branch types (okx/system)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	names := fs.Args()
	if len(names) == 0 {
		sc := bufio.NewScanner(stdin)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			names = append(names, line)
		}
		if err := sc.Err(); err != nil {
			fmt.Fprintf(stderr, "read names: %v\n", err)
			return 1
		}
	}
	if len(names) == 0 {
		fmt.Fprintln(stderr, "branch classify requires a branch name (argument or stdin line)")
		return 2
	}
	results := make([]branchClassifyResult, 0, len(names))
	allClean := true
	for _, name := range names {
		v := branchpolicy.ClassifyInRepo(*repo, name)
		results = append(results, branchClassifyResult{
			Name: name, Type: v.Type, Slug: v.Slug, Date: v.Date,
			Valid: v.Valid, Legacy: v.Legacy, Reason: v.Reason,
		})
		if !v.Valid || v.Legacy {
			allClean = false
		}
	}
	if *jsonOut {
		writeJSON(stdout, map[string]any{"repo": *repo, "names": results, "all_valid": allClean})
	} else {
		for _, r := range results {
			fmt.Fprintf(stdout, "%s: type=%s slug=%s date=%s valid=%t legacy=%t reason=%s\n",
				r.Name, r.Type, r.Slug, r.Date, r.Valid, r.Legacy, r.Reason)
		}
	}
	if !allClean {
		return 3
	}
	return 0
}

func branchSLAMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch sla", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "repo name recorded with the events")
	branch := fs.String("branch", "", "branch name (derived from the first event when empty)")
	head := fs.String("head", "", "observed head sha")
	eventsPath := fs.String("events", "-", "JSONL event journal path ('-' for stdin)")
	nowText := fs.String("now", "", "clock override, RFC3339 (default: current UTC time)")
	record := fs.Bool("record", false, "append events and the verdict to the shadow DB")
	dbPath := fs.String("db", bridgedb.DefaultPath(), "DB path used by -record")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	now := time.Now().UTC()
	if strings.TrimSpace(*nowText) != "" {
		parsed, err := time.Parse(time.RFC3339, *nowText)
		if err != nil {
			fmt.Fprintf(stderr, "invalid -now %q: %v\n", *nowText, err)
			return 2
		}
		now = parsed
	}
	events, err := readBranchEvents(stdin, *eventsPath)
	if err != nil {
		fmt.Fprintf(stderr, "read events: %v\n", err)
		return 1
	}
	if *branch == "" {
		for _, e := range events {
			if e.Branch != "" {
				*branch = e.Branch
				break
			}
		}
	}
	if strings.TrimSpace(*branch) == "" {
		fmt.Fprintln(stderr, "branch sla requires -branch (or an event with branch)")
		return 2
	}
	policy := branchsla.DefaultPolicy()
	verdict, err := branchsla.Determine(branchsla.Input{
		Repo: *repo, Branch: *branch, Head: *head, Events: events,
	}, now, policy)
	if err != nil {
		fmt.Fprintf(stderr, "determine: %v\n", err)
		return 2
	}
	if *record {
		if err := recordBranchSLA(*dbPath, *repo, events, verdict, policy, now); err != nil {
			fmt.Fprintf(stderr, "record: %v\n", err)
			return 1
		}
	}
	if *jsonOut {
		writeJSON(stdout, verdict)
	} else {
		fmt.Fprintf(stdout, "branch: %s\n", verdict.Branch)
		if verdict.Head != "" {
			fmt.Fprintf(stdout, "head: %s\n", verdict.Head)
		}
		fmt.Fprintf(stdout, "state: %s\n", verdict.State)
		fmt.Fprintf(stdout, "reason: %s\n", verdict.Reason)
		if verdict.AnchorKind != "" {
			fmt.Fprintf(stdout, "anchor: %s at %s", verdict.AnchorKind, verdict.AnchorAt.UTC().Format(time.RFC3339))
			if verdict.AnchorSource != "" {
				fmt.Fprintf(stdout, " (source %s)", verdict.AnchorSource)
			}
			fmt.Fprintln(stdout)
		}
		if verdict.HasAge {
			fmt.Fprintf(stdout, "age: %s\n", verdict.Age)
		} else {
			fmt.Fprintln(stdout, "age: unknown")
		}
		fmt.Fprintf(stdout, "events: %d\n", verdict.EventCount)
	}
	return branchSLAExitCode(verdict.State)
}

func readBranchEvents(stdin io.Reader, path string) ([]branchsla.Event, error) {
	var r io.Reader
	if path == "-" {
		r = stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var out []branchsla.Event
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var e branchsla.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

func recordBranchSLA(path, repo string, events []branchsla.Event, v branchsla.Verdict, p branchsla.Policy, now time.Time) error {
	ctx := context.Background()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Role: "branch-sla-cli"})
	if err != nil {
		return err
	}
	defer store.Close()
	insertedEvents := 0
	for _, e := range events {
		_, inserted, err := store.AppendBranchEvent(ctx, bridgedb.BranchEventInput{
			Repo: firstNonEmpty(e.Repo, repo), Branch: e.Branch, HeadSHA: e.Head,
			Kind: e.Kind, EventAtMS: e.At.UnixMilli(), EventSource: e.Source,
		})
		if err != nil {
			return fmt.Errorf("event %s@%s: %w", e.Kind, e.At.Format(time.RFC3339), err)
		}
		if inserted {
			insertedEvents++
		}
	}
	policyJSON, _ := json.Marshal(p)
	_, metricInserted, err := store.AppendBranchSLAMetric(ctx, bridgedb.BranchSLAMetricInput{
		Repo: v.Repo, Branch: v.Branch, HeadSHA: v.Head, State: string(v.State), ReasonCode: v.Reason,
		AnchorKind: v.AnchorKind, AnchorAtMS: v.AnchorAt.UnixMilli(), AnchorSource: v.AnchorSource,
		AgeMS: v.Age.Milliseconds(), HasAge: v.HasAge, EventCount: v.EventCount,
		PolicyJSON: string(policyJSON), ComputedAtMS: now.UnixMilli(),
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "recorded: db=%s events=%d inserted=%d metric_inserted=%t\n",
		path, len(events), insertedEvents, metricInserted)
	return nil
}
