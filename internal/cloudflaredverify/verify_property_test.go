package cloudflaredverify

import (
	"math/rand"
	"testing"
)

// Property invariants for Judge (deterministic seed, stdlib only):
// count!=37 / nil / false / duplicate check always fails; estimate
// monotonicity (pass at e implies pass at e/2); constructive good
// budgets within 90% traffic and 70% disk gates always pass.
func TestPropertyJudgeInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(37))
	for iter := 0; iter < 500; iter++ {
		b := rgbBudget()
		used := rng.Int63n(9000000000)
		est := 1 + rng.Int63n(9000000000)
		b.UsedTodayBytes = ip(used)
		b.EstimateBytes = ip(est)
		r := Judge(goodChecks(), b)
		if r.OK != (len(r.Failures) == 0) {
			t.Fatalf("ok/failures mismatch: %+v", r)
		}
		if r.OK && est >= 2 {
			b2 := b
			b2.EstimateBytes = ip(est / 2)
			if r2 := Judge(goodChecks(), b2); !r2.OK {
				t.Fatalf("monotonicity: pass est=%d fail est=%d %v", est, est/2, r2.Failures)
			}
		}
		// Constructive: used+est <= 90% cap passes traffic gate.
		b3 := rgbBudget()
		b3.UsedTodayBytes = ip(rng.Int63n(4500000000))
		b3.EstimateBytes = ip(1 + rng.Int63n(4500000000))
		if r3 := Judge(goodChecks(), b3); !r3.OK {
			t.Fatalf("constructive good should pass: %v", r3.Failures)
		}
		// Broken checks always fail regardless of budget.
		c := goodChecks()
		switch iter % 4 {
		case 0:
			c = c[:36]
		case 1:
			c[rng.Intn(37)].OK = nil
		case 2:
			c[rng.Intn(37)].OK = bp(false)
		case 3:
			c[1].Name = c[0].Name
		}
		if r4 := Judge(c, rgbBudget()); r4.OK {
			t.Fatalf("broken checks iter=%d should fail", iter)
		}
	}
}
