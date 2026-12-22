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

const maxGateInputBytes = 4 << 20

// branchGateMain implements `bridge branch gate`: a read-only true-switch
// eligibility check over a GateInput JSON document. It never pushes, deletes
// or force-updates a ref; an allowed decision still reports execute=false.
func branchGateMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch gate", flag.ContinueOnError)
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
	if !branchdelete.TrueSwitchEnabled(os.Getenv) {
		fmt.Fprintf(stderr, "branch gate: %s is off (default); true-switch refused\n", branchdelete.EnvTrueSwitch)
		return 4
	}
	path := strings.TrimSpace(*input)
	if path == "" {
		fmt.Fprintln(stderr, "branch gate: -input is required")
		return 2
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "branch gate: read input: %v\n", err)
		return 1
	}
	if len(raw) > maxGateInputBytes {
		fmt.Fprintf(stderr, "branch gate: input exceeds %d bytes\n", maxGateInputBytes)
		return 2
	}
	var in branchdelete.GateInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		fmt.Fprintf(stderr, "branch gate: invalid input JSON: %v\n", err)
		return 2
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		fmt.Fprintln(stderr, "branch gate: trailing JSON after GateInput")
		return 2
	}
	in.Enabled = branchdelete.TrueSwitchEnabled(os.Getenv)
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	decision := branchdelete.EvaluateTrueSwitch(in)
	if *jsonOut {
		writeJSON(stdout, decision)
	} else {
		fmt.Fprintf(stdout, "true_switch=%v allowed=%v execute=false manifest=%s target=%s@%s candidates=%d deletable=%d\n",
			decision.TrueSwitch, decision.Allowed, decision.ManifestID,
			decision.TargetRef, shortShadowOID(decision.TargetHead),
			decision.Candidates, decision.Deletable)
		for _, g := range decision.Gates {
			fmt.Fprintf(stdout, "  %-18s ok=%-5v code=%s blocked=%s\n",
				g.Gate, g.OK, g.Code, strings.Join(g.Blocked, ","))
		}
		fmt.Fprintf(stdout, "reason: %s\n", decision.Reason)
	}
	if decision.Allowed {
		return 0
	}
	return 3
}
