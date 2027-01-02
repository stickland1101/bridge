// Package bddgate is the machine gate for Actions-session BDD dispatch:
// resolve_task fail-closed validation of a task book's scenario pointer,
// and trace-coverage judgement for the envelope verdict.
//
// Rules (actions-session-bdd-gate, user order 2027-01-02):
//   - A task book carrying scenarios must anchor: then_hash equals the
//     canonical-JSON sha256 of the scenario table (same口径 as task-table).
//   - Required scenario kinds: happy/boundary/error/wiring/regression for
//     every row; +behavior for ui/infra/deploy; +lifecycle for
//     infra/deploy or source-involved rows; +presentation for ui or rows
//     with a presentation surface. Missing kind, red cards > 0, bad phase,
//     duplicate id, empty Then, or author == executor all fail closed:
//     pi must not start, envelope records blocked with reasons.
//   - Legacy tasks with no scenario pointer stay exempt (canary口径).
//   - verdict=done requires scenario_count > 0 and trace_coverage = 100.
//     No trace data is neutral "not_collected" (coverage nil), never a
//     fake 0 or 100, and judges unverified.
package bddgate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// Scenario is one row of the BDD scenario table. Author is registration
// metadata, not part of the anchored table, so it is excluded from JSON.
type Scenario struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	EvidenceLayer string `json:"evidence_layer"`
	Source        string `json:"source"`
	Given         string `json:"given"`
	When          string `json:"when"`
	Then          string `json:"then"`
	Author        string `json:"-"`
}

// Task is the resolve_task input: the dispatch task book header.
type Task struct {
	Phase                   string // red | green | blue
	ChangeKind              string
	ThenHash                string
	Executor                string // who will run pi; must differ from author
	Scenarios               []Scenario
	RedCards                int // example-mapping red cards; >0 blocks red
	LegacyNoScenarioPointer bool
	PresentationSurface     bool
	SourceInvolved          bool
}

// Decision is the resolve_task output. Verdict is proceed|blocked|exempt.
type Decision struct {
	Allowed       bool
	Verdict       string
	Reasons       []string
	ScenarioCount int
	ThenHash      string // recomputed anchor of the carried table
}

