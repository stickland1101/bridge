#!/usr/bin/env bash
# Post-deploy acceptance for the dash/collect wiring (read-only).
#
# It answers the four gaps that cannot be settled from a lease:
#   1. collect cron is installed from the repo source (not a drifted copy);
#   2. bridge.db has fresh observations for every collected domain;
#   3. pool_watermark carries a per-pool relay caliber: a pool the relay did
#      not report stays UNKNOWN instead of showing the column-default 0;
#   4. dash's /api/state agrees with bridge.db and never says supply=ok
#      without a relay number (device stays no_data with no relay_agents).
#
# It never writes bridge.db or /etc/cron.d. Missing production paths (the
# normal case inside a lease) are reported as UNKNOWN, not PASS and not FAIL.
#
# Exit: 0 = every check PASS; 1 = at least one FAIL; 2 = no FAIL but UNKNOWN.
#
# Usage:
#   bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
#     [--db /home/bridge/.local/state/bridge/bridge.db] \
#     [--cron-file /etc/cron.d/bridge-collect-dash] \
#     [--systemd-dir DIR] \
#     [--dash-url http://127.0.0.1:8090] [--max-age 900]
set -uo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
db="/home/bridge/.local/state/bridge/bridge.db"
cron="/etc/cron.d/bridge-collect-dash"
systemd_dir=""
dash_url=""
max_age=900

while [ $# -gt 0 ]; do
  case "$1" in
    --db) db="$2"; shift 2 ;;
    --cron-file) cron="$2"; shift 2 ;;
    --systemd-dir) systemd_dir="$2"; shift 2 ;;
    --dash-url) dash_url="$2"; shift 2 ;;
    --max-age) max_age="$2"; shift 2 ;;
    -h|--help) sed -n '2,27p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 64 ;;
  esac
done

python3 - "$repo" "$db" "$cron" "$dash_url" "$max_age" "$systemd_dir" <<'PY'
import json
import os
import sqlite3
import sys
import time
import urllib.request

repo, db, cron, dash_url, max_age, systemd_dir = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], int(sys.argv[5]), sys.argv[6]
now_ms = int(time.time() * 1000)
results = []
db_pools = {}


def add(name, status, detail):
    results.append((name, status, detail))


def finish():
    for name, status, detail in results:
        print("%-7s %-30s %s" % (status, name, detail))
    npass = sum(1 for _, s, _ in results if s == "PASS")
    nfail = sum(1 for _, s, _ in results if s == "FAIL")
    nunknown = sum(1 for _, s, _ in results if s == "UNKNOWN")
    print("SUMMARY pass=%d fail=%d unknown=%d" % (npass, nfail, nunknown))
    sys.exit(1 if nfail else (2 if nunknown else 0))


def normalized_cron(path):
    with open(path, "r", errors="replace") as f:
        return [ln.rstrip() for ln in f if ln.strip() and not ln.lstrip().startswith("#")]


# 1. scheduler installed from the repo source: systemd timer form when
# --systemd-dir is given, otherwise the legacy cron file form.
if systemd_dir:
    for unit in ("bridge-collect-dash.service", "bridge-collect-dash.timer"):
        installed = os.path.join(systemd_dir, unit)
        source = os.path.join(repo, "deploy", "systemd", unit)
        if not os.path.exists(installed):
            add("systemd." + unit, "UNKNOWN", "%s: %s absent" % (systemd_dir, unit))
        elif not os.path.exists(source):
            add("systemd." + unit, "UNKNOWN", "repo source %s missing" % source)
        else:
            with open(installed, "rb") as f:
                got = f.read()
            with open(source, "rb") as f:
                want = f.read()
            if got == want:
                add("systemd." + unit, "PASS", "%s matches repo source" % unit)
            else:
                add("systemd." + unit, "FAIL", "%s drifted from repo source (rerun install.sh --ensure)" % unit)
else:
    source_cron = os.path.join(repo, "deploy", "cron", "bridge-collect-dash.cron")
    if not os.path.exists(cron):
        add("cron.installed", "UNKNOWN", "%s absent (not deployed/accessible here)" % cron)
    elif not os.path.exists(source_cron):
        add("cron.installed", "UNKNOWN", "repo source %s missing" % source_cron)
    elif normalized_cron(cron) == normalized_cron(source_cron):
        add("cron.installed", "PASS", "%s matches repo source" % cron)
    else:
        add("cron.installed", "FAIL", "%s drifted from repo source (rerun install.sh --enable)" % cron)

# 2/3. bridge.db observations and per-pool relay caliber.
if not os.path.exists(db):
    add("db.present", "UNKNOWN", "%s absent (not deployed/accessible here)" % db)
