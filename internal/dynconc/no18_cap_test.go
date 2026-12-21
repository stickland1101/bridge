package dynconc

import (
	"context"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// P0 no-18-cap acceptance (fail-first). The old code clamped every decision to
// the 8..18 user frame and treated 8 as a floor. The revised contract is:
// 0 = unlimited for the configured hard limits, the watermark (8) only warns,
// and only measured hard limits may truncate desired.
func TestNo18CapDefaultPolicyIsUnlimited(t *testing.T) {
	pol := DefaultPolicy()
	if pol.HardMax != 0 || pol.UserMax != 0 {
		t.Fatalf("default policy hard_max=%d user_max=%d, want 0/0 (unlimited)", pol.HardMax, pol.UserMax)
	}
}

func TestNo18CapHeavyDesiredAbove18(t *testing.T) {
	obs := withReady(baseObs(), 50, 5)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 20}, obs.AtMS)
	if dec.Clamped <= 18 {
		t.Fatalf("clamped=%d desired=%d, want clamped>18 with no configured cap", dec.Clamped, dec.Desired)
	}
	if dec.Desired != dec.Clamped {
		t.Fatalf("desired=%d clamped=%d, want equal when nothing measured truncates", dec.Desired, dec.Clamped)
	}
}

func TestNo18CapWatermarkIsNotAFloor(t *testing.T) {
	obs := baseObs()
	obs.Demand = DemandMetrics{Status: StatusUnknown, Source: SourceUnknown, MissingSources: []string{"queue"}}
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 5}, obs.AtMS)
	if dec.Clamped != 5 {
		t.Fatalf("clamped=%d, want hold 5: watermark 8 must not force a floor", dec.Clamped)
	}
	if !HasReason(dec, ReasonBelowWatermark) {
		t.Fatalf("reasons=%s, want below_watermark warning", reasons(dec))
	}
}

// The shipped revision-1 default had hard_max=user_max=18. It is migrated to
// unlimited on load; a later explicit write (revision > 1) is preserved.
func TestNo18CapLegacyPolicyMigratesOnLoad(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	legacy := `{"hard_max":18,"user_max":18}`
	if err := db.SaveDynconcPolicy(ctx, bridgedb.DynconcPolicyRecord{
		Revision: 1, UpdatedAtMS: 1, PolicyJSON: legacy,
	}); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if p.HardMax != 0 || p.UserMax != 0 {
		t.Fatalf("legacy revision-1 policy loaded hard=%d user=%d, want 0/0", p.HardMax, p.UserMax)
	}

	if err := db.SaveDynconcPolicy(ctx, bridgedb.DynconcPolicyRecord{
		Revision: 2, UpdatedAtMS: 2, PolicyJSON: legacy,
	}); err != nil {
		t.Fatal(err)
	}
	p, err = LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if p.HardMax != 18 || p.UserMax != 18 {
		t.Fatalf("explicit revision-2 policy loaded hard=%d user=%d, want 18/18", p.HardMax, p.UserMax)
	}
}
