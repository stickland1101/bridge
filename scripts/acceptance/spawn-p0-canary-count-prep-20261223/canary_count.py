#!/usr/bin/env python3
"""Fail-first counter for the 20-spawn post-deploy spawn P0 canary.

Reads control-plane evidence read-only (tasks.jsonl + dispatch-decision.log,
optionally a codeg SQLite conversation DB for diagnostics) and inspects the most
recent N spawn attempts started at/after --since.

Canary PASS requires, for the last N spawn attempts in start order:
  * every attempt is finalized (a pending attempt breaks the run), and
  * zero cancelled spawns (explicit cancellation/fatal evidence only), and
  * zero traces with no non-empty external_id, and
  * zero terminal spawn failures (outcome=fatal/fail).

An optional codeg conversation DB is diagnostic only: external conversation
status cannot name a spawn attempt, so it neither supplies the sample nor
classifies a spawn as cancelled.

OA-shaped paths (artifact_failed / checkout_not_ready / agent_probe_failed /
artifact exit=3) are first-class spawn traces: they are included in the
denominator and inspected for the same failure conditions.  Candidate-level
failover before a successful external_id does not, by itself, fail the trace.

Missing source, malformed source, or fewer than N finalized post-deploy
attempts is UNKNOWN (never a vacuous PASS).  This script never writes to its
inputs.

Exit codes: 0 PASS, 1 FAIL, 2 UNKNOWN/setup error.
"""

from __future__ import annotations

import argparse
import datetime as _dt
import json
import os
import re
import sqlite3
import subprocess
import sys
import tempfile
from typing import Any, Dict, List, Optional, Set, Tuple

EXIT_PASS = 0
EXIT_FAIL = 1
EXIT_UNKNOWN = 2

TERMINAL_ERROR_CODES = {
    "dispatch_queue_exhausted",
    "all_backends_unavailable",
    "no_available_backend",
    "artifact_config_invalid",
    "spawn_no_ext",
    "spawn_cancelled",
    "spawn cancelled",
    "cancelled",
    "canceled",
    "abandoned",
}
CANCEL_ERROR_CODES = {
    "cancelled",
    "canceled",
    "aborted",
    "abandoned",
    "spawn_cancelled",
    "spawn_no_ext",
}
OA_CODES = {"artifact_failed", "checkout_not_ready", "agent_probe_failed"}
ACTIVE_CODEG_STATUSES = {
    "running",
    "pending",
    "queued",
    "starting",
    "connecting",
    "active",
    "in_progress",
}
CODEG_CANCELLED_STATUSES = {"cancelled", "canceled", "aborted", "abandoned"}

DECISION_RE = re.compile(
    r"^\[dispatch-decision\]\s+(?P<ts>\S+)\s+trace=(?P<trace>\S+)\s+"
    r"stage=(?P<stage>\S+)\s+outcome=(?P<outcome>\S+)\s+"
    r"error_code=(?P<error_code>\S+)(?:\s+(?P<rest>.*))?$"
)
KV_RE = re.compile(r"(?:^|\s)([A-Za-z_][A-Za-z0-9_]*)=(\S+)")


def parse_time_ms(value: str) -> int:
    """Parse ISO8601 (with timezone) or epoch s/ms into epoch milliseconds."""
    raw = value.strip()
    if not raw:
        raise ValueError("empty time")
    try:
        num = float(raw)
    except ValueError:
        try:
            iso = raw[:-1] + "+00:00" if raw.endswith(("Z", "z")) else raw
            dt = _dt.datetime.fromisoformat(iso)
        except Exception as exc:  # noqa: BLE001 - CLI parse error
            raise ValueError(f"invalid time {value!r}: {exc}") from exc
        if dt.tzinfo is None:
            raise ValueError(f"time {value!r} must include timezone (Z or offset)")
        return int(round(dt.timestamp() * 1000))
    if num > 1e12:
        return int(round(num))
    return int(round(num * 1000))


def iso_from_ms(ms: int) -> str:
    dt = _dt.datetime.fromtimestamp(ms / 1000.0, tz=_dt.timezone.utc)
    return dt.strftime("%Y-%m-%dT%H:%M:%SZ")


def redact(text: str) -> str:
    """Keep diagnostics free of obvious credential values / URLs."""
    text = re.sub(r"https?://\S+", "<url>", text)
    text = re.sub(
        r"(?i)(token|secret|password|authorization|bearer)\s*[=:]\s*\S+",
        r"\1=<redacted>",
        text,
    )
    return text[:400]


def _is_cancel_code(code: str) -> bool:
    low = (code or "").strip().lower()
    return low in CANCEL_ERROR_CODES or "cancel" in low or "abandon" in low


