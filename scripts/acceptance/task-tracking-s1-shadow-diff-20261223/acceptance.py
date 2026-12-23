#!/usr/bin/env python3
"""S1 shadow-diff acceptance (fail-first), one slice only.

The slice is shadow reconciliation of the task authority against executor
observations.  The contract asserted here:

  * `task_plan_export` is the authority projection and the *only* authority
    side of the diff (the PLAN export criteria are the diff criteria).
  * `task_shadow_diff` compares exactly the lifecycle fields
    state/attempts/epoch -- no parallel recomputation, no narrower subset.
  * every latest observation is either a real `tasks` row or an explicit
    `UNKNOWN` row with a declared reason; nothing is silently dropped by an
    inner join.
  * `task_shadow_exit` is a declared, machine-checkable exit: it may report
    can_exit=1 only when diff/UNKNOWN/stale are all zero.
  * the shadow surface never dual-writes the authority tables.

`--self-test` proves red-on-current and green-on-target with fixtures.
`--db` copies a real migrated DB (SQLite backup API) and checks the copy; the
input DB is never written.  `--plan` cross-checks a real PLAN export produced
by the CLI against the authority rows.
"""

import argparse
import os
import re
import sqlite3
import sys
import tempfile

# Lifecycle fields the PLAN export carries and the shadow diff must compare.
PLAN_LIFECYCLE_FIELDS = ("state", "attempts", "epoch")
DIFF_CLASSES = ("MATCH", "DIFF", "STALE", "UNKNOWN")
UNKNOWN_REASONS = ("no_observation", "orphan_observation")
SECRET_RE = re.compile(r"\b[0-9a-fA-F]{64}\b|claim_token|claim_hash")


class CheckFail(Exception):
    pass


class CheckSkip(Exception):
    pass


def quote_ident(name):
    return '"' + name.replace('"', '""') + '"'


def objects(conn, kind):
    return {
        r[0]
        for r in conn.execute(
            "SELECT name FROM sqlite_master WHERE type=? AND name NOT LIKE 'sqlite_%'",
            (kind,),
        )
    }


def tables(conn):
    return objects(conn, "table")


def views(conn):
    return objects(conn, "view")


def columns(conn, obj):
    return {r[1] for r in conn.execute("PRAGMA table_info(%s)" % quote_ident(obj))}


def object_sql(conn, name):
    row = conn.execute(
        "SELECT sql FROM sqlite_master WHERE name=?", (name,)
    ).fetchone()
    return (row[0] or "") if row else ""


def triggers(conn, table):
    return [
        r[0] or ""
        for r in conn.execute(
            "SELECT sql FROM sqlite_master WHERE type='trigger' AND tbl_name=?",
            (table,),
        )
    ]


def scalar(conn, sql, args=()):
    row = conn.execute(sql, args).fetchone()
    return row[0] if row else None


def require(cond, detail):
    if not cond:
        raise CheckFail(detail)


def require_shadow_surface(conn):
    ts, vs = tables(conn), views(conn)
    missing = []
    for t in ("tasks", "task_observations"):
        if t not in ts:
            missing.append("table " + t)
    for v in ("task_plan_export", "task_shadow_diff", "task_shadow_exit"):
        if v not in vs:
            missing.append("view " + v)
    if missing:
        raise CheckFail(
            "UNKNOWN: missing shadow surface (%s); diff/exit cannot be computed "
            "and is not inferred as zero" % ", ".join(missing)
        )


def compared_fields(conn):
    cols = columns(conn, "task_shadow_diff")
    paired = {
        c[len("observed_"):]
        for c in cols
        if c.startswith("observed_") and "authority_" + c[len("observed_"):] in cols
    }
    return paired


# --- checks ---------------------------------------------------------------

