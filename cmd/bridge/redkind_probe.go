package main

import (
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/redkind"
)

// redkindProbeReport is the tdd-rigor-2 production probe: built-in
// fixtures really call redkind.Classify for each red kind plus green,
// so the deployed binary proves the classifier wiring on the true row.
// ok=true only when every fixture lands on its expected kind and only
// the assertion fixture is freezable.
func redkindProbeReport() string {
	fixtures := []struct {
		name, output string
		rc           int
	}{
		{"assertion", "--- FAIL: TestProbe (0.00s)\n    probe_test.go:1: expected 1 got 2", 1},
		{"compile", "./probe.go:1:2: undefined: missingSymbol", 1},
		{"env", "dial tcp 127.0.0.1:1: connection refused", 1},
		{"green", "--- FAIL: TestProbe", 0},
	}
	parts := make([]string, 0, len(fixtures))
	ok := true
	for _, f := range fixtures {
		r := redkind.Classify(f.output, f.rc)
		parts = append(parts, f.name+"="+r.Kind)
		if r.Kind != f.name {
			ok = false
		}
		if r.Freezable != (f.name == "assertion") {
			ok = false
		}
	}
	return fmt.Sprintf("redkind-probe %s ok=%v", strings.Join(parts, " "), ok)
}
