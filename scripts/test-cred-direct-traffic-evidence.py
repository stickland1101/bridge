#!/usr/bin/env python3
"""Fail-first contract tests for scripts/cred-direct-traffic-evidence.py.

Pins the canary evidence caliber: UNKNOWN (never PASS) without enough real
samples, 8/10 rule, 96 MiB/min remainder cap, rx as the downlink metric and
60 s normalization.
"""
import importlib.util
import os
import re
import subprocess
import sys
import tempfile
from datetime import datetime, timedelta, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
TOOL = os.path.join(HERE, "cred-direct-traffic-evidence.py")
MIB = 1048576.0


def stamp(dt):
    return dt.strftime("%Y-%m-%dT%H:%M:%SZ")


def make_log(rates, step=60):
    """Build the documented tee format from per-interval MiB/min rates."""
    lines = []
    t0 = datetime(2026, 12, 23, 0, 0, 0, tzinfo=timezone.utc)
    rx = tx = 0
    lines += [stamp(t0), str(rx), str(tx)]
    for i, rate in enumerate(rates):
        delta = int(round(rate * MIB * step / 60.0))
        rx += delta
        tx += max(1, delta // 100)
        lines += [stamp(t0 + timedelta(seconds=step * (i + 1))), str(rx), str(tx)]
    return "\n".join(lines) + "\n"


def run_case(name, log_text, want_status, want_rc, extra_args=None):
    with tempfile.NamedTemporaryFile("w", suffix=".log", delete=False) as fh:
        fh.write(log_text)
        path = fh.name
    try:
        proc = subprocess.run([sys.executable, TOOL, path] + (extra_args or []), capture_output=True, text=True)
    finally:
        os.unlink(path)
    m = re.search(r"^STATUS=(\w+)", proc.stdout, re.M)
    got = m.group(1) if m else "<none>"
    if got != want_status or proc.returncode != want_rc:
        raise AssertionError("%s: STATUS=%s rc=%d, want STATUS=%s rc=%d\n%s\n%s" % (
            name, got, proc.returncode, want_status, want_rc, proc.stdout, proc.stderr))
    if want_status == "UNKNOWN" and "STATUS=PASS" in proc.stdout:
        raise AssertionError("%s: UNKNOWN evidence printed PASS" % name)
    print("case %-28s STATUS=%-7s rc=%d" % (name, got, proc.returncode))
    return proc.stdout


def main():
    run_case("short-5-samples", make_log([5.0] * 5), "UNKNOWN", 2)
    run_case("ten-low", make_log([5.0] * 10), "PASS", 0)
    run_case("seven-low-three-high", make_log([5.0] * 7 + [120.0] * 3), "FAIL", 1)
    run_case("eight-low-two-mid", make_log([5.0] * 8 + [50.0] * 2), "PASS", 0)
    run_case("eight-low-two-over-cap", make_log([5.0] * 8 + [120.0] * 2), "FAIL", 1)
    out = run_case("120s-normalization", make_log([5.0] * 10, step=120), "PASS", 0)
    if "dt_s=120.0" not in out:
        raise AssertionError("120 s sample was not normalized: " + out)
    reset = make_log([5.0] * 10).splitlines()
    # Lower the counter on the last sample: untrustworthy, must be UNKNOWN.
    reset[-2] = str(max(0, int(reset[-2]) - 10 * int(MIB)))
    run_case("counter-reset", "\n".join(reset) + "\n", "UNKNOWN", 2)
    run_case("malformed-counters", "2026-12-23T00:00:00Z\nnotanint\n1\n", "UNKNOWN", 2)
    # The >=90% contract is a ratio against the baseline, not a hardcoded
    # 9.6 MiB/min: at 95% drop a 5 MiB/min sample must FAIL (target 4.8).
    run_case("min-drop-95-mid", make_log([5.0] * 10), "FAIL", 1, ["--min-drop-pct", "95"])
    run_case("min-drop-95-low", make_log([4.0] * 10), "PASS", 0, ["--min-drop-pct", "95"])
    run_case("baseline-unlimited-pass", make_log([40.0] * 10), "PASS", 0, ["--baseline", "unlimited"])
    run_case("baseline-unlimited-fail", make_log([60.0] * 10), "FAIL", 1, ["--baseline", "unlimited"])

    spec = importlib.util.spec_from_file_location("traffic_evidence", TOOL)
    mod = importlib.util.module_from_spec(spec)
    assert spec.loader
    spec.loader.exec_module(mod)
    formula = {
        ("rate-limited", 90): 9.6,
        ("unlimited", 90): 48.3,
        ("rate-limited", 95): 4.8,
    }
    for (baseline, pct), want in formula.items():
        got = mod.target_mib_per_min(baseline, pct)
        if abs(got - want) > 1e-9:
            raise AssertionError("target(%s,%s)=%r want %r" % (baseline, pct, got, want))
    print("TRAFFIC_TEST_PASS cases=13")
    return 0


if __name__ == "__main__":
    sys.exit(main())
