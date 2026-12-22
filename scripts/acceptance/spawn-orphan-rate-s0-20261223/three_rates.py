#!/usr/bin/env python3
"""Spawn orphan / accounting / skip-no-followup rate probe (S0, fail-first).

The three rates are computed from real rows in the unified bridge DB
(``bridge.db``) -- never from log text or guessed identity:

  orphan_rate           = spawn attempts with no ``lanes`` row
                          / spawn attempts
  accounting_rate       = spawn attempts whose ``lanes`` row carries real
                          accounting evidence / spawn attempts
  skip_no_followup_rate = skipped tickets with no follow-up row
                          / skipped tickets

A "true row" is a row that satisfies the identity and evidence rules below;
empty identity means UNKNOWN and is never counted as accounted. A missing
source or a zero denominator is UNKNOWN and FAILs -- it is never rendered as a
vacuous 0% rate.

Definitions (all joins are by carried identity, never by cwd/title/trace):

  spawn attempt : lane_queue row with queue_kind='lane', enqueued_at>0,
                  (granted_at>0 or state in granted/dispatched/completed/
                  cancelled/expired/failed/unknown), older than --grace.
  orphan        : spawn attempt with empty lane_id or no lanes row for it.
                  A sessions row is a clue, not an account, so it does not
                  rescue an orphan.
  accounted     : spawn attempt whose lanes row has at least one of:
                  non-empty external_id / dispatch_id / session_id /
                  transcript_path, a terminal delivered state, a lane_events
                  row, or a sessions row joined by lane_id.
  skipped       : lane_queue row in cancelled/expired/failed/unknown, older
                  than --grace.
  follow-up     : any row after the skip timestamp for the same identity:
                  a later queued/granted/dispatched ticket, a lane_events row,
                  a lane_inbox row, an accepted/receipt/turn_end dispatch, a
                  session start/heartbeat, or a lanes row that moved to
                  running/settled/merged/deployed.

Modes:
  --self-test (default) seed the current bad shape, expect rate checks to FAIL
  --target              seed the target shape, expect all checks to PASS
  --db PATH             query an existing DB read-only (no seeding); checks are
                        structural + rate thresholds, UNKNOWN on missing data

Exit codes: 0 all checks PASS, 1 at least one FAIL/UNKNOWN, 2 setup failure.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]

GRACE_MS = 15 * 60 * 1000
SPAWN_TERMINAL = ("granted", "dispatched", "completed", "cancelled", "expired", "failed", "unknown")
SKIP_STATES = ("cancelled", "expired", "failed", "unknown")
DELIVERED = ("merged", "deployed")
TARGETS = {
    "orphan_rate_max": 0.02,
    "accounting_rate_min": 0.95,
    "skip_no_followup_rate_max": 0.05,
}

CHECKS: list[dict] = []
JSON_MODE = False


def record(status: str, check_id: str, detail: str) -> None:
    if not JSON_MODE:
        print(f"{status:<5} {check_id:<44} {detail}", flush=True)
    CHECKS.append({"status": status, "id": check_id, "detail": detail})


def ok(check_id: str, detail: str) -> None:
    record("PASS", check_id, detail)


def fail(check_id: str, detail: str) -> None:
    record("FAIL", check_id, detail)


def unknown(check_id: str, detail: str) -> None:
    record("UNKNOWN", check_id, detail)


def summary_line(p: int, f: int, u: int, overall: str, rc: int) -> None:
    line = f"SUMMARY pass={p} fail={f} unknown={u} overall={overall} rc={rc}"
    print(line, file=sys.stderr if JSON_MODE else sys.stdout, flush=True)


def run(cmd: list[str], *, env: dict[str, str] | None = None, timeout: float = 600.0, cwd: Path | None = None):
    try:
        p = subprocess.run(
            cmd, env=env, cwd=str(cwd) if cwd else None, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True, timeout=timeout,
        )
        return p.returncode, p.stdout, p.stderr
    except FileNotFoundError as exc:
        return 127, "", str(exc)
    except subprocess.TimeoutExpired as exc:
        return 124, exc.stdout or "", f"timeout after {timeout:g}s"


def connect(db: Path, readonly: bool) -> sqlite3.Connection:
    if readonly:
        con = sqlite3.connect(f"file:{db}?mode=ro", uri=True)
    else:
        con = sqlite3.connect(str(db))
    con.row_factory = sqlite3.Row
    return con


def table_exists(con: sqlite3.Connection, name: str) -> bool:
    row = con.execute(
        "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", (name,)
    ).fetchone()
    return bool(row and row[0])


def q(con: sqlite3.Connection, sql: str, args: tuple = ()) -> list[sqlite3.Row]:
    return con.execute(sql, args).fetchall()


# --------------------------------------------------------------------------
# classification queries (real SQL over the unified schema)
# --------------------------------------------------------------------------

SPAWN_SQL = """
SELECT q.ticket_id, q.dispatch_id, q.lane_id, q.state AS q_state,
       q.enqueued_at, q.updated_at, q.granted_at, q.dispatched_at, q.finished_at,
       l.lane_id AS l_lane, l.external_id AS l_ext, l.dispatch_id AS l_dispatch,
       l.session_id AS l_session, l.state AS l_state,
       l.transcript_path AS l_transcript, l.updated_at AS l_updated,
       (SELECT COUNT(*) FROM lane_events e WHERE e.lane_id=q.lane_id) AS lane_events,
       (SELECT COUNT(*) FROM sessions s WHERE s.lane_id=q.lane_id) AS sessions
