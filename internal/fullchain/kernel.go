package fullchain

import "fmt"

// Record is one applied transition in the kernel journal.
type Record struct {
	Seq      uint64     `json:"seq"`
	Stage    Stage      `json:"stage"`
	Event    Event      `json:"event"`
	From     State      `json:"from"`
	To       State      `json:"to"`
	Artifact ArtifactID `json:"artifact"`
}

// TransitionRequest asks the kernel to apply one event to exactly one
// substate. Artifact is required and must match the artifact the kernel is
// already pinned to, if any.
type TransitionRequest struct {
	Stage    Stage
	Event    Event
	Artifact ArtifactID
}

// Kernel owns the six orthogonal machines plus the pinned artifact identity.
// It is not safe for concurrent use.
type Kernel struct {
	machines    map[Stage]*machine
	order       []Stage
	journal     []Record
	identity    ArtifactID
	hasIdentity bool
}

// NewKernel builds the S0 kernel from the default substate specs.
func NewKernel() (*Kernel, error) {
	k := &Kernel{
		machines: make(map[Stage]*machine, len(defaultSpecs)),
		order:    AllStages(),
	}
	for _, spec := range defaultSpecs {
		if _, dup := k.machines[spec.Stage]; dup {
			return nil, fmt.Errorf("%w: duplicate stage %s", ErrInvalidSpec, spec.Stage)
		}
		m, err := newMachine(spec)
		if err != nil {
			return nil, err
		}
		k.machines[spec.Stage] = m
	}
	for _, stage := range k.order {
		if _, ok := k.machines[stage]; !ok {
			return nil, fmt.Errorf("%w: missing machine for stage %s", ErrInvalidSpec, stage)
		}
	}
	return k, nil
}

// Attest validates a four-point Identity and pins its canonical artifact. It
// refuses a second attestation that disagrees with the pinned value.
func (k *Kernel) Attest(id Identity) error {
	canonical, err := id.Canonical()
	if err != nil {
		return err
	}
	if k.hasIdentity && k.identity != canonical {
		return fmt.Errorf("%w: attested %s, kernel pinned to %s", ErrIdentityMismatch, canonical, k.identity)
	}
	k.identity = canonical
	k.hasIdentity = true
	return nil
}

// Apply advances exactly one substate and appends one journal record. All
// validation happens before mutation, so a rejected request leaves both the
// machine state and the journal unchanged.
func (k *Kernel) Apply(req TransitionRequest) (Record, error) {
	m, ok := k.machines[req.Stage]
	if !ok {
		return Record{}, fmt.Errorf("%w: %q", ErrUnknownStage, req.Stage)
	}
	if req.Artifact == "" {
		if k.hasIdentity {
			return Record{}, fmt.Errorf("%w: missing artifact, kernel pinned to %s", ErrIdentityMismatch, k.identity)
		}
		return Record{}, fmt.Errorf("%w: empty artifact", ErrInvalidArtifact)
	}
	if !req.Artifact.Valid() {
		return Record{}, fmt.Errorf("%w: %q", ErrInvalidArtifact, req.Artifact)
	}
	if k.hasIdentity && req.Artifact != k.identity {
		return Record{}, fmt.Errorf("%w: transition %s/%s carries %s, kernel pinned to %s", ErrIdentityMismatch, req.Stage, req.Event, req.Artifact, k.identity)
	}

	from, to, err := m.apply(req.Event)
	if err != nil {
		return Record{}, err
	}
	if !k.hasIdentity {
		k.identity = req.Artifact
		k.hasIdentity = true
	}
	rec := Record{
		Seq:      uint64(len(k.journal) + 1),
		Stage:    req.Stage,
		Event:    req.Event,
		From:     from,
		To:       to,
		Artifact: req.Artifact,
	}
	k.journal = append(k.journal, rec)
	return rec, nil
}

// State returns the current state of one substate.
func (k *Kernel) State(stage Stage) (State, bool) {
	m, ok := k.machines[stage]
	if !ok {
		return "", false
	}
	return m.state, true
}

// Journal returns a defensive copy of the applied transition journal.
func (k *Kernel) Journal() []Record {
	return append([]Record(nil), k.journal...)
}

// PinnedArtifact returns the artifact pinned by the first transition or
// Attest, if any.
func (k *Kernel) PinnedArtifact() (ArtifactID, bool) {
	return k.identity, k.hasIdentity
}