def check_plan_projection(conn):
    require("task_plan_export" in views(conn), "UNKNOWN: task_plan_export view missing")
    cols = columns(conn, "task_plan_export")
    missing = sorted(set(PLAN_LIFECYCLE_FIELDS) - cols)
    require(not missing, "task_plan_export missing lifecycle fields: %s" % missing)
    require("task_id" in cols, "task_plan_export missing task_id")
    total = scalar(conn, "SELECT COUNT(*) FROM tasks")
    plan = scalar(conn, "SELECT COUNT(*) FROM task_plan_export")
    require(plan == total, "plan rows=%d, tasks rows=%d (authority rows dropped)" % (plan, total))
    dup = scalar(
        conn,
        "SELECT COUNT(*) FROM (SELECT task_id FROM task_plan_export GROUP BY task_id HAVING COUNT(*) <> 1)",
    )
    require(dup == 0, "%d task_id(s) exported more than once" % dup)
    bad = scalar(
        conn,
        "SELECT COUNT(*) FROM tasks t JOIN task_plan_export p ON p.task_id=t.task_id "
        "WHERE p.state IS NOT t.state OR p.attempts IS NOT t.attempts OR p.epoch IS NOT t.epoch",
    )
    require(bad == 0, "%d plan row(s) disagree with authority state/attempts/epoch" % bad)
    if "done" in cols:
        bad_done = scalar(
            conn,
            "SELECT COUNT(*) FROM task_plan_export WHERE (done=1) <> (state='done')",
        )
        require(bad_done == 0, "%d plan row(s) have a checkbox that disagrees with state" % bad_done)
    return "plan export projects every authority row once with state/attempts/epoch"


def check_diff_criteria(conn):
    require("task_shadow_diff" in views(conn), "UNKNOWN: task_shadow_diff view missing")
    cols = columns(conn, "task_shadow_diff")
    require("row_class" in cols and "reason" in cols,
            "task_shadow_diff missing row_class/reason (unknown rows cannot be explicit)")
    got = compared_fields(conn)
    want = set(PLAN_LIFECYCLE_FIELDS)
    require(
        got == want,
        "diff compares %s; PLAN export criteria are exactly %s"
        % (sorted(got), sorted(want)),
    )
    bad = scalar(
        conn,
        "SELECT COUNT(*) FROM task_shadow_diff d JOIN task_plan_export p ON p.task_id=d.task_id "
        "WHERE d.authority_state IS NOT p.state OR d.authority_attempts IS NOT p.attempts "
        "OR d.authority_epoch IS NOT p.epoch",
    )
    require(bad == 0, "%d diff row(s) recompute authority instead of reading the PLAN projection" % bad)
    return "diff criteria == PLAN export lifecycle fields %s, authority side read from plan" % sorted(want)


def check_real_or_unknown(conn):
    require("task_shadow_diff" in views(conn), "UNKNOWN: task_shadow_diff view missing")
    require("task_observation_latest" in views(conn),
            "UNKNOWN: task_observation_latest view missing; observation coverage cannot be proven")
    missing = scalar(
        conn,
        "SELECT COUNT(*) FROM tasks t WHERE NOT EXISTS "
        "(SELECT 1 FROM task_shadow_diff d WHERE d.task_id=t.task_id)",
    )
    require(missing == 0, "%d authority task(s) absent from diff (silently dropped)" % missing)
    dup = scalar(
        conn,
        "SELECT COUNT(*) FROM (SELECT task_id FROM task_shadow_diff GROUP BY task_id HAVING COUNT(*) > 1)",
    )
    require(dup == 0, "%d task_id(s) appear more than once in diff" % dup)
    dropped_obs = scalar(
        conn,
        "SELECT COUNT(*) FROM task_observation_latest o WHERE NOT EXISTS "
        "(SELECT 1 FROM task_shadow_diff d WHERE d.task_id=o.task_id)",
    )
    require(dropped_obs == 0, "%d latest observation(s) absent from diff (inner-join drop)" % dropped_obs)
    bad_unknown = scalar(
        conn,
        "SELECT COUNT(*) FROM task_shadow_diff WHERE row_class='UNKNOWN' AND reason NOT IN (%s)"
        % ",".join("?" * len(UNKNOWN_REASONS)),
        UNKNOWN_REASONS,
    )
    require(bad_unknown == 0, "%d UNKNOWN row(s) without a declared reason" % bad_unknown)
    fake_real = scalar(
        conn,
        "SELECT COUNT(*) FROM task_shadow_diff d WHERE d.row_class <> 'UNKNOWN' "
        "AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.task_id=d.task_id)",
    )
    require(fake_real == 0, "%d non-UNKNOWN row(s) do not map to a real task" % fake_real)
    bad_match = scalar(
        conn,
        "SELECT COUNT(*) FROM task_shadow_diff WHERE row_class='MATCH' AND "
        "(observed_state IS NOT authority_state OR observed_attempts IS NOT authority_attempts "
        "OR observed_epoch IS NOT authority_epoch)",
    )
    require(bad_match == 0, "%d MATCH row(s) still disagree" % bad_match)
    bad_class = scalar(
        conn,
        "SELECT COUNT(*) FROM task_shadow_diff WHERE row_class NOT IN (%s)"
        % ",".join("?" * len(DIFF_CLASSES)),
        DIFF_CLASSES,
    )
    require(bad_class == 0, "%d row(s) have an undeclared row_class" % bad_class)
    return "every observation is a real task or explicit UNKNOWN; no drops, no fake rows"


