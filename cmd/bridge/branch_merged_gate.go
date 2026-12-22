package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

// branchMergedGateMain implements `bridge branch merged-gate`: a read-only
// shadow determination over an existing GateInput JSON document. It does not
// require the true switch and never pushes, deletes or force-updates a ref.
func branchMergedGateMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch merged-gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "GateInput JSON path")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	path := strings.TrimSpace(*input)
	if path == "" {
		fmt.Fprintln(stderr, "branch merged-gate: -input is required")
		return 2
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "branch merged-gate: read input: %v\n", err)
		return 1
	}
	if len(raw) > maxGateInputBytes {
		fmt.Fprintf(stderr, "branch merged-gate: input exceeds %d bytes\n", maxGateInputBytes)
		return 2
	}
	var in branchdelete.GateInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		fmt.Fprintf(stderr, "branch merged-gate: invalid input JSON: %v\n", err)
		return 2
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		fmt.Fprintln(stderr, "branch merged-gate: trailing JSON after GateInput")
		return 2
	}
	// The switch is recorded for the report but never required: this is the
	// shadow determination, not the true-switch proof.
	in.Enabled = branchdelete.TrueSwitchEnabled(os.Getenv)
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	decision := branchdelete.EvaluateMergedGate(in)
	if *jsonOut {
		writeJSON(stdout, decision)
	} else {
		fmt.Fprintf(stdout, "shadow=true execute=false true_switch=%v eligible=%v would_delete=%d manifest=%s target=%s@%s candidates=%d merged=%d\n",
			decision.TrueSwitch, decision.Eligible, decision.WouldDelete,
			decision.ManifestID, decision.TargetRef, shortShadowOID(decision.TargetHead),
			decision.Candidates, decision.MergedCandidates)
		for _, g := range decision.Gates {
			fmt.Fprintf(stdout, "  %-18s ok=%-5v code=%s blocked=%s\n",
				g.Gate, g.OK, g.Code, strings.Join(g.Blocked, ","))
		}
		fmt.Fprintf(stdout, "reason: %s\n", decision.Reason)
	}
	if decision.Eligible {
		return 0
	}
	return 3
}
