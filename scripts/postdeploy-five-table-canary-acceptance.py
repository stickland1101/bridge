#!/usr/bin/env python3
"""Post-deploy acceptance: five real tables must have rows and canary must pass.

This is a read-only SQLite check over the unified bridge.db. It is the
post-deploy acceptance companion to deploy/deploy_canary_gate.py and
deploy/deploy-manifest.py, and intentionally reuses the existing schema
contract instead of maintaining a second copy of table schema.

Exit codes:
  0 = PASS   five tables have real rows AND newest persisted canary passed
  1 = FAIL   missing DB/table, any five-table count == 0, missing/failed canary,
             malformed canary row, or expected tag/sha mismatch
  2 = UNKNOWN operational SQLite error (locked/corrupt) or newest canary is
              explicitly UNKNOWN (indeterminate, never promoted to PASS)

Current live state (bridge.db five tables still 0 rows) must FAIL with rc=1.
"""
from __future__ import annotations

import argparse
import datetime
import json
import os
import sqlite3
import sys
from typing import Any

PASS = "PASS"
FAIL = "FAIL"
UNKNOWN = "UNKNOWN"

FIVE_TABLES = (
    "lanes",
    "lane_events",
    "dynconc_ticks",
    "dynconc_state",
    "dynconc_metrics",
)
REQUIRED_CHECKS = (
    "spawn",
    "capability_exact_repo",
    "four_repo_read",
    "insteadof",
)


def now_utc() -> str:
    return (
        datetime.datetime.now(datetime.timezone.utc)
        .replace(microsecond=0)
        .isoformat()
        .replace("+00:00", "Z")
    )


def default_db() -> str:
    state_dir = os.environ.get("BRIDGE_STATE_DIR") or os.path.expanduser(
        "~/.local/state/bridge"
    )
    return os.path.join(state_dir, "bridge.db")


def _check(status: str, reason: str, **extra: Any) -> dict[str, Any]:
    out = {"status": status, "reason": reason}
    out.update(extra)
    return out


def _validate_canary_row(
    row: dict[str, Any], expected_tag: str, expected_sha256: str
) -> dict[str, Any]:
    run_id = row.get("run_id", "")
    overall = row.get("overall", "")
    tag = row.get("tag", "")
    sha256 = row.get("sha256", "")
    base = {
        "run_id": run_id,
        "overall": overall,
        "tag": tag,
        "sha256": sha256,
        "observed_at_ms": row.get("observed_at_ms"),
    }
    if expected_tag and tag != expected_tag:
        return _check(FAIL, "tag mismatch", **base)
    if expected_sha256 and sha256 != expected_sha256:
        return _check(FAIL, "sha256 mismatch", **base)
    try:
        checks = json.loads(row.get("checks_json") or "null")
        rollback = json.loads(row.get("rollback_json") or "null")
    except (TypeError, json.JSONDecodeError) as exc:
        return _check(FAIL, f"malformed canary JSON: {exc}", **base)
    if not isinstance(checks, dict) or set(checks) != set(REQUIRED_CHECKS):
        return _check(FAIL, "canary checks must be exactly the four required probes", **base)
    if not isinstance(rollback, dict):
        return _check(FAIL, "canary rollback section malformed", **base)
    if bool(rollback.get("attempted")):
        return _check(FAIL, "canary recorded rollback attempt", **base)

    unknown_checks: list[str] = []
    failed_checks: list[str] = []
    for name in REQUIRED_CHECKS:
        item = checks.get(name)
        if not isinstance(item, dict):
            return _check(FAIL, f"canary check {name} malformed", **base)
        ok = item.get("ok") is True
        unknown = item.get("unknown") is True
        if unknown:
            if ok:
                return _check(FAIL, f"canary check {name} claims ok+unknown", **base)
            unknown_checks.append(name)
        elif not ok:
            failed_checks.append(name)
    base["failed_checks"] = failed_checks
    base["unknown_checks"] = unknown_checks

    if overall == "pass":
        if failed_checks or unknown_checks:
            return _check(FAIL, "overall=pass with failed/unknown checks", **base)
        return _check(PASS, "five tables have rows and persisted canary passed", **base)
    if overall == "unknown":
        if failed_checks:
            return _check(FAIL, "overall=unknown has definite failed check", **base)
        if not unknown_checks:
            return _check(FAIL, "overall=unknown has no unknown check", **base)
        return _check(UNKNOWN, "persisted canary overall=unknown (not PASS)", **base)
    if overall == "fail":
        return _check(FAIL, "persisted canary overall=fail", **base)
    return _check(FAIL, f"unexpected canary overall={overall!r}", **base)