def _new_trace(trace: str) -> Dict[str, Any]:
    return {
        "trace": trace,
        "first_ms": None,
        "task_start_ms": None,
        "decision_select_ms": None,
        "last_ms": None,
        "backends": set(),
        "external_ids": set(),
        "error_codes": set(),
        "oa_reasons": set(),
        "start_rows": 0,
        "end_rows": 0,
        "end_exit_codes": [],
        "end_error_codes": set(),
        "fatal_decision": False,
        "terminal_decision": False,
        "terminal_end_error": False,
        "explicit_cancel_text": False,
        "decisions": 0,
    }


def _bump(trace: Dict[str, Any], ms: Optional[int]) -> None:
    if ms is None:
        return
    if trace["first_ms"] is None or ms < trace["first_ms"]:
        trace["first_ms"] = ms
    if trace["last_ms"] is None or ms > trace["last_ms"]:
        trace["last_ms"] = ms


def _note_oa(trace: Dict[str, Any], value: str) -> None:
    low = value.lower()
    if "artifact_failed" in low:
        trace["oa_reasons"].add("artifact_failed")
    if "checkout_not_ready" in low:
        trace["oa_reasons"].add("checkout_not_ready")
    if "agent_probe_failed" in low:
        trace["oa_reasons"].add("agent_probe_failed")
    if "artifact" in low and re.search(r"exit=3\b", low):
        trace["oa_reasons"].add("artifact_exit3")
    for backend in trace["backends"]:
        if backend == "oa" or backend.startswith("oa-"):
            trace["oa_reasons"].add(f"oa_backend:{backend}")


def load_tasks(path: str, traces: Dict[str, Dict[str, Any]]) -> Tuple[int, int]:
    """Stream tasks.jsonl, returning (parsed_rows, malformed_lines)."""
    parsed = malformed = 0
    with open(path, "r", encoding="utf-8", errors="replace") as handle:
        for raw in handle:
            line = raw.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError:
                malformed += 1
                continue
            if not isinstance(row, dict):
                malformed += 1
                continue
            parsed += 1
            kind = str(row.get("kind") or "").strip()
            if kind and kind not in ("acp",):
                # tasks.jsonl also carries non-spawn exec jobs (e.g. tar); only
                # acp spawn attempts belong in the canary denominator.
                continue
            trace_id = str(row.get("trace") or "").strip()
            if not trace_id:
                continue
            tr = traces.setdefault(trace_id, _new_trace(trace_id))
            phase = str(row.get("phase") or "")
            started = row.get("started_at")
            ended = row.get("ended_at")
            start_ms = int(started) if isinstance(started, (int, float)) else None
            end_ms = int(ended) if isinstance(ended, (int, float)) else None
            backend = str(row.get("backend") or "").strip()
            if backend:
                tr["backends"].add(backend)
                if backend == "oa" or backend.startswith("oa-"):
                    tr["oa_reasons"].add(f"oa_backend:{backend}")
            ext = str(row.get("external_id") or "").strip()
            if ext:
                tr["external_ids"].add(ext)
            err_code = str(row.get("error_code") or "").strip()
            if err_code:
                tr["error_codes"].add(err_code)
            for field in ("reason", "error"):
                val = str(row.get(field) or "")
                if val:
                    _note_oa(tr, val)
            if err_code:
                _note_oa(tr, err_code)
            if phase == "start":
                tr["start_rows"] += 1
                if start_ms is not None:
                    _bump(tr, start_ms)
                    if tr["task_start_ms"] is None or start_ms < tr["task_start_ms"]:
                        tr["task_start_ms"] = start_ms
            else:
                _bump(tr, start_ms)
                _bump(tr, end_ms)
            if phase == "end":
                tr["end_rows"] += 1
                if end_ms is not None:
                    _bump(tr, end_ms)
                elif start_ms is not None:
                    _bump(tr, start_ms)
                exit_code = row.get("exit_code")
                if isinstance(exit_code, (int, float)):
                    tr["end_exit_codes"].append(int(exit_code))
                if err_code:
                    tr["end_error_codes"].add(err_code)
                    if err_code in TERMINAL_ERROR_CODES:
                        tr["terminal_end_error"] = True
                    if _is_cancel_code(err_code):
                        tr["explicit_cancel_text"] = True
    return parsed, malformed


