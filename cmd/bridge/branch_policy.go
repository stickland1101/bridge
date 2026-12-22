package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// branchPolicyOutput is the stable JSON shape of `bridge branch policy`.
type branchPolicyOutput struct {
	Now       int64                            `json:"now"`
	Remote    string                           `json:"remote,omitempty"`
	Inventory string                           `json:"inventory,omitempty"`
	Classes   []branchcleanup.NameClass        `json:"classes"`
	Policy    []branchcleanup.SLARuleEntry     `json:"policy"`
	Summary   branchcleanup.SLASummary         `json:"summary"`
	Branches  []branchcleanup.SLADetermination `json:"branches"`
	Missing   []string                         `json:"missing,omitempty"`
}

// branchPolicyMain implements `bridge branch policy`: naming closed-set
// classification plus SLA determination. Last-commit evidence comes from an
// optional inventory TSV and/or the local object store; a missing object is
// reported as unknown, never guessed.
func branchPolicyMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch policy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	var branches csvFlag
	fs.Var(&branches, "branch", "branch to determine (repeatable, comma-separated; default: all remote heads)")
	inventory := fs.String("inventory", "", "optional TSV of branch<TAB>last-commit-unix")
	nowFlag := fs.String("now", "", "clock: unix seconds or RFC3339 (default: now)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}

	fail := func(err error) int {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch policy: %v\n", err)
		}
		return branchcleanup.ExitError
	}

	now, err := parsePolicyNow(*nowFlag)
	if err != nil {
		return fail(err)
	}
	inv, err := readBranchInventory(*inventory)
	if err != nil {
		return fail(err)
	}

	ctx := context.Background()
	runner := branchcleanup.GitRunner{}
	out := branchPolicyOutput{
		Now: now.Unix(), Remote: strings.TrimSpace(*remote),
		Inventory: strings.TrimSpace(*inventory),
		Classes:   branchcleanup.NameClasses(),
		Policy:    branchcleanup.DefaultSLAPolicy().Entries(),
	}
	tips := map[string]string{}
	var names []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}

	if len(branches) == 0 {
		ls := runner.Run(ctx, *dir, "ls-remote", "--heads", *remote)
		if ls.ExitCode != 0 {
			return fail(fmt.Errorf("git ls-remote --heads %s failed rc=%d: %s", *remote, ls.ExitCode, strings.TrimSpace(ls.Stderr)))
		}
		heads := branchcleanup.ParseLSRemoteHeads(ls.Stdout)
		sort.Slice(heads, func(i, j int) bool { return heads[i].Branch < heads[j].Branch })
		for _, h := range heads {
			add(h.Branch)
			tips[h.Branch] = h.Tip
		}
	} else {
		var refs []string
		for _, raw := range branches {
			bn, err := branchcleanup.ClassifyBranchName(raw)
			if err != nil {
				return fail(err)
			}
			add(bn.Branch)
			refs = append(refs, bn.Ref)
		}
		// Only contact git when a timestamp is missing from the inventory.
		needTips := false
		for _, n := range names {
			if _, ok := inv.Timestamps[n]; !ok && !inv.Unknown[n] {
				needTips = true
				break
			}
		}
		if needTips {
			lsArgs := append([]string{"ls-remote", "--heads", *remote}, refs...)
			ls := runner.Run(ctx, *dir, lsArgs...)
			if ls.ExitCode != 0 {
				return fail(fmt.Errorf("git ls-remote --heads %s failed rc=%d: %s", *remote, ls.ExitCode, strings.TrimSpace(ls.Stderr)))
			}
			for _, h := range branchcleanup.ParseLSRemoteHeads(ls.Stdout) {
				tips[h.Branch] = h.Tip
			}
		}
	}

	inputs := make([]branchcleanup.SLAInput, 0, len(names))
	missing := map[string]bool{}
	for _, name := range names {
		bn, err := branchcleanup.ClassifyBranchName(name)
		if err != nil {
			return fail(err)
		}
		in := branchcleanup.SLAInput{Branch: bn.Branch}
		if ts, ok := inv.Timestamps[bn.Branch]; ok {
			in.LastCommit = time.Unix(ts, 0).UTC()
		} else if inv.Unknown[bn.Branch] {
			// Explicitly unknown: never guess from a tip even if one exists.
		} else if tip := tips[bn.Branch]; tip != "" {
			show := runner.Run(ctx, *dir, "show", "-s", "--format=%ct", tip)
			if show.ExitCode == 0 {
				if ts, perr := strconv.ParseInt(strings.TrimSpace(show.Stdout), 10, 64); perr == nil {
					in.LastCommit = time.Unix(ts, 0).UTC()
				}
			}
		} else if len(branches) > 0 {
			missing[bn.Branch] = true
		}
		inputs = append(inputs, in)
	}

	dets, err := branchcleanup.DetermineAll(inputs, now, branchcleanup.DefaultSLAPolicy())
	if err != nil {
		return fail(err)
	}
	for i := range dets {
		if missing[dets[i].Branch] {
			dets[i].Reason = "branch not advertised by remote"
		}
		if dets[i].Reason == "" && dets[i].Status == branchcleanup.SLAUnknown {
			dets[i].Reason = "last-commit object unavailable in this checkout"
		}
	}
	out.Branches = dets
	out.Summary = branchcleanup.SummarizeSLA(dets)
	for _, n := range names {
		if missing[n] {
			out.Missing = append(out.Missing, n)
		}
	}

	if *jsonOut {
		writeJSON(stdout, out)
	} else {
		printBranchPolicy(stdout, out)
	}
	if out.Summary.Breach > 0 || out.Summary.Unknown > 0 || out.Summary.NamingViolations > 0 {
		return branchcleanup.ExitBlocked
	}
	return branchcleanup.ExitOK
}

