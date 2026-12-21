package mode

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// DefaultSettle is how long to wait after a set_mode call before re-reading the
// snapshot. ACP set_mode returns 200 with a null result even when the mode id is
// invalid, so the write must be observed in a fresh snapshot rather than trusted
// from the call's return value.
const DefaultSettle = 3 * time.Second

// Verifier reconciles an agent's permission mode against a live session
// snapshot. The set and read operations are injected so the reconciliation logic
// can be tested with fake snapshots (no real codeg connection).
type Verifier struct {
	// Agent is the agent name (canonical or alias) to verify.
	Agent string
	// SetMode performs the ACP set_mode request. A nil return means only that the
	// request did not fail at the transport/protocol layer: a 200 with a null
	// result is NOT success. It must not be called for SetNone / SetCLIFlag
	// agents.
	SetMode func(ctx context.Context, modeID string) error
	// ReadSnapshot returns the current session snapshot.
	ReadSnapshot func(ctx context.Context) (Snapshot, error)
	// Settle is the delay before re-reading the snapshot. Zero disables waiting
	// (tests set this to 0).
	Settle time.Duration
	// Sleep defaults to time.Sleep in NewVerifier; tests inject a no-op or
	// recorder.
	Sleep func(time.Duration)
}

// NewVerifier returns a Verifier with production defaults (DefaultSettle and
// time.Sleep).
func NewVerifier(agent string, set func(context.Context, string) error, read func(context.Context) (Snapshot, error)) *Verifier {
	return &Verifier{Agent: agent, SetMode: set, ReadSnapshot: read, Settle: DefaultSettle, Sleep: time.Sleep}
}

// MismatchError reports that the mode observed in the snapshot after the set did
// not match the expected one. This is the failure the ACP "200/null" false
// success produces, and it must never pass silently.
type MismatchError struct {
	Agent     string
	Expected  string
	Actual    string
	Available []Mode
}

func (e *MismatchError) Error() string {
	names := make([]string, 0, len(e.Available))
	for _, m := range e.Available {
		if m.Name != "" {
			names = append(names, m.ID+"("+m.Name+")")
		} else {
			names = append(names, m.ID)
		}
	}
	return fmt.Sprintf("mode 核对失败: agent=%q 期望 mode=%q 实际读到 mode=%q (available=[%s])",
		e.Agent, e.Expected, e.Actual, strings.Join(names, ", "))
}

// Ensure makes the session's permission mode match the agent's spec and verifies
// it by re-reading the snapshot. It returns:
//   - nil when the agent needs no runtime set (SetNone, e.g. pi) or is configured
//     via a launch flag (SetCLIFlag, e.g. CodeBuddy), or when the expected mode is
//     observed after the set;
//   - a *MismatchError when the expected mode is not observed, including the case
//     where set_mode returned 200 but did not take effect;
//   - another error when the set or snapshot read failed, or for an unknown agent
//     whose snapshot exposes no bypass mode.
func (v *Verifier) Ensure(ctx context.Context) error {
	spec, known := Lookup(v.Agent)

	expected := spec.ModeID
	method := spec.SetMethod

	if !known {
		// Unknown agent: never guess a mode id. Read the snapshot and pick the
		// mode whose name contains "Bypass".
		if v.ReadSnapshot == nil {
			return fmt.Errorf("mode: agent %q 未知且未提供 ReadSnapshot，无法推断 bypass mode", v.Agent)
		}
		snap, err := v.ReadSnapshot(ctx)
		if err != nil {
			return fmt.Errorf("mode: agent %q 未知，读取快照失败: %w", v.Agent, err)
		}
		expected = snap.BypassID()
		if expected == "" {
			return fmt.Errorf("mode: agent %q 未知，快照 available_modes 中没有 name 含 Bypass 的项（available=%v）", v.Agent, snap.AvailableModes)
		}
		method = SetACP
	}

	switch method {
	case SetNone, SetCLIFlag:
		// Nothing to set at runtime. pi has no bypass mode; CodeBuddy's mode is a
		// launch flag. Do not call set_mode.
		return nil
	case SetACP:
		// Fall through to set + verify.
	default:
		return fmt.Errorf("mode: agent %q 的 SetMethod %q 未知", v.Agent, method)
	}

	if v.SetMode == nil {
		return fmt.Errorf("mode: agent %q 需要设置 mode，但未提供 SetMode", v.Agent)
	}
	if v.ReadSnapshot == nil {
		return fmt.Errorf("mode: agent %q 需要核对快照，但未提供 ReadSnapshot", v.Agent)
	}

	// A nil error here is not success: ACP returns 200/null for bad ids too.
	if err := v.SetMode(ctx, expected); err != nil {
		return fmt.Errorf("mode: agent %q 设置 mode=%q 传输/协议失败: %w", v.Agent, expected, err)
	}

	// Wait, then re-read the snapshot. This is the only accepted proof.
	if v.Sleep != nil {
		v.Sleep(v.Settle)
	}

	snap, err := v.ReadSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("mode: agent %q 设置 mode=%q 后读取快照失败: %w", v.Agent, expected, err)
	}
	if snap.CurrentModeID != expected {
		return &MismatchError{Agent: v.Agent, Expected: expected, Actual: snap.CurrentModeID, Available: snap.AvailableModes}
	}
	return nil
}
