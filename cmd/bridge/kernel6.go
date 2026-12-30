package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/envelope"
	"github.com/stickland1101/bridge/internal/verify"
)

// kernel6JudgeResult is one shadow judgement of a settlement envelope
// through the minimal kernel (envelope.Validate + verify.Registry
// dedup). Shadow only: it signs nothing in production state.
type kernel6JudgeResult struct {
	TaskID    string   `json:"task_id"`
	State     string   `json:"state"`
	Reasons   []string `json:"reasons,omitempty"`
	Hash      string   `json:"hash"`
	Duplicate bool     `json:"duplicate"`
	Shadow    bool     `json:"shadow"`
	Claimed   string   `json:"claimed"`
	// FalseBlock: shadow judge would block a claimed-deliverable
	// envelope. Counted in the shadow ledger toward the Ready gate.
	FalseBlock bool `json:"false_block"`
}

func kernel6JudgeOne(reg *verify.Registry, b []byte) (kernel6JudgeResult, error) {
	e, err := envelope.ParseJSON(b)
	if err != nil {
		return kernel6JudgeResult{}, err
	}
	state, reasons := e.Validate()
	hash := e.Hash()
	_, dup := reg.Register(hash)
	return kernel6JudgeResult{
		TaskID: e.TaskID, State: string(state), Reasons: reasons,
		Hash: hash, Duplicate: dup, Shadow: true,
		Claimed:    e.Verdict,
		FalseBlock: e.Verdict == "deliverable" && state != "deliverable",
	}, nil
}

func kernel6JudgeEnvelopes(inputs [][]byte) ([]kernel6JudgeResult, error) {
	reg := verify.NewRegistry()
	out := make([]kernel6JudgeResult, 0, len(inputs))
	for i, b := range inputs {
		r, err := kernel6JudgeOne(reg, b)
		if err != nil {
			return nil, fmt.Errorf("envelope %d: %w", i, err)
		}
		out = append(out, r)
	}
	return out, nil
}

func kernel6ReadInputs(paths []string) ([][]byte, error) {
	if len(paths) == 0 {
		b, err := io.ReadAll(os.Stdin)
		return [][]byte{b}, err
	}
	inputs := make([][]byte, 0, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, b)
	}
	return inputs, nil
}

// cmdKernel6 is the first production caller of the kernel6 packages:
// `bridge kernel6 judge-envelope [FILE...]` (no file: stdin). Read-only
// shadow judgement; exit 2 only on usage/parse failure.
func kernel6ArgsOK(args []string) bool {
	return len(args) > 0 && (args[0] == "judge-envelope" || args[0] == "shadow-summary" || args[0] == "reconcile-views")
}

func cmdKernel6(args []string) {
	if !kernel6ArgsOK(args) {
		fmt.Fprintln(os.Stderr, "usage: bridge kernel6 judge-envelope [FILE...] | shadow-summary [LEDGER] | reconcile-views [FILE]")
		os.Exit(2)
	}
	if args[0] == "reconcile-views" {
		inputs, err := kernel6ReadInputs(args[1:])
		if err != nil || len(inputs) != 1 {
			fmt.Fprintln(os.Stderr, "reconcile-views: one input file or stdin")
			os.Exit(2)
		}
		res, err := kernel6ReconcileViews(inputs[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(res)
		return
	}
	if args[0] == "shadow-summary" {
		path := os.Getenv("BRIDGE_KERNEL6_SHADOW_LEDGER")
		if len(args) > 1 {
			path = args[1]
		}
		sum, err := kernel6ShadowSummary(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(sum)
		return
	}
	inputs, err := kernel6ReadInputs(args[1:])
	if err == nil {
		var results []kernel6JudgeResult
		results, err = kernel6JudgeEnvelopes(inputs)
		if err == nil {
			if ledger := os.Getenv("BRIDGE_KERNEL6_SHADOW_LEDGER"); ledger != "" {
				_, err = kernel6RecordShadowSamples(ledger, results, time.Now())
			}
		}
		if err == nil {
			enc := json.NewEncoder(os.Stdout)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(results)
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