def load_decisions(path: str, traces: Dict[str, Dict[str, Any]]) -> Tuple[int, int]:
    """Stream dispatch-decision.log, returning (parsed_rows, malformed_lines)."""
    parsed = malformed = 0
    with open(path, "r", encoding="utf-8", errors="replace") as handle:
        for raw in handle:
            line = raw.strip()
            if not line:
                continue
            match = DECISION_RE.match(line)
            if not match:
                if line.startswith("[dispatch-decision]"):
                    malformed += 1
                continue
            parsed += 1
            try:
                ts_ms = parse_time_ms(match.group("ts"))
            except ValueError:
                malformed += 1
                continue
            trace_id = match.group("trace")
            tr = traces.setdefault(trace_id, _new_trace(trace_id))
            tr["decisions"] += 1
            _bump(tr, ts_ms)
            stage = match.group("stage")
            outcome = match.group("outcome")
            err_code = match.group("error_code")
            rest = match.group("rest") or ""
            kv = {k: v for k, v in KV_RE.findall(rest)}
            backend = kv.get("backend", "").strip()
            if backend:
                tr["backends"].add(backend)
                if backend == "oa" or backend.startswith("oa-"):
                    tr["oa_reasons"].add(f"oa_backend:{backend}")
            if err_code and err_code != "-":
                tr["error_codes"].add(err_code)
                _note_oa(tr, err_code)
            if err_code in TERMINAL_ERROR_CODES:
                tr["terminal_end_error"] = True
            if _is_cancel_code(err_code):
                tr["explicit_cancel_text"] = True
            _note_oa(tr, rest)
            if re.search(r"artifact.*exit=3\b", rest.lower()):
                tr["oa_reasons"].add("artifact_exit3")
            if stage == "spawn" and outcome == "select":
                if tr["decision_select_ms"] is None or ts_ms < tr["decision_select_ms"]:
                    tr["decision_select_ms"] = ts_ms
            if stage in ("spawn", "checkout", "probe") and outcome == "fatal":
                tr["fatal_decision"] = True
                tr["terminal_decision"] = True
                tr["explicit_cancel_text"] = True
            if stage == "spawn" and outcome == "fail" and err_code in TERMINAL_ERROR_CODES:
                tr["terminal_decision"] = True
    return parsed, malformed


def load_sessions(path: str, traces: Dict[str, Dict[str, Any]]) -> Tuple[int, int]:
    """Stream sessions.jsonl for live external_id/last-activity evidence (read-only)."""
    parsed = malformed = 0
    with open(path, "r", encoding="utf-8", errors="replace") as handle:
        for raw in handle:
            line = raw.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except ValueError:
                malformed += 1
                continue
            if not isinstance(row, dict):
                malformed += 1
                continue
            parsed += 1
            trace_id = str(row.get("trace") or "").strip()
            if not trace_id:
                continue
            tr = traces.setdefault(trace_id, _new_trace(trace_id))
            ts = row.get("ts")
            if isinstance(ts, (int, float)):
                _bump(tr, int(ts) * 1000)
            ext = str(row.get("external_id") or row.get("sid") or "").strip()
            if ext:
                tr["external_ids"].add(ext)
    return parsed, malformed


def load_codeg_db(
    path: str, since_ms: int, count: int, grace_ms: int, now_ms: int
) -> Dict[str, Any]:
    """Read-only codeg conversation cross-check, if operator supplies the DB."""
    result: Dict[str, Any] = {
        "present": True,
        "rows": 0,
        "window_rows": 0,
        "cancelled": 0,
        "missing_external": 0,
        "error": "",
    }
    try:
        uri = "file:" + os.path.abspath(path) + "?mode=ro"
        con = sqlite3.connect(uri, uri=True)
        try:
            cutoff = iso_from_ms(since_ms).replace("Z", "+00:00")
            rows = con.execute(
                "SELECT id, status, external_id, created_at FROM conversation "
                "WHERE created_at >= ? ORDER BY created_at, id",
                (cutoff,),
            ).fetchall()
        finally:
            con.close()
    except sqlite3.Error as exc:
        result["error"] = f"sqlite read failed: {exc}"
        return result
    result["rows"] = len(rows)
    terminal_rows = []
    for cid, status, ext, created_at in rows:
        st = str(status or "").strip().lower()
        if st in ACTIVE_CODEG_STATUSES:
            continue
        try:
            created_ms = parse_time_ms(str(created_at or ""))
        except ValueError:
            created_ms = None
        # Allow recent terminal rows to settle so a just-finished row with a
        # not-yet-populated external_id is not misread.
        if created_ms is not None and created_ms > now_ms - grace_ms:
            continue
        terminal_rows.append((cid, st, str(ext or "").strip()))
    window = terminal_rows[-count:]
    result["window_rows"] = len(window)
    result["cancelled"] = sum(1 for _, st, _ in window if st in CODEG_CANCELLED_STATUSES)
    result["missing_external"] = sum(1 for _, _, ext in window if not ext)
    return result