def evaluate(
    db_path: str, expected_tag: str = "", expected_sha256: str = ""
) -> dict[str, Any]:
    report: dict[str, Any] = {
        "schema": "bridge-postdeploy-five-table-canary-acceptance/1",
        "generated_at": now_utc(),
        "db": os.path.abspath(db_path),
        "db_exists": os.path.exists(db_path),
        "tables": {},
        "canary": _check(FAIL, "not evaluated"),
        "status": FAIL,
        "exit_code": 1,
    }
    if not report["db_exists"]:
        for name in FIVE_TABLES:
            report["tables"][name] = _check(FAIL, "db missing", rows=None)
        report["canary"] = _check(FAIL, "db missing")
        return report

    try:
        con = sqlite3.connect(
            "file:%s?mode=ro" % report["db"], uri=True, timeout=5.0
        )
        con.row_factory = sqlite3.Row
        con.execute("PRAGMA query_only=ON")
    except sqlite3.Error as exc:
        for name in FIVE_TABLES:
            report["tables"][name] = _check(UNKNOWN, f"sqlite open error: {exc}", rows=None)
        report["canary"] = _check(UNKNOWN, f"sqlite open error: {exc}")
        report["status"] = UNKNOWN
        report["exit_code"] = 2
        return report

    try:
        names = {
            row[0]
            for row in con.execute(
                "SELECT name FROM sqlite_master WHERE type='table'"
            )
        }
        for name in FIVE_TABLES:
            if name not in names:
                report["tables"][name] = _check(FAIL, "table missing", rows=None)
                continue
            try:
                count = con.execute('SELECT count(*) FROM "%s"' % name).fetchone()[0]
            except sqlite3.Error as exc:
                report["tables"][name] = _check(
                    UNKNOWN, f"sqlite query error: {exc}", rows=None
                )
                continue
            if count <= 0:
                report["tables"][name] = _check(FAIL, "zero rows", rows=count)
            else:
                report["tables"][name] = _check(PASS, "rows present", rows=count)

        if "deploy_canary_results" not in names:
            report["canary"] = _check(FAIL, "deploy_canary_results table missing")
        else:
            try:
                rows = con.execute(
                    """SELECT run_id, observed_at_ms, tag, sha256, overall,
                              checks_json, rollback_json, alarm_json
                       FROM deploy_canary_results
                       ORDER BY observed_at_ms DESC, run_id DESC LIMIT 1"""
                ).fetchall()
            except sqlite3.Error as exc:
                report["canary"] = _check(UNKNOWN, f"sqlite query error: {exc}")
            else:
                if not rows:
                    report["canary"] = _check(
                        FAIL, "no persisted deploy_canary_results row"
                    )
                else:
                    report["canary"] = _validate_canary_row(
                        dict(rows[0]),
                        expected_tag.strip(),
                        expected_sha256.strip().lower(),
                    )
    finally:
        con.close()

    states = [c["status"] for c in report["tables"].values()]
    states.append(report["canary"]["status"])
    if FAIL in states:
        report["status"] = FAIL
        report["exit_code"] = 1
    elif UNKNOWN in states:
        report["status"] = UNKNOWN
        report["exit_code"] = 2
    else:
        report["status"] = PASS
        report["exit_code"] = 0
    return report


def render_text(report: dict[str, Any]) -> str:
    lines = [
        "POSTDEPLOY_FIVE_TABLE_CANARY_ACCEPTANCE",
        "DB path=%s exists=%s" % (report["db"], "1" if report["db_exists"] else "0"),
    ]
    for name in FIVE_TABLES:
        item = report["tables"].get(name, {})
        rows = item.get("rows")
        lines.append(
            "TABLE %s rows=%s status=%s reason=%s"
            % (
                name,
                "NA" if rows is None else rows,
                item.get("status"),
                item.get("reason"),
            )
        )
    canary = report["canary"]
    lines.append(
        "CANARY run_id=%s overall=%s status=%s reason=%s"
        % (
            canary.get("run_id", ""),
            canary.get("overall", ""),
            canary.get("status"),
            canary.get("reason"),
        )
    )
    lines.append("OVERALL status=%s rc=%d" % (report["status"], report["exit_code"]))
    return "\n".join(lines) + "\n"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Read-only post-deploy five-table rows + persisted canary acceptance"
    )
    parser.add_argument("--db", default="", help="unified bridge.db path")
    parser.add_argument("--expected-tag", default="")
    parser.add_argument("--expected-sha256", default="")
    parser.add_argument("--json", action="store_true", help="emit JSON report")
    args = parser.parse_args(argv)
    report = evaluate(
        args.db or default_db(), args.expected_tag, args.expected_sha256
    )
    if args.json:
        sys.stdout.write(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    else:
        sys.stdout.write(render_text(report))
    return int(report["exit_code"])


if __name__ == "__main__":
    sys.exit(main())
