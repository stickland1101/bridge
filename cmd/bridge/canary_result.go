package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/stickland1101/bridge/internal/canaryresult"
)

// cmdCanaryResult is the production caller for internal/canaryresult
// (firstframe-writer-wire): it finalizes one measured canary result —
// first_frame_ms from transcript timestamps (null+reason when
// unmeasurable, never 0) and frames_out delta from the relay counter —
// writes canary-result.json and prints the true-row keyword line.
// Rejection writes nothing and exits 2 (NO_WRITER is never faked).
func cmdCanaryResult(args []string) {
	os.Exit(runCanaryResult(args, os.Stdout))
}

// canaryReject is the single rejection path: keyword line + rc 2.
func canaryReject(stdout io.Writer, err error) int {
	fmt.Fprintf(stdout, "canary_result ok=false error=%q\n", err.Error())
	return 2
}

func runCanaryResult(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("canary-result", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	beforePath := fs.String("before", "", "record-before JSON path")
	transcript := fs.String("transcript", "", "transcript jsonl path")
	relayStatus := fs.String("relay-status", "", "relay status JSON path")
	group := fs.String("group", "", "relay group key (empty = top-level)")
	external := fs.String("external", "", "acp external id")
	out := fs.String("out", "", "result JSON output path (optional)")
	if err := fs.Parse(args); err != nil {
		return canaryReject(stdout, err)
	}
	if *beforePath == "" || *transcript == "" || *relayStatus == "" || *external == "" {
		return canaryReject(stdout, fmt.Errorf("missing -before/-transcript/-relay-status/-external"))
	}
	raw, err := os.ReadFile(*beforePath)
	if err != nil {
		return canaryReject(stdout, err)
	}
	var before canaryresult.Before
	if err := json.Unmarshal(raw, &before); err != nil {
		return canaryReject(stdout, err)
	}
	res, err := canaryresult.Finalize(before, *transcript, *relayStatus, *group, *external)
	if err != nil {
		return canaryReject(stdout, err)
	}
	if *out != "" {
		data, err := json.MarshalIndent(res, "", " ")
		if err == nil {
			err = os.WriteFile(*out, append(data, '\n'), 0o644)
		}
		if err != nil {
			return canaryReject(stdout, err)
		}
	}
	ff := "UNKNOWN"
	if res.FirstFrameMs != nil {
		ff = fmt.Sprintf("%d", *res.FirstFrameMs)
	}
	fmt.Fprintf(stdout, "canary_result ok=true first_frame_ms=%s frames_out_delta=%d gate0_pass=%v external=%s\n",
		ff, res.FramesExecDelta, res.Gate0Pass, res.ExternalID)
	return 0
}
