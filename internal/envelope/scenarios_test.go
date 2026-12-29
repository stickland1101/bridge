package envelope

import (
	"slices"
	"strings"
	"testing"
)

// Frozen BDD scenarios S1-S10 (bdd-1-scenarios, then_hash strong anchor
// 5124b9b3477ad8813f88725992030311d406e001dadd6bde248bcd70fba99350).
// Subtests are named by scenario id; Then statements are not edited here.
const frozenScenariosJSON = `[
 {
  "id": "S1",
  "kind": "normal",
  "given": "新行含结构化scenarios、then_hash=sha256(canonical_json(scenarios))、每场景>=1红测scenario_ids覆盖且base断言红",
  "when": "candidate_gate校验envelope v2",
  "then": "场景门通过,不因场景缺失封顶(其余门另判)",
  "evidence_layer": "L1",
  "source": "spec-migration-2"
 },
 {
  "id": "S2",
  "kind": "regression",
  "given": "冻结场景表与then_hash已锚定",
  "when": "改任一Then但不改then_hash后校验",
  "then": "校验红,判据被动过",
  "evidence_layer": "L1",
  "source": "spec-red-candidate-1"
 },
 {
  "id": "S3",
  "kind": "boundary",
  "given": "场景表中存在无红测scenario_ids覆盖的场景",
  "when": "candidate_gate校验envelope v2",
  "then": "封顶unverified,无覆盖场景=未验",
  "evidence_layer": "L1",
  "source": "spec-red-candidate-2"
 },
 {
  "id": "S4",
  "kind": "boundary",
  "given": "红测在base仅编译红(undefined symbol等)非断言红",
  "when": "红测回放判red_kind",
  "then": "判unverified,编译红不冒充断言红",
  "evidence_layer": "L1",
  "source": "spec-red-candidate-3"
 },
 {
  "id": "S5",
  "kind": "regression",
  "given": "绿步已冻结test blob与then_hash",
  "when": "蓝步重构同时改测或改Then",
  "then": "hash不符判红,蓝步测不变",
  "evidence_layer": "L1",
  "source": "spec-red-candidate-4"
 },
 {
  "id": "S6",
  "kind": "boundary",
  "given": "acceptance场景仅有L1证据(场景命令真跑)无L2真行/L3链路窗",
  "when": "申请签done",
  "then": "拒绝签done(红),done须L2+L3",
  "evidence_layer": "L2+L3",
  "source": "spec-red-candidate-5"
 },
 {
  "id": "S7",
  "kind": "escape",
  "given": "同类行已有merged后FAIL/假done生成的escape场景在场景库",
  "when": "派发同类新行未带入该escape场景",
  "then": "WARN且overall=UNKNOWN,不条件通过",
  "evidence_layer": "L1",
  "source": "spec-red-candidate-6"
 },
 {
  "id": "S8",
  "kind": "boundary",
  "given": "新行scenarios为空数组,或含重复id,或kind不在normal|boundary|compat|regression|escape",
  "when": "candidate_gate校验envelope v2",
  "then": "空表封顶unverified;重复id/未知kind校验红",
  "evidence_layer": "L1",
  "source": "boundary-audit-20261228"
 },
 {
  "id": "S9",
  "kind": "compat",
  "given": "存量旧envelope无scenarios字段(shadow期);新行必填scenarios",
  "when": "分别校验旧envelope与缺scenarios的新行envelope",
  "then": "旧envelope absent不封顶;新行缺字段封顶unverified",
  "evidence_layer": "L1",
  "source": "spec-migration-1-2"
 },
 {
  "id": "S10",
  "kind": "boundary",
  "given": "同一scenarios语义相同但JSON键序/空白/unicode转义不同",
  "when": "canonical_json后计算then_hash",
  "then": "then_hash相同;任一Then字符变化则then_hash必变",
  "evidence_layer": "L1",
  "source": "boundary-audit-20261228"
 }
]`

