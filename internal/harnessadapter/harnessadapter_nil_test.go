package harnessadapter

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// S1: nil native (adapter not registered) falls back to ACP.
func TestNilNativeFallsBackToACP(t *testing.T) {
	var got []Event
	sel := Selector{ACP: fake{name: "acp"}}
	used, err := sel.Run(context.Background(), Request{Prompt: "p"},
		func(e Event) { got = append(got, e) })
	if err != nil || used != "acp" || len(got) != 2 || got[0].Source != "acp" {
		t.Fatal(used, err, got)
	}
}

// S2: nil emit discards events instead of panicking.
func TestNilEmitDiscards(t *testing.T) {
	sel := Selector{Native: fake{name: "native"}, ACP: fake{name: "acp"}}
	used, err := sel.Run(context.Background(), Request{Prompt: "p"}, nil)
	if err != nil || used != "native" {
		t.Fatal(used, err)
	}
}

// S3: no adapter registered is an explicit error, never a panic.
func TestNoAdapterErrors(t *testing.T) {
	used, err := Selector{}.Run(context.Background(), Request{}, nil)
	if used != "" || err == nil || !strings.Contains(err.Error(), "no adapter") {
		t.Fatal(used, err)
	}
}

// S4 wiring: mirrors cmd/bridge harnessProbe registration
// (native-echo first, acp-echo fallback, source-stamped events).
func TestProbeWiringShape(t *testing.T) {
	var got []Event
	sel := Selector{Native: fake{name: "native-echo"}, ACP: fake{name: "acp-echo"}}
	used, err := sel.Run(context.Background(), Request{Prompt: "ping"},
		func(e Event) { got = append(got, e) })
	if err != nil || used != "native-echo" || len(got) != 2 ||
		got[0].Source != "native-echo" || got[1].Kind != KindDone {
		t.Fatal(used, err, got)
	}
}

// S5 regression: native failure with no ACP fallback names the
// native error; both-fail still names both, no fake done.
func TestNativeFailNoACPNamed(t *testing.T) {
	sel := Selector{Native: fake{name: "native", err: errors.New("boom")}}
	var got []Event
	used, err := sel.Run(context.Background(), Request{},
		func(e Event) { got = append(got, e) })
	if used != "" || err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatal(used, err)
	}
	for _, e := range got {
		if e.Kind == KindDone {
			t.Fatal("no fake done")
		}
	}
	sel.ACP = fake{name: "acp", err: errors.New("zap")}
	if _, err := sel.Run(context.Background(), Request{}, nil); err == nil ||
		!strings.Contains(err.Error(), "boom") ||
		!strings.Contains(err.Error(), "zap") {
		t.Fatal("both-fail must name both", err)
	}
}