def emit_check(checks: List[Tuple[str, str, str]], name: str, status: str, detail: str) -> None:
    checks.append((name, status, detail))
    print(f"CHECK {name} {status} {detail}")


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--since", help="deploy cutoff (ISO8601 with Z/offset, or epoch s/ms)")
    parser.add_argument("--tasks", help="path to tasks.jsonl (read-only)")
    parser.add_argument("--decisions", help="path to dispatch-decision.log (read-only)")
    parser.add_argument("--sessions", default="", help="optional sessions.jsonl for live external_id evidence (read-only)")
    parser.add_argument("--codeg-db", default="", help="optional codeg SQLite DB (read-only)")
    parser.add_argument("--count", type=int, default=20, help="consecutive completed spawns (default 20)")
    parser.add_argument("--grace-seconds", type=int, default=120, help="settle grace for recent rows (default 120)")
    parser.add_argument("--stall-seconds", type=int, default=1800, help="flag unfinished spawn older than this (default 1800)")
    parser.add_argument("--json", action="store_true", help="also emit a JSON summary")
    parser.add_argument("--self-test", action="store_true", help="run real CLI fixtures (including OA shapes)")
    parser.add_argument("--keep-tmp", action="store_true", help="keep self-test temp dir for inspection")
    args = parser.parse_args(argv)

    if args.self_test:
        return run_self_test(keep_tmp=args.keep_tmp)
    if not args.since:
        print("ERROR --since is required (deploy timestamp; intentionally not guessed)", file=sys.stderr)
        return EXIT_UNKNOWN
    if not args.tasks or not args.decisions:
        print("ERROR --tasks and --decisions are required (read-only evidence files)", file=sys.stderr)
        return EXIT_UNKNOWN
    if args.count <= 0:
        print("ERROR --count must be positive", file=sys.stderr)
        return EXIT_UNKNOWN
    try:
        since_ms = parse_time_ms(args.since)
    except ValueError as exc:
        print(f"ERROR {exc}", file=sys.stderr)
        return EXIT_UNKNOWN
    now_ms = int(_dt.datetime.now(tz=_dt.timezone.utc).timestamp() * 1000)
    grace_ms = args.grace_seconds * 1000
    stall_ms = args.stall_seconds * 1000
    checks: List[Tuple[str, str, str]] = []

    print(f"CANARY since={iso_from_ms(since_ms)} count={args.count} mode=read-only")
    sources = [("tasks", args.tasks), ("decisions", args.decisions)]
    if args.sessions:
        sources.append(("sessions", args.sessions))
    for label, path in sources:
        if not os.path.isfile(path):
            emit_check(checks, f"source_{label}", "UNKNOWN", f"missing file {path}")
        elif not os.access(path, os.R_OK):
            emit_check(checks, f"source_{label}", "UNKNOWN", f"unreadable file {path}")

    if any(status == "UNKNOWN" for _, status, _ in checks):
        emit_summary(checks, args, {}, None, "UNKNOWN")
        return EXIT_UNKNOWN

    traces: Dict[str, Dict[str, Any]] = {}
    try:
        task_rows, task_bad = load_tasks(args.tasks, traces)
        dec_rows, dec_bad = load_decisions(args.decisions, traces)
        sess_rows = sess_bad = 0
        if args.sessions:
            sess_rows, sess_bad = load_sessions(args.sessions, traces)
    except OSError as exc:
        emit_check(checks, "source_read", "UNKNOWN", redact(str(exc)))
        emit_summary(checks, args, {}, None, "UNKNOWN")
        return EXIT_UNKNOWN

    emit_check(checks, "source_tasks", "PASS" if task_rows > 0 else "UNKNOWN", f"rows={task_rows} malformed={task_bad}")
    emit_check(checks, "source_decisions", "PASS" if dec_rows > 0 else "UNKNOWN", f"rows={dec_rows} malformed={dec_bad}")
    if args.sessions:
        emit_check(checks, "source_sessions", "PASS" if sess_rows > 0 else "UNKNOWN", f"rows={sess_rows} malformed={sess_bad}")
    if task_rows == 0 or dec_rows == 0:
        emit_summary(checks, args, {}, None, "UNKNOWN")
        return EXIT_UNKNOWN

    # Attempt start is the tasks phase=start timestamp; decision select is the
    # fallback for traces whose spawn died before a task start was written.
    post_traces: List[Dict[str, Any]] = []
    for tr in traces.values():
        start_ms = tr["task_start_ms"]
        if start_ms is None:
            start_ms = tr["decision_select_ms"]
        if start_ms is None:
            # No start/select evidence at all: do not turn old migrate/end-only
            # rows after --since into fake new spawns.
            continue
        if start_ms < since_ms:
            continue
        tr["attempt_start_ms"] = start_ms
        tr["oa_shaped"] = bool(tr["oa_reasons"])
        # Completed means a task end row was written, or a terminal decision was
        # recorded for a decision-only trace.  A trace that is merely in flight
        # is pending, not a failure.
        # A candidate-level `end` without external_id (e.g. mcp_tunnel_failed)
        # can be followed by failover within the SAME trace.  Finalize a trace on
        # session external_id, terminal decision/error, explicit cancellation,
        # a zero-exit end row, or a decision-only terminal trace past grace.
        finalized = bool(
            tr["external_ids"]
            or tr["terminal_decision"]
            or tr["terminal_end_error"]
            or tr["explicit_cancel_text"]
            or (tr["end_rows"] > 0 and 0 in tr["end_exit_codes"])
        )
        tr["completed"] = finalized
        if not tr["completed"] and tr["terminal_decision"] and tr["start_rows"] == 0:
            terminal_ms = tr["last_ms"] or start_ms
            tr["completed"] = (now_ms - terminal_ms) >= grace_ms
        tr["cancelled"] = bool(tr["fatal_decision"] or tr["explicit_cancel_text"])
        tr["terminal_failure"] = bool(tr["terminal_decision"] or tr["terminal_end_error"])
        tr["missing_external"] = bool(tr["completed"] and not tr["external_ids"])
        tr["stale_unfinished"] = bool((not tr["completed"]) and (now_ms - (tr["last_ms"] or start_ms)) > stall_ms)
        post_traces.append(tr)

    post_traces.sort(key=lambda t: (t["attempt_start_ms"], t["trace"]))
    completed = [t for t in post_traces if t["completed"]]
    pending = [t for t in post_traces if not t["completed"]]
    stale = [t for t in post_traces if t["stale_unfinished"]]
    # Consecutive means the last --count spawn attempts in start order.  A
    # pending attempt is part of the run and breaks it: 20 older completions
    # must never hide a newer in-flight spawn behind a completed-only window.
    window = post_traces[-args.count:]
    window_complete = len(window) >= args.count and all(t["completed"] for t in window)

    emit_check(
        checks,
        "post_deploy_attempts",
        "PASS" if post_traces else "UNKNOWN",
        f"attempts={len(post_traces)} completed={len(completed)} pending={len(pending)}",
    )
    codeg_info: Optional[Dict[str, Any]] = None
    if args.codeg_db:
        codeg_info = load_codeg_db(args.codeg_db, since_ms, args.count, grace_ms, now_ms)
    emit_check(
        checks,
        "canary_sample",
        "PASS" if window_complete else "UNKNOWN",
        f"attempt_window={len(window)} completed_in_window={sum(1 for t in window if t['completed'])} required={args.count}",
    )
    emit_check(
        checks,
        "stale_unfinished",
        "PASS" if not stale else "FAIL",
        f"count={len(stale)} threshold_s={args.stall_seconds}",
    )

    missing_ext = [t for t in window if t["missing_external"]]
    cancelled = [t for t in window if t["cancelled"]]
    terminal_fail = [t for t in window if t["terminal_failure"]]
    oa_window = [t for t in window if t["oa_shaped"]]
    oa_bad = [t for t in oa_window if t["missing_external"] or t["cancelled"] or t["terminal_failure"]]

    emit_check(
        checks,
        "no_missing_external_id",
        "PASS" if not missing_ext else "FAIL",
        f"missing={len(missing_ext)} window={len(window)} traces={','.join(t['trace'] for t in missing_ext[:5]) or '-'}",
    )
    emit_check(
        checks,
        "zero_cancelled",
        "PASS" if not cancelled else "FAIL",
        f"cancelled={len(cancelled)} window={len(window)} traces={','.join(t['trace'] for t in cancelled[:5]) or '-'}",
    )
    emit_check(
        checks,
        "zero_terminal_spawn_failures",
        "PASS" if not terminal_fail else "FAIL",
        f"terminal={len(terminal_fail)} traces={','.join(t['trace'] for t in terminal_fail[:5]) or '-'}",
    )
    emit_check(
        checks,
        "oa_shaped_included",
        "PASS" if not oa_bad else "FAIL",
        f"oa_shaped={len(oa_window)} bad={len(oa_bad)} reasons={','.join(sorted({r for t in oa_window for r in t['oa_reasons']}))[:160] or '-'}",
    )

    if codeg_info is not None:
        # External conversation status is diagnostic only.  It cannot name a
        # spawn attempt, so it never supplies the sample and never classifies a
        # spawn as cancelled (no external cancelled classification).
        if codeg_info.get("error"):
            emit_check(checks, "codeg_diagnostic", "INFO", redact(codeg_info["error"]))
        else:
            emit_check(
                checks,
                "codeg_diagnostic",
                "INFO",
                f"rows={codeg_info['rows']} terminal_window={codeg_info['window_rows']} "
                f"cancelled={codeg_info['cancelled']} missing_external={codeg_info['missing_external']} "
                "gating=no reason=external_conversation_status_not_spawn_evidence",
            )

    if any(status == "FAIL" for _, status, _ in checks):
        verdict, rc = "FAIL", EXIT_FAIL
    elif any(status == "UNKNOWN" for _, status, _ in checks):
        verdict, rc = "UNKNOWN", EXIT_UNKNOWN
    else:
        verdict, rc = "PASS", EXIT_PASS

    summary = {
        "since_ms": since_ms,
        "count": args.count,
        "attempts": len(post_traces),
        "completed": len(completed),
        "pending": len(pending),
        "window": len(window),
        "missing_external": len(missing_ext),
        "cancelled": len(cancelled),
        "terminal_failures": len(terminal_fail),
        "oa_shaped": len(oa_window),
        "oa_bad": len(oa_bad),
        "codeg": codeg_info,
        "traces": [
            {
                "trace": t["trace"],
                "started": iso_from_ms(t["attempt_start_ms"]),
                "backends": sorted(t["backends"]),
                "external": bool(t["external_ids"]),
                "oa_shaped": t["oa_shaped"],
                "oa_reasons": sorted(t["oa_reasons"]),
                "cancelled": t["cancelled"],
                "missing_external": t["missing_external"],
                "terminal_failure": t["terminal_failure"],
            }
            for t in window
        ],
    }
    emit_summary(checks, args, summary, codeg_info, verdict)
    return rc


