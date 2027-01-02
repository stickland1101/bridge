package bddgate

import (
	"strings"
	"testing"
)

// Fixture: actions-session-bdd-gate scenarios as dispatched 2027-01-02.
// then_hash f8dfba5f... is the task-table anchor (canonical JSON sha256).
func fixture() []Scenario {
	src := "hidden_files/task-table-split-20270102.md"
	mk := func(id, kind, layer, given, when, then string) Scenario {
		return Scenario{ID: id, Kind: kind, EvidenceLayer: layer, Source: src,
			Given: given, When: when, Then: then, Author: "keeper"}
	}
	return []Scenario{
		mk("S1", "happy", "L2+L3", "任务书带场景指针+then_hash+change_kind且场景齐全", "派发Actions session", "resolve_task对锚通过,pi启动,envelope trace_coverage=100 scenario_count>0 verdict=done"),
		mk("S2", "boundary", "L1+L3", "scenario_count=0或trace_coverage<100", "green-gate产envelope", "verdict不得done,dispatcher判unverified打回keeper"),
		mk("S3", "error", "L2+L3", "缺S6/S7/S8类或红卡>0或then_hash不对锚", "resolve_task校验", "fail-closed不启动pi省配额,envelope blocked记原因"),
		mk("S4", "wiring", "L2+L3", "keeper派发->任务书->resolve_task->pi phase->green-gate矩阵artifact->dispatcher收割", "真入口全链一发", "每环字段对齐,Then到断言追溯矩阵进artifact"),
		mk("S5", "regression", "L1+L3", "无场景指针的存量canary任务", "push触发session", "存量豁免口径不变不误拦,canary仍done"),
		mk("S6", "behavior", "L2+L3", "用户/keeper看dash与envelope", "查一发被拦与一发正常session", "可见blocked原因与trace_coverage/scenario_count,不靠pi自述"),
		mk("S7", "lifecycle", "L1+L3", "场景作者登记/变更/过期", "同dispatch自写场景自执行尝试", "author与执行者分离校验拦下;场景变更then_hash更新旧锚失效"),
		mk("S8", "presentation", "L2+L3", "无trace数据", "打开dash/envelope视图", "中性未采集呈现禁假100/假0,真缺失判unverified"),
	}
}

const fixtureHash = "f8dfba5f49c5736fd7ae77fe2f68b774748fa9d31ce661131fe5acc4f87765be"

func validTask() Task {
	return Task{Phase: "red", ChangeKind: "infra", ThenHash: fixtureHash,
		Executor: "actions-session", Scenarios: fixture(), PresentationSurface: true}
}

// S1 happy + anchor compatibility with task-table canonical hash.
func TestS1ResolvePassesAndHashAnchors(t *testing.T) {
	if got := ThenHash(fixture()); got != fixtureHash {
		t.Fatalf("ThenHash=%s want task-table anchor %s", got, fixtureHash)
	}
	d := ResolveTask(validTask())
	if !d.Allowed || d.Verdict != "proceed" || d.ScenarioCount != 8 || len(d.Reasons) != 0 {
		t.Fatalf("decision=%+v", d)
	}
}

// S2 boundary: zero scenarios / partial trace can never be done.
func TestS2TraceBoundaryNeverDone(t *testing.T) {
	if tr := EvaluateTrace(nil, nil, true); tr.CanDone() || tr.DoneVerdict() != "unverified" {
		t.Fatalf("empty trace=%+v", tr)
	}
	ids := []string{"S1", "S2", "S3", "S4", "S5", "S6", "S7"} // 7/8
	tr := EvaluateTrace(fixture(), ids, true)
	if tr.Coverage == nil || *tr.Coverage >= 100 || tr.CanDone() || tr.DoneVerdict() != "unverified" {
		t.Fatalf("partial trace=%+v coverage=%v", tr, tr.Coverage)
	}
	full := EvaluateTrace(fixture(), append(ids, "S8", "S8", "bogus"), true)
	if full.Coverage == nil || *full.Coverage != 100 || !full.CanDone() || full.DoneVerdict() != "done" {
		t.Fatalf("full trace=%+v", full)
	}
}

