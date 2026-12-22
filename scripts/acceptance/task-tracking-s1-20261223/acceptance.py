#!/usr/bin/env python3
"""S1 unified-schema / shadow-reconciliation acceptance (fail-first).

Checks one DB shape for the six S1 surfaces:
  tasks authority, task_events journal, attempts counter, outbox linkage,
  claim fencing, dedupe replay -- plus a shadow observation diff = 0.

The script is intentionally red on the current shape and green on the S1
target shape. `--self-test` proves both directions with fixtures; `--db`
checks a real migrated DB without mutating it (the DB is copied first).
"""

import argparse
import json
import os
import re
import shutil
import sqlite3
import sys
import tempfile

MACHINE_STATES = ["queued", "claimed", "running", "settled", "merged", "deployed", "canary", "done"]
LEGACY_STATES = ["starting", "active", "completed", "failed", "cancelled", "unknown"]


class CheckFail(Exception):
    pass


def tables(conn):
    return {r[0] for r in conn.execute("SELECT name FROM sqlite_master WHERE type='table'")}


def columns(conn, table):
    return {r[1] for r in conn.execute("PRAGMA table_info(%s)" % quote_ident(table))}


def quote_ident(name):
    return '"' + name.replace('"', '""') + '"'


def table_sql(conn, table):
    row = conn.execute(
        "SELECT sql FROM sqlite_master WHERE type='table' AND name=?", (table,)
    ).fetchone()
    return (row[0] or "") if row else ""


def trigger_sql(conn, table):
    return [
        r[0] or ""
        for r in conn.execute(
            "SELECT sql FROM sqlite_master WHERE type='trigger' AND tbl_name=?", (table,)
        )
    ]


def unique_single_col_index(conn, table, column):
    for idx in conn.execute("PRAGMA index_list(%s)" % quote_ident(table)):
        # seq, name, unique, origin, partial
        if not idx[2]:
            continue
        cols = [r[2] for r in conn.execute("PRAGMA index_info(%s)" % quote_ident(idx[1]))]
        if cols == [column]:
            row = conn.execute(
                "SELECT sql FROM sqlite_master WHERE type='index' AND name=?", (idx[1],)
            ).fetchone()
            return idx[1], (row[0] or "") if row else "", bool(idx[4])
    return None, "", False


def parse_state_check(conn):
    sql = table_sql(conn, "tasks")
    m = re.search(r"CHECK\s*\(\s*state\s+IN\s*\((.*?)\)\s*\)", sql, re.S | re.I)
    if not m:
        return None
    return set(re.findall(r"'([^']+)'", m.group(1)))


def require(cond, detail):
    if not cond:
        raise CheckFail(detail)


# --- checks ---------------------------------------------------------------

def check_single_authority(conn):
    ts = tables(conn)
    require("tasks" in ts, "tasks table missing")
    parallel = sorted(
        t for t in ts if re.match(r"^tasks_v\d+_legacy$", t) or t.startswith("task_attempt")
    )
    require(
        not parallel,
        "parallel/legacy task tables present (forbidden dual-table landing): %s" % parallel,
    )
    pk = [r[1] for r in conn.execute("PRAGMA table_info(tasks)") if r[5] == 1]
    require(pk == ["task_id"], "tasks primary key is %r, expected ['task_id']" % pk)
    return "one tasks authority, pk=task_id, no tasks_v*_legacy/task_attempt* table"


def check_state_vocabulary(conn):
    states = parse_state_check(conn)
    require(states is not None, "tasks.state CHECK (state IN (...)) not found")
    expected = set(MACHINE_STATES)
    mixed = sorted(states & set(LEGACY_STATES))
    require(
        states == expected,
        "tasks.state CHECK=%s; expected exactly the 8 machine states (mixed legacy=%s)"
        % (sorted(states), mixed),
    )
    return "tasks.state CHECK is exactly 8 machine states"


def check_events_append_only(conn):
    require("task_events" in tables(conn), "task_events table missing")
    trigs = trigger_sql(conn, "task_events")
    upd = any(re.search(r"BEFORE\s+UPDATE\s+ON\s+task_events", s, re.I) for s in trigs)
    dele = any(re.search(r"BEFORE\s+DELETE\s+ON\s+task_events", s, re.I) for s in trigs)
    require(upd and dele, "task_events missing BEFORE UPDATE/DELETE append-only triggers")
    return "task_events append-only triggers present"


def check_events_dedup(conn):
    require("task_events" in tables(conn), "task_events table missing")
    require("dedupe_key" in columns(conn, "task_events"), "task_events.dedupe_key missing")
    name, _, _ = unique_single_col_index(conn, "task_events", "dedupe_key")
    require(name, "task_events.dedupe_key is not UNIQUE")
    return "task_events.dedupe_key UNIQUE (%s)" % name