def emit_summary(
    checks: List[Tuple[str, str, str]],
    args: argparse.Namespace,
    summary: Dict[str, Any],
    _codeg: Optional[Dict[str, Any]],
    verdict: str,
) -> None:
    counts = {
        "attempts": summary.get("attempts", 0),
        "completed": summary.get("completed", 0),
        "window": summary.get("window", 0),
        "cancelled": summary.get("cancelled", 0),
        "missing_external": summary.get("missing_external", 0),
        "oa_shaped": summary.get("oa_shaped", 0),
    }
    print(
        "SUMMARY verdict={verdict} count={count} attempts={attempts} completed={completed} "
        "window={window} cancelled={cancelled} missing_external={missing_external} "
        "oa_shaped={oa_shaped}".format(verdict=verdict, count=args.count, **counts)
    )
    if args.json:
        print("JSON " + json.dumps({"verdict": verdict, "checks": checks, **summary}, ensure_ascii=False, sort_keys=True))


# ---------------------------------------------------------------------------
# Self-test: every case invokes this same CLI as a real subprocess.
# ---------------------------------------------------------------------------

def _ms(iso: str) -> int:
    return parse_time_ms(iso)


def _write_fixture(
    root: str,
    since_iso: str,
    rows: List[Dict[str, Any]],
    decisions: List[str],
) -> Tuple[str, str]:
    tasks = os.path.join(root, "tasks.jsonl")
    dec = os.path.join(root, "dispatch-decision.log")
    with open(tasks, "w", encoding="utf-8") as fh:
        for row in rows:
            fh.write(json.dumps(row, ensure_ascii=False) + "\n")
    with open(dec, "w", encoding="utf-8") as fh:
        for line in decisions:
            fh.write(line + "\n")
    return tasks, dec


