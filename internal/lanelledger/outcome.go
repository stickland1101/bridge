package lanelledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Terminal outcome classes. They are deliberately a closed set: the gate
// records one of these for every inspected lane, and "unknown" is never a
// pass. A remote probe that fails is recorded as unpushed (not verified) with
// the probe error in evidence, so a later low-frequency recheck can promote it.
const (
	OutcomeSettledVerified  = "settled_verified"
	OutcomeUnpushed         = "unpushed"
	OutcomeSilentDegenerate = "silent_degenerate"
	OutcomeZombie           = "zombie"
	OutcomeCancelled        = "cancelled"
)

// Outcome modes. Shadow only records; it never settles a lane, requeues a
// ticket or rewrites lane/queue rows. Active is reserved for the exit
// conditions below and is not enabled by this gate.
const (
	OutcomeModeShadow = "shadow"
	OutcomeModeActive = "active"
)

// Remote proof states for one task branch.
const (
	OutcomeRemoteUnchecked = "unchecked"
	OutcomeRemoteExists    = "exists"
	OutcomeRemoteAbsent    = "absent"
	OutcomeRemoteMerged    = "merged"
	OutcomeRemoteExempt    = "exempt"
	OutcomeRemoteError     = "error"
)

// OutcomeShadowExitConditions is the written shadow exit gate. Shadow records
// only; promotion to active needs all of these, reviewed on real data:
//   - at least 7 days of shadow rows and no PASS_TO_PASS lane classified
//     unpushed/silent_degenerate/zombie without a matching manual audit;
//   - every settled_verified row has a remote head that is equal to, or an
//     ancestor of, the recorded lane head (or an explicit report exemption);
//   - unpushed/silent_degenerate/zombie counts reconcile with the keeper's
//     zombie list and the lane inbox done/blocked events;
//   - the cache TTL keeps ls-remote traffic bounded (one explicit refspec per
//     uncached lane, no full-ref listing);
//   - activation is a separate reviewed change that wires re-dispatch/settle;
//     this gate itself stays accounting-only.
const OutcomeShadowExitConditions = `shadow->active: 7d shadow rows, zero unexplained PASS_TO_PASS misclassification, remote-head/ancestor checks reconciled, unpushed/silent/zombie counts reconciled with keeper+inbox, bounded single-refspec ls-remote, separate reviewed activation change`

// Outcome is one row of lane_outcomes. It is accounting evidence, not a lane
// state: writing it never mutates the lanes or lane_queue tables.
type Outcome struct {
	LaneID      string         `json:"lane_id"`
	Outcome     string         `json:"outcome"`
	Model       string         `json:"model,omitempty"`
	Branch      string         `json:"branch,omitempty"`
	RemoteHead  string         `json:"remote_head,omitempty"`
	RemoteState string         `json:"remote_state,omitempty"`
	Mode        string         `json:"mode"`
	Evidence    map[string]any `json:"evidence,omitempty"`
	CheckedAt   int64          `json:"checked_at"`
	CreatedAt   int64          `json:"created_at"`
	UpdatedAt   int64          `json:"updated_at"`
}

// OutcomeRemoteEvidence is the cached, single-refspec remote proof.
type OutcomeRemoteEvidence struct {
	State     string `json:"state"`
	Head      string `json:"head,omitempty"`
	Detail    string `json:"detail,omitempty"`
	CheckedAt int64  `json:"checked_at"`
	Cached    bool   `json:"cached,omitempty"`
}

// OutcomeOptions controls one outcome pass.
type OutcomeOptions struct {
	Now          time.Time
	CacheTTL     time.Duration
	GitTimeout   time.Duration
	StallAfter   time.Duration
	ReportExempt bool
	Mode         string
	SkipRemote   bool
}

func outcomeMode(mode string) string {
	if strings.TrimSpace(strings.ToLower(mode)) == OutcomeModeActive {
		return OutcomeModeActive
	}
	return OutcomeModeShadow
}