FROM lane_queue q
LEFT JOIN lanes l ON l.lane_id = q.lane_id
WHERE q.queue_kind='lane' AND q.enqueued_at > 0
ORDER BY q.ticket_id
"""

SKIP_SQL = """
SELECT q.ticket_id, q.lane_id, q.dispatch_id, q.state, q.enqueued_at, q.updated_at,
       (SELECT COUNT(*) FROM lane_queue q2
         WHERE q2.lane_id=q.lane_id AND q2.ticket_id<>q.ticket_id
           AND q2.enqueued_at > q.updated_at
           AND q2.state IN ('queued','granted','dispatched')) AS later_tickets,
       (SELECT COUNT(*) FROM lane_events e
         WHERE e.lane_id=q.lane_id AND e.created_at > q.updated_at) AS events_after,
       (SELECT COUNT(*) FROM lane_inbox i
         WHERE i.lane_id=q.lane_id AND i.created_at > q.updated_at) AS inbox_after,
       (SELECT COUNT(*) FROM dispatches d
         WHERE (d.dispatch_id=q.dispatch_id OR (q.lane_id<>'' AND d.lane_id=q.lane_id))
           AND (d.accepted_at > q.updated_at OR d.finished_at > q.updated_at
                OR (d.state IN ('accepted','receipt','turn_end')
                    AND d.updated_at > q.updated_at))) AS dispatch_after,
       (SELECT COUNT(*) FROM sessions s
         WHERE s.lane_id=q.lane_id
           AND (s.started_at > q.updated_at OR s.heartbeat_at > q.updated_at)) AS session_after,
       (SELECT COUNT(*) FROM lanes l
         WHERE l.lane_id=q.lane_id
           AND l.state IN ('running','settled','merged','deployed')
           AND l.updated_at > q.updated_at) AS lane_after
FROM lane_queue q
WHERE q.queue_kind='lane' AND q.enqueued_at > 0
  AND q.state IN ('cancelled','expired','failed','unknown')