func printBranchPolicy(w io.Writer, out branchPolicyOutput) {
	fmt.Fprintf(w, "now: %s\n", time.Unix(out.Now, 0).UTC().Format(time.RFC3339))
	if out.Remote != "" {
		fmt.Fprintf(w, "remote: %s\n", out.Remote)
	}
	if out.Inventory != "" {
		fmt.Fprintf(w, "inventory: %s\n", out.Inventory)
	}
	parts := make([]string, 0, len(out.Classes))
	for _, c := range out.Classes {
		parts = append(parts, string(c))
	}
	fmt.Fprintf(w, "classes: %s\n", strings.Join(parts, ","))
	pol := make([]string, 0, len(out.Policy))
	for _, e := range out.Policy {
		if e.Exempt {
			pol = append(pol, string(e.Class)+"=exempt")
			continue
		}
		pol = append(pol, fmt.Sprintf("%s=warn:%s,max:%s", e.Class,
			time.Duration(e.WarnAfterSeconds)*time.Second, time.Duration(e.MaxAgeSeconds)*time.Second))
	}
	fmt.Fprintf(w, "policy: %s\n", strings.Join(pol, " "))
	for _, d := range out.Branches {
		fmt.Fprintf(w, "branch: %s class=%s sla=%s", d.Branch, d.Class, d.Status)
		if d.HasAge {
			fmt.Fprintf(w, " age=%s", time.Duration(d.AgeSeconds)*time.Second)
		}
		fmt.Fprintf(w, " action=%s", d.Action)
		if d.Reason != "" {
			fmt.Fprintf(w, " reason=%q", d.Reason)
		}
		fmt.Fprintln(w)
	}
	for _, m := range out.Missing {
		fmt.Fprintf(w, "missing: %s\n", m)
	}
	s := out.Summary
	fmt.Fprintf(w, "summary: total=%d exempt=%d ok=%d warn=%d breach=%d unknown=%d naming_violations=%d\n",
		s.Total, s.Exempt, s.OK, s.Warn, s.Breach, s.Unknown, s.NamingViolations)
}

// parsePolicyNow accepts unix seconds or RFC3339; empty means the real clock.
func parsePolicyNow(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Now().UTC(), nil
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(sec, 0).UTC(), nil
	}
	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid -now %q: want unix seconds or RFC3339", raw)
	}
	return ts.UTC(), nil
}

// branchInventory is the parsed -inventory input. A bare NAME line means
// "branch is known, last-commit time is unknown" and is kept separate from an
// absent line so the CLI can honor an explicit unknown instead of guessing.
type branchInventory struct {
	Timestamps map[string]int64
	Unknown    map[string]bool
}

// readBranchInventory reads NAME<TAB>UNIX or bare NAME lines. Duplicate branch
// names are an error (no silent double-write); invalid names and timestamps
// fail closed.
func readBranchInventory(path string) (branchInventory, error) {
	out := branchInventory{Timestamps: map[string]int64{}, Unknown: map[string]bool{}}
	path = strings.TrimSpace(path)
	if path == "" {
		return out, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return branchInventory{}, fmt.Errorf("inventory: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) > 2 {
			return branchInventory{}, fmt.Errorf("inventory %s:%d: want NAME or NAME<TAB>UNIX", path, lineNo)
		}
		bn, err := branchcleanup.ClassifyBranchName(strings.TrimSpace(fields[0]))
		if err != nil {
			return branchInventory{}, fmt.Errorf("inventory %s:%d: %w", path, lineNo, err)
		}
		if _, dup := out.Timestamps[bn.Branch]; dup || out.Unknown[bn.Branch] {
			return branchInventory{}, fmt.Errorf("inventory %s:%d: duplicate branch %s", path, lineNo, bn.Branch)
		}
		if len(fields) == 1 {
			out.Unknown[bn.Branch] = true
			continue
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(fields[1]), 10, 64)
		if err != nil || ts < 0 {
			return branchInventory{}, fmt.Errorf("inventory %s:%d: invalid unix timestamp %q", path, lineNo, strings.TrimSpace(fields[1]))
		}
		out.Timestamps[bn.Branch] = ts
	}
	if err := sc.Err(); err != nil {
		return branchInventory{}, fmt.Errorf("inventory: %w", err)
	}
	return out, nil
}