// ClassifyOutcome is the pure classification step. Precedence is intentional:
// an explicit cancellation wins, then a stalled tool tail (zombie), then a
// completed-but-empty turn (silent), and only then push verification. The
// silent rule is model-agnostic: end_turn with <100 runes after the last tool,
// or no marker, is degenerate for every model.
func ClassifyOutcome(lane Lane, a TranscriptAnalysis, remote OutcomeRemoteEvidence, opts OutcomeOptions) Outcome {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	stall := opts.StallAfter
	if stall <= 0 {
		stall = DefaultStallAfter
	}
	out := Outcome{
		LaneID:      lane.LaneID,
		Model:       lane.Model,
		Branch:      strings.TrimSpace(lane.Branch),
		RemoteHead:  remote.Head,
		RemoteState: remote.State,
		Mode:        outcomeMode(opts.Mode),
	}
	ev := map[string]any{
		"mode":              out.Mode,
		"shadow":            out.Mode == OutcomeModeShadow,
		"remote_state":      remote.State,
		"remote_detail":     remote.Detail,
		"remote_cached":     remote.Cached,
		"remote_checked_at": remote.CheckedAt,
	}
	if h := strings.TrimSpace(lane.Head); h != "" {
		ev["lane_head"] = h
	}
	out.Evidence = ev
	classify := func(class, reason string) Outcome {
		out.Outcome = class
		ev["reason"] = reason
		return out
	}

	if CanonicalState(lane.State) == StateAbandoned {
		return classify(OutcomeCancelled, "lane_abandoned")
	}

	lastActivity := lane.UpdatedAt
	for _, ts := range []int64{lane.LastProgressAt, lane.HeartbeatAt, lane.DispatchedAt} {
		if ts > lastActivity {
			lastActivity = ts
		}
	}
	stale := lastActivity > 0 && now.Sub(time.UnixMilli(lastActivity)) >= stall
	toolTail := isToolKind(a.LastKind) || (a.HasTool && !a.CompletedTurn && !strings.EqualFold(a.LastKind, "turn_end"))
	if toolTail && (stale || CanonicalState(lane.State) == StateStalled) {
		ev["last_activity_at"] = lastActivity
		ev["stale_ms"] = now.UnixMilli() - lastActivity
		ev["last_kind"] = a.LastKind
		ev["last_tool_kind"] = a.LastToolKind
		ev["stall_after_ms"] = stall.Milliseconds()
		if stale {
			return classify(OutcomeZombie, "tool_tail_stalled")
		}
		return classify(OutcomeZombie, "tool_tail_in_stalled_state")
	}

	if a.Exists {
		// A terminal lane with no marker at all is as suspicious as a lane
		// whose expected marker never appeared; running lanes are only judged
		// on the closing text so an in-flight lane is not mislabeled.
		terminal := false
		switch CanonicalState(lane.State) {
		case StateSettled, StateMerged, StateDeployed, StateAbandoned:
			terminal = true
		}
		markerMissing := !a.MarkerFound && (strings.TrimSpace(lane.Marker) != "" || terminal)
		shortText := a.TextAfterTool < 100
		if a.ToolCalls == 0 {
			shortText = a.TotalText < 100
		}
		lengthStop := strings.EqualFold(strings.TrimSpace(a.LastStop), "length") || strings.EqualFold(strings.TrimSpace(a.LastStop), "max_tokens")
		if a.CompletedTurn && (markerMissing || shortText) {
			ev["text_after_tool"] = a.TextAfterTool
			ev["total_text"] = a.TotalText
			ev["tool_calls"] = a.ToolCalls
			ev["marker_missing"] = markerMissing
			ev["last_stop"] = a.LastStop
			if markerMissing && shortText {
				return classify(OutcomeSilentDegenerate, "empty_end_turn_no_marker")
			}
			if markerMissing {
				return classify(OutcomeSilentDegenerate, "end_turn_no_marker")
			}
			return classify(OutcomeSilentDegenerate, "empty_end_turn_short_text")
		}
		if lengthStop {
			ev["last_stop"] = a.LastStop
			return classify(OutcomeSilentDegenerate, "length_stop")
		}
		if a.RepeatedToolLoop && !a.CompletedTurn {
			return classify(OutcomeSilentDegenerate, "repeated_tool_loop")
		}
	}

	switch remote.State {
	case OutcomeRemoteExempt:
		ev["verified"] = true
		return classify(OutcomeSettledVerified, "explicit_report_exemption")
	case OutcomeRemoteMerged:
		ev["verified"] = true
		return classify(OutcomeSettledVerified, "head_merged_ancestor")
	case OutcomeRemoteExists:
		head := strings.TrimSpace(lane.Head)
		if head == "" || remote.Head == "" || strings.EqualFold(head, remote.Head) || remote.Detail == "ancestor" {
			ev["verified"] = true
			return classify(OutcomeSettledVerified, "remote_head_verified")
		}
		ev["lane_head"] = head
		return classify(OutcomeUnpushed, "remote_head_mismatch")
	case OutcomeRemoteAbsent:
		return classify(OutcomeUnpushed, "remote_head_missing")
	case OutcomeRemoteError:
		ev["remote_error"] = remote.Detail
		return classify(OutcomeUnpushed, "remote_check_error")
	default:
		if out.Branch == "" {
			return classify(OutcomeUnpushed, "branch_missing")
		}
		return classify(OutcomeUnpushed, "remote_not_checked")
	}
}

