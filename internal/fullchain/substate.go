package fullchain

import (
	"errors"
	"fmt"
)

var (
	// ErrInvalidSpec reports an inconsistent substate machine definition.
	ErrInvalidSpec = errors.New("fullchain: invalid substate spec")
	// ErrUnknownStage reports a stage that has no machine in the kernel.
	ErrUnknownStage = errors.New("fullchain: unknown stage")
	// ErrUnknownEvent reports an event outside the unified kernel protocol.
	ErrUnknownEvent = errors.New("fullchain: unknown event")
	// ErrInvalidTransition reports an event that is not legal from the
	// machine's current state (including any event from a terminal state).
	ErrInvalidTransition = errors.New("fullchain: invalid transition")
)

// Stage names one orthogonal substate machine.
type Stage string

const (
	StageTask       Stage = "task"
	StageAttempt    Stage = "attempt"
	StageChange     Stage = "change"
	StageTrain      Stage = "train"
	StageDeployment Stage = "deployment"
	StageCanaryRun  Stage = "canary_run"
)

var stageOrder = []Stage{
	StageTask,
	StageAttempt,
	StageChange,
	StageTrain,
	StageDeployment,
	StageCanaryRun,
}

// AllStages returns the six substates in stable order.
func AllStages() []Stage {
	return append([]Stage(nil), stageOrder...)
}

// Valid reports whether s is one of the six S0 substates.
func (s Stage) Valid() bool {
	for _, known := range stageOrder {
		if s == known {
			return true
		}
	}
	return false
}

// State is a substate-local state name.
type State string

// Event is the unified kernel protocol. Every machine uses the same four
// events; each machine decides which edges exist.
type Event string

const (
	EventBegin    Event = "begin"
	EventProgress Event = "progress"
	EventComplete Event = "complete"
	EventFail     Event = "fail"
)

// Valid reports whether e is one of the unified kernel events.
func (e Event) Valid() bool {
	switch e {
	case EventBegin, EventProgress, EventComplete, EventFail:
		return true
	}
	return false
}

// Transition is one edge of a substate machine.
type Transition struct {
	From  State `json:"from"`
	Event Event `json:"event"`
	To    State `json:"to"`
}

// Spec is a declarative substate machine. Terminal states have no outgoing
// edges by construction.
type Spec struct {
	Stage       Stage        `json:"stage"`
	Initial     State        `json:"initial"`
	Terminal    []State      `json:"terminal"`
	Transitions []Transition `json:"transitions"`
}

var defaultSpecs = []Spec{
	{
		Stage:    StageTask,
		Initial:  "created",
		Terminal: []State{"succeeded", "failed"},
		Transitions: []Transition{
			{From: "created", Event: EventBegin, To: "running"},
			{From: "created", Event: EventFail, To: "failed"},
			{From: "running", Event: EventProgress, To: "verifying"},
			{From: "running", Event: EventFail, To: "failed"},
			{From: "verifying", Event: EventComplete, To: "succeeded"},
			{From: "verifying", Event: EventFail, To: "failed"},
		},
	},
	{
		Stage:    StageAttempt,
		Initial:  "opened",
		Terminal: []State{"succeeded", "failed"},
		Transitions: []Transition{
			{From: "opened", Event: EventBegin, To: "running"},
			{From: "opened", Event: EventFail, To: "failed"},
			{From: "running", Event: EventProgress, To: "settling"},
			{From: "running", Event: EventFail, To: "failed"},
			{From: "settling", Event: EventComplete, To: "succeeded"},
			{From: "settling", Event: EventFail, To: "failed"},
		},
	},
	{
		Stage:    StageChange,
		Initial:  "draft",
		Terminal: []State{"merged", "abandoned"},
		Transitions: []Transition{
			{From: "draft", Event: EventBegin, To: "candidate"},
			{From: "draft", Event: EventFail, To: "abandoned"},
			{From: "candidate", Event: EventProgress, To: "validated"},
			{From: "candidate", Event: EventFail, To: "abandoned"},
			{From: "validated", Event: EventComplete, To: "merged"},
			{From: "validated", Event: EventFail, To: "abandoned"},
		},
	},
	{
		Stage:    StageTrain,
		Initial:  "queued",
		Terminal: []State{"built", "failed"},
		Transitions: []Transition{
			{From: "queued", Event: EventBegin, To: "building"},
			{From: "queued", Event: EventFail, To: "failed"},
			{From: "building", Event: EventProgress, To: "verifying"},
			{From: "building", Event: EventFail, To: "failed"},
			{From: "verifying", Event: EventComplete, To: "built"},
			{From: "verifying", Event: EventFail, To: "failed"},
		},
	},
	{
		Stage:    StageDeployment,
		Initial:  "pending",
		Terminal: []State{"deployed", "failed"},
		Transitions: []Transition{
			{From: "pending", Event: EventBegin, To: "rolling"},
			{From: "pending", Event: EventFail, To: "failed"},
			{From: "rolling", Event: EventProgress, To: "canarying"},
			{From: "rolling", Event: EventFail, To: "failed"},
			{From: "canarying", Event: EventComplete, To: "deployed"},
			{From: "canarying", Event: EventFail, To: "failed"},
		},
	},
	{
		Stage:    StageCanaryRun,
		Initial:  "pending",
		Terminal: []State{"passed", "failed"},
		Transitions: []Transition{
			{From: "pending", Event: EventBegin, To: "probing"},
			{From: "pending", Event: EventFail, To: "failed"},
			{From: "probing", Event: EventProgress, To: "judging"},
			{From: "probing", Event: EventFail, To: "failed"},
			{From: "judging", Event: EventComplete, To: "passed"},
			{From: "judging", Event: EventFail, To: "failed"},
		},
	},
}

