#!/usr/bin/env bash
# Failing-first cold-start fixture for real relay_agents rows.
#
# Deploy form: absent DB + authoritative relay-status.json -> one real
# collect-dash round (the per-minute deploy cron entrypoint) -> unified DB.
# relay_groups/pool_watermark may already exist from the relay mirror, but a
# healthy writer must also materialize per-agent relay_agents rows carrying
# by_pool (colab/kaggle/resident) and freshness metadata. A second round must
# be idempotent, and the reader must surface stale rows as UNKNOWN.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/relay-agents-realrows.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
HOME_DIR="$WORK/home"
RELAY_STATUS="$WORK/relay-status.json"
mkdir -p "$HOME_DIR"
python3 - "$RELAY_STATUS" <<'PY'
import json, sys, time
now = int(time.time())
st = {
    "version": 1,
    "pid": 4242,
    "updated": now,
    "groups": [
        {"id": "18881", "listen": "0.0.0.0:18881", "enabled": True, "agents": 2,
         "members": ["colab-a", "colab-b"], "backends": ["colab-a", "colab-b"],
         "updated": now},
        {"id": "18882", "listen": "0.0.0.0:18882", "enabled": True, "agents": 1,
         "members": ["kaggle-a"], "backends": ["kaggle-a"], "updated": now},
        {"id": "18883", "listen": "0.0.0.0:18883", "enabled": True, "agents": 2,
         "members": ["local-a", "local-b"], "backends": ["local-a", "local-b"],
         "updated": now},
    ],
}
with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump(st, f)
PY

if [ -e "$DB" ]; then
  echo "FAIL: db must start absent: $DB" >&2
  exit 1
fi
echo "fixture_work=$WORK"
echo "db_before=ABSENT"

run_collect_round() {
  local round="$1"
  local log="$WORK/collect-round-${round}.log"
  local rc=0
  set +e
  HOME="$HOME_DIR" \
  BRIDGE_DB="$DB" \
  BRIDGE_RELAY_STATUS="$RELAY_STATUS" \
  "$BIN" db collect-dash -once \
    -db "$DB" \
    -relay-status "$RELAY_STATUS" \
    -backends "$WORK/missing-backends.json" \
    -leases "$WORK/missing-leases.json" \
    -colab-lease "$WORK/missing-colab-lease.json" \
    -kaggle-lease "$WORK/missing-kaggle-lease.json" \
    -modelscope-lease "$WORK/missing-modelscope-lease.json" \
    -modelscope-ai-lease "$WORK/missing-modelscope-ai-lease.json" \
    -sessions "$WORK/missing-sessions.jsonl" >"$log" 2>&1
  rc=$?
  set -e
  echo "collect_round_${round}_rc=$rc"
  cat "$log"
  if [ "$rc" -ne 0 ]; then
    echo "FAIL: collect round ${round} exited rc=$rc" >&2
    return "$rc"
  fi
}