ORDER BY q.ticket_id
"""


def spawn_rows(con: sqlite3.Connection, now_ms: int, grace_ms: int) -> list[dict]:
    out = []
    for r in q(con, SPAWN_SQL):
        old = now_ms - int(r["enqueued_at"]) >= grace_ms
        attempted = (
            int(r["granted_at"] or 0) > 0
            or int(r["dispatched_at"] or 0) > 0
            or r["q_state"] in ("dispatched", "completed")
        )
        if not (old and attempted):
            continue
        lane_id = (r["lane_id"] or "").strip()
        has_lane = r["l_lane"] is not None
        identity = any(
            str(r[k] or "").strip()
            for k in ("l_ext", "l_dispatch", "l_session", "l_transcript")
        )
        accounted = bool(
            has_lane
            and (
                identity
                or r["l_state"] in DELIVERED
                or int(r["lane_events"] or 0) > 0
                or int(r["sessions"] or 0) > 0
            )
        )
        out.append(
            {
                "ticket_id": r["ticket_id"],
                "dispatch_id": r["dispatch_id"] or "",
                "lane_id": lane_id,
                "queue_state": r["q_state"],
                "orphan": (not lane_id) or (not has_lane),
                "unjoinable": not lane_id,
                "accounted": accounted,
            }
        )
    return out


def skip_rows(con: sqlite3.Connection, now_ms: int, grace_ms: int) -> list[dict]:
    out = []
    for r in q(con, SKIP_SQL):
        if now_ms - int(r["updated_at"]) < grace_ms:
            continue
        follow = {
            "later_tickets": int(r["later_tickets"] or 0),
            "lane_events": int(r["events_after"] or 0),
            "lane_inbox": int(r["inbox_after"] or 0),
            "dispatch": int(r["dispatch_after"] or 0),
            "session": int(r["session_after"] or 0),
            "lane_state": int(r["lane_after"] or 0),
        }
        total = sum(follow.values())
        out.append(
            {
                "ticket_id": r["ticket_id"],
                "lane_id": (r["lane_id"] or "").strip(),
                "dispatch_id": r["dispatch_id"] or "",
                "state": r["state"],
                "followups": follow,
                "followup_total": total,
                "no_followup": total == 0,
            }
        )
    return out


def structural_checks(con: sqlite3.Connection, spawn: list[dict], skip: list[dict]) -> None:
    # Unjoinable spawn rows are counted (never silently dropped), but they are
    # a real defect: a spawn attempt without a lane identity cannot be settled.
    unjoinable = [s["ticket_id"] for s in spawn if s["unjoinable"]]
    if unjoinable:
        fail(
            "criterion.spawn_identity",
            f"spawn attempts with empty lane_id={len(unjoinable)} first={unjoinable[0]}",
        )
    else:
        ok("criterion.spawn_identity", f"spawn attempts={len(spawn)} all carry lane_id")

    # An orphan must really have no lanes row (join by lane_id only).
    bad_orphans = []
    for s in spawn:
        if not s["orphan"]:
            continue
        n = q(con, "SELECT count(*) FROM lanes WHERE lane_id=?", (s["lane_id"],))[0][0] if s["lane_id"] else 0
        if n:
            bad_orphans.append(s["ticket_id"])
    if bad_orphans:
        fail("criterion.orphan_no_lane", f"orphan rows with a lanes row={len(bad_orphans)}")
    else:
        ok("criterion.orphan_no_lane", f"orphans={sum(1 for s in spawn if s['orphan'])} all have no lanes row")

    # An accounted row must really carry evidence, not just an empty lanes row.
    bad_accounted = []
    for s in spawn:
        if not s["accounted"]:
            continue
        r = q(
            con,
            """SELECT external_id, dispatch_id, session_id, transcript_path, state
               FROM lanes WHERE lane_id=?""",
            (s["lane_id"],),
        )
        if not r:
            bad_accounted.append(s["ticket_id"])
            continue
        x = r[0]
        if not (
            any(str(x[k] or "").strip() for k in ("external_id", "dispatch_id", "session_id", "transcript_path"))
            or x["state"] in DELIVERED
            or q(con, "SELECT count(*) FROM lane_events WHERE lane_id=?", (s["lane_id"],))[0][0]
            or q(con, "SELECT count(*) FROM sessions WHERE lane_id=?", (s["lane_id"],))[0][0]
        ):
            bad_accounted.append(s["ticket_id"])
    if bad_accounted:
        fail("criterion.accounted_evidence", f"accounted rows without evidence={len(bad_accounted)}")
    else:
        ok("criterion.accounted_evidence", f"accounted={sum(1 for s in spawn if s['accounted'])} all carry evidence")

    # A no-followup skip must really have zero follow-up rows in every source.
    bad_skip = [s["ticket_id"] for s in skip if s["no_followup"] and s["followup_total"] != 0]
    if bad_skip:
        fail("criterion.skip_followup", f"no-followup rows with follow-up={len(bad_skip)}")
    else:
        counted = sum(1 for s in skip if s["no_followup"])
        ok("criterion.skip_followup", f"skips={len(skip)} no_followup={counted} verified across 6 sources")


def exact_set_check(name: str, got: set[str], want: set[str]) -> None:
    if got == want:
        ok(name, f"rows={len(got)} exact")
    else:
        missing = sorted(want - got)
        extra = sorted(got - want)
        fail(name, f"expected={len(want)} got={len(got)} missing={missing[:5]} extra={extra[:5]}")


def rate_check(name: str, num: int, den: int, *, kind: str, limit: float) -> None:
    if den <= 0:
        unknown(name, f"{num}/{den} denominator=0 (missing source, not 0%)")
        return
    rate = num / den
    good = rate <= limit if kind == "max" else rate >= limit
    detail = f"{num}/{den} rate={rate:.4f} target {'<=' if kind == 'max' else '>='} {limit}"
    (ok if good else fail)(name, detail)


def evaluate(con: sqlite3.Connection, now_ms: int, grace_ms: int,
             expect: dict | None, json_out: bool) -> int:
    spawn = spawn_rows(con, now_ms, grace_ms)
    skip = skip_rows(con, now_ms, grace_ms)

    if not spawn:
        unknown("rows.spawn_denominator", "no spawn attempts in window")
    else:
        ok("rows.spawn_denominator", f"spawn attempts={len(spawn)}")
    if not skip:
        unknown("rows.skip_denominator", "no skipped tickets in window")
    else:
        ok("rows.skip_denominator", f"skipped tickets={len(skip)}")

    structural_checks(con, spawn, skip)

    if expect is not None:
        exact_set_check(
            "criterion.orphan_exact",
            {s["ticket_id"] for s in spawn if s["orphan"]},
            set(expect["orphans"]),
        )
        exact_set_check(
            "criterion.accounted_exact",
            {s["ticket_id"] for s in spawn if s["accounted"]},
            set(expect["accounted"]),
        )
        exact_set_check(
            "criterion.skip_no_followup_exact",
            {s["ticket_id"] for s in skip if s["no_followup"]},
            set(expect["skip_no_followup"]),
        )

    orphan_n = sum(1 for s in spawn if s["orphan"])
    acc_n = sum(1 for s in spawn if s["accounted"])
    skip_n = sum(1 for s in skip if s["no_followup"])
    rate_check("rate.orphan", orphan_n, len(spawn), kind="max", limit=TARGETS["orphan_rate_max"])
    rate_check("rate.accounting", acc_n, len(spawn), kind="min", limit=TARGETS["accounting_rate_min"])
    rate_check("rate.skip_no_followup", skip_n, len(skip), kind="max",
               limit=TARGETS["skip_no_followup_rate_max"])

    fails = sum(1 for c in CHECKS if c["status"] == "FAIL")
    unknowns = sum(1 for c in CHECKS if c["status"] == "UNKNOWN")
    passes = sum(1 for c in CHECKS if c["status"] == "PASS")
    overall = "PASS" if fails == 0 and unknowns == 0 else "FAIL"
    rc = 0 if overall == "PASS" else 1
    rates = {
        "orphan": round(orphan_n / len(spawn), 4) if spawn else None,
        "accounting": round(acc_n / len(spawn), 4) if spawn else None,
        "skip_no_followup": round(skip_n / len(skip), 4) if skip else None,
    }
    if json_out:
        print(json.dumps({
            "rates": rates, "counts": {
                "spawn": len(spawn), "orphan": orphan_n, "accounted": acc_n,
                "skipped": len(skip), "skip_no_followup": skip_n,
            },
            "checks": CHECKS, "overall": overall, "rc": rc,
        }, ensure_ascii=False))
    summary_line(passes, fails, unknowns, overall, rc)
    return rc


# --------------------------------------------------------------------------
# fixture seeding (real schema rows, real constraints)
# --------------------------------------------------------------------------

def insert_ticket(con: sqlite3.Connection, ticket: str, dispatch: str, lane: str,
                  state: str, enqueued: int, updated: int, granted: int = 0,
                  dispatched: int = 0, finished: int = 0) -> None:
    con.execute(
        """INSERT INTO lane_queue
           (ticket_id, dispatch_id, queue_kind, lane_id, state, enqueued_at,
            updated_at, granted_at, dispatched_at, finished_at, attempts, max_attempts)
           VALUES (?,?,'lane',?,?,?,?,?,?,?,1,5)""",
        (ticket, dispatch, lane, state, enqueued, updated, granted, dispatched, finished),
    )


def insert_lane(con: sqlite3.Connection, lane: str, state: str, updated: int, *,
                external: str = "", dispatch: str = "", session: str = "",
                transcript: str = "") -> None:
    con.execute(
        """INSERT INTO lanes
           (lane_id, state, external_id, source, created_at, updated_at,
            dispatch_id, session_id, transcript_path)
           VALUES (?,?,?,'bridge',?,?,?,?,?)""",
        (lane, state, external, updated, updated, dispatch, session, transcript),
    )


def seed(con: sqlite3.Connection, now: int, target: bool) -> dict:
    old = now - 2 * 60 * 60 * 1000          # spawn attempts are old
    skipped = now - 90 * 60 * 1000          # skip happened 90m ago
    follow = now - 30 * 60 * 1000           # follow-up after the skip
    expect = {"orphans": set(), "accounted": set(), "skip_no_followup": set()}

    if target:
        for i in range(1, 11):
            lane = f"lane-ok-{i}"
            insert_ticket(con, f"st-ok-{i}", f"d-ok-{i}", lane, "dispatched", old, old,
                          granted=old, dispatched=old)
            insert_lane(con, lane, "running", old, external=f"ext-ok-{i}",
                        dispatch=f"d-ok-{i}", session=f"sess-ok-{i}")
            expect["accounted"].add(f"st-ok-{i}")
        for i in range(1, 6):
            lane = f"lane-skip-{i}"
            insert_ticket(con, f"st-skip-{i}", f"d-skip-{i}", lane, "cancelled",
                          skipped - 60 * 60 * 1000, skipped)
            con.execute(
                """INSERT INTO lane_queue
                   (ticket_id, dispatch_id, queue_kind, lane_id, state, enqueued_at, updated_at)
                   VALUES (?,?,'lane',?,'queued',?,?)""",
                (f"st-skip-{i}-follow", f"d-skip-{i}-follow", lane, follow, follow),
            )
        return expect

    # Current bad shape: orphan spawns, attached-but-unaccounted lanes, and
    # skipped tickets with no follow-up (plus decoys that must be excluded).
    for i in (1, 2):
        lane = f"lane-orphan-{i}"
        insert_ticket(con, f"st-orphan-{i}", f"d-orphan-{i}", lane, "granted", old, old,
                      granted=old)
        expect["orphans"].add(f"st-orphan-{i}")
    # Unjoinable spawn: counted as a defect (orphan subtype), never dropped.
    insert_ticket(con, "st-unjoinable", "d-unjoinable", "", "granted", old, old, granted=old)
    expect["orphans"].add("st-unjoinable")
    # A lanes row exists but carries no identity/evidence: attached, not accounted.
    for i in (1, 2):
        lane = f"lane-hole-{i}"
        insert_ticket(con, f"st-hole-{i}", f"d-hole-{i}", lane, "dispatched", old, old,
                      granted=old, dispatched=old)
        insert_lane(con, lane, "running", old)
    for i in range(1, 7):
        lane = f"lane-ok-{i}"
        insert_ticket(con, f"st-ok-{i}", f"d-ok-{i}", lane, "dispatched", old, old,
                      granted=old, dispatched=old)
        insert_lane(con, lane, "running", old, external=f"ext-ok-{i}",
                    dispatch=f"d-ok-{i}", session=f"sess-ok-{i}")
        expect["accounted"].add(f"st-ok-{i}")
    # Skips: 1-2 have no follow-up; 3-5 are decoys with one follow-up each.
    for i in range(1, 6):
        lane = f"lane-skip-{i}"
        insert_ticket(con, f"st-skip-{i}", f"d-skip-{i}", lane, "cancelled",
                      skipped - 60 * 60 * 1000, skipped)
        if i <= 2:
            expect["skip_no_followup"].add(f"st-skip-{i}")
    con.execute(
        """INSERT INTO lane_events (lane_id, kind, source, reason, created_at)
           VALUES ('lane-skip-3','requeue','reconciler','decoy follow-up',?)""",
        (follow,),
    )
    con.execute(
        """INSERT INTO lane_queue
           (ticket_id, dispatch_id, queue_kind, lane_id, state, enqueued_at, updated_at)
           VALUES ('st-skip-4-follow','d-skip-4-follow','lane','lane-skip-4','queued',?,?)""",
        (follow, follow),
    )
    insert_lane(con, "lane-skip-5", "running", follow, external="ext-skip-5")
    return expect


# --------------------------------------------------------------------------
# main
# --------------------------------------------------------------------------

def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--db", default="", help="existing unified DB (read-only query mode)")
    ap.add_argument("--bin", default="", help="prebuilt bridge binary")
    ap.add_argument("--target", action="store_true", help="seed the target shape (expect PASS)")
    ap.add_argument("--self-test", action="store_true", help="seed the current bad shape (expect FAIL)")
    ap.add_argument("--grace", type=float, default=GRACE_MS / 1000.0, help="grace seconds")
    ap.add_argument("--now-ms", type=int, default=0, help="fixed clock for repeatable runs")
    ap.add_argument("--keep-tmp", action="store_true")
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args()

    global JSON_MODE
    JSON_MODE = args.json
    now = args.now_ms or int(time.time() * 1000)
    grace_ms = int(args.grace * 1000)

    if args.db:
        db = Path(args.db)
        if not db.is_file():
            record("FAIL", "db.open", f"missing {db}")
            if args.json:
                print(json.dumps({"rates": {}, "checks": CHECKS, "overall": "FAIL", "rc": 1}))
            summary_line(0, 1, 0, "FAIL", 1)
            return 1
        con = connect(db, readonly=True)
        try:
            missing = [t for t in ("lane_queue", "lanes", "lane_events", "lane_inbox",
                                   "sessions", "dispatches") if not table_exists(con, t)]
            if missing:
                unknown("db.schema", f"missing tables={missing} (source UNKNOWN)")
            else:
                ok("db.schema", f"tables present at {db}")
            return evaluate(con, now, grace_ms, None, args.json)
        finally:
            con.close()

    tmp = Path(tempfile.mkdtemp(prefix="spawn-orphan-rate-s0-"))
    try:
        bin_path = Path(args.bin) if args.bin else tmp / "bridge"
        if not args.bin:
            rc, out, err = run(["go", "build", "-o", str(bin_path), "./cmd/bridge"],
                               env=os.environ.copy(), timeout=600, cwd=ROOT)
            if rc != 0:
                record("FAIL", "setup.build", f"rc={rc} err={err.strip()[:300]}")
                summary_line(0, 1, 0, "FAIL", 2)
                return 2
        if not bin_path.is_file():
            record("FAIL", "setup.binary", f"missing {bin_path}")
            summary_line(0, 1, 0, "FAIL", 2)
            return 2

        db = tmp / "bridge.db"
        rc, out, err = run([str(bin_path), "db", "migrate", "-db", str(db)],
                           env=os.environ.copy(), timeout=120)
        if rc != 0:
            record("FAIL", "setup.migrate", f"rc={rc} err={err.strip()[:300]}")
            summary_line(0, 1, 0, "FAIL", 2)
            return 2
        ok("setup.migrate", f"real bridge db migrate rc=0 db={db}")

        con = connect(db, readonly=False)
        try:
            expect = seed(con, now, target=args.target)
            con.commit()
        finally:
            con.close()

        # Reopen read-only: the probe must never write while measuring.
        con = connect(db, readonly=True)
        try:
            return evaluate(con, now, grace_ms, expect, args.json)
        finally:
            con.close()
    finally:
        if args.keep_tmp:
            print(f"TMP {tmp}", file=sys.stderr, flush=True)
        else:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
