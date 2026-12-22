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

// branchShadowCutoverMain implements `bridge branch shadow-cutover`: a
// read-only checklist for the three shadow cutover conditions (six-gate
// checklist, merged-not-deleted count, shadow exit within 24h). It never
// pushes, deletes or force-updates a ref and always reports execute=false.
func branchShadowCutoverMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch shadow-cutover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "ShadowCutoverInput JSON path")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if !branchdelete.Enabled(os.Getenv) {
		fmt.Fprintf(stderr, "branch shadow-cutover: %s is off (default); nothing evaluated or written\n", branchdelete.EnvEnabled)
		return 4
	}
	path := strings.TrimSpace(*input)
	if path == "" {
		fmt.Fprintln(stderr, "branch shadow-cutover: -input is required")
		return 2
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "branch shadow-cutover: read input: %v\n", err)
		return 1
	}
	if len(raw) > maxGateInputBytes {
		fmt.Fprintf(stderr, "branch shadow-cutover: input exceeds %d bytes\n", maxGateInputBytes)
		return 2
	}
	var in branchdelete.ShadowCutoverInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		fmt.Fprintf(stderr, "branch shadow-cutover: invalid input JSON: %v\n", err)
		return 2
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		fmt.Fprintln(stderr, "branch shadow-cutover: trailing JSON after ShadowCutoverInput")
		return 2
	}
	// The true switch is recorded but never required: this is a readiness
	// checklist, not an execution authorization.
	in.Enabled = branchdelete.TrueSwitchEnabled(os.Getenv)
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	d := branchdelete.EvaluateShadowCutover(in)

	if *jsonOut {
		writeJSON(stdout, d)
	} else {
		fmt.Fprintf(stdout, "shadow=true execute=false true_switch=%v ready=%v manifest=%s target=%s@%s gates=%d/6 merged_not_deleted=%d manifest_merged=%d inventory_merged=%d shadow_exit=%s remaining=%ds max_exit_h=%d\n",
			d.TrueSwitch, d.Ready, d.ManifestID, d.TargetRef, shortShadowOID(d.TargetHead),
			d.SixGates, d.MergedNotDeleted, d.ManifestMerged, d.InventoryMergedNotDeleted,
			d.ShadowExitAt.Format(time.RFC3339), d.ShadowExitInSeconds, d.MaxShadowExitHours)
		for _, c := range d.Conditions {
			fmt.Fprintf(stdout, "  %-32s ok=%-5v code=%-22s %s\n",
				c.Condition, c.OK, c.Code, c.Detail)
		}
		for _, g := range d.Gates {
			if g.OK {
				continue
			}
			fmt.Fprintf(stdout, "  gate %-18s ok=false code=%s blocked=%s detail=%s\n",
				g.Gate, g.Code, strings.Join(g.Blocked, ","), g.Detail)
		}
		fmt.Fprintf(stdout, "reason: %s\n", d.Reason)
	}
	if d.Ready {
		return 0
	}
	return 3
}
