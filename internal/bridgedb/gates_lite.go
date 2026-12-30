package bridgedb

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// B4 gates lite (taskbook-B4-gates, local deterministic core only):
// pure-function judging for the intake gate (candidate->queued), the
// evaluating verdict gate, and the successor exit gate. No DB, no
// flag, no production wiring: callers (transition guard / keeper
// shadow) decide what a non-empty reason list does. Reason codes for
// owner/deadline/debate deliberately match B1ShadowIntake so shadow
// divergence counting speaks one vocabulary; layer rules match
// CheckDoneGate (PASS needs L1+(L2|L3), P0 needs L1+L2+L3).

// IntakeGateInput is the single intake schema. DeliveryRequired is a
// pointer so "not declared" is distinguishable from false;
// PriorDeliveryRequired carries the value recorded at first intake
// (nil on first declaration) so post-hoc rejudging is detectable.
type IntakeGateInput struct {
	Owner            string
	DeadlineAt       int64 // unix ms
	Now              int64 // unix ms; 0 skips the expiry check
	Topology         string
	FactClass        string // "fact" | "soft" | ...
	WrittenReason    string
	FailFirstRef     string // hard acceptance option A
	RubricRef        string // hard acceptance option B, needs RubricHash
	RubricHash       string
	GuardrailClass   string // resource | cognitive
	GuardrailRefs    []string
	SuccessorTrigger string
	Project          string
	Repo             string
	Class            string // e.g. P0, backtest
	MemClass         string // light | standard | heavy
	MemBudgetMB      int

	GateExecutorCapability string
	ParentTaskID           string
	DeliveryRequired      *bool
	PriorDeliveryRequired *bool
	DeliveryDeclaredPhase string // "intake" | "posthoc"
}

var intakeTopologies = map[string]bool{
	"pipeline": true, "coordinator": true, "fanout": true,
	"verifier": true, "race": true, "debate": true,
}

// Successor trigger enum (lite-defined from BRIDGE-C §3:
// deterministic failure / stall / fake DONE, plus verifier FAIL;
// align with B6 before enforce).
var successorTriggers = map[string]bool{
	"deterministic_failure": true, "stall": true,
	"fake_done": true, "verifier_fail": true,
}

// ValidateIntakeGate returns itemised reason codes in schema order;
// empty means the task may enter the dispatch pool. Rejection is not
// discard: the caller keeps the task in candidate with these codes.
func ValidateIntakeGate(in IntakeGateInput) []string {
	var v []string
	v = append(v, ValidateGateReachabilityFields(Task{GateExecutorCapability: in.GateExecutorCapability, ParentTaskID: in.ParentTaskID})...)
	if strings.TrimSpace(in.Owner) == "" {
		v = append(v, "missing_owner")
	}
	if in.DeadlineAt == 0 {
		v = append(v, "missing_deadline")
	} else if in.Now > 0 && in.DeadlineAt <= in.Now {
		v = append(v, "deadline_expired")
	}
	switch {
	case strings.TrimSpace(in.Topology) == "":
		v = append(v, "missing_topology")
	case !intakeTopologies[in.Topology]:
		v = append(v, "invalid_topology")
	case in.Topology == "debate" && in.FactClass == "fact":
		v = append(v, "debate_for_fact")
	case in.Topology == "debate" && strings.TrimSpace(in.WrittenReason) == "":
		v = append(v, "debate_without_written_reason")
	}
	switch {
	case strings.TrimSpace(in.FailFirstRef) != "":
		// hard acceptance via fail-first script reference
	case strings.TrimSpace(in.RubricRef) != "" && strings.TrimSpace(in.RubricHash) != "":
		// hard acceptance via rubric + frozen hash
	case strings.TrimSpace(in.RubricRef) != "":
		v = append(v, "rubric_without_frozen_hash")
	default:
		v = append(v, "missing_hard_acceptance")
	}
	switch in.GuardrailClass {
	case "":
		v = append(v, "missing_guardrail_class")
	case "resource":
		if len(in.GuardrailRefs) == 0 {
			v = append(v, "resource_without_guardrail_refs")
		}
	case "cognitive":
	default:
		v = append(v, "invalid_guardrail_class")
	}
	switch {
	case strings.TrimSpace(in.SuccessorTrigger) == "":
		v = append(v, "missing_successor_trigger")
	case !successorTriggers[in.SuccessorTrigger]:
		v = append(v, "invalid_successor_trigger")
	}
	if strings.TrimSpace(in.Project) == "" {
		v = append(v, "missing_project")
	}
	if strings.TrimSpace(in.Repo) == "" {
		v = append(v, "missing_repo")
	}
	switch in.MemClass {
	case "":
		v = append(v, "missing_mem_class")
	case "light", "standard":
	case "heavy":
		if in.MemBudgetMB <= 0 {
			v = append(v, "heavy_without_mem_budget")
		}
	default:
		v = append(v, "invalid_mem_class")
	}
	if in.Class == "backtest" && in.MemBudgetMB <= 0 && in.MemClass != "heavy" {
		v = append(v, "backtest_without_mem_budget")
	}
	switch {
	case in.DeliveryRequired == nil:
		v = append(v, "missing_delivery_required")
	case in.PriorDeliveryRequired != nil && *in.PriorDeliveryRequired != *in.DeliveryRequired:
		v = append(v, "delivery_required_rejudged")
	case !*in.DeliveryRequired && in.PriorDeliveryRequired == nil &&
		in.DeliveryDeclaredPhase != "intake":
		v = append(v, "delivery_false_not_predeclared")
	}
	return v
}