def check_exit_declared(conn):
    require("task_shadow_exit" in views(conn), "UNKNOWN: task_shadow_exit view missing (shadow has no exit)")
    cols = columns(conn, "task_shadow_exit")
    require({"can_exit", "reason"} <= cols, "task_shadow_exit missing can_exit/reason")
    row = conn.execute("SELECT can_exit, reason FROM task_shadow_exit").fetchone()
    require(row is not None, "task_shadow_exit returned no row")
    can_exit, reason = row
    require(can_exit == 0, "shadow exits with blockers present (can_exit=%r reason=%r)" % (can_exit, reason))
    for cls in ("DIFF", "UNKNOWN", "STALE"):
        require(cls in (reason or ""), "exit reason %r does not name blocker %s" % (reason, cls))
    conn.execute("SAVEPOINT s1_shadow_exit")
    try:
        conn.execute("DELETE FROM task_observations")
        conn.execute(
            "INSERT INTO task_observations(task_id,state,attempts,epoch,observed_at) "
            "SELECT task_id,state,attempts,epoch,updated_at FROM tasks"
        )
        clean = conn.execute("SELECT can_exit, reason FROM task_shadow_exit").fetchone()
        require(clean[0] == 1, "shadow does not exit when diff/unknown/stale are zero: %r" % (clean,))
        require((clean[1] or "") == "", "clean exit still reports a reason: %r" % (clean[1],))
        conn.execute("UPDATE task_observations SET observed_at=0 WHERE task_id=(SELECT task_id FROM tasks ORDER BY task_id LIMIT 1)")
        stale = conn.execute("SELECT can_exit, reason FROM task_shadow_exit").fetchone()
        require(stale[0] == 0 and "STALE" in (stale[1] or ""),
                "stale observation does not block exit: %r" % (stale,))
    finally:
        conn.execute("ROLLBACK TO s1_shadow_exit")
        conn.execute("RELEASE s1_shadow_exit")
    after = conn.execute("SELECT can_exit FROM task_shadow_exit").fetchone()[0]
    require(after == 0, "exit state leaked out of the savepoint")
    return "exit declared: blocked on DIFF/UNKNOWN/STALE, can_exit=1 only when all zero"


def check_no_dual_write(conn):
    ts, vs = tables(conn), views(conn)
    require("task_observations" in ts, "UNKNOWN: task_observations table missing")
    for v in ("task_plan_export", "task_shadow_diff", "task_shadow_exit"):
        if v in vs:
            require(v not in ts, "%s is both a table and a view (second writer)" % v)
    for table in ("tasks", "task_observations"):
        for sql in triggers(conn, table):
            low = sql.lower()
            writes = re.search(r"\b(insert\s+into|update|delete\s+from)\s+(tasks|task_observations)\b", low)
            if writes:
                raise CheckFail(
                    "%s trigger writes %s (dual write): %s"
                    % (table, writes.group(2), " ".join(sql.split())[:160])
                )
    return "shadow is read-only over authority; no cross-table trigger writes"


CHECKS = [
    ("s1.shadow.plan_projection", check_plan_projection),
    ("s1.shadow.diff_criteria", check_diff_criteria),
    ("s1.shadow.real_or_unknown", check_real_or_unknown),
    ("s1.shadow.exit_declared", check_exit_declared),
    ("s1.shadow.no_dual_write", check_no_dual_write),
]