const frozenThenHash = "5124b9b3477ad8813f88725992030311d406e001dadd6bde248bcd70fba99350"

func frozenScenarios(t *testing.T) []Scenario {
	t.Helper()
	sc, err := ParseScenarios([]byte(frozenScenariosJSON))
	if err != nil {
		t.Fatalf("ParseScenarios frozen: %v", err)
	}
	return sc
}

func scenarioEnvelope(t *testing.T) Envelope {
	t.Helper()
	e := valid()
	e.ChangeKind = "code"
	e.RequiresScenarios = true
	e.Scenarios = frozenScenarios(t)
	e.ThenHash = frozenThenHash
	e.RedKind = "assertion"
	e.FrozenTestPatchSHA = e.TestPatchSHA
	ids := []string{"S1", "S2", "S3", "S4", "S5", "S6", "S7", "S8", "S9", "S10"}
	e.TestTypes = []TestTypeBinding{
		{Type: "unit", ScenarioIDs: ids},
		{Type: "regression", ScenarioIDs: []string{"S1", "S9"}},
	}
	return e
}

func hasReason(reasons []string, want string) bool {
	return slices.Contains(reasons, want)
}

func TestBDDScenarios(t *testing.T) {
	t.Run("S1 normal scenario gate passes", func(t *testing.T) {
		e := scenarioEnvelope(t)
		if got, reasons := e.Validate(); got != Deliverable || len(reasons) != 0 {
			t.Errorf("S1: got %s %v want deliverable []", got, reasons)
		}
		if got := ComputeThenHash(e.Scenarios); got != frozenThenHash {
			t.Errorf("S1: ComputeThenHash=%s want %s", got, frozenThenHash)
		}
	})
	t.Run("S2 then changed without hash is blocked", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.Scenarios[0].Then += "改"
		got, reasons := e.Validate()
		if got != Blocked || !hasReason(reasons, "then_hash_mismatch") {
			t.Errorf("S2: got %s %v want blocked then_hash_mismatch", got, reasons)
		}
	})
	t.Run("S3 uncovered scenario caps unverified", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.TestTypes[0].ScenarioIDs = e.TestTypes[0].ScenarioIDs[:9] // drop S10
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "scenario_uncovered:S10") {
			t.Errorf("S3: got %s %v want unverified scenario_uncovered:S10", got, reasons)
		}
	})
	t.Run("S4 compile red is not assertion red", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.RedKind = "compile"
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "red_compile_only") {
			t.Errorf("S4: got %s %v want unverified red_compile_only", got, reasons)
		}
		e.RedKind = "bogus"
		got, reasons = e.Validate()
		if got != Blocked || !hasReason(reasons, "red_kind_unknown") {
			t.Errorf("S4b: got %s %v want blocked red_kind_unknown", got, reasons)
		}
	})
	t.Run("S5 blue changing test blob is blocked", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.TestPatchSHA = h1 // frozen was h2
		got, reasons := e.Validate()
		if got != Blocked || !hasReason(reasons, "test_blob_changed") {
			t.Errorf("S5: got %s %v want blocked test_blob_changed", got, reasons)
		}
	})
	t.Run("S6 acceptance L1 only cannot sign deliverable", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.Handles = []Handle{{Layer: "L1", Ref: "cmd:run"}}
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "l2_handle_missing") || !hasReason(reasons, "l3_handle_missing") {
			t.Errorf("S6: got %s %v want unverified l2+l3 missing", got, reasons)
		}
		e.Handles = []Handle{{Layer: "L2", Ref: "db:row"}}
		got, reasons = e.Validate()
		if got != Unverified || hasReason(reasons, "l2_handle_missing") || !hasReason(reasons, "l3_handle_missing") {
			t.Errorf("S6b: got %s %v want only l3 missing", got, reasons)
		}
	})
	t.Run("S7 missing escape scenario warns unverified", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.RequiredEscapeIDs = []string{"S7", "ESC-9"}
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "escape_scenario_missing:ESC-9") || hasReason(reasons, "escape_scenario_missing:S7") {
			t.Errorf("S7: got %s %v want unverified escape_scenario_missing:ESC-9 only", got, reasons)
		}
		e.RequiredEscapeIDs = []string{"S7"}
		if got, _ := e.Validate(); got != Deliverable {
			t.Errorf("S7b: got %s want deliverable", got)
		}
	})
	t.Run("S8 empty duplicate unknown kind", func(t *testing.T) {
		e := scenarioEnvelope(t)
		e.Scenarios = nil
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "scenario_missing") {
			t.Errorf("S8 empty: got %s %v want unverified scenario_missing", got, reasons)
		}
		e = scenarioEnvelope(t)
		e.Scenarios[1].ID = "S1"
		e.ThenHash = ComputeThenHash(e.Scenarios)
		got, reasons = e.Validate()
		if got != Blocked || !hasReason(reasons, "scenario_duplicate_id:S1") {
			t.Errorf("S8 dup: got %s %v want blocked scenario_duplicate_id:S1", got, reasons)
		}
		e = scenarioEnvelope(t)
		e.Scenarios[0].Kind = "weird"
		e.ThenHash = ComputeThenHash(e.Scenarios)
		got, reasons = e.Validate()
		if got != Blocked || !hasReason(reasons, "scenario_kind_unknown:S1") {
			t.Errorf("S8 kind: got %s %v want blocked scenario_kind_unknown:S1", got, reasons)
		}
		e = scenarioEnvelope(t)
		e.Scenarios[0].ID = ""
		e.ThenHash = ComputeThenHash(e.Scenarios)
		got, reasons = e.Validate()
		if got != Blocked || !hasReason(reasons, "scenario_id_missing") {
			t.Errorf("S8 id: got %s %v want blocked scenario_id_missing", got, reasons)
		}
		e = scenarioEnvelope(t)
		e.Scenarios[0].Then = ""
		e.ThenHash = ComputeThenHash(e.Scenarios)
		got, reasons = e.Validate()
		if got != Blocked || !hasReason(reasons, "scenario_then_missing:S1") {
			t.Errorf("S8 then: got %s %v want blocked scenario_then_missing:S1", got, reasons)
		}
	})
	t.Run("S9 compat old absent new required", func(t *testing.T) {
		old := valid() // no scenarios, not required: shadow compat
		if got, _ := old.Validate(); got != Deliverable {
			t.Errorf("S9 old: got %s want deliverable", got)
		}
		e := valid()
		e.RequiresScenarios = true
		got, reasons := e.Validate()
		if got != Unverified || !hasReason(reasons, "scenario_missing") {
			t.Errorf("S9 new: got %s %v want unverified scenario_missing", got, reasons)
		}
	})
	t.Run("S10 canonical hash stable", func(t *testing.T) {
		a, err := ParseScenarios([]byte(`[{"id":"S1","kind":"normal","given":"g<>&","when":"w","then":"t","evidence_layer":"L1","source":"s"}]`))
		if err != nil {
			t.Fatal(err)
		}
		// Same semantics: reordered keys, whitespace, unicode escape for g.
		b, err := ParseScenarios([]byte("[ { \"source\" : \"s\", \"then\" : \"t\", \"when\" : \"w\", \"given\" : \"\\u0067<>&\", \"kind\" : \"normal\", \"id\" : \"S1\", \"evidence_layer\" : \"L1\" } ]"))
		if err != nil {
			t.Fatal(err)
		}
		if ComputeThenHash(a) != ComputeThenHash(b) {
			t.Errorf("S10: canonical hashes differ %s vs %s", ComputeThenHash(a), ComputeThenHash(b))
		}
		b[0].Then = "t2"
		if ComputeThenHash(a) == ComputeThenHash(b) {
			t.Error("S10: then change did not change hash")
		}
		if ComputeThenHash(nil) != ComputeThenHash([]Scenario{}) {
			t.Error("S10: nil and empty scenarios must hash alike")
		}
		if _, err := ParseScenarios([]byte(`[{"id":"S1","surprise":1}]`)); err == nil {
			t.Error("S10: unknown scenario field accepted")
		}
		if _, err := ParseScenarios([]byte(`not json`)); err == nil {
			t.Error("S10: invalid json accepted")
		}
	})
}