// VerifyOutcomeRemote checks exactly one branch ref with ls-remote. When the
// branch is absent it makes one more single-ref query for beta and tries to
// prove the lane head is already an ancestor. No full ref listing and no
// fetch/unshallow are used.
func VerifyOutcomeRemote(ctx context.Context, lane Lane, opts OutcomeOptions) OutcomeRemoteEvidence {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	res := OutcomeRemoteEvidence{State: OutcomeRemoteUnchecked, CheckedAt: now.UnixMilli()}
	branch := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lane.Branch), "refs/heads/"))
	if branch == "" {
		res.State, res.Detail = OutcomeRemoteAbsent, "branch_missing"
		return res
	}
	if opts.ReportExempt || evidenceBool(lane.Evidence, "report_exempt") {
		res.State, res.Detail = OutcomeRemoteExempt, "explicit_report_exemption"
		return res
	}
	head, err := remoteHead(ctx, lane, branch, opts.GitTimeout)
	if err != nil {
		res.State, res.Detail = OutcomeRemoteError, clipText(err.Error(), 200)
		return res
	}
	if head != "" {
		res.State, res.Head = OutcomeRemoteExists, head
		res.Detail = "head_match"
		laneHead := strings.TrimSpace(lane.Head)
		if laneHead != "" && !strings.EqualFold(laneHead, head) {
			if ancestorOf(ctx, lane, laneHead, head, opts.GitTimeout) {
				res.Detail = "ancestor"
			} else {
				res.Detail = "head_mismatch"
			}
		}
		return res
	}
	res.State, res.Detail = OutcomeRemoteAbsent, "remote_head_missing"
	if strings.TrimSpace(lane.Head) != "" {
		beta, berr := remoteHead(ctx, lane, "beta", opts.GitTimeout)
		if berr == nil && beta != "" && ancestorOf(ctx, lane, lane.Head, beta, opts.GitTimeout) {
			res.State, res.Head, res.Detail = OutcomeRemoteMerged, beta, "ancestor_of_beta"
		}
	}
	return res
}

// ancestorOf proves old is an ancestor of new using objects already present
// in the lane folder. It never fetches: an unprovable ancestry stays unproven
// and the outcome remains unpushed (unknown is not a pass).
func ancestorOf(ctx context.Context, lane Lane, old, new string, timeout time.Duration) bool {
	old, new = strings.TrimSpace(old), strings.TrimSpace(new)
	folder := strings.TrimSpace(lane.Folder)
	if old == "" || new == "" || folder == "" {
		return false
	}
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		return false
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := exec.CommandContext(cctx, "git", "-C", folder, "cat-file", "-e", new+"^{commit}").Run(); err != nil {
		return false
	}
	return exec.CommandContext(cctx, "git", "-C", folder, "merge-base", "--is-ancestor", old, new).Run() == nil
}

// RecordOutcome classifies one lane and records it in lane_outcomes. It never
// mutates the lane or queue. Remote proof is cached by branch+checked_at for
// CacheTTL (default 10m) so a repeated pass does not repeat ls-remote.
func (l *Ledger) RecordOutcome(ctx context.Context, laneID string, opts OutcomeOptions) (Outcome, error) {
	return l.recordOutcome(ctx, laneID, "", opts)
}

// RecordOutcomeWithState is RecordOutcome with an in-memory state override
// for classification only. It never mutates the lanes or lane_queue tables;
// watchdog dead-reclaim uses it to classify a connection-dead lane as zombie
// while preserving 7512's single outcome taxonomy and cache behavior.
func (l *Ledger) RecordOutcomeWithState(ctx context.Context, laneID, stateOverride string, opts OutcomeOptions) (Outcome, error) {
	return l.recordOutcome(ctx, laneID, stateOverride, opts)
}

