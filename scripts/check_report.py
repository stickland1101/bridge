#!/usr/bin/env python3
"""Report writer for scripts/check.sh (stdlib only).

Reads the case table (TSV) and run metadata produced by check.sh, derives a
failure signature from each case log, applies the incremental ratchet baseline
and writes the unified JSON report (schema bridge.check.report.v1) plus an
optional JUnit XML.

Exit codes: 0 = no gating red, 1 = new FAIL under --strict, 2 = UNKNOWN under
--strict (UNKNOWN is never PASS).
"""

import argparse
import datetime as _dt
import json
import os
import re
import sys
import xml.etree.ElementTree as ET

SCHEMA = "bridge.check.report.v1"
BASELINE_SCHEMA = "bridge.check.baseline.v1"
DEFAULT_BASELINE = os.path.join("scripts", "check-baseline.json")


def _read_tsv(path):
    rows = []
    if not path or not os.path.exists(path):
        return rows
    with open(path, encoding="utf-8", errors="replace") as fh:
        for line in fh:
            line = line.rstrip("\n")
            if not line:
                continue
            rows.append(line.split("\t"))
    return rows


def read_cases(path):
    cases = []
    for row in _read_tsv(path):
        row += [""] * (8 - len(row))
        name, module, status, dur, rc, log, cmd, detail = row[:8]
        cases.append({
            "name": name,
            "module": module,
            "status": status if status in ("PASS", "FAIL", "UNKNOWN") else "UNKNOWN",
            "duration_ms": int(dur or 0),
            "rc": int(rc or 0),
            "log": log,
            "command": cmd,
            "detail": detail,
        })
    return cases


def read_meta(path):
    meta = {}
    for row in _read_tsv(path):
        if len(row) >= 2:
            meta[row[0]] = "\t".join(row[1:])
    return meta


def case_id(case):
    module = case.get("module") or ""
    if module in ("", "./...", "changed-python", "manifest", "affected-base"):
        return case["name"]
    return "%s:%s" % (case["name"], module)


def _read_log(path, limit=400_000):
    try:
        with open(path, encoding="utf-8", errors="replace") as fh:
            return fh.read(limit)
    except OSError:
        return ""


def signature(case, text):
    """Stable failure fingerprint: failed test names, race marker, packages."""
    sig = set()
    name = case["name"]
    if name.startswith(("go-test", "go-race")):
        for m in re.finditer(r"^--- FAIL: (\S+)", text, re.M):
            sig.add("test:" + m.group(1))
        for m in re.finditer(r"^FAIL[ \t]+(\S+)", text, re.M):
            sig.add("pkg:" + m.group(1))
        if "WARNING: DATA RACE" in text:
            sig.add("race")
        if re.search(r"^panic:", text, re.M):
            sig.add("panic")
    if name.startswith(("go-build", "go-vet", "go-whole-tree")):
        for m in re.finditer(r"^# (\S+)", text, re.M):
            sig.add("pkg:" + m.group(1))
        for m in re.finditer(r"^package (\S+)", text, re.M):
            sig.add("pkg:" + m.group(1))
        for m in re.finditer(r"(?:^|[\s/(])((?:internal|cmd|test|tests|deploy)/[\w./-]+)", text, re.M):
            sig.add("path:" + m.group(1).rstrip("/"))
    if name.startswith("python"):
        for m in re.finditer(r"^FAILED (\S+)", text, re.M):
            sig.add("pytest:" + m.group(1))
        for m in re.finditer(r"^(\S+?):\d+:\d+: ([A-Z]+\d+)", text, re.M):
            sig.add("ruff:%s:%s" % (m.group(2), m.group(1)))
    if case["status"] == "FAIL" and not sig:
        sig.add("fail")
    if case["status"] == "UNKNOWN" and not sig:
        sig.add("unknown")
    return sorted(sig)


def load_baseline(repo_root, path):
    if not path:
        path = os.path.join(repo_root or ".", DEFAULT_BASELINE)
    data = {"schema": BASELINE_SCHEMA, "entries": {}}
    present = os.path.exists(path)
    if present:
        try:
            with open(path, encoding="utf-8") as fh:
                loaded = json.load(fh)
            if isinstance(loaded, dict):
                data.update(loaded)
                data.setdefault("entries", {})
        except (OSError, ValueError) as exc:
            data["error"] = "cannot read baseline: %s" % exc
    review_after = data.get("review_after", "")
    expired = False
    if review_after:
        try:
            expired = _dt.date.today() > _dt.date.fromisoformat(review_after)
        except ValueError:
            expired = True
    return path, present, data, expired


