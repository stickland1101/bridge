package deploymanifest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gate3Spec() DeclarativeSpec {
	return DeclarativeSpec{Method: "compose", ComposeFile: "compose.yml",
		Image:         "ghcr.io/x/bridge@sha256:" + strings.Repeat("a", 64),
		PreviousImage: "ghcr.io/x/bridge@sha256:" + strings.Repeat("b", 64)}
}
func f64(v float64) *float64 { return &v }
func goodHealth(s DeclarativeSpec) HealthGate {
	return HealthGate{Healthy: true, ObservedImage: s.Image, TrueRowsDelta: 1, FlagReadback: "on", FatalCount: 0}
}
func goodEffect() EffectGate {
	return EffectGate{External: "acp-12345678", FirstFrameSec: f64(30), FramesDelta: 5, Gate0Pass: true, WindowElapsed: true}
}

func TestCanaryKeepWhenBothGatesPass(t *testing.T) {
	s := gate3Spec()
	d := DecideCanary(s, goodHealth(s), goodEffect())
	if d.Action != CanaryKeep || !d.HealthPass || !d.EffectPass || d.Rollback != nil {
		t.Fatalf("want keep both pass no rollback, got %+v", d)
	}
}
func TestCanaryHealthFailRollsBack(t *testing.T) {
	s := gate3Spec()
	for name, mut := range map[string]func(*HealthGate){
		"unhealthy": func(h *HealthGate) { h.Healthy = false },
		"fatal":     func(h *HealthGate) { h.FatalCount = 1 },
		"image":     func(h *HealthGate) { h.ObservedImage = s.PreviousImage },
		"flag":      func(h *HealthGate) { h.FlagReadback = "" },
		"rows":      func(h *HealthGate) { h.TrueRowsDelta = 0 },
	} {
		h := goodHealth(s)
		mut(&h)
		d := DecideCanary(s, h, goodEffect())
		if d.Action != CanaryRollback || d.Rollback == nil || d.Rollback.Image != s.PreviousImage || d.HealthPass {
			t.Fatalf("%s: want rollback to previous, got %+v", name, d)
		}
		if len(d.Reasons) == 0 {
			t.Fatalf("%s: reasons required", name)
		}
	}
}
func TestCanaryEffectFailAfterWindowRollsBack(t *testing.T) {
	s := gate3Spec()
	for name, mut := range map[string]func(*EffectGate){
		"external": func(e *EffectGate) { e.External = "colab" },
		"noframe":  func(e *EffectGate) { e.FirstFrameSec = nil },
		"slow":     func(e *EffectGate) { e.FirstFrameSec = f64(121) },
		"frames":   func(e *EffectGate) { e.FramesDelta = 0 },
		"gate0":    func(e *EffectGate) { e.Gate0Pass = false },
	} {
		e := goodEffect()
		mut(&e)
		d := DecideCanary(s, goodHealth(s), e)
		if d.Action != CanaryRollback || d.EffectPass || d.Rollback == nil {
			t.Fatalf("%s: want rollback, got %+v", name, d)
		}
	}
}
func TestCanaryEffectPendingBeforeWindowHolds(t *testing.T) {
	s := gate3Spec()
	e := goodEffect()
	e.FirstFrameSec, e.FramesDelta, e.WindowElapsed = nil, 0, false
	d := DecideCanary(s, goodHealth(s), e)
	if d.Action != CanaryHold || d.Rollback != nil || !d.HealthPass || d.EffectPass {
		t.Fatalf("want hold, got %+v", d)
	}
}
func TestCanaryBoundaryFirstFrame120(t *testing.T) {
	s := gate3Spec()
	e := goodEffect()
	e.FirstFrameSec = f64(120)
	if d := DecideCanary(s, goodHealth(s), e); d.Action != CanaryKeep {
		t.Fatalf("120s boundary keep, got %+v", d)
	}
	e.FirstFrameSec = f64(0)
	if d := DecideCanary(s, goodHealth(s), e); d.Action != CanaryRollback {
		t.Fatalf("0s invalid rollback, got %+v", d)
	}
}
func TestCanaryInvalidSpecUnknownNoRollback(t *testing.T) {
	s := gate3Spec()
	s.Image = "ghcr.io/x/bridge:latest"
	d := DecideCanary(s, goodHealth(gate3Spec()), goodEffect())
	if d.Action != CanaryUnknown || d.Rollback != nil {
		t.Fatalf("want unknown no rollback, got %+v", d)
	}
}
func TestCanaryCLIDecide(t *testing.T) {
	s := gate3Spec()
	in := map[string]any{"spec": s, "health": goodHealth(s), "effect": goodEffect()}
	raw, _ := json.Marshal(in)
	p := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if rc := Run([]string{"canary-decide", "--input", p}, &out, &errb); rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, errb.String())
	}
	if !strings.Contains(out.String(), `"action":"keep"`) {
		t.Fatalf("out=%s", out.String())
	}
	// rollback exits 1, hold/unknown exit 2
	h := goodHealth(s)
	h.FatalCount = 2
	in["health"] = h
	raw, _ = json.Marshal(in)
	_ = os.WriteFile(p, raw, 0o600)
	out.Reset()
	if rc := Run([]string{"canary-decide", "--input", p}, &out, &errb); rc != 1 || !strings.Contains(out.String(), `"action":"rollback"`) {
		t.Fatalf("rollback rc/out %s", out.String())
	}
	if rc := Run([]string{"canary-decide", "--input", filepath.Join(t.TempDir(), "nope.json")}, &out, &errb); rc != 2 {
		t.Fatalf("missing input rc want2 got %d", rc)
	}
}
