// Package spawnverdict defines the wire record for one spawn verdict and a
// minimal single-writer client. It deliberately has no SQLite dependency so
// the spawn path (cmd/acp-remote) can persist verdicts through the state owner
// without linking a database driver into the process.
package spawnverdict

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Outcome is the terminal state of one spawn attempt.
const (
	// OutcomeSpawned means an external session id was observed.
	OutcomeSpawned = "spawned"
	// OutcomeFailed means the attempt ended without an external session.
	OutcomeFailed = "failed"
	// OutcomeUnknown means the attempt ended with an ambiguous result.
	OutcomeUnknown = "unknown"
)

const (
	MaxTraceLen        = 200
	MaxConversationLen = 200
	MaxDispatchLen     = 200
	MaxExternalLen     = 200
	MaxBackendLen      = 200
	MaxCandidates      = 64
	MaxFailureTypeLen  = 200
	MaxDetailLen       = 2048
	MaxDurMS           = int64(24 * 60 * 60 * 1000)
)

var (
	ErrInvalid  = errors.New("spawn verdict: invalid")
	ErrConflict = errors.New("spawn verdict: conflict")
	ErrNotFound = errors.New("spawn verdict: not found")
)

// Verdict is one spawn attempt result. It is intentionally bounded and
// metadata-only: no prompt text, credentials, or upstream error bodies.
type Verdict struct {
	// VerdictID is the idempotency key; the same id with different content is
	// a conflict. The trace path derives it from trace/wave/attempt/backend.
	VerdictID      string `json:"verdict_id"`
	TraceID        string `json:"trace_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	DispatchID     string `json:"dispatch_id,omitempty"`
	// Wave is the spawn round (1-based). A retry after all candidates failed
	// is a new wave.
	Wave int `json:"wave"`
	// Attempt is the candidate attempt within the wave (1-based).
	Attempt           int      `json:"attempt"`
	Outcome           string   `json:"outcome"`
	ExternalPresent   bool     `json:"external_present"`
	ExternalID        string   `json:"external_id,omitempty"`
	DurMS             int64    `json:"dur_ms"`
	CandidateBackends []string `json:"candidate_backends"`
	SelectedBackend   string   `json:"selected_backend,omitempty"`
	FailureType       string   `json:"failure_type,omitempty"`
	Detail            string   `json:"detail,omitempty"`
	ObservedAtMS      int64    `json:"observed_at_ms"`
}

// MakeID builds the deterministic idempotency key for one attempt. Long
// traces are shortened with a hash so the key always fits the 200-byte bound.
func MakeID(trace string, wave, attempt int) string {
	base := fmt.Sprintf("%s:%d:%d", strings.TrimSpace(trace), wave, attempt)
	if len(base) <= MaxTraceLen {
		return base
	}
	sum := sha256.Sum256([]byte(base))
	trace = strings.TrimSpace(trace)
	if len(trace) > 120 {
		trace = trace[:120]
	}
	return trace + ":" + hex.EncodeToString(sum[:8])
}

// Normalize trims scalar fields and de-duplicates candidate backend names
// while preserving their first-seen order.
func Normalize(in Verdict) Verdict {
	in.VerdictID = strings.TrimSpace(in.VerdictID)
	in.TraceID = strings.TrimSpace(in.TraceID)
	in.ConversationID = strings.TrimSpace(in.ConversationID)
	in.DispatchID = strings.TrimSpace(in.DispatchID)
	in.Outcome = strings.ToLower(strings.TrimSpace(in.Outcome))
	in.ExternalID = strings.TrimSpace(in.ExternalID)
	in.SelectedBackend = strings.TrimSpace(in.SelectedBackend)
	in.FailureType = strings.TrimSpace(in.FailureType)
	in.Detail = strings.TrimSpace(in.Detail)
	seen := map[string]bool{}
	out := make([]string, 0, len(in.CandidateBackends))
	for _, raw := range in.CandidateBackends {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	in.CandidateBackends = out
	return in
}

// Validate rejects records that would make the table lie: unknown outcomes,
// impossible durations, an absent external id marked present (or vice
// versa), a failure without a failure type, or unbounded text.
func Validate(in Verdict) error {
	v := Normalize(in)
	if v.VerdictID == "" || len(v.VerdictID) > MaxTraceLen {
		return fmt.Errorf("%w: verdict_id", ErrInvalid)
	}
	if v.TraceID == "" || len(v.TraceID) > MaxTraceLen {
		return fmt.Errorf("%w: trace_id", ErrInvalid)
	}
	if len(v.ConversationID) > MaxConversationLen || len(v.DispatchID) > MaxDispatchLen {
		return fmt.Errorf("%w: conversation_id/dispatch_id", ErrInvalid)
	}
	if v.Wave < 1 || v.Attempt < 1 {
		return fmt.Errorf("%w: wave/attempt must be >= 1", ErrInvalid)
	}
	switch v.Outcome {
	case OutcomeSpawned, OutcomeFailed, OutcomeUnknown:
	default:
		return fmt.Errorf("%w: outcome %q", ErrInvalid, v.Outcome)
	}
	if v.DurMS < 0 || v.DurMS > MaxDurMS {
		return fmt.Errorf("%w: dur_ms", ErrInvalid)
	}
	if v.ExternalPresent != (v.ExternalID != "") {
		return fmt.Errorf("%w: external_present must match external_id", ErrInvalid)
	}
	if len(v.ExternalID) > MaxExternalLen {
		return fmt.Errorf("%w: external_id", ErrInvalid)
	}
	if len(v.CandidateBackends) > MaxCandidates {
		return fmt.Errorf("%w: candidate_backends max %d", ErrInvalid, MaxCandidates)
	}
	for _, name := range v.CandidateBackends {
		if len(name) > MaxBackendLen {
			return fmt.Errorf("%w: candidate backend name too long", ErrInvalid)
		}
	}
	if len(v.SelectedBackend) > MaxBackendLen {
		return fmt.Errorf("%w: selected_backend", ErrInvalid)
	}
	if len(v.FailureType) > MaxFailureTypeLen {
		return fmt.Errorf("%w: failure_type", ErrInvalid)
	}
	if len(v.Detail) > MaxDetailLen {
		return fmt.Errorf("%w: detail", ErrInvalid)
	}
	if v.Outcome == OutcomeSpawned && !v.ExternalPresent {
		return fmt.Errorf("%w: spawned verdict needs an external id", ErrInvalid)
	}
	if v.Outcome == OutcomeSpawned && v.FailureType != "" {
		return fmt.Errorf("%w: spawned verdict cannot carry failure_type", ErrInvalid)
	}
	if v.Outcome == OutcomeFailed && v.FailureType == "" {
		return fmt.Errorf("%w: failed verdict needs failure_type", ErrInvalid)
	}
	if v.Outcome == OutcomeUnknown && v.FailureType == "" {
		return fmt.Errorf("%w: unknown verdict needs failure_type", ErrInvalid)
	}
	if v.ObservedAtMS <= 0 {
		return fmt.Errorf("%w: observed_at_ms", ErrInvalid)
	}
	return nil
}

// Same reports whether two verdicts carry identical persisted content.
func Same(a, b Verdict) bool {
	a, b = Normalize(a), Normalize(b)
	if a.VerdictID != b.VerdictID || a.TraceID != b.TraceID ||
		a.ConversationID != b.ConversationID || a.DispatchID != b.DispatchID ||
		a.Wave != b.Wave || a.Attempt != b.Attempt || a.Outcome != b.Outcome ||
		a.ExternalPresent != b.ExternalPresent || a.ExternalID != b.ExternalID ||
		a.DurMS != b.DurMS || a.SelectedBackend != b.SelectedBackend ||
		a.FailureType != b.FailureType || a.Detail != b.Detail ||
		a.ObservedAtMS != b.ObservedAtMS || len(a.CandidateBackends) != len(b.CandidateBackends) {
		return false
	}
	for i := range a.CandidateBackends {
		if a.CandidateBackends[i] != b.CandidateBackends[i] {
			return false
		}
	}
	return true
}

// CandidateSummary returns a stable comma-joined candidate list for logs.
func CandidateSummary(candidates []string) string {
	names := Normalize(Verdict{CandidateBackends: candidates}).CandidateBackends
	sort.Strings(names)
	return strings.Join(names, ",")
}
