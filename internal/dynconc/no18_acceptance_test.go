package dynconc

import (
	"context"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/telemetry"
)

// Heavy backlog with measured headroom must be allowed past the legacy 18:
// the decision row records desired and clamped together and neither is
// truncated by a default cap.
func TestRunTickHeavyKeepsDesiredAbove18(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	now := time.Now().Truncate(time.Second)
	nowMS := now.UnixMilli()
	if err := insertQueueFixture(ctx, db, 30, false, nowMS); err != nil {
		t.Fatal(err)
	}
	snap := telemetry.NewMeasured("exec-a", nowMS, 8192, true, 4096, true, 0.2, true, 2, true)
	if _, err := db.UpsertExecutorTelemetry(ctx, snap, nowMS); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mem, la := controlFiles(t, dir, 4096, 0.2)
	if err := SaveState(ctx, db, State{Target: 20}); err != nil {
		t.Fatal(err)
	}
	col := &Collector{
		DB: db, Now: func() time.Time { return now },
		MeminfoPath: mem, LoadavgPath: la, DFPath: dir,
	}
	dec, _, pol, err := RunTick(ctx, db, col)
	if err != nil {
		t.Fatal(err)
	}
	if pol.HardMax != 0 || pol.UserMax != 0 {
		t.Fatalf("loaded policy hard=%d user=%d, want unlimited 0/0", pol.HardMax, pol.UserMax)
	}
	if dec.Desired <= 18 || dec.Clamped != dec.Desired {
		t.Fatalf("desired=%d clamped=%d, want >18 and equal with no measured cap", dec.Desired, dec.Clamped)
	}
	ticks, err := db.ListDynconcTicks(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) != 1 || ticks[0].Desired != dec.Desired || ticks[0].Clamped != dec.Clamped {
		t.Fatalf("persisted tick = %+v, want desired=%d clamped=%d in one row", ticks, dec.Desired, dec.Clamped)
	}
}

// Zero hard limits survive a bridge.db round trip; a positive explicit limit
// is preserved verbatim instead of being re-capped to 18.
func TestPolicyCapsRoundTripDBWithout18(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	saved, err := SavePolicy(ctx, db, DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if saved.HardMax != 0 || saved.UserMax != 0 {
		t.Fatalf("saved default hard=%d user=%d, want 0/0", saved.HardMax, saved.UserMax)
	}
	loaded, err := LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.HardMax != 0 || loaded.UserMax != 0 {
		t.Fatalf("loaded hard=%d user=%d, want 0/0 (no 18 back-fill)", loaded.HardMax, loaded.UserMax)
	}

	if _, err := SavePolicy(ctx, db, Policy{HardMax: 25, UserMax: 0, Shadow: true}); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.HardMax != 25 || loaded.UserMax != 0 || loaded.Upper() != 25 {
		t.Fatalf("explicit hard limit round trip = hard %d user %d upper %d, want 25/0/25",
			loaded.HardMax, loaded.UserMax, loaded.Upper())
	}
}

// Every measured hard-limit class must trip the same fast-decrease + breaker
// path, and recovery must be additive (slow) rather than a jump.
func TestMeasuredHardLimitsFastDownThenSlowUp(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Observation)
		reason string
	}{
		{"mem_below_100mb", func(o *Observation) { o.Control.MemAvailableMB = ptrInt64(60) }, ReasonMemHardFloor},
		{"model_429", func(o *Observation) { o.Inflight.Model429 = ptrInt(1) }, ReasonModel429},
		{"oom", func(o *Observation) { o.Signals.OOM = true }, ReasonOOM},
		{"spawn_failure", func(o *Observation) { o.Inflight.SpawnSuccessRate = ptrFloat(0.2) }, ReasonSpawnFailure},
		{"control_load", func(o *Observation) { o.Control.Load1 = ptrFloat(5) }, ReasonLoadHigh},
		{"control_df", func(o *Observation) { o.Control.DFFreeBytes = ptrInt64(1 << 20) }, ReasonDFLow},
		{"lease_rejected", func(o *Observation) {
			o.Supply.Executors = append(o.Supply.Executors, ExecutorSupply{Name: "exec-b", LeaseStatus: "rejected"})
		}, ReasonLeaseRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pol := DefaultPolicy()
			obs := withReady(baseObs(), 6, 0)
			tc.mutate(&obs)
			dec, _ := Decide(obs, pol, State{Target: 20}, obs.AtMS)
			if dec.Clamped >= 20 {
				t.Fatalf("clamped=%d, want fast decrease from 20 (reasons=%s)", dec.Clamped, reasons(dec))
			}
			if dec.Breaker.State != "open" || dec.Breaker.UntilMS <= obs.AtMS {
				t.Fatalf("breaker=%+v, want open with cooldown", dec.Breaker)
			}
			if !HasReason(dec, tc.reason) || !HasReason(dec, ReasonAIMDDecrease) {
				t.Fatalf("reasons=%s, want %s + %s", reasons(dec), tc.reason, ReasonAIMDDecrease)
			}
			downStep := 20 - dec.Clamped
			if downStep != 5 { // ceil(20 * 0.25)
				t.Fatalf("down step=%d, want 5 (ceil(20*0.25))", downStep)
			}

			// Cooldown expires with heavy demand and real headroom: the
			// breaker half-opens and the target rises by exactly one.
			next := withReady(baseObs(), 20, 0)
			next.AtMS = obs.AtMS + int64(pol.CooldownS)*1000 + 1
			rise, st := Decide(next, pol, State{Target: dec.Clamped, Breaker: dec.Breaker}, next.AtMS)
			if upStep := rise.Clamped - dec.Clamped; upStep != pol.AIMDIncrease {
				t.Fatalf("up step=%d, want %d (clamped %d -> %d, reasons=%s)",
					upStep, pol.AIMDIncrease, dec.Clamped, rise.Clamped, reasons(rise))
			}
			if rise.Breaker.State != "closed" {
				t.Fatalf("breaker after recovery=%+v, want closed", rise.Breaker)
			}
			next.AtMS++
			rise2, _ := Decide(next, pol, st, next.AtMS)
			if upStep := rise2.Clamped - rise.Clamped; upStep != pol.AIMDIncrease {
				t.Fatalf("second up step=%d, want %d (slow additive rise)", upStep, pol.AIMDIncrease)
			}
			if downStep <= pol.AIMDIncrease {
				t.Fatalf("fast down %d must exceed slow up %d", downStep, pol.AIMDIncrease)
			}
		})
	}
}
