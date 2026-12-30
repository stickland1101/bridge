package ancestorpin

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// Scenario table (frozen at red; then_hash anchors these Then lines):
// S1 happy:    ancestors contain pinned baseline => PASS baseline_is_ancestor
// S2 boundary: candidate==pinned PASS; upper/space SHA normalized; 39/41-char
//              rejected; known-empty ancestors FAIL with count=0 explicit
// S3 error:    pin missing/malformed FAIL; candidate missing/malformed UNKNOWN;
//              ancestors uncollected UNKNOWN count=nil (never 0);
//              known ancestors without baseline FAIL (drift)
// S4 wiring:   Run CLI prints ancestor_pin verdict=... exit 0/1/2; pin mode
// S5 regression: Pin never silently moves existing pin; UNKNOWN never PASS/0

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"
)

func countOf(r Result) (int, bool) {
	if r.AncestorCount == nil {
		return 0, false
	}
	return *r.AncestorCount, true
}

func TestCheckHappyAndBoundary(t *testing.T) {
	r := Check(Input{Candidate: shaC, PinnedBaseline: shaA, Ancestors: []string{shaB, shaA}, AncestorsKnown: true})
	if r.Verdict != Pass || r.Reason != "baseline_is_ancestor" {
		t.Fatalf("S1: got %+v", r)
	}
	if n, ok := countOf(r); !ok || n != 2 {
		t.Fatalf("S1 count: %d %v", n, ok)
	}
	// candidate == pinned passes even with known-empty ancestor list
	r = Check(Input{Candidate: shaA, PinnedBaseline: shaA, AncestorsKnown: true})
	if r.Verdict != Pass {
		t.Fatalf("S2 equal: got %+v", r)
	}
	if n, ok := countOf(r); !ok || n != 0 {
		t.Fatalf("S2 known-empty must be explicit 0, got %d %v", n, ok)
	}
	// uppercase + whitespace normalized on all three inputs
	r = Check(Input{Candidate: " " + strings.ToUpper(shaC) + " ", PinnedBaseline: strings.ToUpper(shaA),
		Ancestors: []string{strings.ToUpper(shaA)}, AncestorsKnown: true})
	if r.Verdict != Pass || r.Candidate != shaC || r.PinnedBaseline != shaA {
		t.Fatalf("S2 normalize: got %+v", r)
	}
}

func TestCheckErrorAndUnknown(t *testing.T) {
	cases := []struct {
		name    string
		in      Input
		verdict Verdict
		reason  string
		countOK bool
	}{
		{"pin missing", Input{Candidate: shaC, AncestorsKnown: true}, Fail, "baseline_not_pinned", true},
		{"pin malformed 39", Input{Candidate: shaC, PinnedBaseline: shaA[:39], AncestorsKnown: true}, Fail, "baseline_malformed", true},
		{"pin malformed 41", Input{Candidate: shaC, PinnedBaseline: shaA + "a", AncestorsKnown: true}, Fail, "baseline_malformed", true},
		{"pin non-hex", Input{Candidate: shaC, PinnedBaseline: strings.Repeat("g", 40), AncestorsKnown: true}, Fail, "baseline_malformed", true},
		{"candidate missing", Input{PinnedBaseline: shaA, AncestorsKnown: true}, Unknown, "candidate_missing", true},
		{"candidate malformed", Input{Candidate: "xyz", PinnedBaseline: shaA, AncestorsKnown: true}, Unknown, "candidate_malformed", true},
		{"ancestors uncollected", Input{Candidate: shaC, PinnedBaseline: shaA}, Unknown, "ancestors_unknown", false},
		{"drift known without baseline", Input{Candidate: shaC, PinnedBaseline: shaA, Ancestors: []string{shaB}, AncestorsKnown: true}, Fail, "baseline_not_ancestor", true},
		{"known empty drift", Input{Candidate: shaC, PinnedBaseline: shaA, AncestorsKnown: true}, Fail, "baseline_not_ancestor", true},
	}
	for _, tc := range cases {
		r := Check(tc.in)
		if r.Verdict != tc.verdict || r.Reason != tc.reason {
			t.Errorf("%s: got %s/%s want %s/%s", tc.name, r.Verdict, r.Reason, tc.verdict, tc.reason)
		}
		if _, ok := countOf(r); ok != tc.countOK {
			t.Errorf("%s: count present=%v want %v (UNKNOWN must not fill 0)", tc.name, ok, tc.countOK)
		}
	}
}

