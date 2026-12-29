// Package envelope is the settlement envelope of the minimal kernel:
// one task row settles only through this shape. Reports never sign.
package envelope

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

type State string

const (
	Deliverable State = "deliverable"
	Blocked     State = "blocked"
	Unverified  State = "unverified"
)

type Handle struct {
	Layer string `json:"layer"`
	Ref   string `json:"ref"`
}


// Scenario is one frozen BDD scenario (Given/When/Then). Field order is
// alphabetical by JSON key so canonical marshaling matches
// sha256(canonical_json(scenarios)) with sorted keys, compact, UTF-8.
type Scenario struct {
	EvidenceLayer string `json:"evidence_layer"`
	Given         string `json:"given"`
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Source        string `json:"source"`
	Then          string `json:"then"`
	When          string `json:"when"`
}

// TestTypeBinding binds one executed test type to the scenarios it covers.
type TestTypeBinding struct {
	Type        string   `json:"type"`
	ScenarioIDs []string `json:"scenario_ids"`
}

type Envelope struct {
	TaskID       string   `json:"task_id"`
	Owner        string   `json:"owner"`
	Deadline     string   `json:"deadline"`
	Round        int      `json:"round"`
	ThenHash     string   `json:"then_hash"`
	TestPatchSHA string   `json:"test_patch_sha"`
	ImplPatchSHA string   `json:"impl_patch_sha"`
	F2P          []string `json:"f2p"`
	P2P          []string `json:"p2p"`
	Verdict      string   `json:"verdict"`
	Reasons      []string `json:"reasons,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	Handles      []Handle `json:"handles"`
	TS           string   `json:"ts,omitempty"`
	RunID        string   `json:"run_id,omitempty"`
	// BDD scenario binding (bdd-1). Absent on legacy envelopes: shadow
	// compat, no cap. RequiresScenarios marks a new row where the
	// structured scenarios + strong then_hash anchor are mandatory.
	ChangeKind         string            `json:"change_kind,omitempty"`
	Scenarios          []Scenario        `json:"scenarios,omitempty"`
	TestTypes          []TestTypeBinding `json:"test_types,omitempty"`
	RequiresScenarios  bool              `json:"requires_scenarios,omitempty"`
	RedKind            string            `json:"red_kind,omitempty"`
	FrozenTestPatchSHA string            `json:"frozen_test_patch_sha,omitempty"`
	RequiredEscapeIDs  []string          `json:"required_escape_ids,omitempty"`
}

func isSHA256(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}


var scenarioKinds = map[string]bool{
	"normal": true, "boundary": true, "compat": true,
	"regression": true, "escape": true,
}

var changeKinds = map[string]bool{
	"code": true, "ui": true, "api": true, "infra": true,
	"parser": true, "perf": true, "resilience": true,
}

// scenarioGate is the single-pass BDD gate. Blocked = the frozen
// criterion was tampered with or is malformed (judged red); missing =
// evidence absent (caps unverified). Legacy envelopes without scenarios
// and without RequiresScenarios pass both lists empty (shadow compat).
func (e Envelope) scenarioGate() (blocked, missing []string) {
	if e.ChangeKind != "" && !changeKinds[e.ChangeKind] {
		blocked = append(blocked, "change_kind_unknown")
	}
	switch e.RedKind {
	case "", "assertion":
	case "compile":
		missing = append(missing, "red_compile_only")
	default:
		blocked = append(blocked, "red_kind_unknown")
	}
	if e.FrozenTestPatchSHA != "" && e.FrozenTestPatchSHA != e.TestPatchSHA {
		blocked = append(blocked, "test_blob_changed")
	}
	if e.RequiresScenarios && len(e.Scenarios) == 0 {
		missing = append(missing, "scenario_missing")
	}
	present, covered := map[string]bool{}, map[string]bool{}
	for _, tt := range e.TestTypes {
		for _, id := range tt.ScenarioIDs {
			covered[id] = true
		}
	}
	var uncovered []string
	for _, s := range e.Scenarios {
		if s.ID == "" {
			blocked = append(blocked, "scenario_id_missing")
			continue
		}
		if present[s.ID] {
			blocked = append(blocked, "scenario_duplicate_id:"+s.ID)
		}
		present[s.ID] = true
		if !scenarioKinds[s.Kind] {
			blocked = append(blocked, "scenario_kind_unknown:"+s.ID)
		}
		if s.Then == "" {
			blocked = append(blocked, "scenario_then_missing:"+s.ID)
		}
		if !covered[s.ID] {
			uncovered = append(uncovered, "scenario_uncovered:"+s.ID)
		}
	}
	if len(e.Scenarios) > 0 {
		if ComputeThenHash(e.Scenarios) != e.ThenHash {
			blocked = append(blocked, "then_hash_mismatch")
		}
		for _, tt := range e.TestTypes {
			for _, id := range tt.ScenarioIDs {
				if !present[id] {
					blocked = append(blocked, "scenario_binding_unknown:"+id)
				}
			}
		}
	}
	missing = append(missing, uncovered...)
	for _, id := range e.RequiredEscapeIDs {
		if !present[id] {
			missing = append(missing, "escape_scenario_missing:"+id)
		}
	}
	return blocked, missing
}

// ComputeThenHash is the strong anchor: sha256 of the canonical JSON of
// the scenarios (sorted keys via field order, compact, no HTML escaping,
// UTF-8). Nil and empty hash alike; scenario order is significant.
func ComputeThenHash(scenarios []Scenario) string {
	if scenarios == nil {
		scenarios = []Scenario{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(scenarios)
	b := bytes.TrimRight(buf.Bytes(), "\n")
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ParseScenarios is strict: unknown scenario fields reject.
func ParseScenarios(b []byte) ([]Scenario, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var sc []Scenario
	if err := dec.Decode(&sc); err != nil {
		return nil, fmt.Errorf("scenarios parse: %w", err)
	}
	return sc, nil
}

// Validate signs the tri-state. Blocked (explicit contradiction) beats
// warn-unverified beats deliverable; missing evidence is unverified.
func (e Envelope) Validate() (State, []string) {
	var blocked, missing []string
	if e.Round < 1 || e.Round > 3 {
		blocked = append(blocked, "round_out_of_bounds")
	}
	if !isSHA256(e.ThenHash) {
		blocked = append(blocked, "then_hash_not_frozen")
	}
	if e.Owner == "" {
		blocked = append(blocked, "owner_missing")
	}
	if _, err := time.Parse(time.RFC3339, e.Deadline); err != nil {
		blocked = append(blocked, "deadline_not_rfc3339")
	}
	switch State(e.Verdict) {
	case Deliverable, Blocked, Unverified:
	default:
		blocked = append(blocked, "verdict_not_tristate")
	}
	scenarioBlocked, scenarioMissing := e.scenarioGate()
	blocked = append(blocked, scenarioBlocked...)
	if len(blocked) > 0 {
		return Blocked, blocked
	}
	if State(e.Verdict) == Blocked {
		if len(e.Reasons) == 0 {
			return Unverified, []string{"blocked_without_reason"}
		}
		return Blocked, e.Reasons
	}
	layers := map[string]bool{}
	for _, h := range e.Handles {
		if h.Ref != "" {
			layers[h.Layer] = true
		}
	}
	for _, m := range []struct {
		ok     bool
		reason string
	}{
		{isSHA256(e.TestPatchSHA) && isSHA256(e.ImplPatchSHA), "patch_sha_missing"},
		{len(e.F2P) > 0, "f2p_missing"},
		{len(e.P2P) > 0, "p2p_missing"},
		{layers["L2"], "l2_handle_missing"},
		{layers["L3"], "l3_handle_missing"},
	} {
		if !m.ok {
			missing = append(missing, m.reason)
		}
	}
	missing = append(missing, scenarioMissing...)
	if len(missing) > 0 {
		return Unverified, missing
	}
	if len(e.Warnings) > 0 {
		return Unverified, []string{"warn_present"}
	}
	if State(e.Verdict) != Deliverable {
		return Unverified, []string{"verdict_not_deliverable"}
	}
	return Deliverable, nil
}

// ParseJSON is strict: unknown fields (incl. report/report_claim) reject.
func ParseJSON(b []byte) (Envelope, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var e Envelope
	if err := dec.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("envelope parse: %w", err)
	}
	return e, nil
}

// Hash is the canonical content hash; volatile ts/run_id excluded.
func (e Envelope) Hash() string {
	c := e
	c.TS, c.RunID = "", ""
	c.F2P, c.P2P = sorted(c.F2P), sorted(c.P2P)
	c.Reasons, c.Warnings = sorted(c.Reasons), sorted(c.Warnings)
	c.RequiredEscapeIDs = sorted(c.RequiredEscapeIDs)
	c.TestTypes = sortedBindings(c.TestTypes)
	c.Handles = slices.Clone(c.Handles)
	slices.SortFunc(c.Handles, func(a, b Handle) int {
		if a.Layer != b.Layer {
			return strings.Compare(a.Layer, b.Layer)
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// sorted copies before sorting so Hash never mutates the receiver.
func sorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// sortedBindings canonicalizes test-type bindings for Hash without
// mutating the receiver: bindings sorted by type, scenario ids sorted.
func sortedBindings(in []TestTypeBinding) []TestTypeBinding {
	out := slices.Clone(in)
	for i := range out {
		out[i].ScenarioIDs = sorted(out[i].ScenarioIDs)
	}
	slices.SortFunc(out, func(a, b TestTypeBinding) int {
		return strings.Compare(a.Type, b.Type)
	})
	return out
}
