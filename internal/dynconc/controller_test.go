package dynconc

import (
	"testing"
)

func baseObs() Observation {
	ready := 0
	p0 := 0
	mem := int64(4096)
	avail := int64(4096)
	load := 0.2
	live := 4
	return Observation{
		AtMS: 1_000_000,
		Supply: SupplyMetrics{
			Status: StatusOK, Known: true, HeadroomKnown: true,
			TotalCPUCores: ptrInt(4), AvgLoad1: ptrFloat(load), TotalMemAvailMB: ptrInt64(avail),
			Executors: []ExecutorSupply{{
				Name: "exec-a", State: ExecutorHealthy, MemAvailMB: ptrInt64(avail),
				CPUCores: ptrInt(4), Load1: ptrFloat(load),
				Freshness: Freshness{Source: SourceHeartbeat, Fresh: true},
			}},
		},
		Demand: DemandMetrics{
			Status: StatusOK, Known: true, Source: SourceQueue,
			Ready: &ready, P0: &p0,
		},
		Inflight: InflightMetrics{Status: StatusOK, Known: true, Live: &live},
		Control: ControlMetrics{
			Status: StatusOK, Source: SourceProc, MemAvailableMB: &mem, Load1: &load,
		},
	}
}

func withReady(o Observation, n, p0 int) Observation {
	o.Demand.Ready = ptrInt(n)
	o.Demand.P0 = ptrInt(p0)
	return o
}

func reasons(d Decision) string {
	out := ""
	for i, r := range d.ReasonCodes {
		if i > 0 {
			out += ","
		}
		out += r
	}
	return out
}

func TestDecideHeavyBacklogWithHeadroomRaisesSlowly(t *testing.T) {
	obs := withReady(baseObs(), 6, 1)
	dec, st := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped != 14 {
		t.Fatalf("clamped=%d want 14 reasons=%s", dec.Clamped, reasons(dec))
	}
	if !HasReason(dec, ReasonBacklogHeavy) || !HasReason(dec, ReasonSupplyHeadroom) {
		t.Fatalf("missing raise reasons: %s", reasons(dec))
	}
	if st.Target != 14 {
		t.Fatalf("state target=%d want 14", st.Target)
	}
}

func TestDecideMemoryFloorDecreasesFast(t *testing.T) {
	obs := withReady(baseObs(), 6, 0)
	obs.Control.MemAvailableMB = ptrInt64(60)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped >= 13 {
		t.Fatalf("clamped=%d want <13 reasons=%s", dec.Clamped, reasons(dec))
	}
	if !HasReason(dec, ReasonMemHardFloor) || !HasReason(dec, ReasonAIMDDecrease) {
		t.Fatalf("missing decrease reasons: %s", reasons(dec))
	}
	if dec.Breaker.State != "open" || dec.Breaker.UntilMS <= obs.AtMS {
		t.Fatalf("breaker=%+v want open with cooldown", dec.Breaker)
	}
}

func TestDecide429Decreases(t *testing.T) {
	obs := withReady(baseObs(), 6, 0)
	obs.Inflight.Model429 = ptrInt(3)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped >= 13 || !HasReason(dec, ReasonModel429) {
		t.Fatalf("clamped=%d reasons=%s", dec.Clamped, reasons(dec))
	}
}

func TestDecideSpawnFailureDecreases(t *testing.T) {
	obs := withReady(baseObs(), 6, 0)
	obs.Inflight.SpawnSuccessRate = ptrFloat(0.2)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped >= 13 || !HasReason(dec, ReasonSpawnFailure) {
		t.Fatalf("clamped=%d reasons=%s", dec.Clamped, reasons(dec))
	}
}

func TestDecideNoBacklogReturnsBaseline(t *testing.T) {
	obs := withReady(baseObs(), 0, 0)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 17}, obs.AtMS)
	if dec.Clamped != 13 || !HasReason(dec, ReasonBacklogNone) {
		t.Fatalf("clamped=%d reasons=%s", dec.Clamped, reasons(dec))
	}
}

func TestDecideStaleSupplyNeverRaises(t *testing.T) {
	obs := withReady(baseObs(), 6, 1)
	obs.Supply.Known = false
	obs.Supply.HeadroomKnown = false
	obs.Supply.Status = StatusStale
	obs.Supply.Executors[0].Freshness = Freshness{Source: SourceHeartbeat, Stale: true}
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped > 13 {
		t.Fatalf("stale supply raised to %d", dec.Clamped)
	}
	if !HasReason(dec, ReasonSupplyUnknown) {
		t.Fatalf("missing supply_unknown_no_raise: %s", reasons(dec))
	}
}

func TestDecideUnknownDemandNeverRaises(t *testing.T) {
	obs := baseObs()
	obs.Demand = DemandMetrics{Status: StatusUnknown, Source: SourceUnknown, MissingSources: []string{"queue"}}
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped != 13 {
		t.Fatalf("clamped=%d want hold 13", dec.Clamped)
	}
	if !HasReason(dec, ReasonDemandUnknown) {
		t.Fatalf("missing demand_unknown_hold: %s", reasons(dec))
	}
}

func TestDecideEscapeIsAlways13(t *testing.T) {
	pol := DefaultPolicy()
	pol.Escape = true
	obs := withReady(baseObs(), 50, 5)
	obs.Control.MemAvailableMB = ptrInt64(10)
	dec, _ := Decide(obs, pol, State{Target: 17}, obs.AtMS)
	if dec.Clamped != 13 || !HasReason(dec, ReasonEscape) {
		t.Fatalf("clamped=%d reasons=%s", dec.Clamped, reasons(dec))
	}
}