func (l *Ledger) recordOutcome(ctx context.Context, laneID, stateOverride string, opts OutcomeOptions) (Outcome, error) {
	lane, err := l.Get(ctx, laneID)
	if err != nil {
		return Outcome{}, err
	}
	if canonical := CanonicalState(stateOverride); canonical != "" {
		lane.State = canonical
	}
	now := opts.Now
	if now.IsZero() {
		now = l.statNow()
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	remote := OutcomeRemoteEvidence{State: OutcomeRemoteUnchecked}
	if !opts.SkipRemote {
		if prev, ok, perr := l.GetOutcome(ctx, laneID); perr == nil && ok &&
			prev.Branch == strings.TrimSpace(lane.Branch) && prev.RemoteState != "" &&
			evidenceString(prev.Evidence, "lane_head") == strings.TrimSpace(lane.Head) &&
			prev.CheckedAt > 0 && now.UnixMilli()-prev.CheckedAt < ttl.Milliseconds() {
			remote = OutcomeRemoteEvidence{
				State: prev.RemoteState, Head: prev.RemoteHead,
				Detail: "cached", CheckedAt: prev.CheckedAt, Cached: true,
			}
		} else {
			remote = VerifyOutcomeRemote(ctx, lane, opts)
		}
	}
	analysis, err := AnalyzeTranscript(lane.TranscriptPath, lane.Marker)
	if err != nil {
		return Outcome{}, err
	}
	out := ClassifyOutcome(lane, analysis, remote, opts)
	// A cached proof keeps its original check time: refreshing it on every
	// pass would extend the cache forever and defeat the TTL.
	if remote.Cached && remote.CheckedAt > 0 {
		out.CheckedAt = remote.CheckedAt
	} else {
		out.CheckedAt = now.UnixMilli()
	}
	out.UpdatedAt = now.UnixMilli()
	if err := l.SaveOutcome(ctx, out); err != nil {
		return Outcome{}, err
	}
	return out, nil
}

const outcomeCols = `lane_id,outcome,model,branch,remote_head,remote_state,mode,evidence_json,checked_at,created_at,updated_at`

func scanOutcome(sc interface{ Scan(...any) error }) (Outcome, error) {
	var o Outcome
	var ev string
	err := sc.Scan(&o.LaneID, &o.Outcome, &o.Model, &o.Branch, &o.RemoteHead, &o.RemoteState,
		&o.Mode, &ev, &o.CheckedAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return Outcome{}, err
	}
	o.Evidence = unmarshalMap(ev)
	return o, nil
}

// GetOutcome returns the latest outcome row for a lane. A read-only legacy DB
// without the table is an empty result, not a crash.
func (l *Ledger) GetOutcome(ctx context.Context, laneID string) (Outcome, bool, error) {
	row := l.store.SQL().QueryRowContext(ctx, `SELECT `+outcomeCols+` FROM lane_outcomes WHERE lane_id=?`, laneID)
	o, err := scanOutcome(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Outcome{}, false, nil
	}
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return Outcome{}, false, nil
		}
		return Outcome{}, false, fmt.Errorf("lanelledger: load outcome: %w", err)
	}
	return o, true, nil
}

// ListOutcomes returns recent outcome rows, optionally filtered by class.
func (l *Ledger) ListOutcomes(ctx context.Context, outcome string, limit int) ([]Outcome, error) {
	q := `SELECT ` + outcomeCols + ` FROM lane_outcomes`
	args := []any{}
	if strings.TrimSpace(outcome) != "" {
		q += ` WHERE outcome=?`
		args = append(args, strings.TrimSpace(outcome))
	}
	q += ` ORDER BY updated_at DESC, lane_id ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := l.store.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, nil
		}
		return nil, fmt.Errorf("lanelledger: list outcomes: %w", err)
	}
	defer rows.Close()
	var out []Outcome
	for rows.Next() {
		o, err := scanOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SaveOutcome upserts one outcome row. created_at is preserved across updates.
func (l *Ledger) SaveOutcome(ctx context.Context, o Outcome) error {
	o.LaneID = strings.TrimSpace(o.LaneID)
	if o.LaneID == "" || len(o.LaneID) > 128 {
		return fmt.Errorf("%w: lane_id must be 1..128 bytes", ErrInvalid)
	}
	if o.Outcome == "" {
		return fmt.Errorf("%w: outcome is required", ErrInvalid)
	}
	o.Mode = outcomeMode(o.Mode)
	now := o.UpdatedAt
	if now == 0 {
		now = l.nowMS()
	}
	created := o.CreatedAt
	if created == 0 {
		created = now
	}
	_, err := l.store.SQL().ExecContext(ctx, `INSERT INTO lane_outcomes(`+outcomeCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(lane_id) DO UPDATE SET
			outcome=excluded.outcome,model=excluded.model,branch=excluded.branch,
			remote_head=excluded.remote_head,remote_state=excluded.remote_state,
			mode=excluded.mode,evidence_json=excluded.evidence_json,
			checked_at=excluded.checked_at,updated_at=excluded.updated_at`,
		o.LaneID, o.Outcome, o.Model, o.Branch, o.RemoteHead, o.RemoteState, o.Mode,
		marshalJSON(o.Evidence, "{}"), o.CheckedAt, created, now)
	if err != nil {
		return fmt.Errorf("lanelledger: save outcome: %w", err)
	}
	return nil
}
