#!/usr/bin/env python3
"""Evaluate cred direct-fetch control-plane eth0 traffic evidence.

Caliber (docs/cred-direct-fetch-canary-20261222.md section 3):
  * 60 s byte-counter samples of the control-plane eth0 interface, >= 10.
  * git fetch downlink is rx_bytes (GitHub -> control plane); tx is recorded
    too but is not the acceptance metric.
  * per consecutive pair: delta_MiB_per_min = (b1-b0) / 1048576 * 60 / dt_s.
  * PASS: >= 8 of 10 samples at or below 9.6 MiB/min against the rate-limited
    96 MiB/min baseline (48.3 MiB/min against the unlimited 483 baseline),
    and every remaining sample below 96 MiB/min.
  * UNKNOWN -- never PASS -- when evidence is absent, short, malformed, or the
    counters reset. A canary that has not really run is UNKNOWN.

Exit codes: 0 PASS, 1 FAIL, 2 UNKNOWN.
"""
import argparse
import json
import re
import sys
from datetime import datetime

TS_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$")
BASELINES = {
    "rate-limited": {"bytes_per_min": 96.0},
    "unlimited": {"bytes_per_min": 483.0},
}
DEFAULT_MIN_DROP_PCT = 90.0
# Remainder cap from the canary spec: samples above the target must still stay
# under the rate-limited baseline.
CAP_MIB_PER_MIN = BASELINES["rate-limited"]["bytes_per_min"]


def target_mib_per_min(baseline, min_drop_pct=DEFAULT_MIN_DROP_PCT):
    """Absolute target derived from the baseline and the >=90% drop contract."""
    if baseline not in BASELINES:
        raise KeyError(baseline)
    if not 0 < min_drop_pct < 100:
        raise ValueError("min_drop_pct must be in (0, 100)")
    return BASELINES[baseline]["bytes_per_min"] * (1.0 - min_drop_pct / 100.0)


def parse_samples(text):
    lines = [ln.strip() for ln in text.splitlines() if ln.strip() and not ln.strip().startswith("#")]
    samples, warnings = [], []
    i = 0
    while i < len(lines):
        if not TS_RE.match(lines[i]):
            warnings.append("line %d: expected ISO8601 UTC timestamp, got %r" % (i + 1, lines[i][:32]))
            i += 1
            continue
        ts = datetime.fromisoformat(lines[i].replace("Z", "+00:00"))
        if i + 2 >= len(lines):
            warnings.append("trailing incomplete sample at line %d" % (i + 1))
            break
        try:
            rx, tx = int(lines[i + 1]), int(lines[i + 2])
        except ValueError:
            warnings.append("line %d: non-integer byte counter" % (i + 2))
            i += 1
            continue
        if rx < 0 or tx < 0:
            warnings.append("line %d: negative byte counter" % (i + 2))
            i += 1
            continue
        samples.append((ts, rx, tx))
        i += 3
    return samples, warnings


def med(values):
    if not values:
        return None
    ordered = sorted(values)
    mid = len(ordered) // 2
    if len(ordered) % 2:
        return ordered[mid]
    return (ordered[mid - 1] + ordered[mid]) / 2.0


def evaluate(samples, baseline, min_samples, min_pass, min_drop_pct=DEFAULT_MIN_DROP_PCT):
    target = target_mib_per_min(baseline, min_drop_pct)
    rows, invalid = [], []
    for (t0, rx0, tx0), (t1, rx1, tx1) in zip(samples, samples[1:]):
        dt = (t1 - t0).total_seconds()
        if dt <= 0:
            invalid.append("non-increasing timestamp %s -> %s" % (t0.isoformat(), t1.isoformat()))
            continue
        if rx1 < rx0 or tx1 < tx0:
            invalid.append("counter reset at %s" % t1.isoformat())
            continue
        rows.append({
            "ts": t1.strftime("%Y-%m-%dT%H:%M:%SZ"),
            "dt_s": dt,
            "rx_mib_per_min": (rx1 - rx0) / 1048576.0 * 60.0 / dt,
            "tx_mib_per_min": (tx1 - tx0) / 1048576.0 * 60.0 / dt,
            "rx_raw": rx1,
            "tx_raw": tx1,
        })
    if invalid:
        return "UNKNOWN", rows, "untrustworthy evidence: " + "; ".join(invalid[:3]), []
    if len(rows) < min_samples:
        return "UNKNOWN", rows, "need at least %d samples, got %d" % (min_samples, len(rows)), []
    rx = [r["rx_mib_per_min"] for r in rows]
    low = [v for v in rx if v <= target + 1e-9]
    remaining_ok = all(v < CAP_MIB_PER_MIN for v in rx if v > target + 1e-9)
    passed = len(low) >= min_pass and remaining_ok
    reason = "samples<=target %d/%d (need %d at %.2f MiB/min), remainder<%s %s" % (
        len(low), len(rows), min_pass, target, CAP_MIB_PER_MIN, remaining_ok)
    return ("PASS" if passed else "FAIL"), rows, reason, rx


