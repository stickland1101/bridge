#!/usr/bin/env python3
"""BDD 外环漂移三查 + scenario_count 防假绿红测 (2027-01-01 路3).
S2 boundary: 0 场景判 fail; S3 error: undefined 红/孤儿打回; S5 regression: 绿蓝期 .feature 只读.
"""
import json, sys, tempfile
from pathlib import Path
sys.path.insert(0, str(Path(__file__).parent))
import green_gate_ci as g

FEATURE = """Feature: dash 概览呈现
  Scenario: dash 概览无残留
    Given dash 概览页可达
    When Playwright 打开 dash 概览并截图
    Then 渲染文本不含 "Error" 残留
"""
STEPS_GO = '''package bdd
func InitializeScenario(ctx *godog.ScenarioContext) {
	ctx.Step(`^dash 概览页可达$`, s.dashReachable)
	ctx.Step(`^Playwright 打开 dash 概览并截图$`, s.openDashWithPlaywright)
	ctx.Step(`^渲染文本不含 "Error" 残留$`, s.noErrorResidue)
}
'''

def _tree(feature=FEATURE, steps=STEPS_GO):
    d = Path(tempfile.mkdtemp())
    (d / "bdd" / "features").mkdir(parents=True)
    (d / "bdd" / "features" / "dash_overview.feature").write_text(feature)
    (d / "bdd" / "bdd_test.go").write_text(steps)
    return d

def test_drift_clean():
    d = _tree()
    assert g.bdd_drift_check(str(d)) == [], g.bdd_drift_check(str(d))

def test_undefined_step_red():
    d = _tree(feature=FEATURE + '    And 未定义的步骤\n')
    fails = g.bdd_drift_check(str(d))
    assert any("undefined" in f for f in fails), fails

def test_orphan_step_rejected():
    d = _tree(steps=STEPS_GO.replace("}", '\tctx.Step(`^孤儿步骤$`, s.orphan)\n}', 1))
    fails = g.bdd_drift_check(str(d))
    assert any("orphan" in f for f in fails), fails

def test_feature_hash_stable_and_sensitive():
    d = _tree()
    h1 = g.bdd_feature_hash(str(d))
    assert h1 == g.bdd_feature_hash(str(d)) and len(h1) == 64
    (d / "bdd" / "features" / "dash_overview.feature").write_text(FEATURE + "# drift\n")
    assert g.bdd_feature_hash(str(d)) != h1

def test_feature_readonly_in_green_blue():
    d = _tree()
    fails = g.bdd_drift_check(str(d), changed_features=["bdd/features/dash_overview.feature"], phase="green")
    assert any("readonly" in f for f in fails), fails
    assert g.bdd_drift_check(str(d), changed_features=["bdd/features/dash_overview.feature"], phase="red") == []

def test_scenario_count_zero_is_fail():
    d = Path(tempfile.mkdtemp())
    p = d / "cucumber.json"
    p.write_text("[]")
    assert g.bdd_scenario_count(str(p)) == 0
    assert g.bdd_count_verdict(0) == "fail"  # 0 场景假绿封死
    p.write_text(json.dumps([{"name": "f", "elements": [{"name": "s1", "type": "scenario"}]}]))
    assert g.bdd_scenario_count(str(p)) == 1
    assert g.bdd_count_verdict(1) == "pass"

# --- Then->断言追溯矩阵 (2027-01-02 BDD机器化) ---
CUCUMBER = [{"name": "dash 概览呈现", "elements": [{"name": "dash 概览无残留", "type": "scenario", "steps": [
    {"name": "dash 概览页可达", "result": {"status": "passed"}},
    {"name": "Playwright 打开 dash 概览并截图", "result": {"status": "passed"}},
    {"name": "渲染文本不含 \"Error\" 残留", "result": {"status": "passed"}}]}]}]

def _matrix_tree(feature=FEATURE, steps=STEPS_GO, cucumber=CUCUMBER):
    d = _tree(feature, steps)
    (d / "bdd-artifacts").mkdir(exist_ok=True)
    (d / "bdd-artifacts" / "cucumber.json").write_text(json.dumps(cucumber))
    return d

def test_then_matrix_full_coverage():
    d = _matrix_tree()
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"), run_id="42")
    assert m["schema"] == "then-assertion-matrix/v1" and m["run_id"] == "42"
    assert m["coverage"] == {"then_total": 1, "bound": 1, "bound_rows": 1, "executed": 1, "passed": 1, "coverage_pct": 100.0}, m
    row = m["rows"][0]
    assert row["then_id"].endswith(":T1") and row["result"] == "passed"
    assert row["assertion"]["kind"] == "playwright" and row["assertion"]["layer"] == "S8-page-text" and "noErrorResidue" in row["assertion"]["location"]
    assert g.bdd_matrix_verdict(m) == "pass"

