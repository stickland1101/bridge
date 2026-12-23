#!/usr/bin/env python3
"""Unit-level regression checks for the cred-direct R2 gate helpers.

The real verification is scripts/cred-direct-canary-r2-gate.py; this lightweight
test pins the fail-first predicates themselves (narrowing, TTL, ref_allow).
"""
import datetime as dt
import importlib.util
import os
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("r2gate", ROOT / "scripts" / "cred-direct-canary-r2-gate.py")
gate = importlib.util.module_from_spec(spec)
assert spec.loader
spec.loader.exec_module(gate)

now = dt.datetime(2026, 12, 23, 0, 0, 0, tzinfo=dt.timezone.utc)
good_body = {"repository_ids": [gate.REPO_ID], "permissions": {"contents": "read", "metadata": "read"}}
assert gate.mint_body_narrowed(good_body)
assert not gate.mint_body_narrowed({"repository_ids": [gate.REPO_ID, 2], "permissions": good_body["permissions"]})
assert not gate.mint_body_narrowed({"repository_ids": [gate.REPO_ID], "permissions": {"contents": "write", "metadata": "read"}})
assert gate.ttl_within_limit("2026-12-23T01:00:00Z", now)
assert not gate.ttl_within_limit("2026-12-23T01:10:00Z", now)
assert gate.ref_matches("refs/heads/fix/x", ["refs/heads/fix/*"])
assert not gate.ref_matches("refs/heads/release/x", ["refs/heads/fix/*"])

MIB = 1048576.0


def make_log(rates, step=60):
    lines = []
    t0 = dt.datetime(2026, 12, 23, 0, 0, 0, tzinfo=dt.timezone.utc)
    rx = tx = 0
    lines += [t0.strftime("%Y-%m-%dT%H:%M:%SZ"), str(rx), str(tx)]
    for i, rate in enumerate(rates):
        delta = int(round(rate * MIB * step / 60.0))
        rx += delta
        tx += max(1, delta // 100)
        lines += [(t0 + dt.timedelta(seconds=step * (i + 1))).strftime("%Y-%m-%dT%H:%M:%SZ"), str(rx), str(tx)]
    return "\n".join(lines) + "\n"


def traffic_case(name, log_text, want_status, min_drop=90.0, baseline="rate-limited"):
    path = None
    if log_text is not None:
        with tempfile.NamedTemporaryFile("w", suffix=".log", delete=False) as fh:
            fh.write(log_text)
            path = fh.name
    try:
        status, detail = gate.evaluate_traffic_log(path, baseline, min_drop)
    finally:
        if path:
            os.unlink(path)
    if status != want_status:
        raise AssertionError("%s: STATUS=%s want %s detail=%s" % (name, status, want_status, detail))
    print("traffic_case %-30s STATUS=%s" % (name, status))


traffic_case("missing-evidence", None, "UNKNOWN")
traffic_case("short-5-samples", make_log([5.0] * 5), "UNKNOWN")
traffic_case("seven-low-three-high", make_log([5.0] * 7 + [120.0] * 3), "FAIL")
traffic_case("eight-low-two-mid", make_log([5.0] * 8 + [50.0] * 2), "PASS")
traffic_case("min-drop-95-mid", make_log([5.0] * 10), "FAIL", min_drop=95.0)
print("R2_GATE_UNIT_PASS cases=12")
sys.exit(0)
