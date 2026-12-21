package toolwatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

// ErrActivationNotReviewed refuses active reclaim without reviewed shadow
// exit conditions being explicitly acknowledged by the caller.
var ErrActivationNotReviewed = errors.New("toolwatch: active reclaim requires reviewed shadow exit conditions and a non-empty activation reason")

// ShadowExitConditions reuses 7512's single source of truth (no second gate).
func ShadowExitConditions() string { return lanelledger.OutcomeShadowExitConditions }

type ReclaimOptions struct {
	Now              time.Time
	Mode             string
	Activate         bool
	ActivationReason string
	ReclaimDir       string
	SnapshotDir      string
	Ledger           *lanelledger.Ledger
	Queue            *lanequeue.Store
	OriginalTicket   *lanequeue.Ticket
	SkipRemote       bool
	GitTimeout       time.Duration
	CacheTTL         time.Duration
	StallAfter       time.Duration
}

type RedispatchPlan struct {
	DispatchID string                   `json:"dispatch_id"`
	TicketID   string                   `json:"ticket_id"`
	Request    lanequeue.EnqueueRequest `json:"request"`
	Shadow     bool                     `json:"shadow"`
	Enqueued   bool                     `json:"enqueued"`
	Result     *lanequeue.EnqueueResult `json:"enqueue_result,omitempty"`
	Error      string                   `json:"error,omitempty"`
}

type ReclaimCheckpoint struct {
	Version        int                  `json:"version"`
	WrittenAtMS    int64                `json:"written_at_ms"`
	LaneID         string               `json:"lane_id"`
	Branch         string               `json:"branch,omitempty"`
	Head           string               `json:"head,omitempty"`
	Folder         string               `json:"folder,omitempty"`
	TicketID       string               `json:"ticket_id,omitempty"`
	DispatchID     string               `json:"dispatch_id,omitempty"`
	OriginalTicket *lanequeue.Ticket    `json:"original_ticket,omitempty"`
	Snapshot       SnapshotRef          `json:"snapshot"`
	Decision       Decision             `json:"decision"`
	Evidence       Evidence             `json:"evidence"`
	Outcome        *lanelledger.Outcome `json:"outcome,omitempty"`
	ShadowExitGate string               `json:"shadow_exit_gate"`
}

type ReclaimResult struct {
	LaneID               string               `json:"lane_id"`
	Mode                 string               `json:"mode"`
	Dead                 bool                 `json:"dead"`
	Reclaimed            bool                 `json:"reclaimed"`
	Shadow               bool                 `json:"shadow"`
	CheckpointPath       string               `json:"checkpoint_path,omitempty"`
	Snapshot             SnapshotRef          `json:"snapshot"`
	Outcome              *lanelledger.Outcome `json:"outcome,omitempty"`
	Redispatch           *RedispatchPlan      `json:"redispatch,omitempty"`
	ShadowExitConditions string               `json:"shadow_exit_conditions"`
	Errors               []string             `json:"errors,omitempty"`
}

func defaultReclaimDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "tool-watchdog")
}