def apply_baseline(cases, entries):
    new_fail, unknown_new, baseline_hits = [], [], []
    for case in cases:
        cid = case_id(case)
        entry = entries.get(cid) if case["status"] != "PASS" else None
        case["signature"] = signature(case, _read_log(case.get("log", "")))
        case["baseline"] = False
        if entry is not None:
            allowed = set(entry.get("allow", []))
            if entry.get("allow_all"):
                allowed = set(case["signature"])
            remaining = [s for s in case["signature"] if s not in allowed]
            case["baseline_remaining"] = remaining
            if not remaining:
                case["baseline"] = True
                baseline_hits.append(cid)
        if case["status"] == "FAIL" and not case["baseline"]:
            new_fail.append(cid)
        if case["status"] == "UNKNOWN" and not case["baseline"]:
            unknown_new.append(cid)
    return new_fail, unknown_new, baseline_hits


def build_run(meta, cases, new_fail, unknown_new, baseline_hits, strict, shadow,
              baseline_path, baseline_present, baseline_data, baseline_expired):
    run = {}
    groups = {"repo": {}, "base": {}, "affected": {}, "timeout": {},
              "ingest_alignment": {}, "tool_versions": {}, "race": {}}
    prefix = {"repo_": "repo", "base_": "base", "affected_": "affected",
              "timeout_": "timeout", "ingest_": "ingest_alignment",
              "race_": "race"}
    tool_keys = {"go_version": "go", "python_version": "python3",
                 "ruff_version": "ruff", "pytest_version": "pytest",
                 "git_version": "git", "gcc_version": "gcc"}
    scalars = ("run_id", "lane_id", "trace", "profile", "mode", "strict",
               "shadow", "artifact_dir", "started_at", "finished_at",
               "duration_ms", "merge_gate_present", "no_race")
    for key, value in meta.items():
        if key in tool_keys:
            groups["tool_versions"][tool_keys[key]] = value
        elif key == "changed_files":
            groups["base"]["changed_files"] = int(value or 0)
        else:
            for p, group in prefix.items():
                if key.startswith(p):
                    groups[group][key[len(p):]] = value
                    break
            else:
                if key in scalars:
                    run[key] = value
    for key, value in groups.items():
        if value:
            run[key] = value
    if "strict" in run:
        run["strict"] = str(run["strict"]) in ("1", "true", "True")
    if "shadow" in run:
        run["shadow"] = str(run["shadow"]) in ("1", "true", "True")
    if "repo" in run and "dirty" in run["repo"]:
        run["repo"]["dirty"] = str(run["repo"]["dirty"]) in ("1", "true", "True")
    if "merge_gate_present" in run:
        run["merge_gate_present"] = str(run["merge_gate_present"]) in ("1", "true", "True")
    if "no_race" in run:
        run["no_race"] = str(run["no_race"]) in ("1", "true", "True")
    if "duration_ms" in run:
        run["duration_ms"] = int(run["duration_ms"] or 0)
    if "affected" in run and "packages" in run["affected"]:
        run["affected"]["packages"] = [p for p in run["affected"]["packages"].split(",") if p]
    if "race" in run and "manifest_count" in run["race"]:
        run["race"]["manifest_count"] = int(run["race"]["manifest_count"] or 0)

    counts = {
        "cases": len(cases),
        "pass": sum(1 for c in cases if c["status"] == "PASS"),
        "fail": sum(1 for c in cases if c["status"] == "FAIL"),
        "unknown": sum(1 for c in cases if c["status"] == "UNKNOWN"),
        "baseline_hit": len(baseline_hits),
        "new_fail": len(new_fail),
        "unknown_ungated": len(unknown_new),
        "shadow_fail": sum(1 for c in cases if c["status"] == "FAIL") if shadow else 0,
    }
    run["counts"] = counts
    run["baseline"] = {
        "path": baseline_path,
        "present": baseline_present,
        "schema": baseline_data.get("schema"),
        "review_after": baseline_data.get("review_after"),
        "expired": baseline_expired,
        "error": baseline_data.get("error"),
    }
    if strict:
        if new_fail:
            verdict, exit_code = "FAIL", 1
        elif unknown_new:
            verdict, exit_code = "UNKNOWN", 2
        else:
            verdict, exit_code = "PASS", 0
    else:
        if counts["fail"]:
            verdict, exit_code = "SHADOW_RED", 0
        elif counts["unknown"]:
            verdict, exit_code = "SHADOW_UNKNOWN", 0
        else:
            verdict, exit_code = "PASS", 0
    run["verdict"] = verdict
    run["exit_code"] = exit_code
    run["gating"] = strict
    run["new_fail"] = new_fail
    run["unknown_ungated"] = unknown_new
    return run