// SpecFor returns a defensive copy of the substate spec for stage.
func SpecFor(stage Stage) (Spec, bool) {
	for _, spec := range defaultSpecs {
		if spec.Stage == stage {
			return cloneSpec(spec), true
		}
	}
	return Spec{}, false
}

func cloneSpec(spec Spec) Spec {
	out := spec
	out.Terminal = append([]State(nil), spec.Terminal...)
	out.Transitions = append([]Transition(nil), spec.Transitions...)
	return out
}

type edgeKey struct {
	from  State
	event Event
}

type machine struct {
	spec     Spec
	state    State
	terminal map[State]bool
	edges    map[edgeKey]State
}

func newMachine(spec Spec) (*machine, error) {
	if !spec.Stage.Valid() {
		return nil, fmt.Errorf("%w: stage %q", ErrInvalidSpec, spec.Stage)
	}
	if spec.Initial == "" {
		return nil, fmt.Errorf("%w: stage %s has empty initial state", ErrInvalidSpec, spec.Stage)
	}
	if len(spec.Terminal) == 0 {
		return nil, fmt.Errorf("%w: stage %s has no terminal states", ErrInvalidSpec, spec.Stage)
	}
	m := &machine{
		spec:     cloneSpec(spec),
		state:    spec.Initial,
		terminal: make(map[State]bool, len(spec.Terminal)),
		edges:    make(map[edgeKey]State, len(spec.Transitions)),
	}
	known := map[State]bool{spec.Initial: true}
	for _, state := range spec.Terminal {
		if state == "" {
			return nil, fmt.Errorf("%w: stage %s has empty terminal state", ErrInvalidSpec, spec.Stage)
		}
		if m.terminal[state] {
			return nil, fmt.Errorf("%w: stage %s duplicate terminal %s", ErrInvalidSpec, spec.Stage, state)
		}
		m.terminal[state] = true
		known[state] = true
	}
	if m.terminal[spec.Initial] {
		return nil, fmt.Errorf("%w: stage %s initial state %s is terminal", ErrInvalidSpec, spec.Stage, spec.Initial)
	}
	for _, tr := range spec.Transitions {
		if tr.From == "" || tr.To == "" {
			return nil, fmt.Errorf("%w: stage %s transition with empty state", ErrInvalidSpec, spec.Stage)
		}
		if !tr.Event.Valid() {
			return nil, fmt.Errorf("%w: stage %s transition from %s has event %q", ErrInvalidSpec, spec.Stage, tr.From, tr.Event)
		}
		if m.terminal[tr.From] {
			return nil, fmt.Errorf("%w: stage %s terminal %s has an outgoing edge", ErrInvalidSpec, spec.Stage, tr.From)
		}
		key := edgeKey{from: tr.From, event: tr.Event}
		if _, dup := m.edges[key]; dup {
			return nil, fmt.Errorf("%w: stage %s duplicate edge %s/%s", ErrInvalidSpec, spec.Stage, tr.From, tr.Event)
		}
		m.edges[key] = tr.To
		known[tr.From] = true
		known[tr.To] = true
	}
	for state := range known {
		if state != spec.Initial && !m.terminal[state] {
			// Non-initial, non-terminal states must be reachable from an edge.
			reachable := false
			for key := range m.edges {
				if key.from == state {
					reachable = true
					break
				}
			}
			if !reachable {
				return nil, fmt.Errorf("%w: stage %s state %s is a dead end", ErrInvalidSpec, spec.Stage, state)
			}
		}
	}
	return m, nil
}

func (m *machine) apply(event Event) (from, to State, err error) {
	from = m.state
	if !event.Valid() {
		return from, from, fmt.Errorf("%w: %q", ErrUnknownEvent, event)
	}
	if m.terminal[from] {
		return from, from, fmt.Errorf("%w: stage %s is terminal at %s", ErrInvalidTransition, m.spec.Stage, from)
	}
	to, ok := m.edges[edgeKey{from: from, event: event}]
	if !ok {
		return from, from, fmt.Errorf("%w: stage %s has no %s edge from %s", ErrInvalidTransition, m.spec.Stage, event, from)
	}
	m.state = to
	return from, to, nil
}
