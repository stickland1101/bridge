package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/artifact"
)

// Property tests (plan-df391f85 R5/R13 delta, then_hash 460e4961):
// stdlib deterministic pseudo-random invariants, no new dependency.
// Invariants from the scenario table Then column:
//   - any non-blank -source-sha256 parses, trimmed, flags round-trip
//   - blank/whitespace-only -source-sha256 always errors
//   - text verdict always carries override-exit state=/can_delete= literals
//   - JSON verdict always re-decodes to the same state/can_delete/backup

func TestParseOverrideExitArgsProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(0x460e4961))
	const hexDigits = "0123456789abcdef"
	pads := []string{"", " ", "  ", "\t", " \t "}
	for i := 0; i < 512; i++ {
		n := 1 + rng.Intn(128)
		var sb strings.Builder
		for j := 0; j < n; j++ {
			sb.WriteByte(hexDigits[rng.Intn(len(hexDigits))])
		}
		sha := sb.String()
		apply, jsonOut := rng.Intn(2) == 0, rng.Intn(2) == 0
		args := []string{"-source-sha256", pads[rng.Intn(len(pads))] + sha + pads[rng.Intn(len(pads))]}
		if apply {
			args = append(args, "-apply")
		}
		if jsonOut {
			args = append(args, "-json")
		}
		opts, err := parseOverrideExitArgs(args)
		if err != nil {
			t.Fatalf("iter %d args=%q: non-blank source-sha must parse: %v", i, args, err)
		}
		if opts.SourceSHA != sha {
			t.Fatalf("iter %d SourceSHA=%q want trimmed %q", i, opts.SourceSHA, sha)
		}
		if opts.Apply != apply || opts.JSON != jsonOut {
			t.Fatalf("iter %d opts=%+v want apply=%v json=%v", i, opts, apply, jsonOut)
		}
		if opts.ManifestPath == "" {
			t.Fatalf("iter %d ManifestPath must default non-empty", i)
		}
	}
	for i := 0; i < 64; i++ {
		blank := strings.Repeat(pads[1+rng.Intn(len(pads)-1)], rng.Intn(4))
		if _, err := parseOverrideExitArgs([]string{"-source-sha256", blank}); err == nil {
			t.Fatalf("iter %d blank source-sha %q must error", i, blank)
		}
	}
}

func TestFormatOverrideExitVerdictProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(0x460e4962))
	states := []artifact.OverrideExitState{
		artifact.OverrideNone, artifact.OverrideReadyToDelete,
		artifact.OverrideKeep, artifact.OverrideUnknown,
		artifact.OverrideBlockedSourceMismatch,
		artifact.OverrideBlockedDrift, artifact.OverrideBlockedMissing,
	}
	words := []string{"source", "embedded", "override", "drift", "missing", "sha256", "ready"}
	for i := 0; i < 512; i++ {
		reasons := make([]string, rng.Intn(4))
		for j := range reasons {
			reasons[j] = words[rng.Intn(len(words))]
		}
		backup := ""
		if rng.Intn(2) == 0 {
			backup = fmt.Sprintf("/tmp/override-%d/artifacts.json.bak", rng.Intn(100000))
		}
		v := artifact.OverrideExitVerdict{
			State:      states[rng.Intn(len(states))],
			CanDelete:  rng.Intn(2) == 0,
			Reasons:    reasons,
			BackupPath: backup,
		}
		apply := rng.Intn(2) == 0
		text, err := formatOverrideExitVerdict(v, apply, false)
		if err != nil {
			t.Fatalf("iter %d text format: %v", i, err)
		}
		for _, want := range []string{
			"override-exit state=" + string(v.State),
			fmt.Sprintf("can_delete=%v", v.CanDelete),
			fmt.Sprintf("apply=%v", apply),
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("iter %d text %q missing %q", i, text, want)
			}
		}
		js, err := formatOverrideExitVerdict(v, apply, true)
		if err != nil {
			t.Fatalf("iter %d json format: %v", i, err)
		}
		var decoded artifact.OverrideExitVerdict
		if err := json.Unmarshal([]byte(js), &decoded); err != nil {
			t.Fatalf("iter %d json must re-decode: %v (%s)", i, err, js)
		}
		if decoded.State != v.State || decoded.CanDelete != v.CanDelete ||
			decoded.BackupPath != v.BackupPath || len(decoded.Reasons) != len(v.Reasons) {
			t.Fatalf("iter %d decoded=%+v want %+v", i, decoded, v)
		}
		for j := range v.Reasons {
			if decoded.Reasons[j] != v.Reasons[j] {
				t.Fatalf("iter %d decoded reasons=%q want %q", i, decoded.Reasons, v.Reasons)
			}
		}
	}
}
