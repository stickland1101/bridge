// Package tasktablereconcile is the unified read/reconcile validator for
// bridge-tdd-5-queue-ledger-merge: many ledger/queue views reconciled
// against the single truth (task-table). Pure functions, no I/O, does not
// delete or mutate production ledgers.
//
// C2 接线前置 (明示): strangling the five queues / three ledgers into the
// single truth may only start after claim wiring produces >=20 true-row
// samples (MayStrangle). Until then this package only reports drift.
package tasktablereconcile

import (
	"cmp"
	"slices"
)

// SampleGate is the claim true-row sample count required before strangling.
const SampleGate = 20

// MayStrangle reports whether the C2 claim-wiring prerequisite is met.
func MayStrangle(claimTrueRowSamples int) bool { return claimTrueRowSamples >= SampleGate }

// Row is the common projection of a task in any view.
type Row struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Owner string `json:"owner"`
}

// Drift is one field-level difference between a view and the truth.
type Drift struct {
	View, ID string
	Kind     string // missing_in_view | orphan_in_view | state_drift | owner_drift
	Truth    string
	Got      string
}

// Diff is the reconcile result across all views.
type Diff struct {
	Total  int
	ByView map[string]int
	Drifts []Drift
}

// HasDrift reports whether any view disagrees with the truth.
func (d Diff) HasDrift() bool { return d.Total > 0 }

// Reconcile compares each named view against the task-table truth rows.
// Missing rows, orphan rows, and state/owner drift are each one Drift.
// The final (view, id, kind) sort is the only ordering step, so view
// iteration order is free.
func Reconcile(truth []Row, views map[string][]Row) Diff {
	tm := make(map[string]Row, len(truth))
	for _, r := range truth {
		tm[r.ID] = r
	}
	d := Diff{ByView: map[string]int{}}
	add := func(view, id, kind, truth, got string) {
		d.Drifts = append(d.Drifts, Drift{view, id, kind, truth, got})
		d.ByView[view]++
	}
	for name, rows := range views {
		seen := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			seen[r.ID] = struct{}{}
			t, ok := tm[r.ID]
			if !ok {
				add(name, r.ID, "orphan_in_view", "", r.State)
				continue
			}
			// Empty owner is unprojected, not drift: only count when
			// both sides name one.
			for _, f := range []struct{ kind, truth, got string }{
				{"state_drift", t.State, r.State},
				{"owner_drift", t.Owner, r.Owner},
			} {
				if f.truth != f.got && (f.kind == "state_drift" || (f.truth != "" && f.got != "")) {
					add(name, r.ID, f.kind, f.truth, f.got)
				}
			}
		}
		for _, t := range truth {
			if _, ok := seen[t.ID]; !ok {
				add(name, t.ID, "missing_in_view", t.State, "")
			}
		}
	}
	slices.SortFunc(d.Drifts, func(a, b Drift) int {
		return cmp.Or(cmp.Compare(a.View, b.View), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
	})
	d.Total = len(d.Drifts)
	return d
}
