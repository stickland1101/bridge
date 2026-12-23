package fullchain

import (
	"errors"
	"strings"
	"testing"
)

func artifact(ch byte) ArtifactID {
	return ArtifactID(strings.Repeat(string(ch), ArtifactIDLen))
}

func TestSpecsCoverAllSubstatesAndAreTerminalSafe(t *testing.T) {
	stages := AllStages()
	if len(stages) != 6 {
		t.Fatalf("AllStages()=%v want six substates", stages)
	}
	seenStages := map[Stage]bool{}
	for _, stage := range stages {
		if seenStages[stage] {
			t.Fatalf("duplicate stage %s", stage)
		}
		seenStages[stage] = true
		spec, ok := SpecFor(stage)
		if !ok {
			t.Fatalf("SpecFor(%s) missing", stage)
		}
		terminal := map[State]bool{}
		for _, state := range spec.Terminal {
			terminal[state] = true
		}
		if terminal[spec.Initial] {
			t.Fatalf("stage %s starts terminal", stage)
		}
		edges := map[edgeKey]bool{}
		for _, tr := range spec.Transitions {
			if !tr.Event.Valid() {
				t.Fatalf("stage %s has invalid event %q", stage, tr.Event)
			}
			if terminal[tr.From] {
				t.Fatalf("stage %s terminal %s has outgoing %s", stage, tr.From, tr.Event)
			}
			key := edgeKey{from: tr.From, event: tr.Event}
			if edges[key] {
				t.Fatalf("stage %s duplicate edge %s/%s", stage, tr.From, tr.Event)
			}
			edges[key] = true
		}
	}
}

func TestSpecForReturnsDefensiveCopy(t *testing.T) {
	spec, ok := SpecFor(StageTask)
	if !ok {
		t.Fatal("SpecFor(task) missing")
	}
	spec.Terminal[0] = "mutated"
	spec.Transitions[0].To = "mutated"
	again, _ := SpecFor(StageTask)
	if again.Terminal[0] == "mutated" || again.Transitions[0].To == "mutated" {
		t.Fatalf("SpecFor leaked mutable default: %+v", again)
	}
}

func TestKernelRejectsMalformedRequestsWithoutMutation(t *testing.T) {
	k, err := NewKernel()
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	initial, _ := k.State(StageTask)
	cases := []struct {
		name string
		req  TransitionRequest
		want error
	}{
		{"unknown stage", TransitionRequest{Stage: Stage("nope"), Event: EventBegin, Artifact: artifact('a')}, ErrUnknownStage},
		{"empty artifact", TransitionRequest{Stage: StageTask, Event: EventBegin}, ErrInvalidArtifact},
		{"bad artifact", TransitionRequest{Stage: StageTask, Event: EventBegin, Artifact: "abc"}, ErrInvalidArtifact},
		{"unknown event", TransitionRequest{Stage: StageTask, Event: Event("nope"), Artifact: artifact('a')}, ErrUnknownEvent},
		{"illegal edge", TransitionRequest{Stage: StageTask, Event: EventComplete, Artifact: artifact('a')}, ErrInvalidTransition},
	}
	for _, tc := range cases {
		if _, err := k.Apply(tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("%s: Apply()=%v want %v", tc.name, err, tc.want)
		}
		if len(k.Journal()) != 0 {
			t.Fatalf("%s: rejected request mutated journal", tc.name)
		}
		if state, _ := k.State(StageTask); state != initial {
			t.Fatalf("%s: rejected request moved state to %s", tc.name, state)
		}
	}
}

func TestKernelFailureBranchIsTerminal(t *testing.T) {
	k, _ := NewKernel()
	rec, err := k.Apply(TransitionRequest{Stage: StageCanaryRun, Event: EventFail, Artifact: artifact('a')})
	if err != nil {
		t.Fatalf("Apply(fail): %v", err)
	}
	if rec.From != "pending" || rec.To != "failed" {
		t.Fatalf("record=%+v want pending->failed", rec)
	}
	if _, err := k.Apply(TransitionRequest{Stage: StageCanaryRun, Event: EventBegin, Artifact: artifact('a')}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("terminal accepted transition: %v", err)
	}
	if state, _ := k.State(StageCanaryRun); state != "failed" {
		t.Fatalf("state=%s want failed", state)
	}
}

func TestJournalIsDefensiveCopy(t *testing.T) {
	k, _ := NewKernel()
	if _, err := k.Apply(TransitionRequest{Stage: StageTask, Event: EventBegin, Artifact: artifact('a')}); err != nil {
		t.Fatal(err)
	}
	j := k.Journal()
	j[0].Stage = StageChange
	j[0].Artifact = artifact('b')
	again := k.Journal()
	if again[0].Stage != StageTask || again[0].Artifact != artifact('a') {
		t.Fatalf("Journal leaked mutable record: %+v", again[0])
	}
}

func TestIdentityValidationAndParsing(t *testing.T) {
	a := artifact('a')
	id := Identity{CandidateSHA: a, MergeSHA: a, BuildDigest: a, CanaryDigest: a}
	if err := id.Validate(); err != nil {
		t.Fatalf("Validate(equal): %v", err)
	}
	if got, err := ParseArtifactID(string(a)); err != nil || got != a {
		t.Fatalf("ParseArtifactID(valid)=%s,%v", got, err)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("A", ArtifactIDLen), strings.Repeat("g", ArtifactIDLen), strings.Repeat("a", ArtifactIDLen-1)} {
		if _, err := ParseArtifactID(bad); !errors.Is(err, ErrInvalidArtifact) {
			t.Fatalf("ParseArtifactID(%q)=%v want ErrInvalidArtifact", bad, err)
		}
	}
	if _, err := (Identity{}).Canonical(); !errors.Is(err, ErrInvalidArtifact) {
		t.Fatalf("zero Identity Canonical()=%v want ErrInvalidArtifact", err)
	}
}

func TestNewMachineRejectsInconsistentSpecs(t *testing.T) {
	base := Spec{
		Stage:    StageTask,
		Initial:  "a",
		Terminal: []State{"done"},
		Transitions: []Transition{
			{From: "a", Event: EventBegin, To: "done"},
		},
	}
	if _, err := newMachine(base); err != nil {
		t.Fatalf("base spec rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Spec)
	}{
		{"terminal outgoing", func(s *Spec) {
			s.Transitions = append(s.Transitions, Transition{From: "done", Event: EventFail, To: "a"})
		}},
		{"duplicate edge", func(s *Spec) {
			s.Transitions = append(s.Transitions, Transition{From: "a", Event: EventBegin, To: "done"})
		}},
		{"invalid event", func(s *Spec) { s.Transitions[0].Event = Event("bogus") }},
		{"dead end", func(s *Spec) { s.Transitions[0].To = "orphan" }},
		{"initial terminal", func(s *Spec) { s.Terminal = append(s.Terminal, "a") }},
	}
	for _, tc := range cases {
		spec := base
		spec.Terminal = append([]State(nil), base.Terminal...)
		spec.Transitions = append([]Transition(nil), base.Transitions...)
		tc.mutate(&spec)
		if _, err := newMachine(spec); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("%s: newMachine()=%v want ErrInvalidSpec", tc.name, err)
		}
	}
}
