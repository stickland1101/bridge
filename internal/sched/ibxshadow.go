package sched

import (
	"fmt"
	"strings"
	"time"
)

// InstaBox scheduler-entry shadow experiment.
//
// This is observation only: a candidate is registered and its resource usage
// is metered, but no scheduling decision ever consumes the result. Applied is
// always false. The experiment has one hard exit instant; at or after it the
// evaluation must return exactly one binary conclusion (KEEP or DROP), never
// PENDING.
const (
	IBXProvider = "instabox"
	// IBXCredRef is the only credential form this path accepts. InstaBox keys
	// are referenced through the broker, never passed as plaintext.
	IBXCredRef = "cred://cloud/instabox"

	IBXConclusionPending = "PENDING"
	IBXConclusionKeep    = "KEEP"
	IBXConclusionDrop    = "DROP"
)

var ibxExitAt = time.Date(2026, time.December, 25, 18, 0, 0, 0, time.UTC)

// IBXExitAt is the fixed binary-decision deadline: 2026-12-25T18:00:00Z.
func IBXExitAt() time.Time { return ibxExitAt }

// IBXCandidate is one InstaBox candidate registered in the shadow ledger.
type IBXCandidate struct {
	CandidateID string `json:"candidate_id"`
	Provider    string `json:"provider"`
	Backend     string `json:"backend"`
	Source      string `json:"source"`
	RuntimeKind string `json:"runtime_kind"`
	LeaseID     string `json:"lease_id"`
	CredRef     string `json:"cred_ref"`
}

// NewIBXCandidate builds the deterministic shadow identity instabox/<backend>.
func NewIBXCandidate(backend, source, runtimeKind, leaseID string) IBXCandidate {
	backend = strings.TrimSpace(backend)
	return IBXCandidate{
		CandidateID: IBXProvider + "/" + backend,
		Provider:    IBXProvider,
		Backend:     backend,
		Source:      strings.TrimSpace(source),
		RuntimeKind: strings.TrimSpace(runtimeKind),
		LeaseID:     strings.TrimSpace(leaseID),
		CredRef:     IBXCredRef,
	}
}

// Validate enforces the two invariants that make the shadow safe: a real
// backend identity, and a cred:// reference instead of a raw credential.
func (c IBXCandidate) Validate() error {
	if c.Provider != IBXProvider {
		return fmt.Errorf("instabox shadow: provider %q, want %q", c.Provider, IBXProvider)
	}
	if c.Backend == "" || c.CandidateID == "" {
		return fmt.Errorf("instabox shadow: backend and candidate id are required")
	}
	if !strings.HasPrefix(c.CredRef, "cred://") {
		return fmt.Errorf("instabox shadow: credential must be a cred:// reference, not a raw key")
	}
	for name, v := range map[string]string{
		"candidate_id": c.CandidateID, "backend": c.Backend,
		"source": c.Source, "runtime_kind": c.RuntimeKind, "lease_id": c.LeaseID,
	} {
		if strings.ContainsAny(v, "\x00\n\r") {
			return fmt.Errorf("instabox shadow: %s contains a control character", name)
		}
	}
	return nil
}

// IBXUsage is one metered sample for a registered candidate. It is a resource
// frame, not an action: Decision is a label for later review.
type IBXUsage struct {
	CandidateID     string    `json:"candidate_id"`
	ObservedAt      time.Time `json:"observed_at"`
	Sessions        int       `json:"sessions"`
	MaxSessions     int       `json:"max_sessions"`
	CPUCores        float64   `json:"cpu_cores"`
	MemTotalMB      int64     `json:"mem_total_mb"`
	MemAvailMB      int64     `json:"mem_avail_mb"`
	Load1           float64   `json:"load1"`
	LeaseRemainingS int64     `json:"lease_remaining_s"`
	Decision        string    `json:"decision"`
}

