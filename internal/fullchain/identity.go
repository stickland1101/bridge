// Package fullchain implements the S0 full-chain transition kernel: one
// event-driven kernel plus six orthogonal substate machines (Task, Attempt,
// Change, Train, Deployment, CanaryRun). It is a pure library with no
// production wiring, network or database access.
//
// The chain invariant is expressed twice: ArtifactID is a validated type and
// Identity.Validate requires the candidate SHA, merge SHA, build digest and
// canary digest to be the same canonical artifact. The kernel pins that
// artifact on the first transition and refuses any later drift.
package fullchain

import (
	"errors"
	"fmt"
)

var (
	// ErrInvalidArtifact reports a malformed artifact identity.
	ErrInvalidArtifact = errors.New("fullchain: invalid artifact identity")
	// ErrIdentityMismatch reports two observations of the same artifact that
	// disagree (candidate/merge/build/canary, or a kernel transition drift).
	ErrIdentityMismatch = errors.New("fullchain: artifact identity mismatch")
)

// ArtifactIDLen is the length of the canonical lowercase-hex artifact identity.
const ArtifactIDLen = 64

// ArtifactID is the canonical identity carried through every substate. S0 uses
// one 64-character lowercase hex value for candidate SHA, merge SHA, build
// digest and canary digest; adapters that observe a different spelling (for
// example a short git SHA) must normalize it before entering the kernel.
type ArtifactID string

// ParseArtifactID validates and returns an artifact identity.
func ParseArtifactID(s string) (ArtifactID, error) {
	a := ArtifactID(s)
	if !a.Valid() {
		return "", fmt.Errorf("%w: want %d lowercase hex characters, got %q", ErrInvalidArtifact, ArtifactIDLen, s)
	}
	return a, nil
}

// Valid reports whether a is exactly 64 lowercase hex characters.
func (a ArtifactID) Valid() bool {
	s := string(a)
	if len(s) != ArtifactIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Identity is the four-point artifact observation for one chain candidate. The
// invariant is candidate SHA == merge SHA == build digest == canary digest.
type Identity struct {
	CandidateSHA ArtifactID `json:"candidate_sha"`
	MergeSHA     ArtifactID `json:"merge_sha"`
	BuildDigest  ArtifactID `json:"build_digest"`
	CanaryDigest ArtifactID `json:"canary_digest"`
}

// Validate rejects malformed observations and any disagreement between the
// four points. It returns ErrInvalidArtifact or ErrIdentityMismatch.
func (id Identity) Validate() error {
	fields := []struct {
		name  string
		value ArtifactID
	}{
		{"candidate_sha", id.CandidateSHA},
		{"merge_sha", id.MergeSHA},
		{"build_digest", id.BuildDigest},
		{"canary_digest", id.CanaryDigest},
	}
	for _, f := range fields {
		if !f.value.Valid() {
			return fmt.Errorf("%w: %s=%q", ErrInvalidArtifact, f.name, f.value)
		}
	}
	for _, f := range fields[1:] {
		if f.value != id.CandidateSHA {
			return fmt.Errorf("%w: candidate_sha=%s %s=%s", ErrIdentityMismatch, id.CandidateSHA, f.name, f.value)
		}
	}
	return nil
}

// Canonical validates the four observations and returns their common value.
func (id Identity) Canonical() (ArtifactID, error) {
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id.CandidateSHA, nil
}
