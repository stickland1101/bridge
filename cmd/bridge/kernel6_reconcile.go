package main

import (
	"encoding/json"
	"fmt"

	"github.com/stickland1101/bridge/internal/tasktablereconcile"
)

// bridge-tdd-5 C2 caller: `bridge kernel6 reconcile-views [FILE]`
// reconciles queue/ledger views against task-table truth (shadow,
// read-only). Strangling legacy queues/ledgers stays gated on
// MayStrangle (>=20 claim true-row samples).
type kernel6ReconcileInput struct {
	Truth   []tasktablereconcile.Row            `json:"truth"`
	Views   map[string][]tasktablereconcile.Row `json:"views"`
	Samples int                                 `json:"claim_true_row_samples"`
}

type kernel6ReconcileResult struct {
	Total       int                        `json:"total"`
	ByView      map[string]int             `json:"by_view"`
	Drifts      []tasktablereconcile.Drift `json:"drifts,omitempty"`
	HasDrift    bool                       `json:"has_drift"`
	MayStrangle bool                       `json:"may_strangle"`
	Shadow      bool                       `json:"shadow"`
}

func kernel6ReconcileViews(b []byte) (kernel6ReconcileResult, error) {
	var in kernel6ReconcileInput
	if err := json.Unmarshal(b, &in); err != nil {
		return kernel6ReconcileResult{}, fmt.Errorf("reconcile input: %w", err)
	}
	d := tasktablereconcile.Reconcile(in.Truth, in.Views)
	return kernel6ReconcileResult{
		Total: d.Total, ByView: d.ByView, Drifts: d.Drifts,
		HasDrift: d.HasDrift(), MayStrangle: tasktablereconcile.MayStrangle(in.Samples),
		Shadow: true,
	}, nil
}
