// Package actionsrelaysteer decides whether a GitHub Actions runner may
// dial out to the relay for realtime reporting and steer commands.
//
// The canary is deliberately defer-gated: connecting is allowed only when
// the canary is explicitly enabled AND empirical defer evidence exists.
// This package is the pure decision layer; it performs no I/O and never
// handles a plaintext credential (only a cred:// reference).
package actionsrelaysteer

import "strings"

// State is the runner session state a steer command acts on.
type State string

const (
	StateRunning   State = "running"
	StatePaused    State = "paused"
	StateCancelled State = "cancelled"
	StateCompleted State = "completed"
)

// Action is a steer command sent from the relay to the runner.
type Action string

const (
	ActionPause  Action = "pause"
	ActionResume Action = "resume"
	ActionCancel Action = "cancel"
)

// Config describes one runner-to-relay outbound connection attempt.
type Config struct {
	CanaryEnabled     bool
	DeferEvidence     bool
	RelayURL          string
	RunnerID          string
	SessionID         string
	TokenRef          string
	ReportIntervalSec int
}

// Decision is the outcome of a gate check. Reasons are stable machine
// codes in deterministic order; Allowed is true iff Reasons is empty.
type Decision struct {
	Allowed bool
	Reasons []string
}

type check struct {
	reason string
	bad    bool
}

func decide(checks []check) Decision {
	var reasons []string
	for _, c := range checks {
		if c.bad {
			reasons = append(reasons, c.reason)
		}
	}
	return Decision{Allowed: len(reasons) == 0, Reasons: reasons}
}

func prefixed(s, prefix string) bool {
	return strings.HasPrefix(s, prefix) && len(s) > len(prefix)
}

// DecideConnect gates the outbound relay connection. Missing or invalid
// fields fail closed; a disabled canary or missing defer evidence defers.
func DecideConnect(c Config) Decision {
	return decide([]check{
		{"canary_disabled", !c.CanaryEnabled},
		{"defer_evidence_missing", !c.DeferEvidence},
		{"relay_url_not_wss", !prefixed(c.RelayURL, "wss://")},
		{"runner_id_missing", c.RunnerID == ""},
		{"session_id_missing", c.SessionID == ""},
		{"token_ref_not_cred", !prefixed(c.TokenRef, "cred://")},
		{"report_interval_out_of_range", c.ReportIntervalSec < 1 || c.ReportIntervalSec > 60},
	})
}

// Report is one realtime frame from runner to relay.
type Report struct {
	Seq    int64
	Kind   string
	AtUnix int64
}

var reportKinds = map[string]bool{"heartbeat": true, "progress": true, "steer_ack": true}

// JudgeReport validates a report frame against the previous sequence and
// the receiver clock. Timestamps may skew at most +30s and lag at most
// 120s; both boundaries are inclusive.
func JudgeReport(prevSeq int64, r Report, nowUnix int64) Decision {
	seqBad, seqReason := seqCheck(prevSeq, r.Seq)
	tsBad, tsReason := timestampCheck(r.AtUnix, nowUnix)
	return decide([]check{
		{seqReason, seqBad},
		{"kind_invalid", !reportKinds[r.Kind]},
		{tsReason, tsBad},
	})
}

func seqCheck(prev, seq int64) (bool, string) {
	switch {
	case seq <= 0:
		return true, "seq_not_positive"
	case seq <= prev:
		return true, "seq_not_monotonic"
	}
	return false, ""
}

func timestampCheck(at, now int64) (bool, string) {
	switch {
	case now <= 0:
		return true, "now_missing"
	case at <= 0:
		return true, "timestamp_missing"
	case at > now+30:
		return true, "timestamp_future"
	case at < now-120:
		return true, "timestamp_stale"
	}
	return false, ""
}

// Steer is one command from relay to runner.
type Steer struct {
	ID          string
	Seq         int64
	Action      Action
	ExpiresUnix int64
}

var transitions = map[[2]string]State{
	{string(StateRunning), string(ActionPause)}:  StatePaused,
	{string(StatePaused), string(ActionResume)}:  StateRunning,
	{string(StateRunning), string(ActionCancel)}: StateCancelled,
	{string(StatePaused), string(ActionCancel)}:  StateCancelled,
}

var actions = map[Action]bool{ActionPause: true, ActionResume: true, ActionCancel: true}

// ApplySteer validates and applies a steer command. On any rejection the
// original state is returned unchanged. Terminal states reject all actions.
func ApplySteer(state State, lastSeq int64, s Steer, nowUnix int64) (State, Decision) {
	seqBad, seqReason := seqCheck(lastSeq, s.Seq)
	next, transitionOK := transitions[[2]string{string(state), string(s.Action)}]
	actionReason := "transition_invalid"
	if !actions[s.Action] {
		actionReason = "action_invalid"
	}
	d := decide([]check{
		{"steer_id_missing", s.ID == ""},
		{seqReason, seqBad},
		{"steer_expired", s.ExpiresUnix <= nowUnix},
		{actionReason, !transitionOK},
	})
	if !d.Allowed {
		return state, d
	}
	return next, d
}
