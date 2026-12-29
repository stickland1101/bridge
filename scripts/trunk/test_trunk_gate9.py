#!/usr/bin/env python3
"""trunk-gate-9 red/green test (change_kind=infra).

Required classes: integration / acceptance / regression.
- integration: anchor-check + accept scripts wired same-dir, single
  canonical then_hash 2e47b823... recomputes from frozen THEN.
- acceptance: no true-row input => UNKNOWN rc2 (never fake PASS);
  synthetic two-snapshot input meeting frozen Then => PASS rc0.
  Production five-table true rows remain successor evidence, not here.
- regression: multi-anchor / wrong anchor => FAIL rc1; missing
  manifest, MISSING table, short gap => UNKNOWN rc2; numeric
  violation (three-table diff) => FAIL rc1.
Run: python3 scripts/trunk/test_trunk_gate9.py  (plain asserts, no deps)
"""
import json
import pathlib
import subprocess
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
ACCEPT = HERE / "trunk-gate9-round3-accept.py"
ANCHOR = HERE / "trunk-gate9-anchor-check.py"
CANONICAL = "2e47b823b9e9acec87c4968a2c1ba94860366930cb56d56b3f81f9f978aca9e6"


def run(script, arg=None):
    cmd = [sys.executable, str(script)] + ([str(arg)] if arg else [])
    return subprocess.run(cmd, capture_output=True, text=True).returncode


def tmp_json(obj):
    f = tempfile.NamedTemporaryFile("w", suffix=".json", delete=False)
    json.dump(obj, f)
    f.close()
    return f.name


def snap(ts, changes, gate_runs, pipeline, tick=None):
    s = {"ts": ts, "counts": {"changes": changes, "trains": changes,
                              "train_changes": changes,
                              "gate_runs": gate_runs,
                              "pipeline_events": pipeline}}
    if tick:
        s["tick"] = tick
    return s


def main():
    assert ACCEPT.exists(), "accept script missing (red)"
    assert ANCHOR.exists(), "anchor-check script missing (red)"

    # integration: single canonical anchor passes
    assert run(ANCHOR, tmp_json({"gate": 9, "then_hash": CANONICAL})) == 0
    # regression: multi-anchor and wrong anchor fail, missing is UNKNOWN
    assert run(ANCHOR, tmp_json(
        {"gate": 9, "then_hashes": [CANONICAL, "b505e9d2" + "0" * 56]})) == 1
    assert run(ANCHOR, tmp_json({"gate": 9, "then_hash": "0" * 64})) == 1
    assert run(ANCHOR) == 2

    # acceptance: no true-row input is UNKNOWN, never PASS
    assert run(ACCEPT) == 2
    good = {"host": "8.221.108.244",
            "snap1": snap("2026-12-29T00:00:00+08:00", 2880, 10, 12515),
            "snap2": snap("2026-12-29T00:02:00+08:00", 2881, 11, 12520,
                          {"errors": 0, "ts": "2026-12-29T00:01:30+08:00"})}
    assert run(ACCEPT, tmp_json(good)) == 0

    # regression: MISSING table / short gap UNKNOWN; diff violation FAIL
    bad = json.loads(json.dumps(good))
    bad["snap2"]["counts"]["gate_runs"] = "MISSING"
    assert run(ACCEPT, tmp_json(bad)) == 2
    bad = json.loads(json.dumps(good))
    bad["snap2"]["ts"] = "2026-12-29T00:00:30+08:00"
    assert run(ACCEPT, tmp_json(bad)) == 2
    bad = json.loads(json.dumps(good))
    bad["snap2"]["counts"]["trains"] += 1
    assert run(ACCEPT, tmp_json(bad)) == 1

    print("PASS trunk-gate-9 integration/acceptance/regression")
    return 0


if __name__ == "__main__":
    sys.exit(main())