// ThenHash anchors a scenario table: sha256 of canonical JSON
// (sorted keys, no spaces, UTF-8 unescaped), matching task-table口径.
func ThenHash(scenarios []Scenario) string {
	rows := make([]map[string]string, len(scenarios))
	for i, s := range scenarios {
		rows[i] = map[string]string{
			"id": s.ID, "kind": s.Kind, "evidence_layer": s.EvidenceLayer,
			"source": s.Source, "given": s.Given, "when": s.When, "then": s.Then,
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(rows) // map keys marshal sorted; Encode adds \n, trimmed below
	sum := sha256.Sum256(bytes.TrimRight(buf.Bytes(), "\n"))
	return hex.EncodeToString(sum[:])
}

func requiredKinds(t Task) []string {
	kinds := []string{"happy", "boundary", "error", "wiring", "regression"}
	switch t.ChangeKind {
	case "ui", "infra", "deploy":
		kinds = append(kinds, "behavior")
	}
	if t.ChangeKind == "infra" || t.ChangeKind == "deploy" || t.SourceInvolved {
		kinds = append(kinds, "lifecycle")
	}
	if t.ChangeKind == "ui" || t.PresentationSurface {
		kinds = append(kinds, "presentation")
	}
	return kinds
}

// ResolveTask validates a task book before pi starts. Any failure is
// blocked (fail-closed); only a legacy pointer-less task is exempt.
func ResolveTask(t Task) Decision {
	d := Decision{Verdict: "blocked", ScenarioCount: len(t.Scenarios)}
	if len(t.Scenarios) > 0 {
		d.ThenHash = ThenHash(t.Scenarios)
	}
	if t.LegacyNoScenarioPointer && len(t.Scenarios) == 0 && t.ThenHash == "" {
		d.Allowed, d.Verdict = true, "exempt"
		return d
	}
	if t.Phase != "red" && t.Phase != "green" && t.Phase != "blue" {
		d.Reasons = append(d.Reasons, "bad_phase:"+t.Phase)
	}
	if t.ChangeKind == "" {
		d.Reasons = append(d.Reasons, "missing_change_kind")
	}
	if t.RedCards > 0 {
		d.Reasons = append(d.Reasons, "red_cards>0")
	}
	if len(t.Scenarios) == 0 {
		d.Reasons = append(d.Reasons, "scenario_count=0")
		return d
	}
	seenID, seenKind := map[string]bool{}, map[string]bool{}
	for _, s := range t.Scenarios {
		if seenID[s.ID] {
			d.Reasons = append(d.Reasons, "duplicate_scenario_id:"+s.ID)
		}
		seenID[s.ID], seenKind[s.Kind] = true, true
		if strings.TrimSpace(s.Then) == "" {
			d.Reasons = append(d.Reasons, "empty_then:"+s.ID)
		}
		if t.Executor != "" {
			if s.Author == "" {
				d.Reasons = append(d.Reasons, "author_unregistered:"+s.ID)
			} else if s.Author == t.Executor {
				d.Reasons = append(d.Reasons, "author_equals_executor:"+s.ID)
			}
		}
	}
	for _, k := range requiredKinds(t) {
		if !seenKind[k] {
			d.Reasons = append(d.Reasons, "missing_kind:"+k)
		}
	}
	if t.ThenHash != d.ThenHash {
		d.Reasons = append(d.Reasons, "then_hash_mismatch")
	}
	if len(d.Reasons) == 0 {
		d.Allowed, d.Verdict = true, "proceed"
	}
	return d
}

// Trace is the envelope trace judgement. Coverage is nil when not
// collected (or no scenarios): presentation stays neutral.
type Trace struct {
	ScenarioCount int
	Coverage      *float64 // percent 0..100, nil = not collected
	Presentation  string   // collected | not_collected
}

// CanDone reports whether verdict=done is allowed.
func (tr Trace) CanDone() bool {
	return tr.ScenarioCount > 0 && tr.Coverage != nil && *tr.Coverage == 100
}

// DoneVerdict is done only at full trace, else unverified (never done).
func (tr Trace) DoneVerdict() string {
	if tr.CanDone() {
		return "done"
	}
	return "unverified"
}

// EvaluateTrace judges traced scenario ids against the table.
// collected=false means no trace data arrived at all.
func EvaluateTrace(scenarios []Scenario, traced []string, collected bool) Trace {
	tr := Trace{ScenarioCount: len(scenarios), Presentation: "not_collected"}
	if !collected || len(scenarios) == 0 {
		return tr
	}
	ids := map[string]bool{}
	for _, s := range scenarios {
		ids[s.ID] = true
	}
	hit := map[string]bool{}
	for _, id := range traced {
		if ids[id] {
			hit[id] = true
		}
	}
	cov := float64(len(hit)) / float64(len(scenarios)) * 100
	tr.Coverage, tr.Presentation = &cov, "collected"
	return tr
}

// MatrixEntry is one Then->assertion trace row for the artifact.
type MatrixEntry struct {
	ScenarioID string
	Then       string
	Assertion  string // empty = untraced
}

// BuildMatrix aligns each scenario's Then with its assertion, id-sorted.
func BuildMatrix(scenarios []Scenario, assertions map[string]string) []MatrixEntry {
	m := make([]MatrixEntry, len(scenarios))
	for i, s := range scenarios {
		m[i] = MatrixEntry{ScenarioID: s.ID, Then: s.Then, Assertion: assertions[s.ID]}
	}
	sort.Slice(m, func(i, j int) bool { return m[i].ScenarioID < m[j].ScenarioID })
	return m
}

// EvaluateMatrix judges a trace matrix: entries with an assertion count.
func EvaluateMatrix(m []MatrixEntry) Trace {
	scenarios := make([]Scenario, len(m))
	var traced []string
	for i, e := range m {
		scenarios[i] = Scenario{ID: e.ScenarioID}
		if e.Assertion != "" {
			traced = append(traced, e.ScenarioID)
		}
	}
	return EvaluateTrace(scenarios, traced, true)
}
