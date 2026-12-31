package bridgedb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Gate reachability (防丢弃 P1, plan-67a69318): a blocked task whose gate
// executor capability is empty or not in the caller-supplied reachable set
// can never be unblocked by anyone; leaving it blocked is silent
// abandonment. ApplyGateReachability moves such tasks to exception and
// creates a human decision task (deterministic id, dedup on rerun).
// Reachable blocked tasks are untouched. The reachable set is supplied by
// the caller (keeper/probe owns liveness); this layer never guesses it.

type GateReachabilityResult struct {
	Checked         int
	Exceptioned     int
	DecisionTaskIDs []string
}

func gateDecisionID(taskID, capability string) string {
	sum := sha256.Sum256([]byte(taskID + "\x00" + capability))
	return "decision-gate-" + hex.EncodeToString(sum[:12])
}

type unreachableGate struct {
	task       Task
	capability string
}

// unreachableGates is the pure selection: blocked tasks whose gate
// capability is empty or absent from reachable.
func unreachableGates(blocked []Task, reachable map[string]bool) []unreachableGate {
	var out []unreachableGate
	for _, t := range blocked {
		if capability := strings.TrimSpace(t.GateExecutorCapability); capability == "" || !reachable[capability] {
			out = append(out, unreachableGate{t, capability})
		}
	}
	return out
}

// ensureGateDecision creates the human decision task unless it already
// exists (dedup on rerun); reports whether it created one.
func (s *Store) ensureGateDecision(ctx context.Context, t Task, capability string) (string, bool, error) {
	did := gateDecisionID(t.TaskID, capability)
	if _, err := s.GetTask(ctx, did); err == nil {
		return did, false, nil
	}
	_, err := s.CreateTask(ctx, TaskCreate{
		TaskID: did, ParentTaskID: t.TaskID, ActionKind: TaskActionHuman,
		State: TaskStateWaitingHuman, Priority: "P0",
		Title: fmt.Sprintf("gate unreachable for %s (capability %q): reassign/close/change gate", t.TaskID, capability),
	})
	return did, err == nil, err
}

func (s *Store) ApplyGateReachability(ctx context.Context, reachable map[string]bool) (GateReachabilityResult, error) {
	blocked, err := s.ListTasks(ctx, TaskFilter{State: TaskStateBlocked})
	if err != nil {
		return GateReachabilityResult{}, err
	}
	res := GateReachabilityResult{Checked: len(blocked)}
	for _, u := range unreachableGates(blocked, reachable) {
		if _, err := s.SQL().ExecContext(ctx,
			`UPDATE tasks SET state=?, frozen_reason=?, updated_at=? WHERE task_id=? AND state=?`,
			TaskStateException,
			fmt.Sprintf("gate capability %q unreachable", u.capability),
			s.nowMS(), u.task.TaskID, TaskStateBlocked); err != nil {
			return res, err
		}
		res.Exceptioned++
		did, created, err := s.ensureGateDecision(ctx, u.task, u.capability)
		if err != nil {
			return res, err
		}
		if created {
			res.DecisionTaskIDs = append(res.DecisionTaskIDs, did)
		}
	}
	return res, nil
}