def _clean_trace_rows(idx: int, base_ms: int, oa: Optional[str] = None) -> Tuple[List[Dict[str, Any]], List[str]]:
    trace = f"c{idx:07x}"
    start = base_ms + idx * 60000
    end = start + 30000
    ext = f"ext-{idx:02d}"
    backend = "oa-single" if oa == "oa_backend" else "colab"
    rows = [
        {
            "phase": "start",
            "trace": trace,
            "kind": "acp",
            "agent": "pi",
            "backend": backend,
            "mode": "remote",
            "started_at": start,
        },
        {
            "phase": "end",
            "trace": trace,
            "kind": "acp",
            "agent": "pi",
            "backend": backend,
            "mode": "remote",
            "started_at": start,
            "ended_at": end,
            "dur_ms": end - start,
            "exit_code": 0,
            "external_id": ext,
        },
    ]
    lines = [
        f"[dispatch-decision] {iso_from_ms(start)} trace={trace} stage=spawn outcome=select error_code=- backend={backend} est_mb=200 reason=ready"
    ]
    if oa == "artifact_failed":
        lines += [
            f"[dispatch-decision] {iso_from_ms(start + 1000)} trace={trace} stage=spawn outcome=next error_code=artifact_failed backend={backend} step=工件准备失败 err=artifact ensure 失败 (exit=3)",
            f"[dispatch-decision] {iso_from_ms(start + 2000)} trace={trace} stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready next",
        ]
    elif oa == "checkout_not_ready":
        lines += [
            f"[dispatch-decision] {iso_from_ms(start + 1000)} trace={trace} stage=checkout outcome=next error_code=checkout_not_ready backend={backend} path=/work/okx reason=工作区目录不存在",
            f"[dispatch-decision] {iso_from_ms(start + 2000)} trace={trace} stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready next",
        ]
    elif oa == "oa_backend":
        lines += [
            f"[dispatch-decision] {iso_from_ms(start + 1000)} trace={trace} stage=spawn outcome=select error_code=- backend={backend} reason=oa ok"
        ]
    return rows, lines


def _run_cli(args: List[str]) -> Tuple[int, str]:
    proc = subprocess.run(
        [sys.executable, os.path.abspath(__file__)] + args,
        capture_output=True,
        text=True,
        timeout=60,
    )
    return proc.returncode, (proc.stdout + proc.stderr)