run_collect_round 1
python3 - "$DB" <<'PY'
import json, sqlite3, sys
db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["relay_groups", "relay_agents", "pool_watermark"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("count %s=%d" % (t, counts[t]))
rows = con.execute(
    "SELECT name,state,last_seen_at,metadata_json FROM relay_agents ORDER BY name"
).fetchall()
for r in rows:
    print("row relay_agents=%r" % (r,))
if counts["relay_groups"] < 3:
    sys.exit("FAIL: relay_groups has %d rows, want >=3" % counts["relay_groups"])
if counts["relay_agents"] < 5:
    sys.exit("FAIL: relay_agents has %d rows after one collect round on empty DB (want 5 observed agents)" % counts["relay_agents"])
by_pool = {}
for name, state, seen, meta in rows:
    m = json.loads(meta or "{}")
    pool = m.get("pool") or m.get("by_pool")
    if not pool:
        sys.exit("FAIL: relay_agents row %r missing by_pool metadata: %s" % (name, meta))
    by_pool[pool] = by_pool.get(pool, 0) + 1
print("relay_agents_by_pool=%s" % json.dumps(by_pool, sort_keys=True))
if by_pool != {"colab": 2, "kaggle": 1, "resident": 2}:
    sys.exit("FAIL: by_pool=%r want colab=2 kaggle=1 resident=2" % by_pool)
PY

# Reader: keeper snapshot must expose relay_agents counts by pool (fresh=ok).
SNAP="$WORK/snapshot.json"
"$BIN" snapshot -bridge-db "$DB" \
  -disk-path "$WORK" -meminfo "$WORK/meminfo" -state-dir "$WORK/state" \
  -transcripts "$WORK/transcripts" -inbox "$WORK/inbox" >"$SNAP"
python3 - "$SNAP" <<'PY'
import json, sys
snap = json.load(open(sys.argv[1], encoding="utf-8"))
ra = snap.get("relay_agents") or {}
print("reader relay_agents=" + json.dumps(ra, sort_keys=True))
if ra.get("status") != "ok":
    sys.exit("FAIL: reader relay_agents status=%r want ok" % (ra.get("status"),))
if ra.get("by_pool") != {"colab": 2, "kaggle": 1, "resident": 2}:
    sys.exit("FAIL: reader by_pool=%r want colab=2 kaggle=1 resident=2" % (ra.get("by_pool"),))
PY

run_collect_round 2
python3 - "$DB" <<'PY'
import sqlite3, sys
db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["relay_groups", "relay_agents", "pool_watermark"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("count_after_restart %s=%d" % (t, counts[t]))
if counts["relay_agents"] != 5:
    sys.exit("FAIL: restart duplicated relay_agents rows: %r" % counts)
if counts["relay_groups"] != 3:
    sys.exit("FAIL: restart duplicated relay_groups rows: %r" % counts)
PY

# Stale reader: an old observation must be UNKNOWN, never a fresh count.
STALE_WORK="$WORK/stale"
mkdir -p "$STALE_WORK"
STALE_DB="$STALE_WORK/bridge.db"
STALE_STATUS="$STALE_WORK/relay-status.json"
python3 - "$STALE_STATUS" "$WORK/relay-status.json" <<'PY'
import json, sys, time
st = json.load(open(sys.argv[2], encoding="utf-8"))
old = int(time.time()) - 30 * 60
st["updated"] = old
for g in st["groups"]:
    g["updated"] = old
json.dump(st, open(sys.argv[1], "w", encoding="utf-8"))
PY
HOME="$HOME_DIR" "$BIN" db collect-dash -once -db "$STALE_DB" \
  -relay-status "$STALE_STATUS" \
  -backends "$STALE_WORK/missing-backends.json" \
  -leases "$STALE_WORK/missing-leases.json" \
  -colab-lease "$STALE_WORK/missing-colab-lease.json" \
  -kaggle-lease "$STALE_WORK/missing-kaggle-lease.json" \
  -modelscope-lease "$STALE_WORK/missing-modelscope-lease.json" \
  -modelscope-ai-lease "$STALE_WORK/missing-modelscope-ai-lease.json" \
  -sessions "$STALE_WORK/missing-sessions.jsonl" >"$STALE_WORK/collect.log" 2>&1 || {
    cat "$STALE_WORK/collect.log" >&2; exit 1; }
"$BIN" snapshot -bridge-db "$STALE_DB" \
  -disk-path "$STALE_WORK" -meminfo "$STALE_WORK/meminfo" -state-dir "$STALE_WORK/state" \
  -transcripts "$STALE_WORK/transcripts" -inbox "$STALE_WORK/inbox" >"$STALE_WORK/snapshot.json"
python3 - "$STALE_WORK/snapshot.json" <<'PY'
import json, sys
snap = json.load(open(sys.argv[1], encoding="utf-8"))
ra = snap.get("relay_agents") or {}
print("stale_reader relay_agents=" + json.dumps(ra, sort_keys=True))
if ra.get("status") != "stale":
    sys.exit("FAIL: stale reader status=%r want stale" % (ra.get("status"),))
if ra.get("by_pool"):
    sys.exit("FAIL: stale reader must not report fresh by_pool counts: %r" % (ra.get("by_pool"),))
PY
# Retention exit: explicit prune removes expired rows; missing DB must not be created.
PRUNE_DRY="$STALE_WORK/prune-dry.json"
"$BIN" db prune-relay-agents -db "$STALE_DB" -max-age-minutes 5 -dry-run -json >"$PRUNE_DRY"
python3 - "$PRUNE_DRY" <<'PY'
import json, sys
out = json.load(open(sys.argv[1], encoding="utf-8"))
p = out.get("prune") or {}
print("prune_dry=%s" % json.dumps(p, sort_keys=True))
if p.get("matched") != 5 or p.get("deleted") != 5 or p.get("remaining") != 5 or not p.get("dry_run"):
    sys.exit("FAIL: prune dry-run=%r want matched/deleted 5 remaining 5 dry_run true" % (p,))
PY
PRUNE_REAL="$STALE_WORK/prune-real.json"
"$BIN" db prune-relay-agents -db "$STALE_DB" -max-age-minutes 5 -json >"$PRUNE_REAL"
python3 - "$PRUNE_REAL" <<'PY'
import json, sys
out = json.load(open(sys.argv[1], encoding="utf-8"))
p = out.get("prune") or {}
print("prune_real=%s" % json.dumps(p, sort_keys=True))
if p.get("deleted") != 5 or p.get("remaining") != 0:
    sys.exit("FAIL: prune real=%r want deleted 5 remaining 0" % (p,))
PY
"$BIN" snapshot -bridge-db "$STALE_DB" \
  -disk-path "$STALE_WORK" -meminfo "$STALE_WORK/meminfo" -state-dir "$STALE_WORK/state" \
  -transcripts "$STALE_WORK/transcripts" -inbox "$STALE_WORK/inbox" >"$STALE_WORK/snapshot-after-prune.json"
python3 - "$STALE_WORK/snapshot-after-prune.json" <<'PY'
import json, sys
ra = (json.load(open(sys.argv[1], encoding="utf-8")).get("relay_agents") or {})
print("post_prune_reader=%s" % json.dumps(ra, sort_keys=True))
if ra.get("status") != "no_data" or ra.get("by_pool"):
    sys.exit("FAIL: post-prune reader=%r want no_data with no counts (0 rows is not a measured zero)" % (ra,))
PY
MISSING_PRUNE="$STALE_WORK/missing-prune.json"
MISSING_PRUNE_DB="$STALE_WORK/never-created.db"
"$BIN" db prune-relay-agents -db "$MISSING_PRUNE_DB" -dry-run -json >"$MISSING_PRUNE"
test ! -e "$MISSING_PRUNE_DB" || { echo "FAIL: prune-relay-agents created missing DB" >&2; exit 1; }
python3 - "$MISSING_PRUNE" <<'PY'
import json, sys
out = json.load(open(sys.argv[1], encoding="utf-8"))
print("missing_prune_db=" + json.dumps(bool(out.get("missing_db"))))
if not out.get("missing_db"):
    sys.exit("FAIL: missing DB prune did not report missing_db")
PY
echo "RESULT=PASS relay_agents_realrows_coldstart"