def check_plan_export(conn, plan_path):
    if not plan_path:
        raise CheckSkip("no --plan file (UNKNOWN, not inferred)")
    if not os.path.exists(plan_path):
        raise CheckFail("plan file not found: %s" % plan_path)
    with open(plan_path, "r", encoding="utf-8") as fh:
        text = fh.read()
    leak = SECRET_RE.search(text)
    if leak:
        raise CheckFail("PLAN export leaks a secret-looking value: %r" % leak.group(0)[:12])
    line_re = re.compile(
        r"^-\s+\[([ xX])\]\s+.*?state=([A-Za-z_]+)\s+task_id=(\S+)\s+epoch=(\d+)", re.M
    )
    lines = line_re.findall(text)
    require(lines, "no PLAN checklist lines parsed (format changed?)")
    tasks = {r[0]: (r[1], r[2]) for r in conn.execute("SELECT task_id, state, epoch FROM tasks")}
    for box, state, task_id, epoch in lines:
        require(task_id in tasks, "PLAN line for %s is not a real task row (UNKNOWN task)" % task_id)
        a_state, a_epoch = tasks[task_id]
        require(state == a_state, "PLAN state=%s for %s, authority=%s" % (state, task_id, a_state))
        require(int(epoch) == int(a_epoch), "PLAN epoch=%s for %s, authority=%s" % (epoch, task_id, a_epoch))
        if "done" in columns(conn, "tasks"):
            require((box.lower() == "x") == (a_state == "done"),
                    "PLAN checkbox %r disagrees with state=%s for %s" % (box, a_state, task_id))
    return "%d PLAN line(s) map to real rows with matching state/epoch, no secrets" % len(lines)


# --- runners --------------------------------------------------------------

def run_checks(conn, label, plan_path=None):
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
    try:
        detail = check_plan_export(conn, plan_path)
        results.append(("s1.shadow.plan_export_real", "PASS", detail))
        print("PASS s1.shadow.plan_export_real: %s" % detail)
    except CheckSkip as exc:
        results.append(("s1.shadow.plan_export_real", "SKIP", str(exc)))
        print("SKIP s1.shadow.plan_export_real: %s" % exc)
    except CheckFail as exc:
        results.append(("s1.shadow.plan_export_real", "FAIL", str(exc)))
        print("FAIL s1.shadow.plan_export_real: %s" % exc)
    passed = sum(1 for _, s, _ in results if s == "PASS")
    failed = sum(1 for _, s, _ in results if s == "FAIL")
    skipped = sum(1 for _, s, _ in results if s == "SKIP")
    print("SUMMARY[%s] pass=%d fail=%d skip=%d overall=%s"
          % (label, passed, failed, skipped, "PASS" if failed == 0 else "FAIL"))
    return failed


def apply_fixture(path):
    conn = sqlite3.connect(":memory:")
    with open(path, "r", encoding="utf-8") as fh:
        conn.executescript(fh.read())
    return conn


def db_copy(path):
    src = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
    fd, dst_path = tempfile.mkstemp(prefix="s1-shadow-accept-", suffix=".db")
    os.close(fd)
    dst = sqlite3.connect(dst_path)
    src.backup(dst)
    src.close()
    return dst, dst_path


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", help="real migrated bridge DB (checked on a copy, read-only)")
    ap.add_argument("--plan", help="real PLAN export markdown to cross-check")
    ap.add_argument("--self-test", action="store_true", help="prove fail-first with fixtures")
    args = ap.parse_args(argv)

    here = os.path.dirname(os.path.abspath(__file__))
    if args.self_test:
        cur = apply_fixture(os.path.join(here, "fixtures", "current_legacy.sql"))
        tgt = apply_fixture(os.path.join(here, "fixtures", "shadow_target.sql"))
        try:
            print("== phase 1: current shape (fail-first expected)")
            cur_fail = run_checks(cur, "current")
            print("== phase 2: shadow target fixture (green expected)")
            tgt_fail = run_checks(
                tgt, "target", os.path.join(here, "fixtures", "target_plan.md")
            )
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
        failed = run_checks(conn, "db", args.plan)
    finally:
        conn.close()
        try:
            os.unlink(tmp)
        except OSError:
            pass
    return 0 if failed == 0 else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