def run_self_test(keep_tmp: bool = False) -> int:
    tmp = tempfile.mkdtemp(prefix="spawn-p0-canary-selftest-")
    failures: List[str] = []
    cases: List[Tuple[str, List[str], int, str]] = []
    # Static past timestamps keep the real-CLI fixtures deterministic.
    since = "2026-12-20T20:10:00Z"
    base = _ms("2026-12-20T20:11:00Z")

    def add_case(name: str, rows: List[Dict[str, Any]], lines: List[str], extra: List[str], want_rc: int, want_verdict: str) -> None:
        case_dir = os.path.join(tmp, name)
        os.makedirs(case_dir, exist_ok=True)
        tasks, dec = _write_fixture(case_dir, since, rows, lines)
        cases.append((name, ["--since", since, "--tasks", tasks, "--decisions", dec] + extra, want_rc, want_verdict))

    # 1. 20 clean post-deploy spawns, including OA-shaped failover and OA backend.
    rows: List[Dict[str, Any]] = []
    lines: List[str] = []
    for i in range(20):
        oa = None
        if i == 2:
            oa = "artifact_failed"
        elif i == 5:
            oa = "checkout_not_ready"
        elif i == 9:
            oa = "oa_backend"
        r, l = _clean_trace_rows(i + 1, base, oa)
        rows += r
        lines += l
        if i == 6:
            # candidate-level failover within one trace (mcp tunnel 503) must
            # not look like a missing external_id once the trace succeeds.
            tr = f"c{i + 1:07x}"
            st = base + (i + 1) * 60000
            rows.append({
                "phase": "end", "trace": tr, "kind": "acp", "backend": "colab",
                "started_at": st, "ended_at": st + 10000, "exit_code": 1,
                "error_code": "mcp_tunnel_failed",
            })
            lines.append(f"[dispatch-decision] {iso_from_ms(st + 10000)} trace={tr} stage=spawn outcome=next error_code=mcp_tunnel_failed backend=colab")
    # pre-deploy failure must not contaminate the post-deploy window
    old = base - 3600000
    rows.append({"phase": "start", "trace": "old0001", "backend": "colab", "started_at": old})
    rows.append({"phase": "end", "trace": "old0001", "backend": "colab", "started_at": old, "ended_at": old + 1000, "exit_code": 1, "error_code": "artifact_failed"})
    lines.append(f"[dispatch-decision] {iso_from_ms(old)} trace=old0001 stage=spawn outcome=fatal error_code=artifact_failed backend=oa-single")
    add_case("clean20_with_oa", rows, lines, ["--json"], EXIT_PASS, "PASS")

    # 2. Current-production-like: 5 starts, 0 completed => UNKNOWN, never PASS.
    rows2 = [{"phase": "start", "trace": f"live{i}", "backend": "colab", "started_at": base + i * 1000} for i in range(5)]
    lines2 = [f"[dispatch-decision] {iso_from_ms(base + i * 1000)} trace=live{i} stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready" for i in range(5)]
    add_case("insufficient_5", rows2, lines2, ["--stall-seconds", "999999999"], EXIT_UNKNOWN, "UNKNOWN")

    # 3. OA-shaped trace ending artifact_failed without external_id => FAIL.
    rows3 = list(rows)
    lines3 = list(lines)
    rows3.append({"phase": "start", "trace": "bad0a1", "backend": "oa-single", "started_at": base + 2000000})
    rows3.append({
        "phase": "end", "trace": "bad0a1", "backend": "oa-single",
        "started_at": base + 2000000, "ended_at": base + 2001000,
        "exit_code": 1, "error_code": "artifact_failed",
        "error": "artifact ensure 失败 (exit=3)",
    })
    lines3.append(f"[dispatch-decision] {iso_from_ms(base + 2000000)} trace=bad0a1 stage=spawn outcome=fatal error_code=artifact_failed backend=oa-single step=工件准备失败 err=artifact ensure 失败 (exit=3)")
    add_case("oa_missing_external_fail", rows3, lines3, [], EXIT_FAIL, "FAIL")

    # 4. Fatal/cancelled decision is FAIL even if a task end carries external_id.
    rows4 = list(rows)
    lines4 = list(lines)
    rows4.append({"phase": "start", "trace": "can0001", "backend": "colab", "started_at": base + 2100000})
    rows4.append({
        "phase": "end", "trace": "can0001", "backend": "colab",
        "started_at": base + 2100000, "ended_at": base + 2101000,
        "exit_code": 1, "error_code": "spawn_no_ext", "external_id": "ext-still-present",
    })
    lines4.append(f"[dispatch-decision] {iso_from_ms(base + 2100000)} trace=can0001 stage=spawn outcome=fatal error_code=spawn_no_ext backend=colab")
    add_case("cancelled_with_external_fail", rows4, lines4, [], EXIT_FAIL, "FAIL")

    # 5. codeg is an external conversation DB, not spawn evidence: a cancelled
    #    status there must not be classified as a cancelled spawn. The 20 local
    #    spawn rows stay clean, so the gate is PASS and codeg is diagnostic only.
    rows5 = list(rows)
    lines5 = list(lines)
    codeg_db = os.path.join(tmp, "codeg.db")
    con = sqlite3.connect(codeg_db)
    con.execute("CREATE TABLE conversation (id INTEGER PRIMARY KEY, status TEXT, external_id TEXT, created_at TEXT)")
    for i in range(20):
        status = "cancelled" if i == 3 else "completed"
        ext = "ext-04" if i == 3 else f"ext-{i:02d}"
        ts = _dt.datetime.fromtimestamp((base + i * 60000) / 1000.0, tz=_dt.timezone.utc).isoformat()
        con.execute("INSERT INTO conversation(status, external_id, created_at) VALUES (?,?,?)", (status, ext, ts))
    con.commit()
    con.close()
    add_case("codeg_cancelled_external_not_classified", rows5, lines5, ["--codeg-db", codeg_db], EXIT_PASS, "PASS")

    # 6. Missing source => UNKNOWN.
    cases.append((
        "missing_source_unknown",
        ["--since", since, "--tasks", os.path.join(tmp, "nope-tasks.jsonl"), "--decisions", os.path.join(tmp, "nope-decisions.log")],
        EXIT_UNKNOWN,
        "UNKNOWN",
    ))

    # 7. sessions.jsonl is live-spawn evidence: an external_id finalizes the
    #    trace even without a tasks end row, and recent activity (even a bare
    #    CONNECT without external_id) must keep it out of stale_unfinished.
    case_dir = os.path.join(tmp, "live_session_not_stale")
    os.makedirs(case_dir, exist_ok=True)
    live_start = base + 2300000
    rows7 = [
        {"phase": "start", "trace": "sess0001", "backend": "colab", "started_at": live_start},
        {"phase": "start", "trace": "sess0002", "backend": "colab", "started_at": live_start + 1000},
    ]
    lines7 = [
        f"[dispatch-decision] {iso_from_ms(live_start)} trace=sess0001 stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready",
        f"[dispatch-decision] {iso_from_ms(live_start + 1000)} trace=sess0002 stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready",
    ]
    tasks7, dec7 = _write_fixture(case_dir, since, rows7, lines7)
    sess7 = os.path.join(case_dir, "sessions.jsonl")
    now_s = int(_dt.datetime.now(tz=_dt.timezone.utc).timestamp())
    with open(sess7, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"ts": now_s, "trace": "sess0001", "kind": "HEARTBEAT", "external_id": "ext-live-1"}) + "\n")
        fh.write(json.dumps({"ts": now_s, "trace": "sess0002", "kind": "CONNECT"}) + "\n")
    cases.append((
        "live_session_not_stale",
        ["--since", since, "--tasks", tasks7, "--decisions", dec7, "--sessions", sess7],
        EXIT_UNKNOWN,
        "UNKNOWN",
    ))

    # 8. Consecutive means the last --count spawn attempts, not the last
    #    --count *completed* traces: a newer in-flight spawn breaks the run and
    #    must not leave a vacuous PASS from 20 older completions.
    rows8 = list(rows)
    lines8 = list(lines)
    pending_start = base + 2400000
    rows8.append({"phase": "start", "trace": "pend0001", "backend": "colab", "started_at": pending_start})
    lines8.append(f"[dispatch-decision] {iso_from_ms(pending_start)} trace=pend0001 stage=spawn outcome=select error_code=- backend=colab est_mb=200 reason=ready")
    add_case("pending_breaks_consecutive", rows8, lines8, ["--stall-seconds", "999999999"], EXIT_UNKNOWN, "UNKNOWN")

    for name, args, want_rc, want_verdict in cases:
        rc, out = _run_cli(args)
        ok = rc == want_rc and f"SUMMARY verdict={want_verdict}" in out
        # extra invariants for the important OA cases
        if name == "clean20_with_oa" and ("oa_shaped=3" not in out or "missing_external=0" not in out):
            ok = False
        if name == "oa_missing_external_fail" and "missing_external=1" not in out:
            ok = False
        if name == "codeg_cancelled_external_not_classified" and "codeg_zero_cancelled" in out:
            ok = False
        if name == "live_session_not_stale" and ("stale_unfinished PASS" not in out or "source_sessions PASS" not in out):
            ok = False
        status = "PASS" if ok else "FAIL"
        summary = next((ln for ln in out.splitlines() if ln.startswith("SUMMARY ")), "<no summary>")
        print(f"SELFTEST {name} {status} got_rc={rc} want_rc={want_rc} {summary}")
        if not ok:
            failures.append(f"{name}: rc={rc} want={want_rc} output={redact(out)}")
    if keep_tmp:
        print(f"SELFTEST_TMP {tmp}")
    else:
        import shutil

        shutil.rmtree(tmp, ignore_errors=True)
    print(f"SELFTEST_SUMMARY cases={len(cases)} failed={len(failures)}")
    if failures:
        for item in failures:
            print(f"SELFTEST_FAILURE {item}")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