func TestDecideNoDefaultCapButExplicitHardLimitStillCaps(t *testing.T) {
	// A positive pair is an explicit measured hard limit, not a re-injected
	// default: 99 does not widen anything, it simply is the configured cap.
	pol := DefaultPolicy()
	pol.UserMax = 99
	pol.HardMax = 99
	obs := withReady(baseObs(), 50, 5)
	dec, _ := Decide(obs, pol, State{Target: 18}, obs.AtMS)
	if dec.Clamped != 19 {
		t.Fatalf("clamped=%d, want 19: explicit 99 must not recreate an 18 cap", dec.Clamped)
	}

	pol = DefaultPolicy()
	pol.HardMax = 20
	dec, _ = Decide(obs, pol, State{Target: 20}, obs.AtMS)
	if dec.Clamped != 20 || !dec.NeedsUserOrder || !HasReason(dec, ReasonNeedsUserOrder) {
		t.Fatalf("clamped=%d needs=%v reasons=%s, want explicit cap 20 + needs_user_order",
			dec.Clamped, dec.NeedsUserOrder, reasons(dec))
	}
}

func TestDecideBreakerHoldsDuringCooldown(t *testing.T) {
	pol := DefaultPolicy()
	already := withReady(baseObs(), 6, 0)
	already.Control.MemAvailableMB = ptrInt64(50)
	first, st := Decide(already, pol, State{Target: 13}, already.AtMS)
	if first.Breaker.State != "open" {
		t.Fatalf("first breaker=%+v", first.Breaker)
	}
	// One second later the backlog is still heavy but memory is fine; the
	// breaker must hold the reduced level instead of raising.
	next := withReady(baseObs(), 12, 0)
	next.AtMS = already.AtMS + 1000
	dec, _ := Decide(next, pol, st, next.AtMS)
	if dec.Clamped > first.Clamped {
		t.Fatalf("breaker raised %d -> %d", first.Clamped, dec.Clamped)
	}
	if !HasReason(dec, ReasonBreakerCooldown) {
		t.Fatalf("missing breaker_cooldown: %s", reasons(dec))
	}
}

func TestPolicyNormalizeKeepsExplicitCapsAndWatermark(t *testing.T) {
	p := Policy{Baseline: 30, Min: 1, HardMax: 50, UserMin: 8, UserMax: 18}.Normalize()
	if p.Baseline != 18 || p.Min != 1 || p.HardMax != 50 || p.UserMax != 18 {
		t.Fatalf("normalized=%+v, want baseline 18 (tightest explicit cap), min 1, hard 50, user 18", p)
	}
	// Zero caps stay unlimited; they are never back-filled with 18.
	z := Policy{}.Normalize()
	if z.HardMax != 0 || z.UserMax != 0 {
		t.Fatalf("zero caps normalized to hard=%d user=%d, want 0/0", z.HardMax, z.UserMax)
	}
}

func TestPolicyApplySettings(t *testing.T) {
	p, err := DefaultPolicy().ApplySettings([]string{"escape=true", "backlog_high=9", "queue_truth=off"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Escape || p.BacklogHigh != 9 || p.QueueTruth != "off" {
		t.Fatalf("policy=%+v", p)
	}
	if _, err := p.ApplySettings([]string{"typo_threshold=1"}); err == nil {
		t.Fatal("unknown key must error")
	}
}

func TestPoolSplitKeepsCanaryReserved(t *testing.T) {
	obs := withReady(baseObs(), 6, 0)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.CanaryReserved != 1 {
		t.Fatalf("canary=%d want 1", dec.CanaryReserved)
	}
	if dec.LaneSlots+dec.BacktestSlots+dec.CanaryReserved != dec.Clamped {
		t.Fatalf("pool split %d+%d+%d != %d", dec.LaneSlots, dec.BacktestSlots, dec.CanaryReserved, dec.Clamped)
	}
}

func TestDecideAbove18NeedsNoUserOrderWithoutCap(t *testing.T) {
	obs := withReady(baseObs(), 30, 3)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 18}, obs.AtMS)
	if dec.Desired <= 18 {
		t.Fatalf("desired=%d want >18", dec.Desired)
	}
	if dec.Clamped != dec.Desired || dec.NeedsUserOrder || HasReason(dec, ReasonNeedsUserOrder) {
		t.Fatalf("clamped=%d desired=%d needs=%v reasons=%s, want no 18 cap and no user order",
			dec.Clamped, dec.Desired, dec.NeedsUserOrder, reasons(dec))
	}
}

func TestDecideUnknownDemandHoldsInsteadOfBaseline(t *testing.T) {
	obs := baseObs()
	obs.Demand = DemandMetrics{Status: StatusStale, Known: false, Source: SourceQueue,
		Ready: ptrInt(0), MissingSources: []string{"plan"}}
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 16}, obs.AtMS)
	if dec.Clamped != 16 {
		t.Fatalf("clamped=%d want hold 16 (unknown is not zero)", dec.Clamped)
	}
	if !HasReason(dec, "demand_source_unknown:plan") {
		t.Fatalf("missing named source reason: %s", reasons(dec))
	}
}

func TestDecideLongStopDecreases(t *testing.T) {
	obs := withReady(baseObs(), 6, 0)
	obs.Inflight.LongStopRate = ptrFloat(0.8)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if dec.Clamped >= 13 || !HasReason(dec, ReasonLongStop) {
		t.Fatalf("clamped=%d reasons=%s", dec.Clamped, reasons(dec))
	}
}

func TestDecideMemoryFloorHoldsDispatch(t *testing.T) {
	obs := withReady(baseObs(), 0, 0)
	obs.Control.MemAvailableMB = ptrInt64(99)
	dec, _ := Decide(obs, DefaultPolicy(), State{Target: 13}, obs.AtMS)
	if !dec.DispatchHold {
		t.Fatalf("dispatch_hold=false at 99MB")
	}
}
