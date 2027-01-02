package channelhealth

import (
	"strings"
	"testing"
	"time"
)

// Mutation hardening for kit.ContainsString wiring in Decide:
// negation mutants (!ContainsString flipped) must fail on exact
// rejection-tag counts, not just presence.
func countRejected(dec Decision, tag string) int {
	n := 0
	for _, r := range dec.Rejected {
		if r == tag {
			n++
		}
	}
	return n
}

func TestDecideKitWiringMutationCounts(t *testing.T) {
	now := time.Now().UTC()
	lookup := testLookup("secret-kit-wiring")
	cfg := testConfig("http://127.0.0.1:1")

	// Stable-only healthy: volume suppresses paid fallback exactly once
	// (chain loop tag must not be duplicated by the all-channels sweep).
	st := newStateForConfig(cfg, t, now, lookup)
	for _, ch := range cfg.Channels {
		if ch.ID == StableModelID {
			continue
		}
		st.Channels[ch.ID].State = CircuitOpen
		st.Channels[ch.ID].Classification = ClassUpstreamDown
		st.Channels[ch.ID].ObservedPass = false
		st.Channels[ch.ID].Quota = 0
	}
	dec := Decide(cfg, st, TaskVolume, now, lookup)
	if dec.Action != "no_dispatch" {
		t.Fatalf("volume stable-only must not dispatch: %+v", dec)
	}
	if got := countRejected(dec, StableModelID+":paid_fallback_suppressed"); got != 1 {
		t.Fatalf("paid suppression tag count=%d want exactly 1, rejected=%v", got, dec.Rejected)
	}
	// P0 same state: stable not in chain -> fallback dispatch (negation
	// mutant would skip it and no_dispatch).
	dec = Decide(cfg, st, TaskP0, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != StableModelID || dec.Reason != "stable_model_fallback" {
		t.Fatalf("P0 stable fallback: %+v", dec)
	}

	// Stable already in chain and unhealthy: evaluated once, exactly one
	// stable rejection (negation mutant re-evaluates as fallback).
	cfg2 := testConfig("http://127.0.0.1:1")
	cfg2.Chains[string(TaskP0)] = []string{StableModelID}
	st2 := newStateForConfig(cfg2, t, now, lookup)
	st2.Channels[StableModelID].State = CircuitOpen
	st2.Channels[StableModelID].Classification = ClassUpstreamDown
	st2.Channels[StableModelID].ObservedPass = false
	st2.Channels[StableModelID].Quota = 0
	dec = Decide(cfg2, st2, TaskP0, now, lookup)
	if dec.Action != "no_dispatch" {
		t.Fatalf("stable in-chain unhealthy must not dispatch: %+v", dec)
	}
	stableRejections := 0
	for _, r := range dec.Rejected {
		if strings.HasPrefix(r, StableModelID+":") {
			stableRejections++
		}
	}
	if stableRejections != 1 {
		t.Fatalf("stable rejection count=%d want exactly 1, rejected=%v", stableRejections, dec.Rejected)
	}
}

// INVERT_LOGICAL mutant on (ok && !forbidden && !contains): when the
// stable channel is absent from config, Decide must not invent a stable
// rejection or dispatch; it simply has no fallback.
func TestDecideStableAbsentNoFallbackMutation(t *testing.T) {
	now := time.Now().UTC()
	lookup := testLookup("secret-kit-wiring-absent")
	cfg := testConfig("http://127.0.0.1:1")
	kept := cfg.Channels[:0]
	for _, ch := range cfg.Channels {
		if ch.ID != StableModelID {
			kept = append(kept, ch)
		}
	}
	cfg.Channels = kept
	st := newStateForConfig(cfg, t, now, lookup)
	for _, ch := range cfg.Channels {
		st.Channels[ch.ID].State = CircuitOpen
		st.Channels[ch.ID].Classification = ClassUpstreamDown
		st.Channels[ch.ID].ObservedPass = false
		st.Channels[ch.ID].Quota = 0
	}
	dec := Decide(cfg, st, TaskP0, now, lookup)
	if dec.Action != "no_dispatch" || dec.Channel != "" {
		t.Fatalf("stable absent must not dispatch: %+v", dec)
	}
	for _, r := range dec.Rejected {
		if strings.HasPrefix(r, StableModelID+":") {
			t.Fatalf("stable absent must not add stable rejection, rejected=%v", dec.Rejected)
		}
	}
}