// Validate rejects samples that would make the ledger meaningless.
func (u IBXUsage) Validate() error {
	if u.CandidateID == "" {
		return fmt.Errorf("instabox shadow usage: candidate id is required")
	}
	if u.ObservedAt.IsZero() {
		return fmt.Errorf("instabox shadow usage: observed_at is required")
	}
	if u.Sessions < 0 || u.MaxSessions < 0 {
		return fmt.Errorf("instabox shadow usage: sessions must be >= 0")
	}
	if u.CPUCores < 0 || u.MemTotalMB < 0 || u.MemAvailMB < 0 || u.Load1 < 0 {
		return fmt.Errorf("instabox shadow usage: resource counters must be >= 0")
	}
	if u.LeaseRemainingS < -1 {
		return fmt.Errorf("instabox shadow usage: lease_remaining_s must be >= -1")
	}
	return nil
}

// IBXDecision is the review output. Applied is always false; Binary is false
// only while now < IBXExitAt.
type IBXDecision struct {
	CandidateID   string `json:"candidate_id"`
	Binary        bool   `json:"binary"`
	Conclusion    string `json:"conclusion"`
	Applied       bool   `json:"applied"`
	Samples       int    `json:"samples"`
	ExitAtMS      int64  `json:"exit_at_ms"`
	EvaluatedAtMS int64  `json:"evaluated_at_ms"`
	Reason        string `json:"reason"`
}

// EvaluateIBXShadow is the exit rule. Before the deadline it returns PENDING
// with Binary=false. At/after the deadline it returns exactly KEEP or DROP:
// KEEP requires at least one metered sample with an observed session; lacking
// any usage evidence is a DROP, never an inferred success.
func EvaluateIBXShadow(c IBXCandidate, samples []IBXUsage, now time.Time) IBXDecision {
	d := IBXDecision{
		CandidateID:   c.CandidateID,
		Conclusion:    IBXConclusionPending,
		Applied:       false,
		Samples:       len(samples),
		ExitAtMS:      IBXExitAt().UnixMilli(),
		EvaluatedAtMS: now.UnixMilli(),
	}
	if now.Before(IBXExitAt()) {
		d.Reason = "exit_at_not_reached"
		return d
	}
	d.Binary = true
	used := 0
	for _, s := range samples {
		if s.CandidateID != "" && s.CandidateID != c.CandidateID {
			continue
		}
		if s.Sessions > 0 {
			used++
		}
	}
	switch {
	case len(samples) == 0:
		d.Conclusion = IBXConclusionDrop
		d.Reason = "no_usage_samples"
	case used == 0:
		d.Conclusion = IBXConclusionDrop
		d.Reason = "no_session_observed"
	default:
		d.Conclusion = IBXConclusionKeep
		d.Reason = fmt.Sprintf("sessions_observed=%d samples=%d", used, len(samples))
	}
	return d
}

// IsInstaBox reports whether a scheduler candidate belongs to the InstaBox
// provider. It checks the three fields that can carry the identity depending
// on which layer (backends.json, executor frame, execmodel source) filled it.
func (c Candidate) IsInstaBox() bool {
	for _, v := range []string{c.Provider, c.RuntimeKind, c.Kind} {
		if strings.EqualFold(strings.TrimSpace(v), IBXProvider) {
			return true
		}
	}
	return false
}

// IBXShadowFromCandidate maps a scheduler candidate to a shadow registration
// and usage sample. It is pure: the candidate is never mutated, so enabling
// the shadow cannot change dispatch. ok=false for non-InstaBox candidates.
func IBXShadowFromCandidate(c Candidate, now time.Time) (IBXCandidate, IBXUsage, bool) {
	if !c.IsInstaBox() {
		return IBXCandidate{}, IBXUsage{}, false
	}
	cand := NewIBXCandidate(c.Name, c.Provider, c.RuntimeKind, "")
	remaining := int64(-1)
	if c.LeaseExpiresAt > 0 {
		remaining = c.LeaseExpiresAt - now.Unix()
	}
	usage := IBXUsage{
		CandidateID:     cand.CandidateID,
		ObservedAt:      now,
		Sessions:        int(c.Sessions),
		MaxSessions:     c.MaxSessions,
		CPUCores:        float64(c.CPU),
		MemTotalMB:      c.MemTotalMB,
		MemAvailMB:      c.MemAvailMB,
		Load1:           c.Load1,
		LeaseRemainingS: remaining,
		Decision:        "shadow_observe",
	}
	return cand, usage, true
}