// Reclaim performs dead auto-reclaim: outcome row (7512 taxonomy), payload
// snapshot pointer + checkpoint artifact, and re-dispatch ticket generated
// from original ticket + checkpoint. Shadow only generates the ticket; active
// requires an explicit reviewed activation reason and enqueues it.
func Reclaim(ctx context.Context, lane lanelledger.Lane, ev Evidence, dec Decision, opts ReclaimOptions) (ReclaimResult, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	mode := lanelledger.OutcomeModeShadow
	if strings.EqualFold(strings.TrimSpace(opts.Mode), lanelledger.OutcomeModeActive) || opts.Activate {
		mode = lanelledger.OutcomeModeActive
	}
	res := ReclaimResult{
		LaneID: lane.LaneID, Mode: mode, Dead: dec.Dead,
		Shadow:               mode != lanelledger.OutcomeModeActive,
		ShadowExitConditions: ShadowExitConditions(),
	}
	if mode == lanelledger.OutcomeModeActive && strings.TrimSpace(opts.ActivationReason) == "" {
		return res, ErrActivationNotReviewed
	}
	if !dec.Dead {
		return res, nil
	}
	if mode == lanelledger.OutcomeModeActive && (opts.Ledger == nil || opts.Queue == nil) {
		return res, fmt.Errorf("%w: active reclaim requires ledger and queue", ErrActivationNotReviewed)
	}

	// 1. Outcome row via 7512 classifier (in-memory state override only; no lane mutation).
	var outcome *lanelledger.Outcome
	if opts.Ledger != nil {
		o, err := opts.Ledger.RecordOutcomeWithState(ctx, lane.LaneID, lanelledger.StateStalled, lanelledger.OutcomeOptions{
			Now: now, CacheTTL: opts.CacheTTL, GitTimeout: opts.GitTimeout,
			StallAfter: opts.StallAfter, Mode: mode, SkipRemote: opts.SkipRemote,
		})
		if err != nil {
			res.Errors = append(res.Errors, "outcome: "+err.Error())
			if mode == lanelledger.OutcomeModeActive {
				return res, err
			}
		} else {
			outcome = &o
			res.Outcome = outcome
		}
	} else if mode == lanelledger.OutcomeModeActive {
		return res, fmt.Errorf("%w: missing ledger", ErrActivationNotReviewed)
	}

	// 2. Payload reclaim: locate existing session-git WIP snapshot.
	keys := []string{ev.Trace, ev.SessionID, lane.ExternalID, lane.DispatchID, lane.TicketID, lane.LaneID}
	snap := FindSnapshot(opts.SnapshotDir, lane, keys...)
	res.Snapshot = snap

	orig := opts.OriginalTicket
	if orig == nil && opts.Queue != nil {
		for _, ref := range []string{lane.TicketID, lane.DispatchID} {
			if strings.TrimSpace(ref) == "" {
				continue
			}
			if t, err := opts.Queue.Get(ctx, ref); err == nil {
				cp := t
				orig = &cp
				break
			}
		}
	}

	dir := strings.TrimSpace(opts.ReclaimDir)
	if dir == "" {
		dir = defaultReclaimDir()
	}
	checkpointPath := ""
	if dir != "" {
		base := shortHash(lane.LaneID, lane.DispatchID, lane.TicketID, ev.Trace)
		checkpointPath = filepath.Join(dir, "reclaim-"+sanitizeKey(lane.LaneID)+"-"+base+".json")
	}

	// 3. Build re-dispatch ticket request.
	plan, planErr := buildRedispatchPlan(lane, orig, snap, checkpointPath, dec, mode)
	if planErr != nil {
		res.Errors = append(res.Errors, "redispatch: "+planErr.Error())
		if mode == lanelledger.OutcomeModeActive {
			return res, planErr
		}
	}
	if plan != nil {
		res.Redispatch = plan
	}

	// Write checkpoint after plan/outcome are known.
	if checkpointPath != "" {
		cp := ReclaimCheckpoint{
			Version: 1, WrittenAtMS: now.UnixMilli(), LaneID: lane.LaneID,
			Branch: lane.Branch, Head: lane.Head, Folder: lane.Folder,
			TicketID: lane.TicketID, DispatchID: lane.DispatchID,
			OriginalTicket: orig, Snapshot: snap, Decision: dec, Evidence: ev,
			Outcome: outcome, ShadowExitGate: ShadowExitConditions(),
		}
		if err := marshalFileAtomic(checkpointPath, cp); err != nil {
			res.Errors = append(res.Errors, "checkpoint: "+err.Error())
			if mode == lanelledger.OutcomeModeActive {
				return res, err
			}
		} else {
			res.CheckpointPath = checkpointPath
		}
	}

	// 4. Shadow: ticket generated only. Active: deterministic dispatch id dedupe.
	if plan != nil && !res.Shadow {
		if opts.Queue == nil {
			return res, fmt.Errorf("%w: missing queue", ErrActivationNotReviewed)
		}
		enq, err := opts.Queue.Enqueue(ctx, plan.Request)
		if err != nil {
			plan.Error = err.Error()
			res.Errors = append(res.Errors, "enqueue: "+err.Error())
			return res, err
		}
		plan.Enqueued = true
		plan.Result = &enq
		res.Reclaimed = true
	}
	if res.Shadow && plan != nil && res.CheckpointPath != "" {
		res.Reclaimed = true
	}
	return res, nil
}

