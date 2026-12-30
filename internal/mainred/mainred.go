// Package mainred judges the main-branch red sentinel: freeze the merge
// queue while main is red and auto-revert only when all four conditions hold.
package mainred

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxCulpritAgeMin bounds auto-revert to a fresh culprit commit.
const MaxCulpritAgeMin = 120

type Evidence struct {
	Status           string `json:"status"`
	CulpritSHA       string `json:"culprit_sha"`
	CulpritAgeMin    int    `json:"culprit_age_min"`
	RevertClean      bool   `json:"revert_clean"`
	AlreadyReverted  bool   `json:"already_reverted"`
	FlakeOnly        bool   `json:"flake_only"`
	RerunPassed      bool   `json:"rerun_passed"`
	EvidenceComplete bool   `json:"evidence_complete"`
}

type Decision struct {
	QueueFrozen bool     `json:"queue_frozen"`
	Action      string   `json:"action"`
	Reasons     []string `json:"reasons"`
	TrueRow     string   `json:"true_row"`
}

func decide(frozen bool, action string, reasons ...string) Decision {
	return Decision{QueueFrozen: frozen, Action: action, Reasons: reasons,
		TrueRow: fmt.Sprintf("mainred queue_frozen=%v action=%s", frozen, action)}
}

// Evaluate is fail-closed: unknown/incomplete evidence freezes the queue
// and escalates instead of reverting.
func Evaluate(ev Evidence) Decision {
	status := strings.ToLower(strings.TrimSpace(ev.Status))
	if status != "green" && status != "red" && status != "unknown" {
		return decide(true, "escalate", "invalid_status")
	}
	if !ev.EvidenceComplete {
		return decide(true, "escalate", "evidence_incomplete")
	}
	switch status {
	case "green":
		return decide(false, "none", "main_green")
	case "unknown":
		return decide(true, "escalate", "main_unknown")
	}
	if ev.FlakeOnly && ev.RerunPassed {
		return decide(false, "none", "flake_rerun_passed")
	}
	// Four auto-revert conditions, table-driven; order is the reason order.
	conditions := []struct {
		failed bool
		reason string
	}{
		{strings.TrimSpace(ev.CulpritSHA) == "", "no_culprit"},
		{ev.CulpritAgeMin < 0, "age_invalid"},
		{ev.CulpritAgeMin > MaxCulpritAgeMin, "culprit_stale"},
		{!ev.RevertClean, "revert_conflict"},
		{ev.AlreadyReverted, "already_reverted"},
	}
	reasons := []string{"main_red"}
	for _, c := range conditions {
		if c.failed {
			reasons = append(reasons, c.reason)
		}
	}
	if len(reasons) == 1 {
		return decide(true, "revert", "main_red", "revert_conditions_met")
	}
	return decide(true, "escalate", reasons...)
}

func EvaluateJSON(b []byte) (Decision, error) {
	if len(b) == 0 {
		return Decision{}, errors.New("empty evidence")
	}
	var ev Evidence
	if err := json.Unmarshal(b, &ev); err != nil {
		return Decision{}, err
	}
	return Evaluate(ev), nil
}
