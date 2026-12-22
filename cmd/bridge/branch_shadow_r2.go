package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

// branchShadowR2Main implements `bridge branch shadow-r2`: the merged-not-
// deleted list decided on two facets only, independently computed ancestry and
// the protected list. It is read-only: no ref, row or audit write, and Execute
// is always false even when the true switch is on.
func branchShadowR2Main(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch shadow-r2", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "R2Input JSON path (merged-not-deleted list)")
	dir := fs.String("dir", ".", "git checkout used to verify ancestry")
	target := fs.String("target", "", "target ref override (default input target_ref or refs/heads/main)")
	protected := fs.String("protected", "", "extra protected branch names/globs, comma-separated")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if !branchdelete.Enabled(os.Getenv) {
		fmt.Fprintf(stderr, "branch shadow-r2: %s is off (default); nothing evaluated or written\n", branchdelete.EnvEnabled)
		return 4
	}
	path := strings.TrimSpace(*input)
	if path == "" {
		fmt.Fprintln(stderr, "branch shadow-r2: -input is required")
		return 2
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow-r2: read input: %v\n", err)
		return 1
	}
	if len(raw) > maxGateInputBytes {
		fmt.Fprintf(stderr, "branch shadow-r2: input exceeds %d bytes\n", maxGateInputBytes)
		return 2
	}
	var in branchdelete.R2Input
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		fmt.Fprintf(stderr, "branch shadow-r2: invalid input JSON: %v\n", err)
		return 2
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		fmt.Fprintln(stderr, "branch shadow-r2: trailing JSON after R2Input")
		return 2
	}
	if strings.TrimSpace(*target) != "" {
		in.TargetRef = strings.TrimSpace(*target)
	}
	if in.TargetRef == "" {
		in.TargetRef = "refs/heads/main"
	}
	if strings.TrimSpace(*protected) != "" {
		for _, p := range strings.Split(*protected, ",") {
			if p = strings.TrimSpace(p); p != "" {
				in.Protected = append(in.Protected, p)
			}
		}
	}
	// Record the true switch but never gate on it: r2 is a plan, not an
	// execution authorization.
	in.TrueSwitch = branchdelete.TrueSwitchEnabled(os.Getenv)
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	ctx := context.Background()
	resolved, resolveErr := r2GitOutput(ctx, *dir, "rev-parse", "--verify", in.TargetRef+"^{commit}")
	resolved = strings.TrimSpace(resolved)
	switch {
	case resolveErr == nil && in.TargetHead == "":
		in.TargetHead = resolved
	case resolveErr == nil && in.TargetHead != resolved:
		fmt.Fprintf(stderr, "branch shadow-r2: target head drift: input=%s ref=%s; refusing\n",
			shortShadowOID(in.TargetHead), shortShadowOID(resolved))
		return 3
	case resolveErr != nil && in.TargetHead == "":
		fmt.Fprintf(stderr, "branch shadow-r2: resolve target %s: %v\n", in.TargetRef, resolveErr)
		return 1
	}

	d := branchdelete.EvaluateMergedListShadow(in, branchdelete.R2Options{
		Compare: func(targetHead, candidateHead string) (int, int, error) {
			return r2GitCompare(ctx, *dir, targetHead, candidateHead)
		},
		Now: in.Now,
	})
	if *jsonOut {
		writeJSON(stdout, d)
	} else {
		fmt.Fprintf(stdout, "shadow=true execute=false true_switch=%v eligible=%v target=%s@%s candidates=%d merged=%d would_delete=%d held=%d\n",
			d.TrueSwitch, d.Eligible, d.TargetRef, shortShadowOID(d.TargetHead),
			d.Candidates, d.Merged, d.WouldDelete, d.Held)
		for _, it := range d.Items {
			fmt.Fprintf(stdout, "  %-19s %s\t%s\tahead=%d behind=%d",
				it.Action, it.Branch, shortShadowOID(it.Head), it.Ahead, it.Behind)
			if it.BlockedBy != "" {
				fmt.Fprintf(stdout, "\tblocked_by=%s", it.BlockedBy)
			}
			if it.ProtectedBy != "" {
				fmt.Fprintf(stdout, "\tprotected_by=%s", it.ProtectedBy)
			}
			if it.Reason != "" {
				fmt.Fprintf(stdout, "\treason=%s", it.Reason)
			}
			fmt.Fprintln(stdout)
		}
		for _, p := range d.Protected {
			fmt.Fprintf(stdout, "  protected %s\n", p)
		}
		fmt.Fprintf(stdout, "reason: %s\n", d.Reason)
	}
	if d.Eligible {
		return 0
	}
	return 3
}

// r2GitCompare proves ancestry locally. It never fetches: a missing object is
// an error, not a lazy network read.
func r2GitCompare(ctx context.Context, dir, targetHead, candidateHead string) (int, int, error) {
	for _, h := range []string{targetHead, candidateHead} {
		if _, err := r2GitOutput(ctx, dir, "cat-file", "-e", h+"^{commit}"); err != nil {
			return 0, 0, fmt.Errorf("commit %s unavailable: %w", shortShadowOID(h), err)
		}
	}
	out, err := r2GitOutput(ctx, dir, "rev-list", "--left-right", "--count", targetHead+"..."+candidateHead)
	if err != nil {
		return 0, 0, err
	}
	var behind, ahead int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d\t%d", &behind, &ahead); err != nil {
		return 0, 0, fmt.Errorf("parse ancestry counts %q: %w", strings.TrimSpace(out), err)
	}
	return ahead, behind, nil
}

func r2GitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GIT_NO_LAZY_FETCH=1")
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