func buildRedispatchPlan(lane lanelledger.Lane, orig *lanequeue.Ticket, snap SnapshotRef, checkpointPath string, dec Decision, mode string) (*RedispatchPlan, error) {
	origDispatch := strings.TrimSpace(lane.DispatchID)
	origTicket := strings.TrimSpace(lane.TicketID)
	agentType, workDir, envTier := "", strings.TrimSpace(lane.Folder), ""
	model, taskClass, promptRef, origPrompt := strings.TrimSpace(lane.Model), lane.TaskClass, "", ""
	priority := 0
	estMB := int64(0)
	requestedBackend := ""
	if orig != nil {
		origDispatch = firstNonEmpty(orig.DispatchID, origDispatch)
		origTicket = firstNonEmpty(orig.TicketID, origTicket)
		agentType = strings.TrimSpace(orig.AgentType)
		workDir = firstNonEmpty(strings.TrimSpace(orig.WorkingDir), workDir)
		envTier = strings.TrimSpace(orig.EnvTier)
		model = firstNonEmpty(strings.TrimSpace(orig.Model), model)
		taskClass = firstNonEmpty(strings.TrimSpace(orig.TaskClass), taskClass)
		promptRef = strings.TrimSpace(orig.PromptRef)
		origPrompt = orig.Prompt
		priority = orig.Priority
		estMB = orig.EstMB
		requestedBackend = strings.TrimSpace(orig.RequestedBackend)
	}
	if agentType == "" {
		if v, ok := lane.Metadata["agent_type"].(string); ok {
			agentType = strings.TrimSpace(v)
		}
	}
	if agentType == "" {
		agentType = "task"
	}
	if workDir == "" {
		return nil, fmt.Errorf("lane %s has no working_dir/folder for redispatch", lane.LaneID)
	}
	if envTier == "" {
		envTier = "prod"
	}
	seed := shortHash(lane.LaneID, origDispatch, origTicket, lane.SessionID)
	plan := &RedispatchPlan{
		DispatchID: "reclaim-" + seed,
		TicketID:   "reclaim-" + seed,
		Shadow:     mode != lanelledger.OutcomeModeActive,
	}
	snapshotText := "missing (UNKNOWN; inspect branch/checkpoint)"
	if snap.Status == "found" {
		snapshotText = snap.Path
	}
	if checkpointPath == "" {
		checkpointPath = "(checkpoint write failed)"
	}
	prefix := fmt.Sprintf("[bridge watchdog reclaim] 原工单 ticket=%s dispatch=%s branch=%s 会话在未闭合工具期间失联（reason=%s，证据=%s）。checkpoint=%s；WIP 快照=%s。结果可能为 UNKNOWN：请先只读核对 checkpoint/快照/git status/相关文件，再从未完成处继续，不要重做已完成工作或凭推测执行破坏性操作。\n\n",
		firstNonEmpty(origTicket, "-"), firstNonEmpty(origDispatch, "-"), firstNonEmpty(lane.Branch, "-"),
		dec.Reason, strings.Join(dec.ConnectionProof, ","), checkpointPath, snapshotText)
	plan.Request = lanequeue.EnqueueRequest{
		DispatchID: plan.DispatchID, TicketID: plan.TicketID,
		AgentType: agentType, EnvTier: envTier, LaneID: lane.LaneID,
		WorkingDir: workDir, PromptRef: promptRef, Prompt: prefix + origPrompt, Model: model,
		Priority: priority, EstMB: estMB, RequestedBackend: requestedBackend,
		TaskClass: taskClass,
	}
	return plan, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// WriteCheckpoint is exported for smoke/CLI diagnostics.
func WriteCheckpoint(path string, cp ReclaimCheckpoint) error {
	return marshalFileAtomic(path, cp)
}