func TestScenarioBindingEdges(t *testing.T) {
	e := scenarioEnvelope(t)
	e.TestTypes = append(e.TestTypes, TestTypeBinding{Type: "unit", ScenarioIDs: []string{"NOPE"}})
	got, reasons := e.Validate()
	if got != Blocked || !hasReason(reasons, "scenario_binding_unknown:NOPE") {
		t.Errorf("binding unknown: got %s %v", got, reasons)
	}
	e = scenarioEnvelope(t)
	e.ChangeKind = "bogus"
	got, reasons = e.Validate()
	if got != Blocked || !hasReason(reasons, "change_kind_unknown") {
		t.Errorf("change_kind: got %s %v", got, reasons)
	}
	for _, kind := range []string{"code", "ui", "api", "infra", "parser", "perf", "resilience", ""} {
		e = scenarioEnvelope(t)
		e.ChangeKind = kind
		if got, reasons := e.Validate(); got != Deliverable {
			t.Errorf("change_kind %q: got %s %v want deliverable", kind, got, reasons)
		}
	}
	for _, kind := range []string{"normal", "boundary", "compat", "regression", "escape"} {
		e = scenarioEnvelope(t)
		e.Scenarios[0].Kind = kind
		e.ThenHash = ComputeThenHash(e.Scenarios)
		if got, reasons := e.Validate(); got != Deliverable {
			t.Errorf("scenario kind %q: got %s %v want deliverable", kind, got, reasons)
		}
	}
	// Envelope JSON round-trip carries scenario fields; unknown still rejected.
	parsed, err := ParseJSON([]byte(`{"task_id":"x","change_kind":"code","requires_scenarios":true,` +
		`"scenarios":[{"id":"S1","kind":"normal","given":"g","when":"w","then":"t","evidence_layer":"L1","source":"s"}],` +
		`"test_types":[{"type":"unit","scenario_ids":["S1"]}],"red_kind":"assertion",` +
		`"required_escape_ids":["S7"],"frozen_test_patch_sha":"` + h2 + `"}`))
	if err != nil {
		t.Fatalf("ParseJSON scenarios: %v", err)
	}
	if len(parsed.Scenarios) != 1 || parsed.Scenarios[0].Then != "t" ||
		len(parsed.TestTypes) != 1 || parsed.TestTypes[0].ScenarioIDs[0] != "S1" ||
		!parsed.RequiresScenarios || parsed.ChangeKind != "code" || parsed.RedKind != "assertion" ||
		parsed.RequiredEscapeIDs[0] != "S7" || parsed.FrozenTestPatchSHA != h2 {
		t.Errorf("ParseJSON scenarios mismatch: %+v", parsed)
	}
	// Hash is order-insensitive for bindings/escape ids and does not mutate.
	a, b := scenarioEnvelope(t), scenarioEnvelope(t)
	a.RequiredEscapeIDs = []string{"S7", "S3"}
	b.RequiredEscapeIDs = []string{"S3", "S7"}
	b.TestTypes[0].ScenarioIDs = slices.Clone(b.TestTypes[0].ScenarioIDs)
	slices.Reverse(b.TestTypes[0].ScenarioIDs)
	if a.Hash() != b.Hash() {
		t.Error("Hash: binding order changed hash")
	}
	if b.TestTypes[0].ScenarioIDs[0] != "S10" {
		t.Error("Hash mutated receiver binding order")
	}
	if !strings.HasPrefix(frozenThenHash, "5124b9b3") {
		t.Fatal("anchor drift")
	}
}
