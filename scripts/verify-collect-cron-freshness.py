#!/usr/bin/env python3
"""Read-only verification of collect-dash cron wiring and bridge.db freshness.

Checks, without writing anything:

1. The installed cron file (default /etc/cron.d/bridge-collect-dash) is
   byte-identical to the checked-in deploy/cron/bridge-collect-dash.cron.
2. bridge.db (default $BRIDGE_DB or ~/.local/state/bridge/bridge.db) opens in
   SQLite read-only mode, and the four dash domains (components/leases/
   sessions/events) have a source_observations watermark no older than
   --max-age seconds.

A missing cron file, a drifted cron file, a missing DB, a missing observation
(no_data) or an observation older than --max-age all make the command exit 1.
The DB is never created or migrated; a missing DB stays missing.

Usage:
  python3 scripts/verify-collect-cron-freshness.py
  python3 scripts/verify-collect-cron-freshness.py --db PATH --cron-file PATH
  python3 scripts/verify-collect-cron-freshness.py --max-age 180 --json
"""

import argparse
import json
import os
import sqlite3
import sys
import time
from pathlib import Path
from urllib.parse import quote

DOMAINS = ("components", "leases", "sessions", "events")
TABLE_FOR = {
    "components": "backends",
    "leases": "leases",
    "sessions": "sessions",
    "events": "events",
}


def repo_root():
    return Path(__file__).resolve().parent.parent


def default_db():
    return os.environ.get("BRIDGE_DB") or str(
        Path.home() / ".local/state/bridge/bridge.db"
    )


def parse_args(argv):
    p = argparse.ArgumentParser(
        description="read-only check: collect-dash cron is installed from the repo and bridge.db observations are fresh"
    )
    p.add_argument("--db", default=default_db(), help="bridge.db path (default: BRIDGE_DB or ~/.local/state/bridge/bridge.db)")
    p.add_argument("--cron-file", default="/etc/cron.d/bridge-collect-dash", help="installed cron file to compare")
    p.add_argument(
        "--cron-source",
        default=str(repo_root() / "deploy/cron/bridge-collect-dash.cron"),
        help="checked-in cron source (default: deploy/cron/bridge-collect-dash.cron)",
    )
    p.add_argument("--max-age", type=float, default=180.0, help="max observation age in seconds (default: 180)")
    p.add_argument("--now-ms", type=int, default=None, help="test hook: override current epoch milliseconds")
    p.add_argument("--json", action="store_true", help="emit one JSON object")
    return p.parse_args(argv)


def check_cron(path, source):
    target = Path(path)
    src = Path(source)
    out = {"path": str(target), "source": str(src), "state": "missing", "ok": False}
    if not target.exists():
        return out
    if not src.exists():
        out["state"] = "source_missing"
        return out
    same = target.read_bytes() == src.read_bytes()
    out["state"] = "installed" if same else "drift"
    out["ok"] = same
    return out


def table_exists(con, name):
    return (
        con.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (name,)
        ).fetchone()
        is not None
    )


def open_read_only(path):
    uri = "file:" + quote(str(Path(path).resolve()), safe="/") + "?mode=ro"
    con = sqlite3.connect(uri, uri=True, timeout=5)
    con.execute("PRAGMA query_only=ON")
    return con


def check_db(path, max_age_s, now_ms):
    out = {
        "path": str(path),
        "state": "missing",
        "ok": False,
        "domains": {},
        "counts": {},
        "latest": {},
    }
    for name in DOMAINS:
        out["domains"][name] = {
            "status": "no_data",
            "rows": None,
            "observed_rows": None,
            "observed_at_ms": None,
            "age_s": None,
            "revision": None,
        }
    if not Path(path).exists():
        return out
    try:
        con = open_read_only(path)
    except sqlite3.Error as exc:
        out["state"] = "error"
        out["error"] = str(exc)
        return out
    try:
        observations = {}
        if table_exists(con, "source_observations"):
            for source, revision, observed_at_ms, row_count in con.execute(
                "SELECT source, revision, observed_at_ms, row_count FROM source_observations"
            ):
                observations[source] = {
                    "revision": revision,
                    "observed_at_ms": observed_at_ms,
                    "row_count": row_count,
                }
        for domain in DOMAINS:
            table = TABLE_FOR[domain]
            rows = None
            if table_exists(con, table):
                rows = con.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0]
            out["counts"][table] = rows
            obs = observations.get(domain)
            entry = out["domains"][domain]
            entry["rows"] = rows
            if obs is None:
                continue
            age_s = (now_ms - obs["observed_at_ms"]) / 1000.0
            entry.update(
                observed_rows=obs["row_count"],
                observed_at_ms=obs["observed_at_ms"],
                age_s=round(age_s, 3),
                revision=obs["revision"],
                status="ok" if age_s <= max_age_s else "stale",
            )
        if table_exists(con, "leases"):
            out["latest"]["leases_updated_at"] = con.execute(
                "SELECT COALESCE(MAX(updated_at),0) FROM leases"
            ).fetchone()[0]
        if table_exists(con, "sessions"):
            out["latest"]["sessions_heartbeat_at"] = con.execute(
                "SELECT COALESCE(MAX(heartbeat_at),0) FROM sessions"
            ).fetchone()[0]
        if table_exists(con, "events"):
            out["latest"]["events_received_at"] = con.execute(
                "SELECT COALESCE(MAX(received_at),0) FROM events"
            ).fetchone()[0]
    except sqlite3.Error as exc:
        out["state"] = "error"
        out["error"] = str(exc)
        return out
    finally:
        con.close()
    out["state"] = "ok"
    out["ok"] = True
    return out


def build_report(args):
    now_ms = args.now_ms if args.now_ms is not None else int(time.time() * 1000)
    cron = check_cron(args.cron_file, args.cron_source)
    db = check_db(args.db, args.max_age, now_ms)
    ok = cron["ok"] and db["state"] == "ok" and all(
        db["domains"][name]["status"] == "ok" for name in DOMAINS
    )
    return {
        "ok": ok,
        "max_age_s": args.max_age,
        "now_ms": now_ms,
        "cron": cron,
        "db": db,
    }


def fmt(value):
    return "-" if value is None else str(value)


def emit(report, as_json):
    if as_json:
        print(json.dumps(report, ensure_ascii=False, sort_keys=True))
        return
    cron = report["cron"]
    print(f"cron: {cron['state']} path={cron['path']} source={cron['source']}")
    db = report["db"]
    line = f"db: {db['state']} path={db['path']}"
    if db.get("error"):
        line += f" error={db['error']}"
    print(line)
    for name in DOMAINS:
        entry = db["domains"][name]
        age = "-" if entry["age_s"] is None else f"{entry['age_s']:.3f}s"
        suffix = ""
        if entry["status"] == "stale":
            suffix = f" max_age={report['max_age_s']:.3f}s"
        print(
            f"{name}: {entry['status']} rows={fmt(entry['rows'])}"
            f" observed_rows={fmt(entry['observed_rows'])}"
            f" revision={fmt(entry['revision'])} age={age}{suffix}"
        )
    if db["latest"]:
        print("latest: " + " ".join(f"{k}={v}" for k, v in sorted(db["latest"].items())))
    print(f"RESULT: {'PASS' if report['ok'] else 'FAIL'}")


def main(argv):
    args = parse_args(argv)
    report = build_report(args)
    emit(report, args.json)
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
