"""ci-6-trunk-sep: trunk-gate only queue/combination/FF; testing in green-gate."""
import os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from separation_guard import check_separation

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")

def _read(p):
    with open(os.path.join(ROOT, p), encoding="utf-8") as f:
        return f.read()

def test_trunk_gate_has_no_test_execution():
    r = check_separation(_read(".github/workflows/trunk-gate.yml"),
                         _read(".github/workflows/green-gate.yml"))
    assert r["violations"] == [], r

def test_queue_combination_ff_retained():
    r = check_separation(_read(".github/workflows/trunk-gate.yml"),
                         _read(".github/workflows/green-gate.yml"))
    assert r["queue_semantics"] is True, r
    assert r["ff_land"] is True, r

def test_violation_reported_not_unknown():
    r = check_separation('run: ["go", "test", "./..."]\nconcurrency: trunk-land\n',
                         "green-gate")
    assert r["violations"], r

if __name__ == "__main__":
    test_trunk_gate_has_no_test_execution()
    test_queue_combination_ff_retained()
    test_violation_reported_not_unknown()
    print("separation_guard ok")
