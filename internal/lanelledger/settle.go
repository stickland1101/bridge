package lanelledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SettleOptions controls automatic/manual settlement.
type SettleOptions struct {
	Now            time.Time
	TranscriptRoot string
	HeadOverride   string
	Marker         string
	VerifyRemote   bool
	AllowNoMarker  bool
	AllowNoHead    bool
	// AllowUnpushed permits settling when the branch is proven absent from
	// the remote. Default false: an unpushed branch is a settlement block,
	// not a successful merge. ls-remote errors still block (unknown is not
	// the same as absent).
	AllowUnpushed bool
	SkipEvaluate  bool
	GitTimeout    time.Duration
}

// SettleResult is returned by SettleLane.
type SettleResult struct {
	Lane       Lane           `json:"lane"`
	Settled    bool           `json:"settled"`
	Reason     string         `json:"reason,omitempty"`
	Evidence   SettleEvidence `json:"evidence"`
	Evaluation *Evaluation    `json:"evaluation,omitempty"`
}

func evidenceString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func evidenceBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	if v, ok := m[key]; ok {
		switch b := v.(type) {
		case bool:
			return b
		case string:
			return b == "true" || b == "1"
		case float64:
			return b != 0
		}
	}
	return false
}

// SettleLane checks completion evidence and settles a lane when the transcript
// ends in turn_end and the marker/head evidence matches (including ls-remote
// verification when requested/possible). On success it auto-evaluates.
func (l *Ledger) SettleLane(ctx context.Context, laneID string, opts SettleOptions) (SettleResult, error) {
	lane, err := l.Get(ctx, laneID)
	if err != nil {
		return SettleResult{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = l.statNow()
	}
	res := SettleResult{Lane: lane}
	ev := SettleEvidence{
		TranscriptPath: lane.TranscriptPath,
		InboxDone:      evidenceBool(lane.Evidence, "inbox_done"),
		InboxBlocked:   evidenceBool(lane.Evidence, "inbox_blocked"),
		InboxMarker:    evidenceString(lane.Evidence, "inbox_marker"),
		InboxCommit:    evidenceString(lane.Evidence, "inbox_commit"),
	}
	if lane.State == StateSettled || lane.State == StateMerged || lane.State == StateDeployed {
		ev.Reason = "already_terminal"
		res.Evidence = ev
		res.Reason = ev.Reason
		if e, ok, _ := l.GetEvaluation(ctx, lane.LaneID); ok {
			res.Evaluation = &e
		}
		return res, nil
	}
	if !CanTransition(lane.State, StateSettled) {
		ev.Reason = "state_not_settleable:" + lane.State
		res.Evidence, res.Reason = ev, ev.Reason
		return res, nil
	}
	path := lane.TranscriptPath
	if path == "" && opts.TranscriptRoot != "" {
		if p := findTranscript(opts.TranscriptRoot, lane); p != "" {
			path = p
			ev.TranscriptPath = p
		}
	}
	marker := strings.TrimSpace(opts.Marker)
	if marker == "" {
		marker = lane.Marker
	}
	analysis, err := AnalyzeTranscript(path, marker)
	if err != nil {
		return res, err
	}
	ev.TranscriptExists = analysis.Exists
	ev.LastKind = analysis.LastKind
	ev.LastStop = analysis.LastStop
	ev.TurnEnd = analysis.CompletedTurn
	ev.UsageOnly = analysis.UsageOnly
	if !analysis.Exists {
		if len(optsAllowsNoTranscript(opts)) > 0 {
			// no-op; explicit allow flags are not exposed for live settlement
		}
		ev.Reason = "transcript_missing"
		res.Evidence, res.Reason = ev, ev.Reason
		return res, nil
	}
	if !analysis.CompletedTurn {
		ev.Reason = "turn_not_complete"
		if analysis.LastKind != "" {
			ev.Reason += ":" + analysis.LastKind
		}
		res.Evidence, res.Reason = ev, ev.Reason
		return res, nil
	}
	if marker != "" {
		ev.MarkerChecked = true
		if analysis.MarkerFound || (ev.InboxMarker != "" && ev.InboxMarker == marker) {
			ev.MarkerVerified = true
		} else if !opts.AllowNoMarker {
			ev.Reason = "marker_not_verified"
			res.Evidence, res.Reason = ev, ev.Reason
			return res, nil
		}
	}
	candidate := strings.TrimSpace(opts.HeadOverride)
	if candidate == "" {
		candidate = strings.TrimSpace(lane.Head)
	}
	if candidate == "" {
		candidate = strings.TrimSpace(ev.InboxCommit)
	}
	branch := strings.TrimSpace(lane.Branch)
	if opts.VerifyRemote {
		head, err := remoteHead(ctx, lane, branch, opts.GitTimeout)
		if err != nil {
			ev.Reason = "remote_check_failed:" + clipText(err.Error(), 180)
			res.Evidence, res.Reason = ev, ev.Reason
			return res, nil
		}
		if head == "" {
			ev.BranchPushKnown = true
			ev.BranchPushed = false
			ev.Reason = "remote_head_missing"
			res.Evidence, res.Reason = ev, ev.Reason
			return res, nil
		}
		ev.RemoteHead = head
		ev.RemoteVerified = true
		ev.BranchPushKnown = true
		ev.BranchPushed = true
		if candidate != "" && !strings.EqualFold(candidate, head) {
			ev.Reason = "head_mismatch"
			res.Evidence, res.Reason = ev, ev.Reason
			return res, nil
		}
		candidate = head
		ev.HeadVerified = true
	} else if branch != "" && (lane.Repo != "" || lane.Folder != "") {
		head, err := remoteHead(ctx, lane, branch, opts.GitTimeout)
		switch {
		case err != nil:
			ev.BranchPushKnown = false
			ev.Reason = "remote_check_failed:" + clipText(err.Error(), 180)
			res.Evidence, res.Reason = ev, ev.Reason
			return res, nil
		case head == "":
			ev.BranchPushKnown = true
			ev.BranchPushed = false
			ev.Reason = "branch_unpushed"
			if !opts.AllowUnpushed {
				res.Evidence, res.Reason = ev, ev.Reason
				return res, nil
			}
		default:
			ev.BranchPushKnown = true
			ev.BranchPushed = true
			ev.RemoteHead = head
			ev.RemoteVerified = true
			if candidate == "" {
				candidate = head
				ev.HeadVerified = true
			}
		}
	}
	if candidate == "" && !opts.AllowNoHead {
		ev.Reason = "head_missing"
		res.Evidence, res.Reason = ev, ev.Reason
		return res, nil
	}
	if candidate != "" {
		ev.HeadVerified = true
	}
	ev.Reason = "settled"
	head := candidate
	settledAt := now.UnixMilli()
	var updated Lane
	updated, err = l.touchLane(ctx, lane.LaneID, func(x *Lane) error {
		if !CanTransition(x.State, StateSettled) {
			return fmt.Errorf("%w: %s -> settled", ErrTransition, x.State)
		}
		x.State = StateSettled
		x.Head = head
		if x.SettledAt == 0 {
			x.SettledAt = settledAt
		}
		if x.FinishedAt == 0 {
			x.FinishedAt = x.SettledAt
		}
		x.FailureClass = ""
		x.LastError = ""
		if path != "" && x.TranscriptPath == "" {
			x.TranscriptPath = path
		}
		x.Evidence = mergeMap(x.Evidence, map[string]any{
			"settled": true, "settle_reason": "settled",
			"transcript_turn_end": true, "marker_verified": ev.MarkerVerified,
			"remote_verified": ev.RemoteVerified, "remote_head": ev.RemoteHead,
			"branch_pushed": ev.BranchPushed, "branch_push_known": ev.BranchPushKnown,
			"head": head, "last_kind": ev.LastKind, "last_stop": ev.LastStop,
		})
		x.UpdatedAt = settledAt
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Lane = updated
	res.Settled = true
	res.Reason = "settled"
	res.Evidence = ev
	if !opts.SkipEvaluate {
		eval, err := l.EvaluateLane(ctx, updated.LaneID, EvalOptions{Now: now})
		if err != nil {
			return res, err
		}
		res.Evaluation = &eval
		if refreshed, gerr := l.Get(ctx, updated.LaneID); gerr == nil {
			res.Lane = refreshed
		}
	}
	return res, nil
}

// optsAllowsNoTranscript is a tiny hook kept for future explicit override;
// live settlement never settles a missing transcript.
func optsAllowsNoTranscript(SettleOptions) string { return "" }

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func remoteHead(ctx context.Context, lane Lane, branch string, timeout time.Duration) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", errors.New("branch is empty")
	}
	ref := "refs/heads/" + strings.TrimPrefix(branch, "refs/heads/")
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var cmd *exec.Cmd
	repo := strings.TrimSpace(lane.Repo)
	folder := strings.TrimSpace(lane.Folder)
	switch {
	case repo != "":
		cmd = exec.CommandContext(cctx, "git", "ls-remote", repo, ref)
	case folder != "":
		if st, err := os.Stat(folder); err != nil || !st.IsDir() {
			return "", errors.New("folder is not a directory")
		}
		cmd = exec.CommandContext(cctx, "git", "-C", folder, "ls-remote", "origin", ref)
	default:
		return "", errors.New("repo/folder is empty")
	}
	// Do not prompt for credentials; this is a read-only ref probe.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		head := fields[0]
		if strings.HasSuffix(fields[len(fields)-1], "^{}") {
			continue
		}
		if hexHeadRe.MatchString(head) {
			return head, nil
		}
	}
	return "", nil
}

func findTranscript(root string, lane Lane) string {
	if strings.TrimSpace(root) == "" {
		return ""
	}
	names := []string{}
	for _, v := range []string{lane.SessionID, lane.ExternalID, lane.DispatchID, lane.LaneID} {
		if strings.TrimSpace(v) != "" {
			names = append(names, strings.TrimSpace(v))
		}
	}
	if len(names) == 0 {
		return ""
	}
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	var found string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".jsonl.gz") {
			return nil
		}
		stem := strings.TrimSuffix(name, ".gz")
		stem = strings.TrimSuffix(stem, ".jsonl")
		if set[stem] {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func indexTranscripts(root string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(root) == "" {
		return out
	}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".jsonl.gz") {
			return nil
		}
		stem := strings.TrimSuffix(name, ".gz")
		stem = strings.TrimSuffix(stem, ".jsonl")
		if _, exists := out[stem]; !exists {
			out[stem] = path
		}
		return nil
	})
	return out
}
