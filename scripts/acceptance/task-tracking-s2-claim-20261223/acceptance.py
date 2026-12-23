#!/usr/bin/env python3
"""S2 task-tracking admission/claim acceptance (fail-first).

One slice: ready-set filter -> score -> composition (cred > infrastructure >
project, infrastructure >= half) -> claim CAS + fencing token, shadow mode
records only the decision log, and a shadow-vs-manual-dispatch diff.

The script drives the real `bridge tasks db` CLI against a disposable SQLite
database. It never writes a production database. In the pre-implementation
shape every admission check is RED (missing table/CLI), not silently skipped.
"""
from __future__ import annotations

import argparse
import json
import os
import random
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time

PASS = FAIL = SKIP = 0
LINES: list[str] = []


def record(name: str, ok: bool, detail: str = "", skip: bool = False) -> bool:
    global PASS, FAIL, SKIP
    if skip:
        SKIP += 1
        LINES.append(f"SKIP {name}: {detail}")
    elif ok:
        PASS += 1
        LINES.append(f"PASS {name}: {detail}")
    else:
        FAIL += 1
        LINES.append(f"FAIL {name}: {detail}")
    return ok


def run(argv: list[str], timeout: int = 60) -> subprocess.CompletedProcess:
    return subprocess.run(argv, text=True, capture_output=True, timeout=timeout)


def short(p: subprocess.CompletedProcess, n: int = 300) -> str:
    text = (p.stderr or p.stdout or "").strip().replace("\n", " | ")
    return text[:n]


def load_json(p: subprocess.CompletedProcess):
    try:
        return json.loads(p.stdout)
    except Exception:
        return None


class Fixture:
    def __init__(self, binary: str, db: str):
        self.binary = binary
        self.db = db

    def cli(self, *args: str) -> subprocess.CompletedProcess:
        return run([self.binary, "tasks", "db", *args, "-db", self.db])

    def create(self, task_id: str, **flags: object) -> subprocess.CompletedProcess:
        argv = ["create", task_id, "-title", task_id]
        for k, v in flags.items():
            key = "-" + k.replace("_", "-")
            if isinstance(v, bool):
                argv.append(f"{key}={str(v).lower()}")
            else:
                argv.extend([key, str(v)])
        return self.cli(*argv)

    def admit(self, mode: str, key: str, limit: int = 4, owner: str = "acceptance") -> subprocess.CompletedProcess:
        return self.cli("admit", "-mode", mode, "-key", key, "-limit", str(limit), "-owner", owner, "-json")


def task_row(db: str, task_id: str):
    con = sqlite3.connect(db)
    try:
        return con.execute(
            "SELECT task_id,state,epoch,claim_token_hash,claim_owner,claim_expires_at,executor_role,metadata_json FROM tasks WHERE task_id=?",
            (task_id,),
        ).fetchone()
    finally:
        con.close()


def scalar(db: str, sql: str, args: tuple = ()):
    con = sqlite3.connect(db)
    try:
        row = con.execute(sql, args).fetchone()
        return row[0] if row else None
    finally:
        con.close()


def decision_claimed_tasks(round_obj: dict) -> list[str]:
    dec = round_obj.get("decision") or {}
    return [d.get("task_id", "") for d in dec.get("selected", []) if d.get("claimed")]


def seed_main(fx: Fixture) -> bool:
    ok = True
    now = int(time.time() * 1000)
    specs = [
        ("dep-done", dict(state="done")),
        ("t-cred-1", dict(category="cred", priority=10)),
        ("t-cred-2", dict(category="cred", priority=9)),
        ("t-infra-1", dict(category="infrastructure", priority=5)),
        ("t-infra-2", dict(category="infrastructure", priority=4)),
        ("t-infra-3", dict(category="infrastructure", priority=3)),
        ("t-infra-4", dict(category="infrastructure", priority=2)),
        ("t-proj-1", dict(category="project", priority=100)),
        ("t-blocked", dict(category="cred", priority=50, blocked=True)),
        ("t-future", dict(category="cred", priority=50, ready_at=now + 3600_000)),
        ("t-dep", dict(category="cred", priority=50, depends_on="dep-missing")),
        ("t-dep-ok", dict(category="cred", priority=1, depends_on="dep-done")),
    ]
    for task_id, flags in specs:
        p = fx.create(task_id, **flags)
        if p.returncode != 0:
            ok = record(f"seed.{task_id}", False, short(p)) and ok
    p = fx.create("t-bg", category="cred", priority=99)
    if p.returncode == 0:
        p = fx.cli("demote", "t-bg", "background", "-reason", "acceptance")
    if p.returncode != 0:
        ok = record("seed.t-bg", False, short(p)) and ok
    return ok