def test_then_matrix_unbound_is_red():
    d = _matrix_tree(feature=FEATURE + '    And 未绑定的Then\n')
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    assert any(r["result"] == "unbound" for r in m["rows"]), m
    assert g.bdd_matrix_verdict(m) == "fail"

def test_then_matrix_not_run_is_red():
    d = _matrix_tree(cucumber=[])
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    assert m["rows"] and all(r["result"] == "not_run" for r in m["rows"]), m
    assert g.bdd_matrix_verdict(m) == "fail"

def test_then_matrix_zero_then_is_fail():
    d = _matrix_tree(feature="Feature: x\n  Scenario: y\n    Given dash 概览页可达\n")
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    assert m["coverage"]["then_total"] == 0 and g.bdd_matrix_verdict(m) == "fail"

def test_examples_expand_and_shared_bound_counts_once():
    feat = FEATURE + """
  Scenario Outline: 残留词参数化
    Given dash 概览页可达
    When Playwright 打开 dash 概览并截图
    Then 渲染文本不含 "<word>" 残留
    Examples:
      | word |
      | Error |
      | No Data |
"""
    steps = STEPS_GO.replace("noErrorResidue", "noResidueWord").replace('"Error"', '"([^"]+)"')
    cuc = [{"name": "f", "elements": [{"name": "s", "type": "scenario", "steps": [
        {"name": '渲染文本不含 "Error" 残留', "result": {"status": "passed"}},
        {"name": '渲染文本不含 "No Data" 残留', "result": {"status": "passed"}}]}]}]
    d = _matrix_tree(feature=feat, steps=steps, cucumber=cuc)
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    assert m["coverage"]["then_total"] == 3, m
    assert m["coverage"]["bound"] == 1 and m["coverage"]["bound_rows"] == 3, m  # 共用断言bound只计一
    assert g.bdd_matrix_verdict(m) == "pass"

def test_matrix_coverage_property_boundary():
    # Examples边界喂property: 任意passed/total组合 verdict pass iff 全passed且total>0
    import random
    rng = random.Random(20270102)
    for _ in range(200):
        total = rng.randint(0, 8)
        rows = [{"assertion": {"location": "x:f"} if rng.random() < 0.8 else None,
                 "result": rng.choice(["passed", "failed", "not_run", "unbound"])}
                for _ in range(total)]
        for r in rows:
            if r["assertion"] is None:
                r["result"] = "unbound"
        cov = g._bdd_matrix_coverage(rows)
        expect = "pass" if total > 0 and all(r["result"] == "passed" for r in rows) else "fail"
        assert g.bdd_matrix_verdict({"coverage": cov}) == expect, (rows, cov)
        assert 0.0 <= cov["coverage_pct"] <= 100.0


def test_bdd_trace_schema_full_bound():
    d = _matrix_tree()
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"), run_id="42")
    t = g.bdd_trace(m, scenario_count=1)
    assert t["schema_version"] == 1 and t["scenario_count"] == 1
    assert t["coverage"] == {"bound": 1, "total": 1, "pct": 100.0}, t
    assert t["unbound"] == []
    b = t["bindings"][0]
    assert b["status"] == "pass" and b["then"]
    a = b["assertion"]
    assert a["kind"] == "playwright" and a["file"].endswith("bdd_test.go")
    assert isinstance(a["line"], int) and a["line"] > 0 and a["name"] == "noErrorResidue", a

def test_bdd_trace_unbound_not_bound():
    d = _matrix_tree(feature=FEATURE + '    And 未绑定的Then\n')
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    t = g.bdd_trace(m, scenario_count=1)
    assert t["coverage"]["total"] == 2 and t["coverage"]["bound"] == 1, t
    assert len(t["unbound"]) == 1

def test_bdd_trace_shared_assertion_counts_once():
    d = _matrix_tree(feature=FEATURE + '    And 渲染文本不含 "Error" 残留\n')
    m = g.bdd_then_matrix(str(d), str(d / "bdd-artifacts" / "cucumber.json"))
    t = g.bdd_trace(m, scenario_count=1)
    assert t["coverage"]["total"] == 1 and t["coverage"]["bound"] == 1, t  # 相同Then去重不膨胀(契约§6)

if __name__ == "__main__":
    for name, fn in sorted(dict(globals()).items()):
        if name.startswith("test_"):
            fn(); print(f"ok {name}")
    print("all bdd_gate tests pass")