def drop_pct_arg(value):
    try:
        pct = float(value)
    except (TypeError, ValueError):
        raise argparse.ArgumentTypeError("must be a number in (0, 100)")
    if not 0 < pct < 100:
        raise argparse.ArgumentTypeError("must be in (0, 100)")
    return pct


def main(argv):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("log", nargs="?", help="sample log (timestamp, rx_bytes, tx_bytes per 60 s)")
    p.add_argument("--log", dest="log_opt", help="sample log path")
    p.add_argument("--baseline", choices=sorted(BASELINES), default="rate-limited")
    p.add_argument("--min-samples", type=int, default=10)
    p.add_argument("--min-pass", type=int, default=8)
    p.add_argument("--min-drop-pct", type=drop_pct_arg, default=DEFAULT_MIN_DROP_PCT,
                   help="required reduction vs baseline (default 90)")
    p.add_argument("--json", action="store_true")
    args = p.parse_args(argv)
    path = args.log_opt or args.log
    if not path:
        p.error("a sample log path is required")
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as fh:
            text = fh.read()
    except OSError as exc:
        print("STATUS=UNKNOWN reason=cannot read evidence: %s" % exc)
        print("EVIDENCE_RC=2")
        return 2
    samples, warnings = parse_samples(text)
    status, rows, reason, rx = evaluate(
        samples, args.baseline, args.min_samples, args.min_pass, args.min_drop_pct)
    base = BASELINES[args.baseline]
    target = target_mib_per_min(args.baseline, args.min_drop_pct)
    out = {
        "status": status,
        "reason": reason,
        "baseline": args.baseline,
        "baseline_mib_per_min": base["bytes_per_min"],
        "min_drop_pct": args.min_drop_pct,
        "target_mib_per_min": target,
        "cap_mib_per_min": CAP_MIB_PER_MIN,
        "samples": len(rows),
        "pass_samples": len([v for v in rx if v <= target + 1e-9]),
        "mean_rx_mib_per_min": round(sum(rx) / len(rx), 4) if rx else None,
        "median_rx_mib_per_min": round(med(rx), 4) if rx else None,
        "mean_tx_mib_per_min": round(sum(r["tx_mib_per_min"] for r in rows) / len(rows), 4) if rows else None,
        "median_tx_mib_per_min": round(med([r["tx_mib_per_min"] for r in rows]), 4) if rows else None,
        "warnings": warnings,
        "rows": rows,
    }
    if args.json:
        print(json.dumps(out, sort_keys=True))
    else:
        print("STATUS=%s reason=%s" % (status, reason))
        print("baseline=%s min_drop_pct=%.1f target_mib_per_min=%.2f cap_mib_per_min=%.2f samples=%d pass_samples=%d" % (
            args.baseline, args.min_drop_pct, target, CAP_MIB_PER_MIN, len(rows), out["pass_samples"]))
        for r in rows:
            print("sample ts=%s dt_s=%.1f rx_mib_per_min=%.4f tx_mib_per_min=%.4f" % (
                r["ts"], r["dt_s"], r["rx_mib_per_min"], r["tx_mib_per_min"]))
        print("mean_rx=%s median_rx=%s mean_tx=%s median_tx=%s" % (
            out["mean_rx_mib_per_min"], out["median_rx_mib_per_min"],
            out["mean_tx_mib_per_min"], out["median_tx_mib_per_min"]))
        for w in warnings:
            print("warning: %s" % w)
        print("EVIDENCE_RC=%d" % {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[status])
    return {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[status]


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