def check_claim_fencing(conn):
    need = {"claim_token_hash", "claim_owner", "claim_expires_at", "epoch"}
    have = columns(conn, "tasks")
    missing = sorted(need - have)
    require(not missing, "tasks missing claim fencing columns: %s" % missing)
    name, sql, partial = unique_single_col_index(conn, "tasks", "claim_token_hash")
    require(name, "no UNIQUE index on tasks.claim_token_hash")
    require(partial and re.search(r"WHERE.*state.*claimed", sql, re.S | re.I),
            "active-claim index is not partial on claimed/running: %s" % (sql or name))
    trigs = " ".join(trigger_sql(conn, "tasks"))
    for state in ("running", "claimed"):
        require(
            re.search(r"NEW\.state\s*=\s*'%s'.*NEW\.claim_token_hash\s*=\s*''" % state, trigs, re.S | re.I),
            "missing %s-requires-claim trigger" % state,
        )
    return "claim token/owner/expiry/epoch + unique partial active claim + guards"


def check_attempts_single_counter(conn):
    have = columns(conn, "tasks")
    missing = sorted({"attempts", "max_attempts"} - have)
    require(not missing, "tasks missing attempt counter columns: %s" % missing)
    ts = tables(conn)
    require("task_attempts" not in ts, "parallel task_attempts table present (forbidden)")
    require("attempts" not in columns(conn, "task_events"),
            "task_events carries a second attempts counter")
    require("outbox" in ts, "outbox table missing")
    outbox_cols = columns(conn, "outbox")
    require({"source", "attempts", "dedupe_key"} <= outbox_cols,
            "outbox missing source/attempts/dedupe_key namespacing columns")
    return "attempts/max_attempts on tasks; outbox delivery attempts namespaced by source"


def check_outbox_linkage(conn):
    ts = tables(conn)
    require("outbox" in ts, "outbox table missing")
    require("dedupe_key" in columns(conn, "outbox"), "outbox.dedupe_key missing")
    name, _, _ = unique_single_col_index(conn, "outbox", "dedupe_key")
    require(name, "outbox.dedupe_key is not UNIQUE")
    linked = [
        s for s in trigger_sql(conn, "task_events")
        if re.search(r"INSERT\s+INTO\s+outbox", s, re.I) and "dedupe_key" in s
    ]
    require(linked, "no task_events -> outbox dedupe linkage trigger")
    return "task_events -> outbox linkage via dedupe_key"


def check_shadow_diff_zero(conn):
    ts = tables(conn)
    for t in ("tasks", "task_events", "outbox", "task_observations"):
        require(t in ts, "shadow reconcile needs table %s" % t)
    conn.execute("SAVEPOINT s1_shadow")
    try:
        conn.execute(
            "INSERT INTO tasks(task_id, state, attempts, epoch, updated_at, created_at) "
            "VALUES ('t1','queued',0,0,100,100)"
        )
        conn.execute(
            "INSERT INTO task_events(task_id,kind,from_state,to_state,epoch,dedupe_key,created_at) "
            "VALUES ('t1','created','','queued',0,'task:t1:created:0',100)"
        )
        conn.execute(
            "UPDATE tasks SET state='claimed', claim_token_hash='h1', claim_owner='o1', "
            "claim_expires_at=999, epoch=1, attempts=1, updated_at=101 WHERE task_id='t1'"
        )
        conn.execute(
            "INSERT INTO task_events(task_id,kind,from_state,to_state,epoch,dedupe_key,created_at) "
            "VALUES ('t1','claimed','queued','claimed',1,'task:t1:claimed:1',101)"
        )
        conn.execute(
            "INSERT INTO task_observations(task_id,state,attempts,epoch,observed_at) "
            "VALUES ('t1','claimed',1,1,101)"
        )
        diff = conn.execute("SELECT count(*) FROM task_shadow_diff").fetchone()[0]
        require(diff == 0, "shadow diff rows=%d, expected 0" % diff)
        state_diff = conn.execute(
            "SELECT count(*) FROM tasks t WHERE t.state <> ("
            " SELECT e.to_state FROM task_events e WHERE e.task_id=t.task_id AND e.to_state<>''"
            " ORDER BY e.event_id DESC LIMIT 1)"
        ).fetchone()[0]
        require(state_diff == 0, "tasks.state vs last event to_state diff rows=%d" % state_diff)
        boxed = conn.execute(
            "SELECT count(*) FROM outbox WHERE dedupe_key LIKE 'task:t1:%'"
        ).fetchone()[0]
        require(boxed == 2, "outbox rows for t1=%d, expected 2" % boxed)
        active = conn.execute(
            "SELECT count(*) FROM tasks WHERE state IN ('claimed','running') "
            "AND claim_token_hash<>''"
        ).fetchone()[0]
        require(active == 1, "active claims=%d, expected 1" % active)
    finally:
        conn.execute("ROLLBACK TO s1_shadow")
        conn.execute("RELEASE s1_shadow")
    return "shadow diff=0, state/event/outbox/active-claim agree"


