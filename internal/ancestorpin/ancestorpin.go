// Package ancestorpin is trunk gate #10: ancestor verification against a
// pinned baseline (祖先核清+基线钉死). A candidate PASSes only when collected
// ancestor evidence contains the pinned baseline. A missing or malformed pin
// and known ancestors without the baseline FAIL (missing/drift). Missing
// evidence is UNKNOWN and AncestorCount stays nil: unknown is never filled
// with 0, and a known-empty ancestor list reports an explicit 0.
package ancestorpin

import (
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

type Verdict string

const (
	Pass    Verdict = "PASS"
	Fail    Verdict = "FAIL"
	Unknown Verdict = "UNKNOWN"
)

type Input struct {
	Candidate      string
	PinnedBaseline string
	Ancestors      []string
	AncestorsKnown bool
}

type Result struct {
	Verdict        Verdict
	Reason         string
	Candidate      string
	PinnedBaseline string
	// AncestorCount is nil when ancestor evidence was not collected.
	AncestorCount *int
}

func normalizeSHA(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validSHA(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 40 && err == nil
}

// Check judges one candidate against the pinned baseline.
func Check(in Input) Result {
	r := Result{Candidate: normalizeSHA(in.Candidate), PinnedBaseline: normalizeSHA(in.PinnedBaseline)}
	if in.AncestorsKnown {
		n := len(in.Ancestors)
		r.AncestorCount = &n
	}
	switch {
	case r.PinnedBaseline == "":
		r.Verdict, r.Reason = Fail, "baseline_not_pinned"
	case !validSHA(r.PinnedBaseline):
		r.Verdict, r.Reason = Fail, "baseline_malformed"
	case r.Candidate == "":
		r.Verdict, r.Reason = Unknown, "candidate_missing"
	case !validSHA(r.Candidate):
		r.Verdict, r.Reason = Unknown, "candidate_malformed"
	case !in.AncestorsKnown:
		r.Verdict, r.Reason = Unknown, "ancestors_unknown"
	case r.Candidate == r.PinnedBaseline:
		r.Verdict, r.Reason = Pass, "baseline_is_ancestor"
	case slices.ContainsFunc(in.Ancestors, func(a string) bool {
		return normalizeSHA(a) == r.PinnedBaseline
	}):
		r.Verdict, r.Reason = Pass, "baseline_is_ancestor"
	default:
		r.Verdict, r.Reason = Fail, "baseline_not_ancestor"
	}
	return r
}

// Pin pins the baseline once and never moves it silently: an observed head
// different from the existing pin is drift (FAIL, pin unchanged); missing
// observation is UNKNOWN with the pin held.
func Pin(existing, observed string) Result {
	r := Result{PinnedBaseline: normalizeSHA(existing)}
	obs := normalizeSHA(observed)
	switch {
	case r.PinnedBaseline != "" && !validSHA(r.PinnedBaseline):
		r.Verdict, r.Reason = Fail, "baseline_malformed"
	case obs == "":
		r.Verdict, r.Reason = Unknown, "observed_missing"
	case !validSHA(obs):
		r.Verdict, r.Reason = Unknown, "observed_malformed"
	case r.PinnedBaseline == "":
		r.Verdict, r.Reason, r.PinnedBaseline = Pass, "baseline_pinned", obs
	case obs == r.PinnedBaseline:
		r.Verdict, r.Reason = Pass, "baseline_pin_held"
	default:
		r.Verdict, r.Reason = Fail, "baseline_drift"
	}
	return r
}

// Run is the production CLI path (cmd/ancestor-pin): exit 0 PASS, 1 FAIL,
// 2 UNKNOWN or bad flags.
func Run(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("ancestor-pin", flag.ContinueOnError)
	fs.SetOutput(stdout)
	candidate := fs.String("candidate", "", "candidate head SHA")
	baseline := fs.String("baseline", "", "pinned baseline SHA")
	ancestors := fs.String("ancestors", "", "comma-separated ancestor SHAs")
	known := fs.Bool("ancestors-known", false, "ancestor evidence was collected")
	pinExisting := fs.String("pin-existing", "", "existing pin (pin mode)")
	pinObserved := fs.String("pin-observed", "", "observed head (pin mode)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pinMode := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "pin-existing" || f.Name == "pin-observed" {
			pinMode = true
		}
	})
	var r Result
	if pinMode {
		r = Pin(*pinExisting, *pinObserved)
	} else {
		var anc []string
		if strings.TrimSpace(*ancestors) != "" {
			anc = strings.Split(*ancestors, ",")
		}
		r = Check(Input{Candidate: *candidate, PinnedBaseline: *baseline,
			Ancestors: anc, AncestorsKnown: *known})
	}
	fmt.Fprintf(stdout, "ancestor_pin verdict=%s reason=%s candidate=%s pinned_baseline=%s ancestor_count=%s\n",
		r.Verdict, r.Reason, r.Candidate, r.PinnedBaseline, countString(r.AncestorCount))
	return exitCode(r.Verdict)
}

// countString renders unknown evidence as "unknown", never 0.
func countString(n *int) string {
	if n == nil {
		return "unknown"
	}
	return fmt.Sprint(*n)
}

func exitCode(v Verdict) int {
	if code, ok := map[Verdict]int{Pass: 0, Fail: 1}[v]; ok {
		return code
	}
	return 2
}