else:
    try:
        con = sqlite3.connect("file:%s?mode=ro" % db, uri=True, timeout=2)
        tables = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table'")}
    except Exception as e:
        add("db.present", "UNKNOWN", "read-only open failed: %s" % e)
    else:
        add("db.present", "PASS", db)
        if "source_observations" not in tables:
            add("db.observations", "UNKNOWN", "source_observations table missing (schema not collected yet)")
        else:
            obs = dict(con.execute("SELECT source, observed_at_ms FROM source_observations").fetchall())
            for src in ("components", "leases", "sessions", "events", "relay"):
                at = obs.get(src)
                if not at:
                    add("obs." + src, "UNKNOWN", "no observation row")
                    continue
                age = (now_ms - at) / 1000.0
                if age > max_age:
                    add("obs." + src, "FAIL", "stale age_s=%.0f > %d" % (age, max_age))
                else:
                    add("obs." + src, "PASS", "age_s=%.0f" % age)

        if "pool_watermark" not in tables:
            add("db.watermark", "UNKNOWN", "pool_watermark table missing (schema v9 not applied?)")
        else:
            rows = {}
            for pool, agents, observed, at in con.execute(
                    "SELECT pool,relay_agents,relay_observed,observed_at_ms FROM pool_watermark "
                    "WHERE observed_at_ms=(SELECT MAX(observed_at_ms) FROM pool_watermark)"):
                rows[pool] = (agents, bool(observed), at)
            db_pools = rows
            if not rows:
                add("db.watermark", "UNKNOWN", "no pool_watermark rows")
            for pool in ("colab", "kaggle", "resident"):
                r = rows.get(pool)
                if not r:
                    add("pool." + pool, "UNKNOWN", "no row (missing is not zero)")
                    continue
                agents, observed, at = r
                age = (now_ms - at) / 1000.0
                if age > max_age:
                    add("pool." + pool, "FAIL", "stale age_s=%.0f > %d" % (age, max_age))
                elif not observed:
                    add("pool." + pool, "UNKNOWN",
                        "relay unobserved, agents=%d is not a live measurement" % agents)
                else:
                    add("pool." + pool, "PASS", "relay_agents=%d age_s=%.0f" % (agents, age))

        if "relay_groups" not in tables:
            add("relay.groups", "UNKNOWN", "relay_groups table missing")
        else:
            total, bad = 0, 0
            n = 0
            for (meta,) in con.execute("SELECT metadata_json FROM relay_groups"):
                n += 1
                try:
                    g = json.loads(meta)
                    agents = g.get("agents")
                    if agents is None and isinstance(g.get("status"), dict):
                        agents = g["status"].get("agents")
                    if agents is None:
                        bad += 1
                    else:
                        total += int(agents)
                except Exception:
                    bad += 1
            if n == 0:
                add("relay.groups", "UNKNOWN", "no relay_groups rows")
            elif bad:
                add("relay.groups", "UNKNOWN", "%d/%d groups without agents metadata" % (bad, n))
            elif db_pools and all(observed for _, observed, _ in db_pools.values()):
                observed_sum = sum(a for a, o, _ in db_pools.values() if o)
                if observed_sum == total:
                    add("relay.groups", "PASS", "groups_agents=%d == pool_watermark sum" % total)
                else:
                    add("relay.groups", "FAIL",
                        "groups_agents=%d != pool_watermark sum=%d" % (total, observed_sum))
            else:
                add("relay.groups", "UNKNOWN",
                    "groups_agents=%d, per-pool caliber incomplete (unobserved pool)" % total)

# 4. dash HTTP API, when a URL is supplied.
if not dash_url:
    add("dash.api", "UNKNOWN", "--dash-url not given")
else:
    try:
        with urllib.request.urlopen(dash_url.rstrip("/") + "/api/state?full=1", timeout=5) as r:
            state = json.load(r)
    except Exception as e:
        add("dash.api", "UNKNOWN", "not reachable: %s" % e)
    else:
        add("dash.api", "PASS", dash_url)
        pools = {p.get("pool"): p for p in state.get("overview", {}).get("pools", [])}
        for name in ("colab", "kaggle", "local"):
            p = pools.get(name)
            if not p:
                add("dash." + name, "UNKNOWN", "pool absent from overview")
                continue
            if p.get("supply_status") == "ok" and p.get("relay_agents") is None:
                add("dash." + name, "FAIL", "supply_status=ok without relay_agents")
                continue
            if p.get("relay_agents") is None:
                add("dash." + name, "UNKNOWN",
                    "supply_status=%s relay unobserved" % p.get("supply_status"))
                continue
            add("dash." + name, "PASS", "relay_agents=%s status=%s age_s=%s" % (
                p.get("relay_agents"), p.get("supply_status"), p.get("supply_age_s")))
            wm_pool = "resident" if name == "local" else name
            row = db_pools.get(wm_pool)
            if row and row[1] and row[0] != p.get("relay_agents"):
                add("dash." + name + ".db_match", "FAIL",
                    "dash=%s db=%s" % (p.get("relay_agents"), row[0]))
        d = pools.get("device")
        if d:
            if d.get("relay_agents") is not None or d.get("supply_status") != "no_data":
                add("dash.device", "FAIL", "device must be no_data without relay_agents: %s" % d)
            else:
                add("dash.device", "PASS", "no_data without relay_agents")

finish()
PY
