#!/usr/bin/env python3
"""Unit tests for scripts/check_report.py (no external deps)."""

import importlib.util
import json
import os
import tempfile
import xml.etree.ElementTree as ET

HERE = os.path.dirname(os.path.abspath(__file__))
REPORT = os.path.join(HERE, "..", "scripts", "check_report.py")
spec = importlib.util.spec_from_file_location("check_report", REPORT)
cr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cr)


def _case(name, module, status, log_text=""):
    fd, path = tempfile.mkstemp(prefix="check-case-", suffix=".log")
    with os.fdopen(fd, "w", encoding="utf-8") as fh:
        fh.write(log_text)
    return {"name": name, "module": module, "status": status,
            "duration_ms": 1, "rc": 0 if status == "PASS" else 1,
            "log": path, "command": "", "detail": ""}


def test_case_id_keeps_package_identity():
    assert cr.case_id(_case("go-race", "internal/sched", "FAIL")) == "go-race:internal/sched"
    assert cr.case_id(_case("go-build", "./...", "FAIL")) == "go-build"
    assert cr.case_id(_case("go-test", "affected", "FAIL")) == "go-test:affected"


def test_signature_extracts_failed_tests_and_race_marker():
    c = _case("go-race", "internal/sched", "FAIL",
              "--- FAIL: TestA (0.01s)\nWARNING: DATA RACE\nFAIL\tpkg/sched\t0.2s\n")
    sig = cr.signature(c, open(c["log"], encoding="utf-8").read())
    assert "test:TestA" in sig
    assert "race" in sig
    assert "pkg:pkg/sched" in sig


def test_signature_names_broken_package_from_build_output():
    c = _case("go-build", "./...", "FAIL",
              "found packages broken (a.go) and other (b.go) in /tmp/x/internal/broken\n")
    sig = cr.signature(c, open(c["log"], encoding="utf-8").read())
    assert "path:internal/broken" in sig


def test_baseline_allows_only_known_signature():
    known = _case("go-test", "affected", "FAIL",
                  "--- FAIL: TestKnown (0.01s)\nFAIL\tpkg/x\t0.1s\n")
    new = _case("go-test", "affected", "FAIL",
                "--- FAIL: TestNew (0.01s)\nFAIL\tpkg/x\t0.1s\n")
    entries = {"go-test:affected": {"allow": ["test:TestKnown", "pkg:pkg/x"]}}
    new_fail, unknown, hits = cr.apply_baseline([known, new], entries)
    assert known["baseline"] is True
    assert new["baseline"] is False
    assert new_fail == ["go-test:affected"]
    assert hits == ["go-test:affected"]
    assert unknown == []


def test_unknown_is_never_pass():
    c = _case("go-vet", "./...", "UNKNOWN", "go toolchain missing\n")
    new_fail, unknown, _ = cr.apply_baseline([c], {})
    assert new_fail == []
    assert unknown == ["go-vet"]


def test_junit_marks_gating_failure_and_skips_shadow():
    cases = [
        dict(_case("go-build", "./...", "FAIL", "boom\n"), signature=["fail"],
             gating=True, baseline=False, id="go-build"),
        dict(_case("go-vet", "./...", "FAIL", "boom\n"), signature=["fail"],
             gating=False, baseline=True, id="go-vet"),
        dict(_case("python-ruff", "changed-python", "UNKNOWN", "no ruff\n"),
             signature=["unknown"], gating=False, baseline=False, id="python-ruff"),
    ]
    run = {"profile": "lane", "duration_ms": 3}
    with tempfile.TemporaryDirectory() as tmp:
        path = os.path.join(tmp, "junit.xml")
        cr.write_junit(path, run, cases)
        suite = ET.parse(path).getroot().find("testsuite")
        assert suite.get("tests") == "3"
        assert suite.get("failures") == "1"
        assert suite.get("skipped") == "2"


def test_report_json_roundtrip():
    cases = [dict(_case("go-build", "./...", "PASS"), signature=[], baseline=False,
                  gating=False, id="go-build")]
    meta = {"repo_root": ".", "profile": "lane", "strict": "0", "shadow": "1",
            "duration_ms": "5"}
    run = cr.build_run(meta, cases, [], [], [], False, True, "b.json", False, {}, False)
    payload = json.loads(json.dumps({"schema": cr.SCHEMA, "run": run, "cases": cases}))
    assert payload["schema"] == "bridge.check.report.v1"
    assert payload["run"]["verdict"] == "PASS"
    assert payload["cases"][0]["status"] == "PASS"