func TestPinNeverMoves(t *testing.T) {
	r := Pin("", shaA)
	if r.Verdict != Pass || r.Reason != "baseline_pinned" || r.PinnedBaseline != shaA {
		t.Fatalf("pin new: %+v", r)
	}
	if r.AncestorCount != nil {
		t.Fatalf("pin has no ancestor evidence, count must be nil not 0: %+v", r)
	}
	r = Pin(shaA, shaA)
	if r.Verdict != Pass || r.Reason != "baseline_pin_held" || r.PinnedBaseline != shaA {
		t.Fatalf("pin held: %+v", r)
	}
	r = Pin(shaA, shaB) // drift: FAIL and pin unchanged (S5)
	if r.Verdict != Fail || r.Reason != "baseline_drift" || r.PinnedBaseline != shaA {
		t.Fatalf("pin drift must fail and not move: %+v", r)
	}
	r = Pin(shaA, "")
	if r.Verdict != Unknown || r.Reason != "observed_missing" || r.PinnedBaseline != shaA {
		t.Fatalf("pin observed missing: %+v", r)
	}
	r = Pin("", "")
	if r.Verdict != Unknown || r.Reason != "observed_missing" || r.PinnedBaseline != "" {
		t.Fatalf("pin nothing: %+v", r)
	}
	r = Pin("", "nope")
	if r.Verdict != Unknown || r.Reason != "observed_malformed" {
		t.Fatalf("pin observed malformed: %+v", r)
	}
	r = Pin("nope", shaA)
	if r.Verdict != Fail || r.Reason != "baseline_malformed" {
		t.Fatalf("pin existing malformed: %+v", r)
	}
	r = Pin(strings.ToUpper(shaA), shaB)
	if r.Verdict != Fail || r.PinnedBaseline != shaA {
		t.Fatalf("pin drift normalized: %+v", r)
	}
}

func TestRunWiring(t *testing.T) {
	var buf bytes.Buffer
	code := Run([]string{"-candidate", shaC, "-baseline", shaA, "-ancestors", shaB + "," + shaA, "-ancestors-known"}, &buf)
	if code != 0 || !strings.Contains(buf.String(), "ancestor_pin verdict=PASS") ||
		!strings.Contains(buf.String(), "ancestor_count=2") {
		t.Fatalf("S4 pass: code=%d out=%q", code, buf.String())
	}
	buf.Reset()
	code = Run([]string{"-candidate", shaC, "-baseline", shaA, "-ancestors", shaB, "-ancestors-known"}, &buf)
	if code != 1 || !strings.Contains(buf.String(), "verdict=FAIL") {
		t.Fatalf("S4 fail: code=%d out=%q", code, buf.String())
	}
	buf.Reset()
	code = Run([]string{"-candidate", shaC, "-baseline", shaA}, &buf)
	if code != 2 || !strings.Contains(buf.String(), "verdict=UNKNOWN") ||
		!strings.Contains(buf.String(), "ancestor_count=unknown") {
		t.Fatalf("S4 unknown must not print 0: code=%d out=%q", code, buf.String())
	}
	buf.Reset()
	code = Run([]string{"-pin-existing", shaA, "-pin-observed", shaB}, &buf)
	if code != 1 || !strings.Contains(buf.String(), "reason=baseline_drift") ||
		!strings.Contains(buf.String(), "pinned_baseline="+shaA) {
		t.Fatalf("S4 pin drift: code=%d out=%q", code, buf.String())
	}
	buf.Reset()
	code = Run([]string{"-pin-observed", shaA}, &buf)
	if code != 0 || !strings.Contains(buf.String(), "reason=baseline_pinned") {
		t.Fatalf("S4 pin new: code=%d out=%q", code, buf.String())
	}
	buf.Reset()
	if code := Run([]string{"-nope"}, &buf); code != 2 {
		t.Fatalf("S4 bad flag exit=%d want 2", code)
	}
}

// Property: PASS iff known evidence contains the pin (or candidate==pin);
// UNKNOWN always has nil count. Deterministic sweep, no external deps.
func TestCheckProperty(t *testing.T) {
	shas := []string{shaA, shaB, shaC, "", "bad"}
	for _, cand := range shas {
		for _, pin := range shas {
			for _, known := range []bool{false, true} {
				for mask := 0; mask < 8; mask++ {
					var anc []string
					for i, s := range []string{shaA, shaB, shaC} {
						if mask&(1<<i) != 0 {
							anc = append(anc, s)
						}
					}
					r := Check(Input{Candidate: cand, PinnedBaseline: pin, Ancestors: anc, AncestorsKnown: known})
					if !known && r.AncestorCount != nil {
						t.Fatalf("unknown evidence filled count: %+v", r)
					}
					if r.Verdict == Pass {
						contains := cand == pin
						for _, s := range anc {
							if s == pin {
								contains = true
							}
						}
						if !known || !contains || len(pin) != 40 {
							t.Fatalf("PASS without known containing evidence: cand=%q pin=%q known=%v anc=%v", cand, pin, known, anc)
						}
					}
				}
			}
		}
	}
}

func FuzzCheckNeverPanics(f *testing.F) {
	f.Add(shaC, shaA, shaB, true)
	f.Add("", "", "", false)
	f.Fuzz(func(t *testing.T, cand, pin, anc string, known bool) {
		r := Check(Input{Candidate: cand, PinnedBaseline: pin, Ancestors: []string{anc}, AncestorsKnown: known})
		if r.Verdict != Pass && r.Verdict != Fail && r.Verdict != Unknown {
			t.Fatalf("verdict %q", r.Verdict)
		}
		if !known && r.AncestorCount != nil {
			t.Fatalf("unknown filled count %+v", r)
		}
		_ = fmt.Sprint(r)
	})
}