// EvalGateInput is one evaluating-gate judgement. Only structured
// item results are accepted: an LLM judge absolute score is refused
// outright, never a PASS basis.
type EvalGateInput struct {
	Class            string // "P0" gets the stricter layer rule
	GateKind         string // pre_merge | post_deploy | post_enable
	Layers           []string
	HealthyOnly      bool // evidence is only 200/healthy
	WarnPresent      bool
	VerifierRequired bool
	VerifierEvidence bool // independent verifier attempt evidence
	ReceiptPresent   bool
	HardFail         bool
	Trust            string // PASS requires "evidenced"
	LLMAbsoluteScore *float64
}

type EvalGateResult struct {
	Verdict string   `json:"verdict"` // PASS | FAIL | UNKNOWN
	Reasons []string `json:"reasons,omitempty"`
}

var evalGateKinds = map[string]bool{
	"pre_merge": true, "post_deploy": true, "post_enable": true,
}

// JudgeEvalGate is the deterministic evaluating verdict. UNKNOWN is
// the default for anything unproven; WARN in presence can never
// become a conditional PASS; healthy alone never passes.
func JudgeEvalGate(in EvalGateInput) EvalGateResult {
	if in.LLMAbsoluteScore != nil {
		return EvalGateResult{"UNKNOWN", []string{"llm_absolute_score_rejected"}}
	}
	if !in.ReceiptPresent {
		return EvalGateResult{"UNKNOWN", []string{"receipt_missing"}}
	}
	if in.HardFail {
		return EvalGateResult{"FAIL", []string{"hard_check_failed"}}
	}
	var v []string
	if !evalGateKinds[in.GateKind] {
		v = append(v, "invalid_gate_kind")
	}
	if in.WarnPresent {
		v = append(v, "warn_present")
	}
	if in.HealthyOnly {
		v = append(v, "healthy_only_never_pass")
	}
	if in.VerifierRequired && !in.VerifierEvidence {
		v = append(v, "verifier_required_unmet")
	}
	if in.Trust != "evidenced" {
		v = append(v, "trust_below_evidenced")
	}
	layers := map[string]bool{}
	for _, l := range in.Layers {
		layers[strings.TrimSpace(l)] = true
	}
	switch {
	case in.Class == "P0" && !(layers["L1"] && layers["L2"] && layers["L3"]):
		if layers["L1"] && (layers["L2"] || layers["L3"]) {
			v = append(v, "p0_needs_l2_and_l3")
		} else {
			v = append(v, "insufficient_evidence_layers")
		}
	case !layers["L1"] || (!layers["L2"] && !layers["L3"]):
		v = append(v, "insufficient_evidence_layers")
	}
	if len(v) > 0 {
		return EvalGateResult{"UNKNOWN", v}
	}
	return EvalGateResult{Verdict: "PASS"}
}

// SuccessorGateInput is the successor exit check: a successor must
// cite a failure packet, declare a non-empty delta, and differ in
// shape from the previous attempt (signature comparison, not
// self-report). Complements CreateSuccessor, which enforces the
// first two at write time but has no shape signature yet.
type SuccessorGateInput struct {
	FailurePacketRef string
	DeltaDeclared    string
	Signature        string
	PrevSignature    string
	SameReasonStreak int
}

func ValidateSuccessorGate(in SuccessorGateInput) []string {
	var v []string
	if strings.TrimSpace(in.FailurePacketRef) == "" {
		v = append(v, "missing_failure_packet")
	}
	if strings.TrimSpace(in.DeltaDeclared) == "" {
		v = append(v, "missing_delta")
	}
	switch {
	case strings.TrimSpace(in.Signature) == "" || strings.TrimSpace(in.PrevSignature) == "":
		v = append(v, "missing_signature")
	case in.Signature == in.PrevSignature:
		v = append(v, "same_shape_signature")
		if in.SameReasonStreak >= 2 {
			v = append(v, "same_reason_streak_exceeded")
		}
	}
	return v
}

// SuccessorShapeSignature hashes the shape-defining fields of an
// attempt (normalised) so same-shape redispatch is comparable
// server-side.
func SuccessorShapeSignature(topology, scope, approach string) string {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	sum := sha256.Sum256([]byte(norm(topology) + "\x00" + norm(scope) + "\x00" + norm(approach)))
	return hex.EncodeToString(sum[:])
}
