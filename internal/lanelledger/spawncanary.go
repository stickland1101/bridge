package lanelledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Canonical spawn-canary outcomes. A cancelled lane is split by whether an
// external id was ever established; both classes are breaks, but they are
// different failure shapes and must stay separately countable.
const (
	SpawnOutcomeSuccess          = "success"
	SpawnOutcomeCancelledNoExt   = "cancelled_no_ext"
	SpawnOutcomeCancelledWithExt = "cancelled_with_ext"
	SpawnOutcomeNoExternal       = "no_external"
	SpawnOutcomePending          = "pending"
)

const (
	SpawnCanaryVerdictPass    = "pass"
	SpawnCanaryVerdictHold    = "hold"
	SpawnCanaryVerdictFail    = "fail"
	SpawnCanaryVerdictUnknown = "unknown"

	SpawnCanarySource        = "bridge.db:lanes"
	DefaultSpawnCanaryWindow = 20
)

// SpawnCanaryOptions anchors the recomputable window. SinceMS is the deployment
// (or canary start) timestamp: lanes spawned before it are not evidence for the
// post-deploy gate. Window is the required consecutive-success count.
type SpawnCanaryOptions struct {
	SinceMS int64 `json:"since_ms,omitempty"`
	Window  int   `json:"window"`
}

