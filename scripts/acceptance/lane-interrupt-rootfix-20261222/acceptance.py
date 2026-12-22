#!/usr/bin/env python3
"""Lane interrupt root-fix S0 acceptance (fixture-first, fail-first).

The script builds the current ``bridge`` binary, seeds a throwaway unified DB
with sanitized interrupt fixtures, runs the real reconciler CLI, and asserts
the frozen S0 contract:

  1. seven interruption classes are classified by the unified ledger reconciler
  2. stopped lanes have a persisted disposition event (resume / split_race / abandon)
  3. spawn_no_ext is automatically requeued in bridge.db lane_queue
  4. a second concurrent claim for the same lane returns HTTP-equivalent 409
  5. dash exposes reconciled candidate/live/interrupt-rate/disposition-latency

Exit codes: 0 all checks PASS, 1 at least one FAIL, 2 setup/build failure.
This script is intentionally expected to FAIL against the pre-fix code; do not
weaken assertions to make it green.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
FIX = HERE / "fixtures"
ROOT = HERE.parents[2]

EXPECTED_CLASSES = [
    "spawn_no_ext",
    "silent_length",
    "repetition",
    "stall_zombie",
    "lease_migration_terminal",
    "gateway_504_429",
    "oversize",
]
STOPPED_CLASSES = ["silent_length", "repetition", "stall_zombie"]
DISPOSITIONS = {"resume", "split_race", "abandon"}
MIN_OVERSIZE = 10 * 1024 * 1024

CHECKS: list[tuple[str, str, str]] = []


def record(status: str, check_id: str, detail: str) -> None:
    print(f"{status:<5} {check_id:<42} {detail}", flush=True)
    CHECKS.append((status, check_id, detail))


def ok(check_id: str, detail: str) -> None:
    record("PASS", check_id, detail)


def fail(check_id: str, detail: str) -> None:
    record("FAIL", check_id, detail)


def run(cmd: list[str], *, env: dict[str, str] | None = None, timeout: float = 90.0):
    try:
        p = subprocess.run(
            cmd, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True, timeout=timeout,
        )
        return p.returncode, p.stdout, p.stderr
    except FileNotFoundError as exc:
        return 127, "", str(exc)
    except subprocess.TimeoutExpired as exc:
        return 124, exc.stdout or "", f"timeout after {timeout:g}s"


def sql(db: Path, query: str, args: tuple = ()) -> list[tuple]:
    con = sqlite3.connect(str(db))
    try:
        return con.execute(query, args).fetchall()
    finally:
        con.close()


def sql_exec(db: Path, query: str, args: tuple = ()) -> None:
    con = sqlite3.connect(str(db))
    try:
        con.execute(query, args)
        con.commit()
    finally:
        con.close()


def parse_json(text: str):
    text = (text or "").strip()
    if not text:
        return None
    try:
        return json.loads(text)
    except json.JSONDecodeError:
        # CLI may print leading logs; try the last JSON object block.
        for i in range(len(text)):
            if text[i] in "{[":
                try:
                    return json.loads(text[i:])
                except json.JSONDecodeError:
                    continue
        return None


def make_oversize(path: Path, min_bytes: int) -> int:
    line = (
        '{"sessionUpdate":"agent_message_chunk","p":{"sessionUpdate":'
        '"agent_message_chunk","content":{"text":"sanitized oversize padding '
        + ("x" * 900) + '"}}}\n'
    )
    tail = (
        '{"sessionUpdate":"turn_end","p":{"stopReason":"end_turn"}}\n'
    )
    n = (min_bytes // len(line)) + 2
    with path.open("w", encoding="utf-8") as f:
        for _ in range(n):
            f.write(line)
        f.write(tail)
    return path.stat().st_size


def register(bin_path: Path, db: Path, lane: str, state: str, ext: str = "",
             trans: str = "", failure: str = "", last_error: str = "",
             env: dict[str, str] | None = None) -> tuple[int, str, str]:
    cmd = [
        str(bin_path), "lane-ledger", "register", "-db", str(db),
        "-lane-id", lane, "-state", state, "-external-id", ext,
        "-source", "bridge", "-transcript", trans,
        "-failure-class", failure, "-last-error", last_error,
    ]
    return run(cmd, env=env)


def free_port() -> int:
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", default="", help="path to an already-built bridge binary")
    ap.add_argument("--keep-tmp", action="store_true", help="keep the temp fixture directory")
    args = ap.parse_args()

    tmp = Path(tempfile.mkdtemp(prefix="lane-interrupt-s0-"))
    home = tmp / "home"
    state = tmp / "state"
    tr = tmp / "transcripts"
    inbox = tmp / "lane-inbox"
    for d in (home, state, tr, inbox):
        d.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env.update({
        "HOME": str(home),
        "BRIDGE_STATE_DIR": str(state),
        "BRIDGE_LANE_INBOX": str(inbox),
        "CODEG_ACP_TRANSCRIPTS": str(tr),
        "BRIDGE_DB": str(tmp / "bridge.db"),
    })

    # ---- build -----------------------------------------------------------
    bin_path = Path(args.bin) if args.bin else tmp / "bridge"
    if not args.bin:
        print("== build bridge ==", flush=True)
        rc, out, err = run(["go", "build", "-o", str(bin_path), "./cmd/bridge"], env=env, timeout=600)
        if rc != 0:
            print(f"BUILD FAIL rc={rc}\n{out}\n{err}")
            print("SUMMARY pass=0 fail=0 setup_fail=1 rc=2")
            return 2
    if not bin_path.is_file():
        print(f"BUILD FAIL: binary missing: {bin_path}")
        return 2

    db = tmp / "bridge.db"
    try:
        # ---- sanitized fixture files ------------------------------------
        print("== prepare sanitized fixtures ==", flush=True)
        f_silent = tr / "ext-silent.jsonl"
        shutil.copyfile(FIX / "end_turn_tool_zero_text.jsonl", f_silent)
        f_rep = tr / "ext-repetition.jsonl"
        shutil.copyfile(FIX / "repetition_tool_loop.jsonl", f_rep)
        f_zombie = tr / "ext-stall-zombie.jsonl"
        shutil.copyfile(FIX / "static_snapshot.jsonl", f_zombie)
        f_gw = tr / "ext-gateway.jsonl"
        shutil.copyfile(FIX / "turn_end_upstream_interrupted.jsonl", f_gw)
        f_live = tr / "ext-live.jsonl"
        shutil.copyfile(FIX / "live_complete.jsonl", f_live)
        f_over = tr / "ext-oversize.jsonl"
        over_bytes = make_oversize(f_over, MIN_OVERSIZE)
        if over_bytes <= MIN_OVERSIZE:
            fail("fixture.oversize_gt_10mib", f"bytes={over_bytes} needs >{MIN_OVERSIZE}")

        # Lease migration terminal inbox event (sanitized).
        mig_dir = inbox / "lane-lease-migration"
        mig_dir.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(
            FIX / "lease_migration_terminal.event.json",
            mig_dir / "1-blocked-20261222T000000Z.json",
        )

        # ---- register fixture lanes -------------------------------------
        print("== register fixture lanes ==", flush=True)
        specs = [
            ("lane-spawn-no-ext", "dispatching", "", ""),
            ("lane-silent-length", "running", "ext-silent", str(f_silent)),
            ("lane-repetition", "running", "ext-repetition", str(f_rep)),
            ("lane-stall-zombie", "running", "ext-stall-zombie", str(f_zombie)),
            ("lane-lease-migration", "blocked", "ext-lease-migration", ""),
            ("lane-gateway", "running", "ext-gateway", str(f_gw)),
            ("lane-oversize", "running", "ext-oversize", str(f_over)),
            ("lane-live", "running", "ext-live", str(f_live)),
            ("lane-claim", "queued", "", ""),
        ]
        for lane, st, ext, trans in specs:
            rc, out, err = register(
                bin_path, db, lane, st, ext, trans,
                failure="migration_exhausted" if lane == "lane-lease-migration" else "",
                last_error="MIGRATE-EXHAUSTED: no alternative lease (terminal)"
                if lane == "lane-lease-migration" else "",
                env=env,
            )
            if rc != 0:
                fail(f"setup.register.{lane}", f"rc={rc} err={err.strip()[:160]}")

        # Prime heartbeat bytes with one read-only scan pass so subsequent
        # no-growth fixtures stay no-growth (only lane-live is appended later).
        rc, out, err = run([
            str(bin_path), "lane-ledger", "scan", "-db", str(db), "-json",
            "-transcript-root", str(tr), "-inbox-root", str(inbox),
            "-stall-after", "24h", "-no-settle", "-no-eval",
        ], env=env)
        if rc != 0:
            fail("setup.prime_scan", f"rc={rc} err={err.strip()[:160]}")

        now = int(time.time() * 1000)
        old = now - 2 * 60 * 60 * 1000

        # Backdate all fixture rows to deterministic timestamps, then set the
        # per-lane liveness shape. Transcript mtimes are set explicitly.
        sql_exec(db, (
            "UPDATE lanes SET created_at=?, updated_at=?, queued_at=?, dispatched_at=?, "
            "heartbeat_at=?, last_progress_at=?, heartbeat_live=0"
        ), (old, old, old, old, old, old))

        def set_lane(lane: str, *, st: str, ext: str | None = None,
                     trans: str | None = None, mtime: int | None = None,
                     hb_bytes: int | None = None, disp: int | None = None,
                     last_prog: int | None = None, hb_at: int | None = None) -> None:
            sets = ["state=?"]
            vals: list = [st]
            if ext is not None:
                sets.append("external_id=?"); vals.append(ext)
            if trans is not None:
                sets.append("transcript_path=?"); vals.append(trans)
            if mtime is not None:
                sets.append("heartbeat_mtime=?"); vals.append(mtime)
            if hb_bytes is not None:
                sets.append("heartbeat_bytes=?"); vals.append(hb_bytes)
            if disp is not None:
                sets.append("dispatched_at=?"); vals.append(disp)
            if last_prog is not None:
                sets.append("last_progress_at=?"); vals.append(last_prog)
            if hb_at is not None:
                sets.append("heartbeat_at=?"); vals.append(hb_at)
            vals.append(lane)
            sql_exec(db, "UPDATE lanes SET " + ", ".join(sets) + " WHERE lane_id=?", tuple(vals))

        def set_mtime(path: Path, ms: int) -> None:
            t = ms / 1000.0
            os.utime(path, (t, t))

        # spawn_no_ext: no external id, no transcript, dispatched 30m ago.
        set_lane("lane-spawn-no-ext", st="dispatching", ext="", trans="",
                 hb_bytes=0, mtime=0, disp=now - 30 * 60 * 1000,
                 last_prog=now - 30 * 60 * 1000, hb_at=now - 30 * 60 * 1000)

        # silent_length: end_turn after a tool with 0 agent text.
        set_mtime(f_silent, now - 4 * 60 * 1000)
        set_lane("lane-silent-length", st="running", ext="ext-silent", trans=str(f_silent),
                 mtime=now - 4 * 60 * 1000, hb_bytes=f_silent.stat().st_size,
                 last_prog=now - 4 * 60 * 1000, hb_at=now - 4 * 60 * 1000)

        # repetition: same tool call repeated 16 times.
        set_mtime(f_rep, now - 3 * 60 * 1000)
        set_lane("lane-repetition", st="running", ext="ext-repetition", trans=str(f_rep),
                 mtime=now - 3 * 60 * 1000, hb_bytes=f_rep.stat().st_size,
                 last_prog=now - 3 * 60 * 1000, hb_at=now - 3 * 60 * 1000)

        # stall_zombie: two snapshots equal, old mtime beyond zombie threshold.
        set_mtime(f_zombie, now - 2 * 60 * 60 * 1000)
        set_lane("lane-stall-zombie", st="running", ext="ext-stall-zombie", trans=str(f_zombie),
                 mtime=now - 2 * 60 * 60 * 1000, hb_bytes=f_zombie.stat().st_size,
                 last_prog=now - 2 * 60 * 60 * 1000, hb_at=now - 2 * 60 * 60 * 1000)

        # lease_migration_terminal: blocked inbox event above; recent activity.
        set_lane("lane-lease-migration", st="blocked", ext="ext-lease-migration", trans="",
                 hb_bytes=0, mtime=0,
                 last_prog=now - 60 * 1000, hb_at=now - 60 * 1000)

        # gateway_504_429: turn_end rejected upstream_interrupted.
        set_mtime(f_gw, now - 2 * 60 * 1000)
        set_lane("lane-gateway", st="running", ext="ext-gateway", trans=str(f_gw),
                 mtime=now - 2 * 60 * 1000, hb_bytes=f_gw.stat().st_size,
                 last_prog=now - 2 * 60 * 1000, hb_at=now - 2 * 60 * 1000)

        # oversize: >10MiB transcript.
        set_mtime(f_over, now - 60 * 1000)
        set_lane("lane-oversize", st="running", ext="ext-oversize", trans=str(f_over),
                 mtime=now - 60 * 1000, hb_bytes=f_over.stat().st_size,
                 last_prog=now - 60 * 1000, hb_at=now - 60 * 1000)

        # live: same bytes as heartbeat, then append one new agent line.
        base_live = f_live.stat().st_size
        set_mtime(f_live, now - 60 * 1000)
        set_lane("lane-live", st="running", ext="ext-live", trans=str(f_live),
                 mtime=now - 60 * 1000, hb_bytes=base_live,
                 last_prog=now - 60 * 1000, hb_at=now - 60 * 1000)
        with f_live.open("a", encoding="utf-8") as fh:
            fh.write('{"sessionUpdate":"agent_message_chunk","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"live progress"}}}\n')
        set_mtime(f_live, now - 5 * 1000)

        # claim lane: fresh queued lane for double-claim probe.
        set_lane("lane-claim", st="queued", ext="", trans="", hb_bytes=0, mtime=0,
                 disp=0, last_prog=now, hb_at=now)

        # ---- run reconciler ---------------------------------------------
        print("== reconcile-lanes ==", flush=True)
        rec_cmd = [
            str(bin_path), "lane-ledger", "reconcile-lanes", "-db", str(db), "-json",
            "-transcript-root", str(tr), "-inbox-root", str(inbox),
            "-legacy-db", str(tmp / "missing-lane-queue.db"),
            "-stall-after", "5m", "-zombie-after", "30m", "-spawn-after", "10m",
            "-no-settle", "-no-eval",
        ]
        rc, out, err = run(rec_cmd, env=env, timeout=120)
        res = parse_json(out)
        if rc != 0 or not isinstance(res, dict):
            print(f"DEBUG reconcile rc={rc} stdout={out[:500]!r} stderr={err[:500]!r}", flush=True)
            rows = {}
        else:
            rows = {}
            for r in res.get("rows", []):
                if isinstance(r, dict) and r.get("lane_id"):
                    rows[r["lane_id"]] = r

        class_lanes = {
            "spawn_no_ext": "lane-spawn-no-ext",
            "silent_length": "lane-silent-length",
            "repetition": "lane-repetition",
            "stall_zombie": "lane-stall-zombie",
            "lease_migration_terminal": "lane-lease-migration",
            "gateway_504_429": "lane-gateway",
            "oversize": "lane-oversize",
        }
        for cls in EXPECTED_CLASSES:
            lane = class_lanes[cls]
            row = rows.get(lane, {})
            got = row.get("class") if isinstance(row, dict) else None
            if got == cls:
                ok(f"class.{cls}", f"lane={lane} class={got}")
            else:
                fail(f"class.{cls}", f"lane={lane} expected={cls} got={got!r} reason={row.get('reason','') if isinstance(row, dict) else ''}")

        # ---- SLA: disposition events on stopped lanes -------------------
        for cls in STOPPED_CLASSES:
            lane = class_lanes[cls]
            row = rows.get(lane, {})
            action = row.get("disposition") if isinstance(row, dict) else None
            at = row.get("disposition_at_ms") if isinstance(row, dict) else None
            events = []
            try:
                events = sql(
                    db,
                    "SELECT payload_json FROM lane_events WHERE lane_id=? AND kind='disposition'",
                    (lane,),
                )
            except sqlite3.Error as exc:
                events = []
                ev_err = str(exc)
            else:
                ev_err = ""
            payload_action = None
            for (payload,) in events:
                try:
                    p = json.loads(payload or "{}")
                    payload_action = p.get("action") or p.get("disposition") or payload_action
                except Exception:
                    pass
            if action in DISPOSITIONS and isinstance(at, (int, float)) and at > 0 and payload_action == action:
                ok(f"disposition.{cls}", f"lane={lane} action={action} events={len(events)} at={int(at)}")
            else:
                fail(
                    f"disposition.{cls}",
                    f"lane={lane} expected persisted disposition in {sorted(DISPOSITIONS)} "
                    f"row.action={action!r} row.at={at!r} events={len(events)} payload_action={payload_action!r} err={ev_err}",
                )

        # ---- SLA: spawn_no_ext auto requeue -----------------------------
        try:
            q = sql(
                db,
                "SELECT ticket_id, state, attempts FROM lane_queue WHERE lane_id=? AND state='queued'",
                ("lane-spawn-no-ext",),
            )
        except sqlite3.Error as exc:
            q = []
            q_err = str(exc)
        else:
            q_err = ""
        if q:
            ok("requeue.spawn_no_ext", f"lane_queue queued rows={len(q)} first={q[0]}")
        else:
            fail("requeue.spawn_no_ext", f"no queued lane_queue row for lane-spawn-no-ext err={q_err}")

        # ---- SLA: double claim second returns 409 -----------------------
        first_cmd = [
            str(bin_path), "lane-ledger", "claim", "-db", str(db),
            "-lane-id", "lane-claim", "-owner", "owner-A", "-json",
        ]
        rc1, out1, err1 = run(first_cmd, env=env)
        p1 = parse_json(out1)
        if rc1 == 0 and isinstance(p1, dict) and p1.get("http_status") == 200 and (p1.get("claim_token") or p1.get("status") == "claimed"):
            ok("claim.first", f"http_status=200 token_present={bool(p1.get('claim_token'))}")
        else:
            fail("claim.first", f"rc={rc1} expected http_status=200 claimed; out={out1.strip()[:180]!r} err={err1.strip()[:120]!r}")

        second_cmd = [
            str(bin_path), "lane-ledger", "claim", "-db", str(db),
            "-lane-id", "lane-claim", "-owner", "owner-B", "-json",
        ]
        rc2, out2, err2 = run(second_cmd, env=env)
        p2 = parse_json(out2)
        status2 = p2.get("http_status") if isinstance(p2, dict) else None
        if isinstance(p2, dict) and status2 == 409:
            ok("claim.second_409", f"http_status=409 error={p2.get('error') or p2.get('code')}")
        else:
            fail("claim.second_409", f"rc={rc2} expected http_status=409; out={out2.strip()[:180]!r} err={err2.strip()[:120]!r}")

        # ---- dash reconciliation ----------------------------------------
        print("== dash /api/lane-ledger reconciliation ==", flush=True)
        backends = tmp / "backends.json"
        backends.write_text('{"backends":[]}\n', encoding="utf-8")
        port = free_port()
        dash_env = env.copy()
        dash_env["BRIDGE_DASH_INTERVAL"] = "3600"
        dash_cmd = [
            str(bin_path), "dash", "-listen", f"127.0.0.1:{port}",
            "-config", str(backends), "-lane-ledger-db", str(db),
            "-bridge-db", str(db), "-bridge-db-socket", "",
            "-state", "", "-events-file", "", "-tasks", "", "-tasks-n", "0",
            "-queue-state", "", "-exec-queue", "", "-lane-queue", "",
            "-interval", "3600",
        ]
        dash_proc = subprocess.Popen(
            dash_cmd, env=dash_env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        body = None
        last_err = ""
        try:
            deadline = time.time() + 12
            while time.time() < deadline:
                if dash_proc.poll() is not None:
                    o, e = dash_proc.communicate(timeout=2)
                    last_err = f"dash exited rc={dash_proc.returncode} out={o[:160]!r} err={e[:160]!r}"
                    break
                try:
                    with urllib.request.urlopen(f"http://127.0.0.1:{port}/api/lane-ledger", timeout=2) as resp:
                        body = json.loads(resp.read().decode("utf-8"))
                    break
                except Exception as exc:
                    last_err = str(exc)
                    time.sleep(0.25)
        finally:
            if dash_proc.poll() is None:
                dash_proc.terminate()
                try:
                    dash_proc.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    dash_proc.kill()

        if not isinstance(body, dict):
            fail("dash.interrupt_reconciliation", f"GET /api/lane-ledger failed: {last_err}")
        else:
            ir = body.get("interrupt_reconciliation")
            if not isinstance(ir, dict):
                fail("dash.interrupt_reconciliation", f"missing interrupt_reconciliation in snapshot keys={sorted(body.keys())}")
            else:
                db_candidates = 0
                try:
                    db_candidates = sql(
                        db,
                        "SELECT count(*) FROM lanes WHERE state NOT IN ('settled','merged','deployed','abandoned')",
                    )[0][0]
                except sqlite3.Error:
                    pass
                exp_interrupted = len(EXPECTED_CLASSES)
                exp_live = 1
                exp_rate = exp_interrupted / db_candidates if db_candidates else 0.0

                cand_ok = ir.get("candidates") == db_candidates
                record("PASS" if cand_ok else "FAIL", "dash.candidates",
                       f"expected={db_candidates} got={ir.get('candidates')!r}")
                live_ok = ir.get("live") == exp_live
                record("PASS" if live_ok else "FAIL", "dash.live",
                       f"expected={exp_live} got={ir.get('live')!r}")
                int_ok = ir.get("interrupted") == exp_interrupted
                record("PASS" if int_ok else "FAIL", "dash.interrupted",
                       f"expected={exp_interrupted} got={ir.get('interrupted')!r}")
                rate = ir.get("interrupt_rate")
                rate_ok = isinstance(rate, (int, float)) and abs(float(rate) - exp_rate) <= 0.011
                record("PASS" if rate_ok else "FAIL", "dash.interrupt_rate",
                       f"expected~={exp_rate:.4f} got={rate!r}")

                lat = ir.get("disposition_latency_ms")
                lat_ok = (
                    isinstance(lat, dict)
                    and lat.get("count") == exp_interrupted
                    and all(isinstance(lat.get(k), (int, float)) and lat.get(k) >= 0 for k in ("p50", "p95", "max"))
                )
                record("PASS" if lat_ok else "FAIL", "dash.disposition_latency",
                       f"expected count={exp_interrupted} with p50/p95/max>=0 got={lat!r}")
                rec_ok = ir.get("reconciled") is True
                record("PASS" if rec_ok else "FAIL", "dash.reconciled",
                       f"expected=true got={ir.get('reconciled')!r}")

    finally:
        if args.keep_tmp:
            print(f"ARTIFACTS {tmp}")
        else:
            shutil.rmtree(tmp, ignore_errors=True)

    passed = sum(1 for s, _, _ in CHECKS if s == "PASS")
    failed = sum(1 for s, _, _ in CHECKS if s == "FAIL")
    overall = "PASS" if failed == 0 else "FAIL"
    print(f"SUMMARY pass={passed} fail={failed} overall={overall} rc={0 if failed == 0 else 1}")
    return 0 if failed == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
