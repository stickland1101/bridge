package spawnverdict

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func valid() Verdict {
	return Verdict{
		VerdictID:         "trace-1:1:1",
		TraceID:           "trace-1",
		Wave:              1,
		Attempt:           1,
		Outcome:           OutcomeFailed,
		FailureType:       "backend_dead",
		DurMS:             12,
		CandidateBackends: []string{"agent", "colab"},
		ObservedAtMS:      1000,
	}
}

func TestValidateRejectsLyingRecords(t *testing.T) {
	cases := map[string]func(*Verdict){
		"missing trace":        func(v *Verdict) { v.TraceID = "" },
		"zero wave":            func(v *Verdict) { v.Wave = 0 },
		"unknown outcome":      func(v *Verdict) { v.Outcome = "maybe" },
		"negative duration":    func(v *Verdict) { v.DurMS = -1 },
		"present without id":   func(v *Verdict) { v.ExternalPresent = true },
		"id without present":   func(v *Verdict) { v.ExternalID = "conv-1" },
		"failed without type":  func(v *Verdict) { v.FailureType = "" },
		"spawned with failure": func(v *Verdict) { v.Outcome = OutcomeSpawned },
		"missing observed":     func(v *Verdict) { v.ObservedAtMS = 0 },
		"too many candidates": func(v *Verdict) {
			for i := 0; i < MaxCandidates; i++ {
				v.CandidateBackends = append(v.CandidateBackends, fmt.Sprintf("extra-%d", i))
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			v := valid()
			mutate(&v)
			if err := Validate(v); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestValidateSpawnedAndUnknown(t *testing.T) {
	v := valid()
	v.Outcome = OutcomeSpawned
	v.FailureType = ""
	v.ExternalPresent = true
	v.ExternalID = "conv-1"
	if err := Validate(v); err != nil {
		t.Fatalf("spawned: %v", err)
	}
	v.Outcome = OutcomeUnknown
	v.FailureType = "ambiguous_reply"
	if err := Validate(v); err != nil {
		t.Fatalf("unknown: %v", err)
	}
}

func TestNormalizeDedupesCandidatesAndSame(t *testing.T) {
	a := valid()
	a.CandidateBackends = []string{" colab ", "agent", "colab", ""}
	b := valid()
	b.CandidateBackends = []string{"colab", "agent"}
	if !Same(a, b) {
		t.Fatalf("normalized records should match: %+v %+v", Normalize(a), Normalize(b))
	}
	if got := CandidateSummary(a.CandidateBackends); got != "agent,colab" {
		t.Fatalf("CandidateSummary = %q", got)
	}
	if strings.Contains(CandidateSummary(a.CandidateBackends), "  ") {
		t.Fatal("candidate summary leaked whitespace")
	}
	b.DurMS++
	if Same(a, b) {
		t.Fatal("different duration must not compare equal")
	}
}

func TestMakeIDStaysBoundedForLongTrace(t *testing.T) {
	long := strings.Repeat("x", MaxTraceLen)
	id := MakeID(long, 4, 2)
	if len(id) > MaxTraceLen {
		t.Fatalf("id len=%d: %q", len(id), id)
	}
	if MakeID(long, 4, 2) != id {
		t.Fatal("id must be deterministic")
	}
	if MakeID(long, 4, 3) == id {
		t.Fatal("attempt must be part of the key")
	}
	if got := MakeID("trace-1", 1, 1); got != "trace-1:1:1" {
		t.Fatalf("short id = %q", got)
	}
}