def write_junit(path, run, cases):
    suite = ET.Element("testsuite", {
        "name": "check.sh %s" % run.get("profile", ""),
        "tests": str(len(cases)),
        "failures": str(sum(1 for c in cases if c["status"] == "FAIL" and c.get("gating"))),
        "skipped": str(sum(1 for c in cases if c["status"] == "UNKNOWN" or
                          (c["status"] == "FAIL" and not c.get("gating")))),
        "time": "%.3f" % (run.get("duration_ms", 0) / 1000.0),
    })
    for case in cases:
        tc = ET.SubElement(suite, "testcase", {
            "classname": "check.%s" % run.get("profile", ""),
            "name": case_id(case),
            "time": "%.3f" % (case["duration_ms"] / 1000.0),
        })
        msg = "%s [%s]" % (case["status"], ",".join(case.get("signature", [])))
        if case["status"] == "PASS":
            continue
        if case["status"] == "FAIL" and case.get("gating"):
            el = ET.SubElement(tc, "failure", {"message": msg})
            el.text = case.get("detail") or msg
        else:
            ET.SubElement(tc, "skipped", {"message": msg})
    root = ET.Element("testsuites")
    root.append(suite)
    ET.ElementTree(root).write(path, encoding="utf-8", xml_declaration=True)


def write_baseline(path, cases, repo_root):
    entries = {}
    for case in cases:
        if case["status"] != "FAIL":
            continue
        cid = case_id(case)
        entries[cid] = {
            "allow": case.get("signature", []),
            "note": "recorded by --write-baseline; verify it is pre-existing before keeping",
            "generated_at": _dt.datetime.now(_dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        }
    review_after = (_dt.date.today() + _dt.timedelta(days=90)).isoformat()
    data = {
        "schema": BASELINE_SCHEMA,
        "generated_by": "scripts/check.sh --profile merge --write-baseline scripts/check-baseline.json",
        "review_after": review_after,
        "review_reason": "re-review pre-existing reds; remove fixed entries and re-check expired ones",
        "entries": entries,
    }
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(data, fh, ensure_ascii=False, indent=2, sort_keys=True)
        fh.write("\n")
    print("check_report: baseline written to %s (%d entries, review_after %s)"
          % (path, len(entries), review_after), file=sys.stderr)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--cases", required=True)
    ap.add_argument("--meta", required=True)
    ap.add_argument("--json", required=True)
    ap.add_argument("--junit", default="")
    ap.add_argument("--baseline", default="")
    ap.add_argument("--write-baseline", default="")
    args = ap.parse_args(argv)

    cases = read_cases(args.cases)
    meta = read_meta(args.meta)
    repo_root = meta.get("repo_root", ".")
    baseline_path, present, baseline_data, expired = load_baseline(repo_root, args.baseline or "")
    strict = meta.get("strict") == "1"
    shadow = meta.get("shadow") == "1"
    new_fail, unknown_new, baseline_hits = apply_baseline(
        cases, baseline_data.get("entries", {}) if present else {})
    run = build_run(meta, cases, new_fail, unknown_new, baseline_hits, strict, shadow,
                    baseline_path, present, baseline_data, expired)
    for case in cases:
        case["shadow"] = shadow
        case["gating"] = bool(strict and case["status"] == "FAIL" and not case["baseline"])
        case["pointer"] = case.pop("log", "")
        case["id"] = case_id(case)

    report = {"schema": SCHEMA, "run": run, "cases": cases}
    if args.write_baseline:
        write_baseline(args.write_baseline, cases, repo_root)
        return 0
    payload = json.dumps(report, ensure_ascii=False, indent=2, sort_keys=False) + "\n"
    if args.json == "-":
        sys.stdout.write(payload)
    else:
        os.makedirs(os.path.dirname(os.path.abspath(args.json)), exist_ok=True)
        with open(args.json, "w", encoding="utf-8") as fh:
            fh.write(payload)
    if args.junit:
        os.makedirs(os.path.dirname(os.path.abspath(args.junit)), exist_ok=True)
        write_junit(args.junit, run, cases)
    return int(run["exit_code"])


if __name__ == "__main__":
    sys.exit(main())
