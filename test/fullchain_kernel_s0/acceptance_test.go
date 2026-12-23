// Package fullchain_s0_test is the frozen black-box acceptance gate for the
// full-chain transition kernel S0 skeleton. It only uses the exported
// fullchain API; once this gate is green it must not be loosened.
package fullchain_s0_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/fullchain"
)

func artifact(ch byte) fullchain.ArtifactID {
	return fullchain.ArtifactID(strings.Repeat(string(ch), 64))
}

func validIdentity() fullchain.Identity {
	a := artifact('a')
	return fullchain.Identity{
		CandidateSHA: a,
		MergeSHA:     a,
		BuildDigest:  a,
		CanaryDigest: a,
	}
}

// pathToTerminal walks the exported spec to a terminal state without assuming
// any particular edge order.
func pathToTerminal(t *testing.T, spec fullchain.Spec) []fullchain.Transition {
	t.Helper()
	terminal := make(map[fullchain.State]bool, len(spec.Terminal))
	for _, state := range spec.Terminal {
		terminal[state] = true
	}
	type node struct {
		state fullchain.State
		path  []fullchain.Transition
	}
	queue := []node{{state: spec.Initial}}
	seen := map[fullchain.State]bool{spec.Initial: true}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if terminal[n.state] {
			return n.path
		}
		for _, tr := range spec.Transitions {
			if tr.From != n.state || seen[tr.To] {
				continue
			}
			seen[tr.To] = true
			path := append(append([]fullchain.Transition{}, n.path...), tr)
			queue = append(queue, node{state: tr.To, path: path})
		}
	}
	t.Fatalf("stage %s has no path to a terminal state", spec.Stage)
	return nil
}

func TestS0OrthogonalSubstateMachinesAndJournal(t *testing.T) {
	wantStages := []fullchain.Stage{
		fullchain.StageTask,
		fullchain.StageAttempt,
		fullchain.StageChange,
		fullchain.StageTrain,
		fullchain.StageDeployment,
		fullchain.StageCanaryRun,
	}
	stages := fullchain.AllStages()
	if len(stages) != len(wantStages) {
		t.Fatalf("AllStages()=%v want %d orthogonal substates", stages, len(wantStages))
	}
	for i, want := range wantStages {
		if stages[i] != want {
			t.Fatalf("AllStages()[%d]=%s want %s", i, stages[i], want)
		}
	}

	k, err := fullchain.NewKernel()
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	initial := make(map[fullchain.Stage]fullchain.State, len(stages))
	for _, stage := range stages {
		spec, ok := fullchain.SpecFor(stage)
		if !ok {
			t.Fatalf("SpecFor(%s) missing", stage)
		}
		state, ok := k.State(stage)
		if !ok || state != spec.Initial {
			t.Fatalf("stage %s initial=%s ok=%v want %s", stage, state, ok, spec.Initial)
		}
		initial[stage] = spec.Initial
	}

	driven := map[fullchain.Stage]bool{}
	seq := 0
	for _, stage := range stages {
		spec, _ := fullchain.SpecFor(stage)
		for _, tr := range pathToTerminal(t, spec) {
			rec, err := k.Apply(fullchain.TransitionRequest{
				Stage:    stage,
				Event:    tr.Event,
				Artifact: artifact('a'),
			})
			if err != nil {
				t.Fatalf("Apply(%s %s->%s %s): %v", stage, tr.From, tr.To, tr.Event, err)
			}
			seq++
			if rec.Seq != uint64(seq) {
				t.Fatalf("journal seq=%d want %d", rec.Seq, seq)
			}
			if rec.Stage != stage || rec.From != tr.From || rec.To != tr.To {
				t.Fatalf("record=%+v want stage=%s %s->%s", rec, stage, tr.From, tr.To)
			}
			if rec.Artifact != artifact('a') {
				t.Fatalf("record artifact=%s want canonical identity", rec.Artifact)
			}
		}
		driven[stage] = true

		// Orthogonality: advancing one substate must not advance any other.
		for _, other := range stages {
			state, ok := k.State(other)
			if !ok {
				t.Fatalf("State(%s) missing", other)
			}
			if !driven[other] && state != initial[other] {
				t.Fatalf("driving %s moved orthogonal substate %s to %s", stage, other, state)
			}
		}

		// A terminal substate must refuse further transitions.
		if _, err := k.Apply(fullchain.TransitionRequest{
			Stage:    stage,
			Event:    fullchain.EventBegin,
			Artifact: artifact('a'),
		}); !errors.Is(err, fullchain.ErrInvalidTransition) {
			t.Fatalf("terminal %s accepted another transition: %v", stage, err)
		}
	}
	if len(k.Journal()) != seq {
		t.Fatalf("journal length=%d want %d", len(k.Journal()), seq)
	}
}