def check_schema(db: str) -> None:
    con = sqlite3.connect(db)
    try:
        tables = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        triggers = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='trigger'")}
        indexes = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='index'")}
        head = con.execute("SELECT COUNT(*) FROM task_admission_head WHERE id=1").fetchone()[0] if "task_admission_head" in tables else -1
    except sqlite3.DatabaseError as e:
        record("s2.schema.rounds", False, f"schema read: {e}")
        return
    finally:
        con.close()
    record("s2.schema.rounds", "task_admission_rounds" in tables, "task_admission_rounds present")
    record("s2.schema.head", head == 1, f"task_admission_head singleton rows={head}")
    record("s2.schema.append_only", {"task_admission_rounds_no_update", "task_admission_rounds_no_delete"} <= triggers,
           f"triggers={sorted(triggers)}")
    record("s2.schema.key_unique", "idx_task_admission_round_key" in indexes, f"indexes={sorted(indexes)}")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", required=True)
    ap.add_argument("--db", default="")
    ap.add_argument("--kill-rounds", type=int, default=8)
    ap.add_argument("--seed", type=int, default=20261223)
    args = ap.parse_args()
    random.seed(args.seed)
    binary = os.path.abspath(args.bin)
    tmp = tempfile.mkdtemp(prefix="task-s2-accept-")
    try:
        db = args.db or os.path.join(tmp, "bridge.db")
        if not args.db:
            p = run([binary, "db", "migrate", "-db", db, "-json"])
            if p.returncode != 0:
                record("s2.db.migrate", False, short(p))
                return 2
            record("s2.db.migrate", True, "real CLI migrate rc=0")
        fx = Fixture(binary, db)
        check_schema(db)
        seed_main(fx)

        # --- shadow: filter + score + composition, no authority mutation ---
        p = fx.admit("shadow", "shadow-main", limit=4)
        rnd = load_json(p)
        record("s2.shadow.cli", p.returncode == 0 and isinstance(rnd, dict), f"rc={p.returncode} {short(p)}")
        if isinstance(rnd, dict):
            selected = [d.get("task_id") for d in (rnd.get("decision") or {}).get("selected", [])]
            cats = [d.get("category") for d in (rnd.get("decision") or {}).get("selected", [])]
            rank = {"cred": 0, "infrastructure": 1, "project": 2}
            infra = sum(1 for c in cats if c == "infrastructure")
            record("s2.shadow.composition_size", len(selected) == 4, f"selected={selected}")
            record("s2.shadow.infra_half", len(selected) > 0 and infra >= (len(selected) + 1) // 2,
                   f"infra={infra} selected={len(selected)}")
            record("s2.shadow.category_order", cats == sorted(cats, key=lambda c: rank.get(c, 9)), f"categories={cats}")
            record("s2.shadow.filter_blocked", "t-blocked" not in selected, f"selected={selected}")
            record("s2.shadow.filter_future", "t-future" not in selected, f"selected={selected}")
            record("s2.shadow.filter_missing_dep", "t-dep" not in selected, f"selected={selected}")
            record("s2.shadow.filter_demoted", "t-bg" not in selected, f"selected={selected}")
            ready_ids = (rnd.get("decision") or {}).get("ready", [])
            record("s2.shadow.filter_dep_done", "t-dep-ok" in ready_ids and "t-dep" not in ready_ids,
                   f"ready={ready_ids}")
            row = task_row(db, selected[0]) if selected else None
            record("s2.shadow.no_claim", bool(row) and row[1] == "queued" and row[3] == "" and row[4] == "",
                   f"row={row[:5] if row else None}")
            record("s2.shadow.epoch_not_burned", bool(row) and row[2] == 0, f"epoch={row[2] if row else None}")
            p2 = fx.admit("shadow", "shadow-main", limit=4)
            rnd2 = load_json(p2)
            record("s2.shadow.idempotent_key", isinstance(rnd2, dict) and rnd2.get("round_id") == rnd.get("round_id"),
                   f"first={rnd.get('round_id')} second={rnd2.get('round_id') if isinstance(rnd2, dict) else None}")

        # --- claim CAS + fencing token ---
        p = fx.admit("claim", "claim-main", limit=4, owner="admission-accept")
        crnd = load_json(p)
        record("s2.claim.cli", p.returncode == 0 and isinstance(crnd, dict), f"rc={p.returncode} {short(p)}")
        claimed = decision_claimed_tasks(crnd) if isinstance(crnd, dict) else []
        record("s2.claim.some", len(claimed) >= 1, f"claimed={claimed}")
        fences_ok = True
        for tid in claimed:
            row = task_row(db, tid)
            fences_ok = fences_ok and bool(row) and row[1] == "claimed" and row[2] >= 1 and row[3] != "" and row[4] == "admission-accept"
        record("s2.claim.fenced_rows", len(claimed) >= 1 and fences_ok, f"claimed={claimed}")
        p2 = fx.admit("claim", "claim-main", limit=4, owner="admission-accept")
        crnd2 = load_json(p2)
        record("s2.claim.idempotent_key", isinstance(crnd2, dict) and crnd2.get("round_id") == crnd.get("round_id"),
               f"first={crnd.get('round_id') if isinstance(crnd, dict) else None} second={crnd2.get('round_id') if isinstance(crnd2, dict) else None}")
        ev = scalar(db, "SELECT COUNT(*) FROM task_events WHERE source='task-admission' AND kind='claimed'")
        record("s2.claim.events_once", len(claimed) >= 1 and ev == len(claimed), f"claimed_events={ev} decisions={len(claimed)}")

        # --- concurrent claim competition: exactly one winner ---
        race_db = os.path.join(tmp, "race.db")
        p = run([binary, "db", "migrate", "-db", race_db, "-json"])
        record("s2.race.migrate", p.returncode == 0, f"rc={p.returncode} {short(p)}")
        rfx = Fixture(binary, race_db)
        p = rfx.create("race-task", category="project", priority=1)
        record("s2.race.seed", p.returncode == 0, short(p))
        procs = []
        for i in range(8):
            procs.append(subprocess.Popen(
                [binary, "tasks", "db", "admit", "-mode", "claim", "-key", f"race-{i}", "-limit", "1",
                 "-owner", f"race-owner-{i}", "-db", race_db, "-json"],
                text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE))
        outs = []
        for pr in procs:
            out, err = pr.communicate(timeout=60)
            try:
                outs.append((pr.returncode, json.loads(out)))
            except Exception:
                outs.append((pr.returncode, None))
        winners = [o for rc, o in outs if rc == 0 and isinstance(o, dict) and o.get("claimed_n", 0) == 1]
        record("s2.race.single_winner", len(winners) == 1, f"winners={len(winners)} rcs={[rc for rc, _ in outs]}")
        row = task_row(race_db, "race-task")
        record("s2.race.one_claim", bool(row) and row[1] == "claimed" and row[2] == 1 and row[3] != "",
               f"row={row[:5] if row else None}")
        owners = scalar(race_db, "SELECT COUNT(DISTINCT claim_owner) FROM tasks WHERE task_id='race-task'")
        record("s2.race.one_owner", owners == 1, f"distinct_owners={owners}")
        ev = scalar(race_db, "SELECT COUNT(*) FROM task_events WHERE task_id='race-task' AND kind='claimed'")
        record("s2.race.one_event", ev == 1, f"claimed_events={ev}")
        try:
            con = sqlite3.connect(race_db)
            try:
                rounds = [json.loads(r[0]) for r in con.execute("SELECT decision_json FROM task_admission_rounds")]
            finally:
                con.close()
        except sqlite3.DatabaseError as e:
            rounds = []
            record("s2.race.decision_log", False, str(e))
        per_task: dict[str, int] = {}
        for r in rounds:
            for tid in decision_claimed_tasks(r):
                per_task[tid] = per_task.get(tid, 0) + 1
        double_dispatch = sum(max(0, n - 1) for n in per_task.values())
        record("s2.race.double_dispatch_zero", double_dispatch == 0, f"per_task={per_task}")
        p = run([binary, "tasks", "db", "admit-replay", "-db", race_db, "-json"])
        rrep = load_json(p)
        record("s2.race.replay_ok", p.returncode == 0 and isinstance(rrep, dict) and rrep.get("ok") is True,
               f"rc={p.returncode} {short(p)}")

        # --- kill -9 injection: one round per key, claim and decision together ---
        kill_db = os.path.join(tmp, "kill.db")
        p = run([binary, "db", "migrate", "-db", kill_db, "-json"])
        record("s2.kill.migrate", p.returncode == 0, f"rc={p.returncode} {short(p)}")
        kfx = Fixture(binary, kill_db)
        for i in range(6):
            kfx.create(f"kill-task-{i}", category="infrastructure" if i % 2 else "cred", priority=i)
        for mode, key, owner in (("shadow", "kill-shadow", "kill-shadow"), ("claim", "kill-claim", "kill-claim-owner")):
            for _ in range(args.kill_rounds):
                pr = subprocess.Popen(
                    [binary, "tasks", "db", "admit", "-mode", mode, "-key", key, "-limit", "3",
                     "-owner", owner, "-db", kill_db, "-json"],
                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                time.sleep(random.uniform(0.0, 0.03))
                if pr.poll() is None:
                    pr.kill()  # SIGKILL
                pr.wait()
            p = kfx.admit(mode, key, limit=3, owner=owner)
            record(f"s2.kill.{mode}.final_rc", p.returncode == 0, f"rc={p.returncode} {short(p)}")
            try:
                n = scalar(kill_db, "SELECT COUNT(*) FROM task_admission_rounds WHERE round_key=?", (key,))
            except sqlite3.DatabaseError as e:
                n = -1
                record(f"s2.kill.{mode}.table", False, str(e))
            record(f"s2.kill.{mode}.one_round", n == 1, f"rounds_for_key={n}")
            if mode == "claim":
                krnd = load_json(p)
                dec = decision_claimed_tasks(krnd) if isinstance(krnd, dict) else []
                db_claimed = scalar(kill_db, "SELECT COUNT(DISTINCT task_id) FROM tasks WHERE claim_owner=?", (owner,))
                record("s2.kill.claim.no_loss", isinstance(krnd, dict) and len(dec) >= 1 and len(dec) == db_claimed,
                       f"decision_claimed={len(dec)} db_claimed={db_claimed}")
                dup = scalar(kill_db,
                             "SELECT COUNT(*) FROM (SELECT task_id,COUNT(*) c FROM task_events WHERE kind='claimed' GROUP BY task_id HAVING c>1)")
                record("s2.kill.claim.no_dup", dup == 0, f"tasks_with_duplicate_claim_events={dup}")
        p = kfx.cli("admit-replay", "-json")
        krep = load_json(p)
        record("s2.kill.replay_ok", p.returncode == 0 and isinstance(krep, dict) and krep.get("ok") is True,
               f"rc={p.returncode} {short(p)}")

        # --- decision log replay + tamper detection ---
        p = fx.cli("admit-replay", "-json")
        rep = load_json(p)
        record("s2.replay.ok", p.returncode == 0 and isinstance(rep, dict) and rep.get("ok") is True,
               f"rc={p.returncode} {short(p)}")
        if isinstance(rep, dict):
            record("s2.replay.rounds", rep.get("rounds", 0) >= 2, f"rounds={rep.get('rounds')}")

        tampered = os.path.join(tmp, "tampered.db")
        tamper_ok = True
        src = sqlite3.connect(db)
        dst = sqlite3.connect(tampered)
        try:
            src.backup(dst)
            dst.executescript(
                "DROP TRIGGER IF EXISTS task_admission_rounds_no_update;"
                "UPDATE task_admission_rounds SET decision_json='{\"tampered\":true}' "
                "WHERE round_id=(SELECT MIN(round_id) FROM task_admission_rounds);"
            )
            dst.commit()
        except sqlite3.DatabaseError as e:
            tamper_ok = False
            record("s2.replay.tamper_fixture", False, str(e))
        finally:
            src.close()
            dst.close()
        p = run([binary, "tasks", "db", "admit-replay", "-db", tampered, "-json"])
        trep = load_json(p)
        record("s2.replay.tamper_detected",
               tamper_ok and p.returncode == 1 and isinstance(trep, dict) and trep.get("ok") is False and trep.get("errors"),
               f"rc={p.returncode} errors={(trep or {}).get('errors')}")

        # --- shadow vs keeper manual dispatch diff ---
        # A shadow-only round predicts a task; the keeper then claims it by
        # hand. That overlap is the agreement signal. A second manual claim of
        # a task no admission round picked is the manual-only signal.
        p = fx.admit("shadow", "shadow-diff", limit=1)
        srnd = load_json(p)
        predicted = ((srnd or {}).get("decision") or {}).get("selected", [])
        target = predicted[0].get("task_id", "") if predicted else ""
        record("s2.diff.shadow_prediction", bool(target), f"predicted={target}")
        p = fx.cli("claim", target, "-owner", "keeper-manual", "-ttl", "30m")
        record("s2.diff.manual_claim_predicted", p.returncode == 0, f"rc={p.returncode} {short(p)}")
        p = fx.cli("claim", "t-proj-1", "-owner", "keeper-manual", "-ttl", "30m")
        record("s2.diff.manual_claim_other", p.returncode == 0, f"rc={p.returncode} {short(p)}")
        p = fx.cli("admit-diff", "-since", "0", "-json")
        diff = load_json(p)
        record("s2.diff.cli", p.returncode == 0 and isinstance(diff, dict), f"rc={p.returncode} {short(p)}")
        if isinstance(diff, dict):
            record("s2.diff.manual_only", "t-proj-1" in (diff.get("manual_only") or []),
                   f"manual_only={diff.get('manual_only')}")
            record("s2.diff.agreement", bool(target) and target in (diff.get("agree") or []),
                   f"agree={diff.get('agree')} target={target}")
    finally:
        for line in LINES:
            print(line)
        print(f"SUMMARY pass={PASS} fail={FAIL} skip={SKIP} overall={'PASS' if FAIL == 0 else 'FAIL'}")
        if not args.db:
            shutil.rmtree(tmp, ignore_errors=True)
    return 0 if FAIL == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
