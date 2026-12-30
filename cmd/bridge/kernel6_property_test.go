package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Property invariants (deterministic seed, 500 iterations):
// P1 duplicate: judging the same envelope n times marks all but first duplicate.
// P2 false_block only when claimed deliverable and judged otherwise.
// P3 argsOK true iff first arg in the known subcommand set.
func TestPropertyKernel6Invariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261229))
	subs := []string{"judge-envelope", "shadow-summary", "reconcile-views"}
	for i := 0; i < 500; i++ {
		n := rng.Intn(6)
		inputs := make([][]byte, n)
		for j := range inputs { inputs[j] = []byte(kernel6ValidEnvelope) }
		got, err := kernel6JudgeEnvelopes(inputs)
		if err != nil { t.Fatalf("iter %d: %v", i, err) }
		if len(got) != n { t.Fatalf("iter %d len %d!=%d", i, len(got), n) }
		for j, r := range got {
			if r.Duplicate != (j > 0) { t.Fatalf("P1 iter %d idx %d dup=%v", i, j, r.Duplicate) }
			if r.FalseBlock && !(r.Claimed == "deliverable" && r.State != "deliverable") {
				t.Fatalf("P2 iter %d %+v", i, r)
			}
			if !r.Shadow || len(r.Hash) != 64 { t.Fatalf("iter %d %+v", i, r) }
		}
		arg := fmt.Sprintf("sub-%d", rng.Intn(10))
		if rng.Intn(2) == 0 { arg = subs[rng.Intn(len(subs))] }
		want := arg == subs[0] || arg == subs[1] || arg == subs[2]
		if kernel6ArgsOK([]string{arg}) != want { t.Fatalf("P3 arg %q", arg) }
		if kernel6ArgsOK(nil) { t.Fatal("P3 nil args accepted") }
		bad := strings.Repeat("{", rng.Intn(20))
		if _, err := kernel6JudgeEnvelopes([][]byte{[]byte(bad)}); err == nil {
			t.Fatalf("iter %d malformed accepted %q", i, bad)
		}
	}
}
