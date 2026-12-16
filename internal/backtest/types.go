// Package backtest defines the check/gate/post backtest task semantics and the
// deterministic candidate-tree planner that connects them to the lane queue.
//
// This package is a planning skeleton: it defines contracts and pure
// transformations (BuildTree, Tree.EnqueueRequests). It does not own lease,
// ownership, dependency-readiness or failure-propagation semantics; those are
// the relationship model owned by lane 5475 (lane-backtest-lease-model) and are
// only referenced as explicit alignment points here.
package backtest

import (
	"fmt"
	"strings"
)

// Type is one of the three backtest task kinds.
type Type string

const (
	// TypeCheck is the pre-merge advisory check.
	TypeCheck Type = "check"
	// TypeGate is the merge-blocking gate that runs on the candidate tree.
	TypeGate Type = "gate"
	// TypePost is the post-merge verification that requires the merged tree.
	TypePost Type = "post"
)

// Task classes understood by the lane queue metadata interface (phase 1 stores
// them as opaque strings; see docs/backtest-check-gate-post-20261216.md).
const (
	TaskClassCheck = "backtest.check"
	TaskClassGate  = "backtest.gate"
	TaskClassPost  = "backtest.post"
)

// Semantics describes what a backtest type means at the workflow boundaries.
type Semantics struct {
	Type               Type   `json:"type"`
	Stage              int    `json:"stage"`
	Phase              string `json:"phase"`
	TaskClass          string `json:"task_class"`
	BlocksMerge        bool   `json:"blocks_merge"`
	RequiresMergedTree bool   `json:"requires_merged_tree"`
	Advisory           bool   `json:"advisory"`
	FeedsGate          bool   `json:"feeds_gate"`
}

// ParseType parses a type name case-insensitively with surrounding whitespace
// trimmed. The canonical value is lowercase.
func ParseType(raw string) (Type, error) {
	t := Type(strings.ToLower(strings.TrimSpace(raw)))
	if !t.Valid() {
		return "", fmt.Errorf("backtest: unknown type %q (want check|gate|post)", raw)
	}
	return t, nil
}

// Valid reports whether t is one of the canonical lowercase types.
func (t Type) Valid() bool {
	return t == TypeCheck || t == TypeGate || t == TypePost
}

// Semantics returns the workflow contract for t.
func (t Type) Semantics() (Semantics, error) {
	switch t {
	case TypeCheck:
		return Semantics{
			Type: TypeCheck, Stage: 1, Phase: "pre-merge", TaskClass: TaskClassCheck,
			Advisory: true, FeedsGate: true,
		}, nil
	case TypeGate:
		return Semantics{
			Type: TypeGate, Stage: 2, Phase: "merge-gate", TaskClass: TaskClassGate,
			BlocksMerge: true,
		}, nil
	case TypePost:
		return Semantics{
			Type: TypePost, Stage: 3, Phase: "post-merge", TaskClass: TaskClassPost,
			RequiresMergedTree: true,
		}, nil
	default:
		return Semantics{}, fmt.Errorf("backtest: unknown type %q", string(t))
	}
}

// Stage returns 1/2/3 for check/gate/post and 0 for invalid types.
func (t Type) Stage() int {
	sem, err := t.Semantics()
	if err != nil {
		return 0
	}
	return sem.Stage
}

// TaskClass returns the lane queue task_class for t, or "" when invalid.
func (t Type) TaskClass() string {
	sem, err := t.Semantics()
	if err != nil {
		return ""
	}
	return sem.TaskClass
}

// TaskClassType maps a lane queue task_class back to its backtest type.
func TaskClassType(taskClass string) (Type, bool) {
	switch strings.TrimSpace(taskClass) {
	case TaskClassCheck:
		return TypeCheck, true
	case TaskClassGate:
		return TypeGate, true
	case TaskClassPost:
		return TypePost, true
	default:
		return "", false
	}
}
