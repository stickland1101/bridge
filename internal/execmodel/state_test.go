package execmodel

import (
	"math/rand"
	"testing"
	"time"
)

func frameAt(seq uint64, at time.Time) *Frame {
	ms := at.UnixMilli()
	return &Frame{V: FrameVersion, Seq: seq, SentAtMS: ms, Executor: Descriptor{Name: "exec-a", Source: SourceResident}}
}

func TestEvaluateLegacyNoTelemetryIsUnknownNotDead(t *testing.T) {
	now := time.Unix(1000, 0)
	// 旧执行端：从没上报过，即便隧道断了也只能 UNKNOWN（兼容期）。
	rec := Evaluate(Record{}, Input{Now: now, TunnelDown: true})
	if rec.State != StateUnknown || rec.Reason != "no_telemetry" {
		t.Fatalf("got %+v, want UNKNOWN/no_telemetry", rec)
	}
}

func TestEvaluateStaleIsUnknownAndMissedIsSuspect(t *testing.T) {
	cfg := Config{IntervalMS: 10_000}.Normalized() // suspect 20s, stale 30s
	base := time.Unix(2000, 0)
	rec := Evaluate(Record{}, Input{Now: base, Config: cfg, Frame: frameAt(1, base), HasTelemetry: true})
	if rec.State != StateSuspect {
		// 第一帧只是恢复起点，不应直接 HEALTHY。
		t.Fatalf("first frame state=%s, want SUSPECT (recovering)", rec.State)
	}
	rec = Evaluate(rec, Input{Now: base.Add(21 * time.Second), Config: cfg, Frame: frameAt(2, base.Add(21*time.Second)), HasTelemetry: true})
	if rec.State != StateHealthy {
		t.Fatalf("second frame after recoverAfter state=%s, want HEALTHY", rec.State)
	}
	// 丢一帧：距最后一帧 21s -> SUSPECT
	rec = Evaluate(rec, Input{Now: base.Add(42 * time.Second), Config: cfg, HasTelemetry: true})
	if rec.State != StateSuspect || rec.Reason != "missed_frames" {
		t.Fatalf("got %+v, want SUSPECT/missed_frames", rec)
	}
	// 距最后一帧 31s -> stale -> UNKNOWN
	rec = Evaluate(rec, Input{Now: base.Add(52 * time.Second), Config: cfg, HasTelemetry: true})
	if rec.State != StateUnknown || rec.Reason != "stale" {
		t.Fatalf("got %+v, want UNKNOWN/stale", rec)
	}
}

func TestEvaluateSingleFrameDoesNotReviveDead(t *testing.T) {
	cfg := Config{IntervalMS: 10_000}.Normalized()
	base := time.Unix(3000, 0)
	rec := Evaluate(Record{}, Input{Now: base, Config: cfg, Frame: frameAt(1, base), HasTelemetry: true})
	rec = Evaluate(rec, Input{Now: base.Add(21 * time.Second), Config: cfg, Frame: frameAt(2, base.Add(21*time.Second)), HasTelemetry: true})
	if rec.State != StateHealthy {
		t.Fatalf("setup state=%s", rec.State)
	}
	// 隧道断 -> DEAD
	rec = Evaluate(rec, Input{Now: base.Add(22 * time.Second), Config: cfg, TunnelDown: true, HasTelemetry: true})
	if rec.State != StateDead {
		t.Fatalf("tunnel down state=%s, want DEAD", rec.State)
	}
	// 一帧不能复活：仍在恢复窗口外只算 recovering/SUSPECT
	rec = Evaluate(rec, Input{Now: base.Add(23 * time.Second), Config: cfg, Frame: frameAt(3, base.Add(23*time.Second)), HasTelemetry: true})
	if rec.State == StateHealthy {
		t.Fatalf("one frame revived DEAD: %+v", rec)
	}
	// 持续健康（>=recoverAfter 的第二帧）才回 HEALTHY
	rec = Evaluate(rec, Input{Now: base.Add(44 * time.Second), Config: cfg, Frame: frameAt(4, base.Add(44*time.Second)), HasTelemetry: true})
	if rec.State != StateHealthy {
		t.Fatalf("sustained recovery state=%s, want HEALTHY", rec.State)
	}
}

func TestEvaluateDeadHeldAcrossStale(t *testing.T) {
	cfg := Config{IntervalMS: 10_000}.Normalized()
	base := time.Unix(4000, 0)
	rec := Record{State: StateDead, Reason: "tunnel_down", LastFrameAtMS: base.UnixMilli()}
	rec = Evaluate(rec, Input{Now: base.Add(time.Hour), Config: cfg, HasTelemetry: true})
	if rec.State != StateDead {
		t.Fatalf("DEAD was washed to %s by stale, want DEAD held", rec.State)
	}
}

func TestEvaluateOutOfOrderFrameIgnored(t *testing.T) {
	cfg := Config{IntervalMS: 10_000}.Normalized()
	base := time.Unix(5000, 0)
	rec := Record{State: StateHealthy, LastSeq: 5, LastFrameAtMS: base.UnixMilli(), ConsecutiveHealthy: 3}
	got := Evaluate(rec, Input{Now: base.Add(time.Second), Config: cfg, Frame: frameAt(4, base), HasTelemetry: true})
	if got.LastSeq != 5 || got.State != StateHealthy {
		t.Fatalf("late frame advanced state: %+v", got)
	}
}

func TestNextDelayJitterBounds(t *testing.T) {
	cfg := Config{IntervalMS: 15_000, JitterPct: 20}
	rng := rand.New(rand.NewSource(1))
	minD, maxD := time.Duration(1<<62), time.Duration(0)
	for i := 0; i < 1000; i++ {
		d := cfg.NextDelay(rng)
		if d < minD {
			minD = d
		}
		if d > maxD {
			maxD = d
		}
	}
	if minD < 12*time.Second || maxD > 18*time.Second {
		t.Fatalf("jitter out of ±20%%: min=%s max=%s", minD, maxD)
	}
	if minD == maxD {
		t.Fatalf("jitter produced a constant delay %s", minD)
	}
	if got := (Config{IntervalMS: 15_000}).NextDelay(rng); got != 15*time.Second {
		t.Fatalf("zero jitter delay=%s", got)
	}
}

func TestConfigNormalizedDerivesThresholds(t *testing.T) {
	c := Config{IntervalMS: 15_000}.Normalized()
	if c.SuspectAfterMS != 30_000 || c.StaleAfterMS != 45_000 || c.RecoverAfterMS != 30_000 {
		t.Fatalf("derived thresholds = %+v", c)
	}
	c = Config{IntervalMS: 1, JitterPct: 999}.Normalized()
	if c.IntervalMS != MinInterval || c.JitterPct != MaxJitterPct {
		t.Fatalf("clamp = %+v", c)
	}
}
