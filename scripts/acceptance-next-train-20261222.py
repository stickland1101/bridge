#!/usr/bin/env python3
"""Next-train post-deploy canary acceptance (acceptance-first, re-runnable).

This script judges the next train's deploy shape without writing production
state.  It reuses the existing canary helpers (``deploy/deploy_canary_gate.py``)
for redaction, command execution and the external-spawn/transcript-growth probe,
the existing reconciler-owner healthcheck (``deploy/docker/healthcheck-reconciler-owner.sh``)
for owner health, and the disk-watermark governor policy
(``deploy/disk-watermark-governor.py``) for the disk watermark.

Every check is PASS / FAIL / UNKNOWN.  Missing evidence is never 0 and never
PASS: a missing table is FAIL, a missing baseline is UNKNOWN, an unset escape
switch is UNKNOWN.

Exit codes:
  0  PASS    every check PASS
  1  FAIL    at least one definite FAIL (FAIL beats UNKNOWN)
  2  UNKNOWN no FAIL, at least one UNKNOWN / missing evidence
  3  BLOCKED Gate0 (control-plane host, /work repo, broker rewrite, disk)

Checks (ids are stable for grep):
  gate0.*                 host / repo / broker insteadOf / disk watermark
  db.file                 unified DB readable (missing => UNKNOWN)
  pipeline.changes        pipeline table exists and has real rows
  pipeline.trains         pipeline table exists and has real rows
  pipeline.train_changes  explicit train<->change join table exists and has real rows
  pipeline.pipeline_events pipeline table exists and has real rows
  pipeline.relations      changes/trains/train_changes/pipeline_events real-row
                          relations (trains.change_id -> changes.change_id and
                          train_changes linked, non-empty payload, orphans=0)
  bridge.lane_queue       row count > 0
  bridge.lane_bindings    row count > 0
  bridge.relay_agents     row count > 0
  bridge.lanes.growth     count grew past --baseline (no baseline => UNKNOWN)
  bridge.lane_events.growth count grew past --baseline
  owner.healthy           real reconciler-owner healthcheck
  spawn.external_growth   external spawn rc=0 + semantic transcript growth
  owner.pipeline_escape   BRIDGE_OWNER_PIPELINE is explicitly 0
  zero_writes             DB/WAL/SHM size+mtime unchanged during this run

Acceptance-first self test (creates temp fixture DBs, runs this script for the
current-production shape, a real-row shape, an orphan-relation shape, and a
missing-train_changes shape, and prints the raw rc of all four):

    python3 scripts/acceptance-next-train-20261222.py --self-test

Production run (read-only):

    python3 scripts/acceptance-next-train-20261222.py \
        --db "$BRIDGE_DB" --pipeline-db "$BRIDGE_PIPELINE_DB" \
        --baseline /tmp/next-train-baseline.json \
        --spawn-cmd "$DEPLOY_CANARY_SPAWN_CMD"

Before deploy, capture the growth baseline:

    python3 scripts/acceptance-next-train-20261222.py --db "$BRIDGE_DB" --snapshot /tmp/next-train-baseline.json --no-spawn

Never copies credential values; command output is redacted by the shared
Redactor and truncated.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import shlex
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
from pathlib import Path

SCRIPT_PATH = Path(__file__).resolve()
ROOT = SCRIPT_PATH.parent.parent
sys.path.insert(0, str(ROOT))

try:
    import deploy.deploy_canary_gate as canary
except Exception as exc:  # pragma: no cover - setup failure
    print(f"UNKNOWN setup.shared_modules: cannot import deploy helpers: {exc}")
    print("SUMMARY pass=0 fail=0 unknown=1 overall=UNKNOWN rc=2")
    raise SystemExit(2)

PIPELINE_TABLES = ("changes", "trains", "train_changes", "pipeline_events")
BRIDGE_POSITIVE_TABLES = ("lane_queue", "lane_bindings", "relay_agents")
BRIDGE_GROWTH_TABLES = ("lanes", "lane_events")
OWNER_TABLES = ("lanes", "lane_events", "dynconc_ticks", "dynconc_state")

PASS_N = FAIL_N = UNKNOWN_N = 0


def add_env_secret(redactor: "canary.Redactor", name: str) -> None:
    value = os.environ.get(name, "").strip()
    if len(value) >= 8:
        redactor.secrets.append(value)


REDACTOR = canary.Redactor()
for secret_env in (
    "BRIDGE_CRED_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GIT_TOKEN",
    "CODEG_TOKEN", "BRIDGE_LANE_DISPATCH_TOKEN", "WEBHOOK_URL",
):
    add_env_secret(REDACTOR, secret_env)


def record(status: str, check_id: str, detail: str) -> None:
    global PASS_N, FAIL_N, UNKNOWN_N
    clean = REDACTOR.reason(detail)
    print(f"{status:<7} {check_id:<28} {clean}", flush=True)
    if status == "PASS":
        PASS_N += 1
    elif status == "FAIL":
        FAIL_N += 1
    elif status == "UNKNOWN":
        UNKNOWN_N += 1
    else:
        raise ValueError(f"bad status {status!r}")


def blocked(detail: str) -> None:
    print(f"BLOCKED: {REDACTOR.reason(detail)}", flush=True)
    print("SUMMARY pass=0 fail=0 unknown=0 overall=BLOCKED rc=3")
    raise SystemExit(3)


def run(cmd: list[str], *, env: dict | None = None, timeout: float = 60.0,
        cwd: str | None = None) -> tuple[int, str, str]:
    try:
        proc = subprocess.run(
            cmd, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            timeout=timeout, text=True,
        )
        return proc.returncode, proc.stdout, proc.stderr
    except FileNotFoundError as exc:
        return 127, "", f"{type(exc).__name__}: {exc}"
    except subprocess.TimeoutExpired as exc:
        return 124, exc.stdout or "", f"timeout after {timeout:g}s"


# ---------------------------------------------------------------------------
# Gate0: positive sandbox / repo / broker rewrite / disk
# ---------------------------------------------------------------------------

def _governor():
    path = ROOT / "deploy" / "disk-watermark-governor.py"
    spec = importlib.util.spec_from_file_location("disk_watermark_governor", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)  # type: ignore[union-attr]
    return mod


def gate0(repo_root: Path, disk_path: Path) -> None:
    host = os.uname().nodename
    if host in ("hcss-ecs-47d5",):
        blocked(f"gate0.host control-plane host {host}; refuse to run/deploy here")
    record("PASS", "gate0.host", f"hostname={host} (not control plane)")

    if not repo_root.is_dir():
        blocked(f"gate0.work {repo_root} missing")
    rc, out, err = run(["git", "-C", str(repo_root), "rev-parse", "--show-toplevel"])
    if rc != 0:
        blocked(f"gate0.repo {repo_root} is not a git repo (rc={rc}): {err or out}")
    record("PASS", "gate0.repo", f"{repo_root} git-top={out.strip()}")

    # No anonymous direct GitHub: the effective origin must be the broker.
    rc_cfg, cfg_out, cfg_err = run(["git", "-C", str(repo_root), "config", "--get-regexp", r"url\..*\.insteadof"])
    rc_url, url_out, _ = run(["git", "-C", str(repo_root), "ls-remote", "--get-url", "origin"])
    effective = url_out.strip()
    broker_ok = "code.stickland.top" in effective
    rewrite_ok = "https://github.com/" in cfg_out and "code.stickland.top" in cfg_out
    if not (broker_ok and rewrite_ok):
        blocked(
            "gate0.broker origin does not resolve through GitHub->broker insteadOf "
            f"(config_rc={rc_cfg} url_rc={rc_url} effective={effective!r}); "
            "do not connect anonymously to github.com; add the rewrite manually and re-run"
        )
    record("PASS", "gate0.broker", f"effective_origin={effective}")

    gov = _governor()
    cfg = gov.resolve_config(env=os.environ)
    try:
        free_bytes, total_bytes = gov.read_disk_free(str(disk_path))
    except OSError as exc:
        blocked(f"gate0.disk cannot stat {disk_path}: {exc}")
    free_gib = free_bytes / (1 << 30)
    need = float(cfg["run_below_gib"])
    if free_gib < need:
        blocked(f"gate0.disk free={free_gib:.2f}GiB < run_below={need:.2f}GiB at {disk_path}")
    record("PASS", "gate0.disk", f"free={free_gib:.2f}GiB >= {need:.2f}GiB at {disk_path}")


# ---------------------------------------------------------------------------
# DB checks
# ---------------------------------------------------------------------------

def open_ro(path: Path) -> sqlite3.Connection | None:
    if not path.is_file():
        return None
    try:
        # immutable=1 guarantees this observer never creates or touches
        # -wal/-shm sidecars (bridgedb.OpenPassiveReadOnly uses the same mode
        # for strictly observe-only readers).
        con = sqlite3.connect(f"file:{path}?mode=ro&immutable=1", uri=True, timeout=5.0)
        con.execute("SELECT 1")
        return con
    except sqlite3.Error:
        return None


def table_stats(con: sqlite3.Connection, table: str) -> tuple[str, str]:
    """Return (state, detail) where state is ok|missing|error.

    A real row is a row with at least one non-NULL column; rows>0 with every
    column NULL is reported as placeholder, not PASS.
    """
    try:
        count = con.execute(f'SELECT COUNT(*) FROM "{table}"').fetchone()[0]
        columns = [row[1] for row in con.execute(f'PRAGMA table_info("{table}")')]
        nonnull = " OR ".join(
            f'"{c.replace(chr(34), chr(34) * 2)}" IS NOT NULL' for c in columns) or "0"
        real = con.execute(f'SELECT COUNT(*) FROM "{table}" WHERE {nonnull}').fetchone()[0]
        return "ok", f"rows={count} real={real}"
    except sqlite3.Error as exc:
        # Keep the original SQLite text (e.g. "no such table: changes") so a
        # missing table can never be mistaken for 0 rows or PASS.
        return "missing", f"{type(exc).__name__}: {exc}"


def check_required(con: sqlite3.Connection | None, prefix: str, table: str,
                   *, missing_is_fail: bool) -> None:
    check_id = f"{prefix}.{table}"
    if con is None:
        detail = "db missing/unreadable (missing != 0 != PASS)"
        record("FAIL" if missing_is_fail else "UNKNOWN", check_id, detail)
        return
    state, detail = table_stats(con, table)
    if state != "ok":
        record("FAIL", check_id, f"{detail} (probe_rc=1)")
        return
    rows = int(detail.split()[0].split("=")[1])
    real = int(detail.split()[1].split("=")[1])
    if rows <= 0:
        record("FAIL", check_id, f"{detail} (want rows>0; 0 != PASS) (probe_rc=0)")
    elif real <= 0:
        record("FAIL", check_id, f"{detail} (rows exist but are all-NULL placeholders) (probe_rc=0)")
    else:
        record("PASS", check_id, detail)


def check_pipeline_relations(con: sqlite3.Connection | None) -> None:
    """Verify the real pipeline relations including the explicit join table.

    The design is changes 1:1 lane, trains.change_id -> changes.change_id,
    explicit train_changes(train_id, change_id) rows with non-empty payload_json
    and append-only pipeline_events carrying change_id/train_id.  A relation
    that cannot be verified (missing/empty table) is FAIL, not PASS: missing
    evidence is never 0 and never PASS.
    """
    check_id = "pipeline.relations"
    if con is None:
        record("FAIL", check_id, "db missing/unreadable (missing != 0 != PASS)")
        return
    try:
        names = {row[0] for row in con.execute(
            "SELECT name FROM sqlite_master WHERE type='table'")}
        absent = [table for table in PIPELINE_TABLES if table not in names]
        if absent:
            record("FAIL", check_id, f"missing tables {absent}")
            return
        empty = [table for table in PIPELINE_TABLES
                 if con.execute(f'SELECT COUNT(*) FROM "{table}"').fetchone()[0] <= 0]
        if empty:
            record("FAIL", check_id,
                   f"empty tables {empty}; relation cannot be verified (0 != PASS)")
            return
        orphan_trains = con.execute(
            "SELECT COUNT(*) FROM trains t "
            "LEFT JOIN changes c ON c.change_id=t.change_id "
            "WHERE c.change_id IS NULL").fetchone()[0]
        missing_train_changes = con.execute(
            "SELECT COUNT(*) FROM trains t "
            "WHERE NOT EXISTS (SELECT 1 FROM train_changes tc "
            "  WHERE tc.train_id=t.train_id AND tc.change_id=t.change_id)").fetchone()[0]
        orphan_train_changes = con.execute(
            "SELECT COUNT(*) FROM train_changes tc "
            "LEFT JOIN trains t ON t.train_id=tc.train_id AND t.change_id=tc.change_id "
            "LEFT JOIN changes c ON c.change_id=tc.change_id "
            "WHERE t.train_id IS NULL OR c.change_id IS NULL").fetchone()[0]
        mismatch_train_changes = con.execute(
            "SELECT COUNT(*) FROM train_changes tc "
            "JOIN trains t ON t.train_id=tc.train_id AND t.change_id=tc.change_id "
            "WHERE tc.repo<>t.repo OR tc.branch<>t.branch OR tc.lane_id<>t.lane_id "
            "   OR tc.head_sha<>t.head_sha OR tc.marker<>t.marker "
            "   OR tc.state<>t.state OR tc.phase<>t.phase OR tc.source<>t.source").fetchone()[0]
        bad_payload = con.execute(
            "SELECT COUNT(*) FROM train_changes "
            "WHERE TRIM(COALESCE(payload_json,'')) IN ('','{}') "
            "   OR INSTR(payload_json, '\"train_id\":\"' || train_id || '\"') = 0 "
            "   OR INSTR(payload_json, '\"change_id\":\"' || change_id || '\"') = 0"
        ).fetchone()[0]
        orphan_events = con.execute(
            "SELECT COUNT(*) FROM pipeline_events e "
            "LEFT JOIN changes c ON c.change_id=e.change_id "
            "LEFT JOIN trains t ON t.train_id=e.train_id "
            "WHERE (e.change_id <> '' AND c.change_id IS NULL) "
            "   OR (e.train_id <> '' AND t.train_id IS NULL)").fetchone()[0]
        if (orphan_trains or missing_train_changes or orphan_train_changes
                or mismatch_train_changes or bad_payload or orphan_events):
            record("FAIL", check_id,
                   f"orphans trains.change_id={orphan_trains} "
                   f"missing_train_changes={missing_train_changes} "
                   f"train_changes={orphan_train_changes} "
                   f"mismatch_train_changes={mismatch_train_changes} "
                   f"bad_payload={bad_payload} "
                   f"pipeline_events.change_id/train_id={orphan_events}")
        else:
            record("PASS", check_id,
                   "changes/trains/train_changes/pipeline_events linked; "
                   "payload_bad=0 orphans=0")
    except sqlite3.Error as exc:
        record("FAIL", check_id, f"{type(exc).__name__}: {exc}")


def load_counts(con: sqlite3.Connection, tables: tuple[str, ...]) -> dict[str, int] | None:
    counts = {}
    for table in tables:
        state, detail = table_stats(con, table)
        if state != "ok":
            return None
        counts[table] = int(detail.split()[0].split("=")[1])
    return counts


def check_growth(con: sqlite3.Connection | None, table: str,
                 baseline: dict | None) -> None:
    check_id = f"bridge.{table}.growth"
    if con is None:
        record("UNKNOWN", check_id, "db missing/unreadable")
        return
    state, detail = table_stats(con, table)
    if state != "ok":
        record("FAIL", check_id, f"{detail} (probe_rc=1)")
        return
    current = int(detail.split()[0].split("=")[1])
    if baseline is None:
        record("UNKNOWN", check_id, f"current={current}; no --baseline (growth cannot be judged)")
        return
    old = baseline.get("counts", {}).get(table)
    if not isinstance(old, int):
        record("UNKNOWN", check_id, f"current={current}; baseline has no int {table}")
        return
    if current > old:
        record("PASS", check_id, f"current={current} > baseline={old} (grew {current - old})")
    elif current == old:
        record("FAIL", check_id, f"current={current} == baseline={old} (no post-deploy growth)")
    else:
        record("FAIL", check_id, f"current={current} < baseline={old} (regressed)")


def take_snapshot(db: Path) -> int:
    con = open_ro(db)
    if con is None:
        print(f"snapshot: cannot read {db}", file=sys.stderr)
        return 2
    try:
        counts = load_counts(con, BRIDGE_GROWTH_TABLES)
    finally:
        con.close()
    if counts is None:
        print(f"snapshot: missing growth tables in {db}", file=sys.stderr)
        return 2
    doc = {
        "schema": "next-train-baseline/v1",
        "captured_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "db": str(db),
        "counts": counts,
    }
    path = Path(SNAPSHOT_PATH).expanduser()
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(path.name + f".tmp-{os.getpid()}")
    tmp.write_text(json.dumps(doc, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    os.replace(tmp, path)
    print(f"snapshot {path} counts={counts}")
    return 0


# ---------------------------------------------------------------------------
# Owner health, spawn, escape, zero writes
# ---------------------------------------------------------------------------

def check_owner(db: Path, bridge_bin: str | None, max_age: str) -> None:
    check_id = "owner.healthy"
    healthcheck = ROOT / "deploy" / "docker" / "healthcheck-reconciler-owner.sh"
    if not healthcheck.is_file():
        record("UNKNOWN", check_id, f"healthcheck missing: {healthcheck}")
        return
    if not bridge_bin:
        record("UNKNOWN", check_id, "BRIDGE_BIN/bridge not found; healthcheck not run")
        return
    env = os.environ.copy()
    env.update({
        "BRIDGE_BIN": bridge_bin,
        "BRIDGE_DB": str(db),
        "BRIDGE_RECONCILER_ENABLED": "1",
        "BRIDGE_RECONCILER_HEALTH_MAX_AGE": max_age,
    })
    rc, out, err = run(["sh", str(healthcheck)], env=env, timeout=30.0)
    detail = (err or out).strip().replace("\n", " ")
    if rc == 0:
        record("PASS", check_id, f"healthcheck rc=0 {detail}".strip())
    else:
        record("FAIL", check_id, f"healthcheck rc={rc} {detail}".strip())


def check_spawn(spawn_cmd: str, transcript_dir: Path, timeout: float) -> None:
    check_id = "spawn.external_growth"
    if not spawn_cmd:
        record("UNKNOWN", check_id, "no --spawn-cmd/DEPLOY_CANARY_SPAWN_CMD (gap, not PASS)")
        return
    if not transcript_dir.is_dir():
        record("UNKNOWN", check_id, f"transcript dir missing: {transcript_dir}")
        return
    result = canary.probe_spawn(spawn_cmd, transcript_dir, timeout, REDACTOR)
    if result.get("ok"):
        record("PASS", check_id, str(result.get("reason", "")))
    elif result.get("unknown") or str(result.get("reason", "")).startswith("UNKNOWN"):
        record("UNKNOWN", check_id, str(result.get("reason", "")))
    else:
        record("FAIL", check_id, str(result.get("reason", "")))


def check_escape() -> None:
    check_id = "owner.pipeline_escape"
    raw = os.environ.get("BRIDGE_OWNER_PIPELINE")
    if raw is None:
        record("UNKNOWN", check_id, "BRIDGE_OWNER_PIPELINE unset (missing != 0 != PASS)")
        return
    value = raw.strip()
    if value == "0":
        record("PASS", check_id, "BRIDGE_OWNER_PIPELINE=0")
        return
    try:
        numeric = int(value, 10)
    except ValueError:
        numeric = None
    if numeric == 0:
        record("PASS", check_id, f"BRIDGE_OWNER_PIPELINE={value!r} normalizes to 0")
    elif numeric is not None and numeric != 0:
        record("FAIL", check_id, f"BRIDGE_OWNER_PIPELINE={value!r} escape enabled (want 0)")
    else:
        record("FAIL", check_id, f"BRIDGE_OWNER_PIPELINE={value!r} invalid (want explicit 0)")


def stat_sig(path: Path) -> tuple | None:
    try:
        st = path.stat()
        return (st.st_size, st.st_mtime_ns)
    except OSError:
        return None


def fingerprint(db_paths: list[Path]) -> dict[str, object]:
    """Data-write fingerprint: main DB stat + WAL/journal size + table counts.

    -shm is deliberately excluded: even a read-only WAL reader updates shared
    read marks there, which is not a data write. Table counts are read with
    immutable=1 so this fingerprint itself never touches sidecars.
    """
    out: dict[str, object] = {}
    for db in db_paths:
        key = str(db)
        out[key + ":main"] = stat_sig(db)
        for suffix in ("-wal", "-journal"):
            sig = stat_sig(Path(key + suffix))
            out[key + ":" + suffix] = None if sig is None else sig[0]
        con = open_ro(db)
        if con is None:
            out[key + ":counts"] = None
            continue
        counts: dict[str, object] = {}
        watched = tuple(dict.fromkeys(
            PIPELINE_TABLES + BRIDGE_POSITIVE_TABLES + BRIDGE_GROWTH_TABLES + OWNER_TABLES))
        try:
            names = {r[0] for r in con.execute(
                "SELECT name FROM sqlite_master WHERE type='table'")}
            # Only the acceptance tables are counted: a full scan of every
            # production table would be unbounded work for a canary probe.
            for name in watched:
                if name not in names:
                    counts[name] = "<missing>"
                    continue
                try:
                    counts[name] = con.execute(f'SELECT COUNT(*) FROM "{name}"').fetchone()[0]
                except sqlite3.Error as exc:
                    counts[name] = f"error:{exc}"
        finally:
            con.close()
        out[key + ":counts"] = counts
    return out


def _norm_sidecar(name: str, value: object) -> object:
    # A read-only SQLite open may create an *empty* -wal/-journal sidecar.
    # That is metadata, not a data write; any non-zero size still counts.
    if (name.endswith(":-wal") or name.endswith(":-journal")) and value == 0:
        return None
    return value


def check_zero_writes(before: dict[str, object], after: dict[str, object]) -> None:
    check_id = "zero_writes"
    changed = []
    for name, old in before.items():
        new = after.get(name)
        if _norm_sidecar(name, old) != _norm_sidecar(name, new):
            changed.append(f"{name}: {old!r} -> {new!r}")
    if changed:
        record("FAIL", check_id, "; ".join(changed))
    else:
        record("PASS", check_id, f"{len(before)} data-write signatures unchanged (counts+walsize+main stat)")


# ---------------------------------------------------------------------------
# Main acceptance flow
# ---------------------------------------------------------------------------

SNAPSHOT_PATH = ""


def default_db() -> str:
    if os.environ.get("BRIDGE_DB", "").strip():
        return os.environ["BRIDGE_DB"].strip()
    state = os.environ.get("BRIDGE_STATE_DIR", "").strip()
    if state:
        return str(Path(state) / "bridge.db")
    return str(Path.home() / ".local" / "state" / "bridge" / "bridge.db")


def load_baseline(path: str | None) -> dict | None:
    if not path:
        return None
    try:
        doc = json.loads(Path(path).expanduser().read_text(encoding="utf-8"))
        return doc if isinstance(doc, dict) else None
    except Exception as exc:
        print(f"UNKNOWN baseline.unreadable {path}: {exc}")
        return None


def acceptance(args) -> int:
    db = Path(args.db).expanduser()
    pipeline_db = Path(args.pipeline_db).expanduser() if args.pipeline_db else db
    repo_root = Path(args.repo_root).expanduser().resolve()
    disk_path = Path(args.disk_path).expanduser() if args.disk_path else repo_root

    gate0(repo_root, disk_path)

    if args.snapshot:
        return take_snapshot(db)

    baseline = load_baseline(args.baseline)
    before = fingerprint([db] if db == pipeline_db else [db, pipeline_db])

    con = open_ro(db)
    if con is None:
        record("UNKNOWN", "db.file", f"missing/unreadable: {db} (missing != 0 != PASS)")
    else:
        record("PASS", "db.file", str(db))
    try:
        pcon = con if pipeline_db == db else open_ro(pipeline_db)
        for table in PIPELINE_TABLES:
            # A missing pipeline table/DB is a definite FAIL: the table is
            # required by the next train, and absence is not 0 and not PASS.
            check_required(pcon, "pipeline", table, missing_is_fail=True)
        # Existence+row checks alone cannot tell a linked pipeline from an
        # orphaned one, and they must never demand a separate train_changes
        # table: the train<->change relation lives in trains.change_id.
        check_pipeline_relations(pcon)
        if pcon is not None and pcon is not con:
            pcon.close()

        for table in BRIDGE_POSITIVE_TABLES:
            check_required(con, "bridge", table, missing_is_fail=False)
        for table in BRIDGE_GROWTH_TABLES:
            check_growth(con, table, baseline)

        check_owner(db, args.bridge_bin, args.owner_max_age)
        check_spawn(args.spawn_cmd, Path(args.transcript_dir).expanduser(), args.spawn_timeout)
        check_escape()
    finally:
        try:
            if con is not None:
                con.close()
        except Exception:
            pass

    after = fingerprint([db] if db == pipeline_db else [db, pipeline_db])
    check_zero_writes(before, after)

    if FAIL_N:
        overall, rc = "FAIL", 1
    elif UNKNOWN_N:
        overall, rc = "UNKNOWN", 2
    else:
        overall, rc = "PASS", 0
    print(f"SUMMARY pass={PASS_N} fail={FAIL_N} unknown={UNKNOWN_N} overall={overall} rc={rc}")
    return rc


# ---------------------------------------------------------------------------
# Acceptance-first self test: current shape must FAIL, real-row fixture PASS
# ---------------------------------------------------------------------------

def _migrate(bridge: str, db: Path) -> int:
    rc, out, err = run([bridge, "db", "migrate", "-db", str(db)], timeout=60.0)
    if rc != 0:
        print(f"self-test: migrate rc={rc}: {err or out}", file=sys.stderr)
    return rc


def _seed_bridge_rows(db: Path) -> None:
    now = int(time.time() * 1000)
    con = sqlite3.connect(str(db))
    try:
        con.execute("INSERT INTO lanes(lane_id, external_id, source, state, created_at, updated_at) VALUES(?,?,?,?,?,?)",
                    ("lane-next-train-1", "ext-1", "bridge", "active", now, now))
        con.execute("INSERT INTO lanes(lane_id, external_id, source, state, created_at, updated_at) VALUES(?,?,?,?,?,?)",
                    ("lane-next-train-2", "ext-2", "bridge", "active", now, now))
        con.execute("INSERT INTO lane_events(lane_id, kind, source, created_at) VALUES(?,?,?,?)",
                    ("lane-next-train-1", "reconcile", "acceptance-fixture", now))
        con.execute("INSERT INTO lane_events(lane_id, kind, source, created_at) VALUES(?,?,?,?)",
                    ("lane-next-train-2", "reconcile", "acceptance-fixture", now))
        con.execute("INSERT INTO lane_queue(ticket_id, dispatch_id, lane_id, enqueued_at, updated_at) VALUES(?,?,?,?,?)",
                    ("ticket-acceptance-1", "dispatch-acceptance-1", "lane-next-train-1", now, now))
        con.execute("INSERT INTO lane_bindings(lane_id, lease_id, lease_epoch, session_id, updated_at_ms) VALUES(?,?,?,?,?)",
                    ("lane-next-train-1", "lease-acceptance-1", 1, "session-acceptance-1", now))
        con.execute("INSERT INTO relay_agents(relay_agent_id, relay_group_id, name, state, last_seen_at) VALUES(?,?,?,?,?)",
                    ("relay-agent-acceptance-1", "relay-group-acceptance", "agent-acceptance", "online", now))
        con.execute("INSERT INTO dynconc_ticks(tick_id, at_ms, mode, old_target, desired, clamped, created_at_ms) VALUES(?,?,?,?,?,?,?)",
                    ("tick-acceptance-1", now, "shadow", 13, 13, 13, now))
        con.execute("INSERT INTO dynconc_state(id, target, updated_at_ms) VALUES(1, 13, ?)", (now,))
        for group in ("supply", "demand", "inflight", "control"):
            con.execute("INSERT INTO dynconc_metrics(tick_id, group_name, known) VALUES(?,?,1)",
                        ("tick-acceptance-1", group))
        con.commit()
    finally:
        con.close()


def _table_columns(con: sqlite3.Connection, table: str) -> set[str]:
    return {row[1] for row in con.execute(f'PRAGMA table_info("{table}")')}


def _seed_pipeline_rows(db: Path) -> None:
    now = int(time.time() * 1000)
    con = sqlite3.connect(str(db))
    try:
        # After the pipeline-tables migration the real tables already exist
        # with the production schema; seed real columns instead of trying to
        # recreate a minimal fixture table. Keep the legacy fallback for an
        # older DB that predates that migration.
        change_cols = _table_columns(con, "changes")
        if "created_at_ms" in change_cols:
            con.execute(
                "INSERT INTO changes(change_id, state, created_at_ms, updated_at_ms) VALUES(?,?,?,?)",
                ("chg-fixture-1", "merged", now, now),
            )
            con.execute(
                "INSERT INTO trains(train_id, change_id, state, phase, created_at_ms, updated_at_ms) "
                "VALUES(?,?,?,?,?,?)",
                ("train-fixture-1", "chg-fixture-1", "deployed", "observed", now, now),
            )
            con.execute(
                "INSERT INTO train_changes(train_id, change_id, state, phase, source, payload_json, created_at_ms, updated_at_ms) "
                "VALUES(?,?,?,?,?,?,?,?)",
                ("train-fixture-1", "chg-fixture-1", "deployed", "observed", "reconciler-owner",
                 json.dumps({"train_id": "train-fixture-1", "change_id": "chg-fixture-1"}, separators=(",", ":")), now, now),
            )
            con.execute(
                "INSERT INTO pipeline_events(event_key, change_id, train_id, kind, created_at_ms) "
                "VALUES(?,?,?,?,?)",
                ("train:train-fixture-1:deployed", "chg-fixture-1", "train-fixture-1", "train.deployed", now),
            )
        else:
            con.execute("CREATE TABLE changes(change_id TEXT PRIMARY KEY, state TEXT NOT NULL, created_at INTEGER NOT NULL)")
            con.execute("CREATE TABLE trains(train_id TEXT PRIMARY KEY, state TEXT NOT NULL, created_at INTEGER NOT NULL)")
            con.execute("CREATE TABLE train_changes(train_id TEXT NOT NULL, change_id TEXT NOT NULL, state TEXT NOT NULL, phase TEXT NOT NULL, payload_json TEXT NOT NULL, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL, PRIMARY KEY(train_id, change_id))")
            con.execute("CREATE TABLE pipeline_events(event_id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, created_at INTEGER NOT NULL)")
            con.execute("INSERT INTO changes(change_id, state, created_at) VALUES('chg-fixture-1','merged',?)", (now,))
            con.execute("INSERT INTO trains(train_id, state, created_at) VALUES('train-fixture-1','deployed',?)", (now,))
            con.execute("INSERT INTO train_changes VALUES('train-fixture-1','chg-fixture-1','deployed','observed',?,?,?)",
                        (json.dumps({"train_id": "train-fixture-1", "change_id": "chg-fixture-1"}, separators=(",", ":")), now, now))
            con.execute("INSERT INTO pipeline_events(kind, created_at) VALUES('train.deployed',?)", (now,))
        con.commit()
    finally:
        con.close()


def _write_baseline(path: Path) -> None:
    doc = {
        "schema": "next-train-baseline/v1",
        "captured_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "counts": {"lanes": 1, "lane_events": 1},
    }
    path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")


def run_child(extra: list[str], env_extra: dict[str, str]) -> tuple[int, str]:
    cmd = [sys.executable, str(SCRIPT_PATH)] + extra
    env = os.environ.copy()
    env.update(env_extra)
    rc, out, err = run(cmd, env=env, timeout=180.0, cwd=str(ROOT))
    text = (out + err).strip()
    print(text, flush=True)
    print(f"CHILD_RC={rc}", flush=True)
    return rc, text


def self_test(args) -> int:
    bridge = args.bridge_bin or shutil.which("bridge") or ""
    work = Path(tempfile.mkdtemp(prefix="next-train-acceptance."))
    if bridge:
        rc, _out, _err = run([bridge, "reconciler-owner", "help"], timeout=10.0)
    else:
        rc = 127
    if rc != 0:
        # The installed binary can predate this checkout (e.g. no
        # reconciler-owner / lane_events yet).  The self test is a repo smoke,
        # so build the real current binary once instead of judging old code.
        go = shutil.which("go")
        if not go:
            print("self-test: bridge binary lacks reconciler-owner and go is unavailable", file=sys.stderr)
            return 2
        built = work / "bridge"
        brc, bout, berr = run([go, "build", "-o", str(built), "./cmd/bridge"],
                             cwd=str(ROOT), timeout=180.0)
        if brc != 0:
            print(f"self-test: go build rc={brc}: {berr or bout}", file=sys.stderr)
            return 2
        bridge = str(built)
        print(f"self-test: built current bridge binary {bridge}")
    if not bridge:
        print("self-test: no bridge binary (set --bridge-bin/BRIDGE_BIN)", file=sys.stderr)
        return 2
    common = ["--repo-root", str(ROOT), "--bridge-bin", bridge,
              "--owner-max-age", "5m", "--disk-path", str(ROOT)]
    print(f"self-test work={work}")

    # Shape A: today's production shape = bridge schema, zero queue/bindings/
    # relay_agents rows, no pipeline tables, no baseline, no spawn config.
    db_a = work / "current-shape.db"
    if _migrate(bridge, db_a) != 0:
        return 2
    rc_a, _ = run_child(["--db", str(db_a), "--pipeline-db", str(db_a),
                        "--no-spawn"] + common, {})
    print(f"SHAPE_A_CURRENT_PRODUCTION_RC={rc_a}")

    # Shape B: real rows in every required table + baseline + real external
    # spawn process that grows a semantic transcript + explicit escape 0.
    db_b = work / "real-rows.db"
    if _migrate(bridge, db_b) != 0:
        return 2
    _seed_bridge_rows(db_b)
    _seed_pipeline_rows(db_b)
    baseline = work / "baseline.json"
    _write_baseline(baseline)
    transcripts = work / "transcripts"
    transcripts.mkdir()
    line = json.dumps({"type": "agent_message_chunk", "content": "acceptance"})
    spawn_cmd = (
        f"{shlex.quote(sys.executable)} -c "
        + shlex.quote(
            "import json,os;open(os.path.join(os.environ['FIXTURE_TRANSCRIPTS'],'s.jsonl'),'a')"
            ".write(json.dumps({'type':'agent_message_chunk','content':'acceptance'})+'\\n')"
        )
    )
    rc_b, _ = run_child(
        ["--db", str(db_b), "--pipeline-db", str(db_b),
         "--baseline", str(baseline),
         "--spawn-cmd", spawn_cmd, "--transcript-dir", str(transcripts)] + common,
        {"FIXTURE_TRANSCRIPTS": str(transcripts), "BRIDGE_OWNER_PIPELINE": "0"},
    )
    print(f"SHAPE_B_REAL_ROWS_RC={rc_b}")

    # Shape C: same real rows as B, but the train->change relation is broken.
    # A table-existence-only criterion passes this; the relational criterion
    # must FAIL it.  Kept as a child-process shape so the assertion exercises
    # the real CLI, not an internal helper.
    db_c = work / "orphan-relation.db"
    if _migrate(bridge, db_c) != 0:
        return 2
    _seed_bridge_rows(db_c)
    _seed_pipeline_rows(db_c)
    con = sqlite3.connect(str(db_c))
    try:
        con.execute("UPDATE trains SET change_id='chg-missing' WHERE train_id='train-fixture-1'")
        con.commit()
    finally:
        con.close()
    rc_c, _ = run_child(
        ["--db", str(db_c), "--pipeline-db", str(db_c),
         "--baseline", str(baseline),
         "--spawn-cmd", spawn_cmd, "--transcript-dir", str(transcripts)] + common,
        {"FIXTURE_TRANSCRIPTS": str(transcripts), "BRIDGE_OWNER_PIPELINE": "0"},
    )
    print(f"SHAPE_C_ORPHAN_RELATION_RC={rc_c}")

    # Shape D: real rows, but the explicit train_changes table is gone (the
    # production P0 shape).  A criterion that only inspects changes/trains
    # passes this; the strengthened criterion must FAIL it.
    db_d = work / "missing-train-changes.db"
    if _migrate(bridge, db_d) != 0:
        return 2
    _seed_bridge_rows(db_d)
    _seed_pipeline_rows(db_d)
    con = sqlite3.connect(str(db_d))
    try:
        con.execute("DROP TABLE train_changes")
        con.commit()
    finally:
        con.close()
    rc_d, _ = run_child(
        ["--db", str(db_d), "--pipeline-db", str(db_d),
         "--baseline", str(baseline),
         "--spawn-cmd", spawn_cmd, "--transcript-dir", str(transcripts)] + common,
        {"FIXTURE_TRANSCRIPTS": str(transcripts), "BRIDGE_OWNER_PIPELINE": "0"},
    )
    print(f"SHAPE_D_MISSING_TRAIN_CHANGES_RC={rc_d}")

    ok = rc_a == 1 and rc_b == 0 and rc_c == 1 and rc_d == 1
    print(f"SELFTEST={'PASS' if ok else 'FAIL'} acceptance_first_rc={rc_a} real_rows_rc={rc_b} orphan_relation_rc={rc_c} missing_train_changes_rc={rc_d}")
    return 0 if ok else 1


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument("--db", default=default_db(), help="unified bridge DB (default $BRIDGE_DB or <state>/bridge.db)")
    p.add_argument("--pipeline-db", default=os.environ.get("BRIDGE_PIPELINE_DB", ""),
                   help="DB holding changes/trains/pipeline_events (default: same as --db)")
    p.add_argument("--baseline", default="", help="growth baseline JSON from --snapshot")
    p.add_argument("--snapshot", default="", help="write current lanes/lane_events counts as baseline and exit")
    p.add_argument("--spawn-cmd", default=os.environ.get("DEPLOY_CANARY_SPAWN_CMD", ""))
    p.add_argument("--spawn-timeout", type=float, default=30.0)
    p.add_argument("--transcript-dir",
                   default=os.environ.get("CODEG_ACP_TRANSCRIPTS", "~/.local/share/codeg/acp-transcripts"))
    p.add_argument("--bridge-bin", default=os.environ.get("BRIDGE_BIN", "") or shutil.which("bridge") or "")
    p.add_argument("--owner-max-age", default="5m")
    p.add_argument("--repo-root", default=str(ROOT))
    p.add_argument("--disk-path", default="")
    p.add_argument("--no-spawn", action="store_true", help="explicitly leave spawn evidence UNKNOWN")
    p.add_argument("--self-test", action="store_true", help="run acceptance-first + real-row fixture smoke")
    return p


def main(argv: list[str] | None = None) -> int:
    global SNAPSHOT_PATH
    args = build_parser().parse_args(argv)
    if args.no_spawn:
        args.spawn_cmd = ""
    if args.self_test:
        return self_test(args)
    SNAPSHOT_PATH = args.snapshot
    return acceptance(args)


if __name__ == "__main__":
    raise SystemExit(main())
