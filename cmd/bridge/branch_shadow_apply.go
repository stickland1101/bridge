package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

// branchShadowApplyMain implements `bridge branch shadow-apply`: it applies the
// merged-only shadow gate to an existing GateInput document and prints a
// would-delete/hold plan. With -apply it persists only metrics_samples rows.
// It never pushes, deletes or force-updates a ref, and the true switch is
// recorded but never required or able to turn Execute on.
func branchShadowApplyMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch shadow-apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "GateInput JSON path")
	dbPath := fs.String("db", "", "bridge.db path for -apply (default BRIDGE_DB)")
	apply := fs.Bool("apply", false, "persist shadow-apply metrics (never refs)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if !branchdelete.Enabled(os.Getenv) {
		fmt.Fprintf(stderr, "branch shadow-apply: %s is off (default); nothing evaluated or written\n", branchdelete.EnvEnabled)
		return 4
	}
	path := strings.TrimSpace(*input)
	if path == "" {
		fmt.Fprintln(stderr, "branch shadow-apply: -input is required")
		return 2
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow-apply: read input: %v\n", err)
		return 1
	}
	if len(raw) > maxGateInputBytes {
		fmt.Fprintf(stderr, "branch shadow-apply: input exceeds %d bytes\n", maxGateInputBytes)
		return 2
	}
	var in branchdelete.GateInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		fmt.Fprintf(stderr, "branch shadow-apply: invalid input JSON: %v\n", err)
		return 2
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		fmt.Fprintln(stderr, "branch shadow-apply: trailing JSON after GateInput")
		return 2
	}
	// Record the true switch but never gate on it: this command is shadow-only.
	in.Enabled = branchdelete.TrueSwitchEnabled(os.Getenv)
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	d := branchdelete.ApplyShadowGate(in)

	applied := 0
	if *apply {
		path := strings.TrimSpace(*dbPath)
		if path == "" {
			path = strings.TrimSpace(os.Getenv("BRIDGE_DB"))
		}
		if path == "" {
			fmt.Fprintln(stderr, "branch shadow-apply: -db or BRIDGE_DB is required with -apply")
			return 2
		}
		ctx := context.Background()
		db, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true, Role: "branch-shadow-apply-cli"})
		if err != nil {
			fmt.Fprintf(stderr, "branch shadow-apply: open db: %v\n", err)
			return 1
		}
		defer db.Close()
		n, err := branchdelete.NewSQLStore(db.SQL()).RecordShadowApplyMetrics(ctx, d)
		if err != nil {
			fmt.Fprintf(stderr, "branch shadow-apply: persist metrics: %v\n", err)
			return 1
		}
		applied = n
	}

	if *jsonOut {
		writeJSON(stdout, struct {
			branchdelete.ShadowApplyDecision
			AppliedMetrics int `json:"applied_metrics,omitempty"`
		}{ShadowApplyDecision: d, AppliedMetrics: applied})
	} else {
		fmt.Fprintf(stdout, "shadow=true execute=false true_switch=%v eligible=%v would_delete=%d held=%d manifest=%s target=%s@%s protected=%d denied_403=%d\n",
			d.TrueSwitch, d.Eligible, d.WouldDelete, d.Held, d.ManifestID,
			d.TargetRef, shortShadowOID(d.TargetHead), len(d.Protected), len(d.Denied403))
		for _, it := range d.Items {
			fmt.Fprintf(stdout, "  %-12s %-7s %s\t%s", it.Action, it.Tier, it.Branch, shortShadowOID(it.Head))
			if it.BlockedBy != "" {
				fmt.Fprintf(stdout, "\tblocked_by=%s", it.BlockedBy)
			}
			if it.Reason != "" {
				fmt.Fprintf(stdout, "\treason=%s", it.Reason)
			}
			fmt.Fprintln(stdout)
		}
		for _, denied := range d.Denied403 {
			fmt.Fprintf(stdout, "  403 %s status=%d reason=%s\n", denied.Branch, denied.Status, denied.Reason)
		}
		for _, p := range d.Protected {
			fmt.Fprintf(stdout, "  protected %s\n", p)
		}
		if *apply {
			fmt.Fprintf(stdout, "applied_metrics=%d source=%s (no refs changed)\n", applied, branchdelete.ShadowApplyMetricSource)
		}
		fmt.Fprintf(stdout, "reason: %s\n", d.Reason)
	}
	if d.Eligible {
		return 0
	}
	return 3
}