func TestS0ChainIdentityInvariant(t *testing.T) {
	id := validIdentity()
	if err := id.Validate(); err != nil {
		t.Fatalf("equal candidate/merge/build/canary identity rejected: %v", err)
	}
	got, err := id.Canonical()
	if err != nil || got != id.CandidateSHA {
		t.Fatalf("Canonical()=%s,%v want %s", got, err, id.CandidateSHA)
	}

	cases := []struct {
		name   string
		mutate func(*fullchain.Identity)
	}{
		{"candidate_vs_merge", func(v *fullchain.Identity) { v.MergeSHA = artifact('b') }},
		{"merge_vs_build", func(v *fullchain.Identity) { v.BuildDigest = artifact('b') }},
		{"build_vs_canary", func(v *fullchain.Identity) { v.CanaryDigest = artifact('b') }},
	}
	for _, tc := range cases {
		bad := validIdentity()
		tc.mutate(&bad)
		if err := bad.Validate(); !errors.Is(err, fullchain.ErrIdentityMismatch) {
			t.Fatalf("%s: Validate()=%v want ErrIdentityMismatch", tc.name, err)
		}
	}

	bad := validIdentity()
	bad.CandidateSHA = "not-a-digest"
	if err := bad.Validate(); !errors.Is(err, fullchain.ErrInvalidArtifact) {
		t.Fatalf("malformed artifact Validate()=%v want ErrInvalidArtifact", err)
	}
}

func TestS0KernelRefusesArtifactDrift(t *testing.T) {
	k, err := fullchain.NewKernel()
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	id := validIdentity()
	if err := k.Attest(id); err != nil {
		t.Fatalf("Attest(valid): %v", err)
	}

	spec, _ := fullchain.SpecFor(fullchain.StageTask)
	first := spec.Transitions[0]
	if _, err := k.Apply(fullchain.TransitionRequest{
		Stage:    fullchain.StageTask,
		Event:    first.Event,
		Artifact: id.CandidateSHA,
	}); err != nil {
		t.Fatalf("Apply(attested): %v", err)
	}

	before := len(k.Journal())
	drift := artifact('b')
	if _, err := k.Apply(fullchain.TransitionRequest{
		Stage:    fullchain.StageAttempt,
		Event:    fullchain.EventBegin,
		Artifact: drift,
	}); !errors.Is(err, fullchain.ErrIdentityMismatch) {
		t.Fatalf("drifted artifact accepted: %v", err)
	}
	if _, err := k.Apply(fullchain.TransitionRequest{
		Stage: fullchain.StageAttempt,
		Event: fullchain.EventBegin,
	}); !errors.Is(err, fullchain.ErrIdentityMismatch) {
		t.Fatalf("missing artifact after attestation accepted: %v", err)
	}
	if len(k.Journal()) != before {
		t.Fatalf("rejected transitions mutated journal: %d want %d", len(k.Journal()), before)
	}

	conflict := validIdentity()
	conflict.CandidateSHA = drift
	conflict.MergeSHA = drift
	conflict.BuildDigest = drift
	conflict.CanaryDigest = drift
	if err := k.Attest(conflict); !errors.Is(err, fullchain.ErrIdentityMismatch) {
		t.Fatalf("conflicting Attest accepted: %v", err)
	}

	if _, err := k.Apply(fullchain.TransitionRequest{
		Stage:    fullchain.StageAttempt,
		Event:    fullchain.EventBegin,
		Artifact: id.CandidateSHA,
	}); err != nil {
		t.Fatalf("Apply(correct artifact after rejected drift): %v", err)
	}
}