// SpawnCanaryRow is one spawn route in spawn order. TerminalAtMS is shown for
// audit only; ordering never uses it.
type SpawnCanaryRow struct {
	LaneID       string `json:"lane_id"`
	Outcome      string `json:"outcome"`
	State        string `json:"state"`
	ExternalID   string `json:"external_id,omitempty"`
	SpawnAtMS    int64  `json:"spawn_at_ms,omitempty"`
	TerminalAtMS int64  `json:"terminal_at_ms,omitempty"`
	FailureClass string `json:"failure_class,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

// SpawnCanary is the single-source read model for the post-deploy
// "N consecutive spawns, zero cancelled" gate. Streak counts consecutive
// successes in terminal spawn order; pending newest routes still block a pass
// because they have not been judged yet.
type SpawnCanary struct {
	Source       string           `json:"source"`
	SinceMS      int64            `json:"since_ms,omitempty"`
	Window       int              `json:"window"`
	Verdict      string           `json:"verdict"`
	Pass         bool             `json:"pass"`
	Streak       int              `json:"streak"`
	Remaining    int              `json:"remaining"`
	Pending      int              `json:"pending_in_window"`
	Counts       map[string]int   `json:"counts"`
	WindowCounts map[string]int   `json:"window_counts"`
	Rows         []SpawnCanaryRow `json:"rows"`
	Blocker      *SpawnCanaryRow  `json:"blocker,omitempty"`
	Reason       string           `json:"reason,omitempty"`
}

func normalizeSpawnCanaryOptions(opts SpawnCanaryOptions) SpawnCanaryOptions {
	if opts.Window <= 0 {
		opts.Window = DefaultSpawnCanaryWindow
	}
	return opts
}

// UnknownSpawnCanary is the explicit no-data shape. Consumers must never
// render a missing source as zero or PASS.
func UnknownSpawnCanary(reason string, opts SpawnCanaryOptions) SpawnCanary {
	out := emptySpawnCanary(opts)
	out.Verdict = SpawnCanaryVerdictUnknown
	out.Reason = reason
	return out
}

func emptySpawnCanary(opts SpawnCanaryOptions) SpawnCanary {
	opts = normalizeSpawnCanaryOptions(opts)
	return SpawnCanary{
		Source: SpawnCanarySource, SinceMS: opts.SinceMS, Window: opts.Window,
		Verdict: SpawnCanaryVerdictHold, Counts: map[string]int{}, WindowCounts: map[string]int{}, Rows: []SpawnCanaryRow{},
	}
}

// classifySpawnCanaryLane is the only place that decides success vs cancelled
// classes. It reads the lane row (the unified DB truth), never logs or inbox
// summaries.
func classifySpawnCanaryLane(l Lane) SpawnCanaryRow {
	state := CanonicalState(l.State)
	r := SpawnCanaryRow{
		LaneID:       l.LaneID,
		State:        state,
		ExternalID:   strings.TrimSpace(l.ExternalID),
		SpawnAtMS:    firstPositive(l.DispatchedAt, l.QueuedAt, l.CreatedAt),
		TerminalAtMS: firstPositive(l.FinishedAt, l.SettledAt, l.UpdatedAt, l.CreatedAt),
		FailureClass: l.FailureClass,
		LastError:    truncate(l.LastError, 240),
	}
	switch {
	case !isTerminalLaneState(state):
		r.Outcome = SpawnOutcomePending
	case state == StateAbandoned:
		if r.ExternalID == "" {
			r.Outcome = SpawnOutcomeCancelledNoExt
		} else {
			r.Outcome = SpawnOutcomeCancelledWithExt
		}
	case r.ExternalID == "":
		r.Outcome = SpawnOutcomeNoExternal
	default:
		r.Outcome = SpawnOutcomeSuccess
	}
	return r
}

// ComputeSpawnCanary is pure and deterministic: same lanes + options produce
// the same verdict. Rows are ordered by spawn time (desc), then lane id.
func ComputeSpawnCanary(lanes []Lane, opts SpawnCanaryOptions) SpawnCanary {
	opts = normalizeSpawnCanaryOptions(opts)
	out := emptySpawnCanary(opts)
	rows := make([]SpawnCanaryRow, 0, len(lanes))
	for _, lane := range lanes {
		row := classifySpawnCanaryLane(lane)
		if opts.SinceMS > 0 && row.SpawnAtMS < opts.SinceMS {
			continue
		}
		out.Counts[row.Outcome]++
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].SpawnAtMS != rows[j].SpawnAtMS {
			return rows[i].SpawnAtMS > rows[j].SpawnAtMS
		}
		return rows[i].LaneID < rows[j].LaneID
	})
	if len(rows) == 0 {
		out.Remaining = opts.Window
		if opts.SinceMS > 0 {
			out.Reason = "no spawn routes at or after since_ms"
		} else {
			out.Reason = "no spawn routes in lanes"
		}
		return out
	}
	windowRows := rows
	if len(windowRows) > opts.Window {
		windowRows = windowRows[:opts.Window]
	}
	out.Rows = windowRows
	for _, row := range windowRows {
		out.WindowCounts[row.Outcome]++
	}

	var pendingInWindow int
	var hardBreak *SpawnCanaryRow
	for i := range windowRows {
		switch windowRows[i].Outcome {
		case SpawnOutcomePending:
			pendingInWindow++
			if hardBreak == nil && out.Blocker == nil {
				r := windowRows[i]
				out.Blocker = &r
			}
		case SpawnOutcomeSuccess:
		default:
			if hardBreak == nil {
				r := windowRows[i]
				hardBreak = &r
			}
		}
	}
	out.Pending = pendingInWindow

	// Streak considers terminal routes only; pending rows are neither success
	// nor failure, but they still block a pass (see below).
	for _, row := range rows {
		if row.Outcome == SpawnOutcomePending {
			continue
		}
		if row.Outcome != SpawnOutcomeSuccess {
			break
		}
		out.Streak++
	}
	if out.Streak > opts.Window {
		out.Streak = opts.Window
	}
	out.Remaining = opts.Window - out.Streak
	if out.Remaining < 0 {
		out.Remaining = 0
	}

	switch {
	case hardBreak != nil:
		out.Verdict = SpawnCanaryVerdictFail
		out.Blocker = hardBreak
		out.Reason = fmt.Sprintf("spawn canary broken at %s: %s (streak=%d/%d)",
			hardBreak.LaneID, hardBreak.Outcome, out.Streak, opts.Window)
	case pendingInWindow > 0:
		out.Verdict = SpawnCanaryVerdictHold
		out.Reason = fmt.Sprintf("%d pending route(s) in newest window; not judged yet", pendingInWindow)
	case out.Streak >= opts.Window:
		out.Verdict = SpawnCanaryVerdictPass
		out.Pass = true
		out.Blocker = nil
		out.Reason = fmt.Sprintf("%d/%d consecutive spawns without cancellation", out.Streak, opts.Window)
	default:
		out.Verdict = SpawnCanaryVerdictHold
		out.Reason = fmt.Sprintf("consecutive successes %d/%d (need %d more)", out.Streak, opts.Window, out.Remaining)
	}
	return out
}

// SpawnCanary reads the same unified lanes table as dash/keeper. The query is
// unbounded by an arbitrary limit: the window is applied after ordering, and
// SinceMS normally narrows the scan to the deployment window.
func (l *Ledger) SpawnCanary(ctx context.Context, opts SpawnCanaryOptions) (SpawnCanary, error) {
	opts = normalizeSpawnCanaryOptions(opts)
	q := `SELECT ` + laneCols + ` FROM lanes`
	args := []any{}
	if opts.SinceMS > 0 {
		q += ` WHERE COALESCE(NULLIF(dispatched_at,0), NULLIF(queued_at,0), created_at) >= ?`
		args = append(args, opts.SinceMS)
	}
	q += ` ORDER BY COALESCE(NULLIF(dispatched_at,0), NULLIF(queued_at,0), created_at) DESC, lane_id ASC`
	rows, err := l.store.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		return SpawnCanary{}, fmt.Errorf("lanelledger: spawn canary lanes: %w", err)
	}
	defer rows.Close()
	lanes := make([]Lane, 0)
	for rows.Next() {
		lane, err := scanLane(rows)
		if err != nil {
			return SpawnCanary{}, fmt.Errorf("lanelledger: spawn canary scan: %w", err)
		}
		lanes = append(lanes, lane)
	}
	if err := rows.Err(); err != nil {
		return SpawnCanary{}, fmt.Errorf("lanelledger: spawn canary iterate: %w", err)
	}
	return ComputeSpawnCanary(lanes, opts), nil
}

// ReadSpawnCanary opens the unified DB read-only and computes the counter.
// A missing DB is explicit UNKNOWN (not a fabricated zero/pass), matching the
// dash/keeper no-data convention.
func ReadSpawnCanary(ctx context.Context, dbPath string, opts SpawnCanaryOptions) (SpawnCanary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	l, err := Open(ctx, Options{Path: dbPath, Role: "spawn-canary", ReadOnly: true})
	if errors.Is(err, ErrNoDB) {
		return UnknownSpawnCanary("database not found", opts), nil
	}
	if err != nil {
		// Old/partial DBs (no schema_migrations or no lanes yet) are explicit
		// UNKNOWN, matching supply/dash no-data. A real I/O error stays an error.
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return UnknownSpawnCanary("database schema has no lane tables yet", opts), nil
		}
		return SpawnCanary{}, err
	}
	defer l.Close()
	return l.SpawnCanary(ctx, opts)
}