def check_dedup_replay_zero(conn):
    ts = tables(conn)
    for t in ("tasks", "task_events", "outbox"):
        require(t in ts, "dedupe replay needs table %s" % t)
    conn.execute("SAVEPOINT s1_replay")
    try:
        conn.execute(
            "INSERT INTO tasks(task_id, state, attempts, epoch, updated_at, created_at) "
            "VALUES ('t2','queued',0,0,200,200)"
        )
        key = "task:t2:created:0"
        conn.execute(
            "INSERT INTO task_events(task_id,kind,to_state,dedupe_key,created_at) "
            "VALUES ('t2','created','queued',?,200)", (key,)
        )
        events_before = conn.execute("SELECT count(*) FROM task_events").fetchone()[0]
        outbox_before = conn.execute("SELECT count(*) FROM outbox").fetchone()[0]
        replay_rejected = False
        try:
            conn.execute(
                "INSERT INTO task_events(task_id,kind,to_state,dedupe_key,created_at) "
                "VALUES ('t2','created','queued',?,200)", (key,)
            )
        except sqlite3.IntegrityError:
            replay_rejected = True
        require(replay_rejected, "duplicate task_events dedupe_key was accepted")
        conn.execute(
            "INSERT INTO outbox(source,topic,dedupe_key,created_at) VALUES ('task-tracking','task.event',?,200) "
            "ON CONFLICT(dedupe_key) DO NOTHING", (key,)
        )
        events_after = conn.execute("SELECT count(*) FROM task_events").fetchone()[0]
        outbox_after = conn.execute("SELECT count(*) FROM outbox").fetchone()[0]
        require(events_after == events_before, "event replay grew journal %d -> %d"
                % (events_before, events_after))
        require(outbox_after == outbox_before, "outbox replay grew outbox %d -> %d"
                % (outbox_before, outbox_after))
    finally:
        conn.execute("ROLLBACK TO s1_replay")
        conn.execute("RELEASE s1_replay")
    return "duplicate dedupe_key rejected; event/outbox counts unchanged"


CHECKS = [
    ("s1.tasks.single_authority", check_single_authority),
    ("s1.tasks.state_vocabulary", check_state_vocabulary),
    ("s1.task_events.append_only", check_events_append_only),
    ("s1.task_events.dedup", check_events_dedup),
    ("s1.claim.fencing", check_claim_fencing),
    ("s1.attempts.single_counter", check_attempts_single_counter),
    ("s1.outbox.linkage", check_outbox_linkage),
    ("s1.shadow.reconcile_diff_zero", check_shadow_diff_zero),
    ("s1.dedup.replay_zero", check_dedup_replay_zero),
]


def run_checks(conn, label):
    results = []
    for name, fn in CHECKS:
        try:
            detail = fn(conn)
            results.append((name, "PASS", detail))
            print("PASS %s: %s" % (name, detail))
        except CheckFail as exc:
            results.append((name, "FAIL", str(exc)))
            print("FAIL %s: %s" % (name, exc))
        except sqlite3.Error as exc:
            results.append((name, "FAIL", "sqlite: %s" % exc))
            print("FAIL %s: sqlite: %s" % (name, exc))
    passed = sum(1 for _, s, _ in results if s == "PASS")
    failed = sum(1 for _, s, _ in results if s == "FAIL")
    print("SUMMARY[%s] pass=%d fail=%d skip=0 overall=%s"
          % (label, passed, failed, "PASS" if failed == 0 else "FAIL"))
    return passed, failed


def apply_fixture(path):
    conn = sqlite3.connect(":memory:")
    with open(path, "r", encoding="utf-8") as fh:
        conn.executescript(fh.read())
    return conn


def db_copy(path):
    src = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
    fd, dst_path = tempfile.mkstemp(prefix="s1-accept-", suffix=".db")
    os.close(fd)
    dst = sqlite3.connect(dst_path)
    src.backup(dst)
    src.close()
    return dst, dst_path


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", help="real migrated bridge DB (checked on a copy)")
    ap.add_argument("--self-test", action="store_true", help="prove fail-first with fixtures")
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args(argv)

    here = os.path.dirname(os.path.abspath(__file__))
    if args.self_test:
        cur = apply_fixture(os.path.join(here, "fixtures", "current_legacy.sql"))
        tgt = apply_fixture(os.path.join(here, "fixtures", "unified_target.sql"))
        try:
            print("== phase 1: current shape (fail-first expected)")
            _, cur_fail = run_checks(cur, "current")
            print("== phase 2: unified target fixture (green expected)")
            _, tgt_fail = run_checks(tgt, "target")
        finally:
            cur.close()
            tgt.close()
        ok = cur_fail > 0 and tgt_fail == 0
        print("SELF-TEST current_fail=%d target_fail=%d RESULT=%s"
              % (cur_fail, tgt_fail, "PASS" if ok else "FAIL"))
        return 0 if ok else 1

    if not args.db:
        ap.print_help()
        return 2
    if not os.path.exists(args.db):
        print("FAIL db not found: %s" % args.db)
        return 1
    conn, tmp = db_copy(args.db)
    try:
        _, failed = run_checks(conn, "db")
    finally:
        conn.close()
        try:
            os.unlink(tmp)
        except OSError:
            pass
    return 0 if failed == 0 else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