// S3 error: missing kind / red cards / bad anchor / bad phase fail closed.
func TestS3FailClosed(t *testing.T) {
	cases := map[string]func(*Task){
		"missing behavior":     func(tk *Task) { tk.Scenarios = tk.Scenarios[:5] },
		"missing presentation": func(tk *Task) { tk.Scenarios = tk.Scenarios[:7] },
		"red cards":            func(tk *Task) { tk.RedCards = 1 },
		"bad anchor":           func(tk *Task) { tk.ThenHash = strings.Repeat("0", 64) },
		"bad phase":            func(tk *Task) { tk.Phase = "purple" },
		"no change_kind":       func(tk *Task) { tk.ChangeKind = "" },
		"empty then":           func(tk *Task) { tk.Scenarios[0].Then = "" },
		"duplicate id":         func(tk *Task) { tk.Scenarios[1].ID = "S1" },
	}
	for name, mutate := range cases {
		tk := validTask()
		mutate(&tk)
		// Re-anchor where the mutation is not itself the anchor, so each
		// case fails for its own reason, not hash drift.
		if name != "bad anchor" {
			tk.ThenHash = ThenHash(tk.Scenarios)
		}
		d := ResolveTask(tk)
		if d.Allowed || d.Verdict != "blocked" || len(d.Reasons) == 0 {
			t.Errorf("%s: decision=%+v want blocked with reasons", name, d)
		}
	}
}

// S4 wiring: resolve -> matrix -> trace -> verdict, fields aligned.
func TestS4MatrixWiring(t *testing.T) {
	d := ResolveTask(validTask())
	if !d.Allowed {
		t.Fatalf("resolve blocked: %+v", d)
	}
	assertions := map[string]string{}
	for _, s := range fixture() {
		assertions[s.ID] = "Test" + s.ID
	}
	m := BuildMatrix(fixture(), assertions)
	if len(m) != 8 || m[0].ScenarioID != "S1" || m[0].Then == "" || m[0].Assertion != "TestS1" {
		t.Fatalf("matrix=%+v", m)
	}
	if tr := EvaluateMatrix(m); !tr.CanDone() || tr.ScenarioCount != 8 {
		t.Fatalf("matrix trace=%+v", tr)
	}
	delete(assertions, "S6")
	if tr := EvaluateMatrix(BuildMatrix(fixture(), assertions)); tr.CanDone() {
		t.Fatalf("missing assertion must not be done: %+v", tr)
	}
}

// S5 regression: legacy canary without scenario pointer stays exempt.
func TestS5LegacyExempt(t *testing.T) {
	d := ResolveTask(Task{Phase: "green", LegacyNoScenarioPointer: true})
	if !d.Allowed || d.Verdict != "exempt" {
		t.Fatalf("legacy decision=%+v", d)
	}
	// Exemption must not swallow a task that does carry scenarios.
	tk := validTask()
	tk.LegacyNoScenarioPointer = true
	tk.ThenHash = strings.Repeat("0", 64)
	if d := ResolveTask(tk); d.Allowed {
		t.Fatalf("scenario task with bad anchor exempted: %+v", d)
	}
}

// S6 behavior: blocked reasons and trace numbers are machine-visible.
func TestS6VisibleReasonsAndNumbers(t *testing.T) {
	tk := validTask()
	tk.RedCards = 2
	d := ResolveTask(tk)
	if !strings.Contains(strings.Join(d.Reasons, ";"), "red_card") {
		t.Fatalf("reasons not visible: %+v", d)
	}
	tr := EvaluateTrace(fixture(), []string{"S1"}, true)
	if tr.ScenarioCount != 8 || tr.Coverage == nil || *tr.Coverage != 12.5 {
		t.Fatalf("trace numbers=%+v", tr)
	}
}

// S7 lifecycle: author/executor separation; scenario change kills old anchor.
func TestS7AuthorSeparationAndAnchorExpiry(t *testing.T) {
	tk := validTask()
	tk.Executor = "keeper" // same as scenario author
	if d := ResolveTask(tk); d.Allowed || !strings.Contains(strings.Join(d.Reasons, ";"), "author") {
		t.Fatalf("self-authored decision=%+v", d)
	}
	tk = validTask()
	tk.Scenarios[0].Author = ""
	if d := ResolveTask(tk); d.Allowed {
		t.Fatalf("unregistered author allowed: %+v", d)
	}
	tk = validTask()
	tk.Scenarios[0].Then += " (changed)" // old anchor must now fail
	if d := ResolveTask(tk); d.Allowed {
		t.Fatalf("changed scenario passed old anchor: %+v", d)
	}
}

// S8 presentation: no trace data = neutral not_collected, never fake 0/100.
func TestS8NotCollectedNeutral(t *testing.T) {
	tr := EvaluateTrace(fixture(), nil, false)
	if tr.Coverage != nil || tr.Presentation != "not_collected" || tr.CanDone() || tr.DoneVerdict() != "unverified" {
		t.Fatalf("not-collected trace=%+v", tr)
	}
}
