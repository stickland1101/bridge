package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/spawnverdict"
)

// spawn verdict persistence is deliberately best-effort: a missing state
// owner, a full disk, or a schema mismatch must never fail a spawn. The
// verdict is a diagnostic row, not a gate.
const (
	spawnVerdictTimeout   = time.Second
	spawnverdictSocketEnv = "BRIDGE_DB_SOCKET"
)

func targetNames(targets []preflight.Target) []string {
	out := make([]string, 0, len(targets))
	for _, t := range targets {
		if name := strings.TrimSpace(t.Backend.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// beginSpawnWave starts a new spawn round. A round is retried as a whole when
// every candidate is in the short breaker window or a transient failure backs
// off, so each retry is a distinct wave in the verdict table.
func (r *acpRunner) beginSpawnWave() {
	if r == nil {
		return
	}
	r.spawnMu.Lock()
	r.spawnWave++
	if r.spawnWave < 1 {
		r.spawnWave = 1
	}
	if r.spawnAttemptAt.IsZero() {
		r.spawnAttemptAt = time.Now()
	}
	r.spawnMu.Unlock()
}

func (r *acpRunner) setSpawnCandidates(targets []preflight.Target) {
	if r == nil {
		return
	}
	names := targetNames(targets)
	r.spawnMu.Lock()
	r.spawnCandidates = names
	r.spawnMu.Unlock()
}

// noteSpawnExternal freezes how long it took to see an external session id.
// The verdict itself is written when the attempt ends, so a long session does
// not inflate the spawn duration.
func (r *acpRunner) noteSpawnExternal() {
	if r == nil {
		return
	}
	r.spawnMu.Lock()
	if r.spawnExternalAt.IsZero() && !r.spawnAttemptAt.IsZero() {
		r.spawnExternalAt = time.Now()
	}
	r.spawnMu.Unlock()
}

type spawnVerdictSnapshot struct {
	wave       int
	attempt    int
	candidates []string
	started    time.Time
	externalAt time.Time
	selected   string
}

func (r *acpRunner) takeSpawnVerdictSnapshot() spawnVerdictSnapshot {
	r.spawnMu.Lock()
	defer r.spawnMu.Unlock()
	r.spawnAttempt++
	snap := spawnVerdictSnapshot{
		wave:       r.spawnWave,
		attempt:    r.spawnAttempt,
		candidates: append([]string(nil), r.spawnCandidates...),
		started:    r.spawnAttemptAt,
		externalAt: r.spawnExternalAt,
		selected:   strings.TrimSpace(r.rec.Backend),
	}
	if snap.wave < 1 {
		snap.wave = 1
	}
	if snap.attempt < 1 {
		snap.attempt = 1
	}
	r.spawnAttemptAt = time.Now()
	r.spawnExternalAt = time.Time{}
	return snap
}

// recordSpawnVerdict persists one attempt outcome. Called from endAttempt, the
// single choke point every failed/successful spawn attempt already goes
// through. No socket configured (or any write error) is only logged.
func (r *acpRunner) recordSpawnVerdict(code int, failureType string) {
	if r == nil || r.cfg == nil || strings.TrimSpace(r.cfg.trace) == "" {
		return
	}
	socket := strings.TrimSpace(os.Getenv(spawnverdictSocketEnv))
	if socket == "" {
		return
	}
	// Local adapter fallback is not a remote spawn: no backend verdict.
	if strings.EqualFold(r.rec.Backend, "local") || strings.EqualFold(r.rec.Mode, "local") {
		return
	}
	snap := r.takeSpawnVerdictSnapshot()
	external := r.conversationID()
	now := time.Now()
	dur := int64(0)
	if !snap.started.IsZero() {
		end := now
		if !snap.externalAt.IsZero() && snap.externalAt.After(snap.started) {
			end = snap.externalAt
		}
		if d := end.Sub(snap.started); d > 0 {
			dur = d.Milliseconds()
		}
	}
	outcome := spawnverdict.OutcomeFailed
	failureType = strings.TrimSpace(failureType)
	if code == 0 && failureType == "" {
		if external != "" {
			outcome = spawnverdict.OutcomeSpawned
		} else {
			// Exit 0 without any external session is not proof of a spawn.
			outcome = spawnverdict.OutcomeUnknown
			failureType = "external_id_missing"
		}
	}
	if outcome != spawnverdict.OutcomeSpawned && failureType == "" {
		failureType = "unclassified_failure"
	}
	if outcome == spawnverdict.OutcomeSpawned {
		failureType = ""
	}
	v := spawnverdict.Verdict{
		VerdictID:         spawnverdict.MakeID(r.cfg.trace, snap.wave, snap.attempt),
		TraceID:           r.cfg.trace,
		ConversationID:    external,
		DispatchID:        r.dispatchIDOf(),
		Wave:              snap.wave,
		Attempt:           snap.attempt,
		Outcome:           outcome,
		ExternalPresent:   external != "",
		ExternalID:        external,
		DurMS:             dur,
		CandidateBackends: snap.candidates,
		SelectedBackend:   snap.selected,
		FailureType:       failureType,
		ObservedAtMS:      now.UnixMilli(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), spawnVerdictTimeout)
	defer cancel()
	if _, err := spawnverdict.NewClient(socket).Record(ctx, v); err != nil {
		r.logf("SPAWN-VERDICT-ERR trace=%s wave=%d attempt=%d err=%v", r.cfg.trace, snap.wave, snap.attempt, err)
		return
	}
	r.logf("SPAWN-VERDICT trace=%s wave=%d attempt=%d outcome=%s external=%t dur_ms=%d candidates=%s failure=%s",
		r.cfg.trace, snap.wave, snap.attempt, v.Outcome, v.ExternalPresent, v.DurMS,
		spawnverdict.CandidateSummary(v.CandidateBackends), v.FailureType)
}

func (r *acpRunner) dispatchIDOf() string {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	return r.dispatchID
}

// conversationID returns the codeg external_id without taking dispatchMu:
// decisionf runs on paths that already hold it.
func (r *acpRunner) conversationID() string {
	if r == nil {
		return ""
	}
	if v := r.conversationIDValue.Load(); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
