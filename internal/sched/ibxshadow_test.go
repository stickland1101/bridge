package sched

import (
	"reflect"
	"testing"
	"time"
)

func ibxFixture() IBXCandidate {
	return NewIBXCandidate("instabox-canary-a", "instabox", "instabox", "lease-1")
}

func TestIBXShadowExitIsBinaryAtDeadline(t *testing.T) {
	c := ibxFixture()
	samples := []IBXUsage{{
		CandidateID: c.CandidateID,
		ObservedAt:  IBXExitAt().Add(-time.Minute),
		Sessions:    1,
		MaxSessions: 2,
	}}

	before := EvaluateIBXShadow(c, samples, IBXExitAt().Add(-time.Second))
	if before.Binary || before.Conclusion != IBXConclusionPending {
		t.Fatalf("before exit: %+v, want non-binary PENDING", before)
	}
	if before.Applied {
		t.Fatalf("before exit: applied must always be false")
	}

	at := EvaluateIBXShadow(c, samples, IBXExitAt())
	if !at.Binary || at.Conclusion != IBXConclusionKeep {
		t.Fatalf("at exit with usage: %+v, want binary KEEP", at)
	}
	if at.Applied {
		t.Fatalf("at exit: applied must always be false")
	}

	none := EvaluateIBXShadow(c, nil, IBXExitAt())
	if !none.Binary || none.Conclusion != IBXConclusionDrop {
		t.Fatalf("at exit without usage: %+v, want binary DROP", none)
	}
	if none.Applied {
		t.Fatalf("no-usage exit: applied must always be false")
	}
}

func TestIBXShadowRejectsRawCredential(t *testing.T) {
	c := ibxFixture()
	if err := c.Validate(); err != nil {
		t.Fatalf("fixture should be valid: %v", err)
	}
	c.CredRef = "sk-live-raw-key"
	if err := c.Validate(); err == nil {
		t.Fatalf("raw credential must be rejected; only cred:// references are allowed")
	}
}

func TestIBXShadowObservationDoesNotMutateCandidate(t *testing.T) {
	c := Candidate{
		Name: "instabox-canary-a", Provider: IBXProvider, RuntimeKind: IBXProvider,
		Healthy: true, CPU: 4, Load1: 0.1, Sessions: 1, MaxSessions: 2,
	}
	before := c
	cand, usage, ok := IBXShadowFromCandidate(c, time.UnixMilli(1798040000000))
	if !ok {
		t.Fatalf("instabox candidate should be observed")
	}
	if cand.Provider != IBXProvider || usage.CandidateID != cand.CandidateID {
		t.Fatalf("unexpected observation cand=%+v usage=%+v", cand, usage)
	}
	if !reflect.DeepEqual(c, before) {
		t.Fatalf("shadow observation mutated scheduler candidate: before=%+v after=%+v", before, c)
	}

	other := Candidate{Name: "colab-a", Provider: "colab-lab"}
	if _, _, ok := IBXShadowFromCandidate(other, time.Now()); ok {
		t.Fatalf("non-instabox candidate must not be observed")
	}
}
