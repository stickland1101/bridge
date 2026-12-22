#!/usr/bin/env bash
# Deploy-shape cold-start smoke for real dash_snapshots rows.
#
# Absent DB + authoritative legacy fixtures -> one real `bridge db collect-dash
# -once` round (the per-minute deploy entrypoint) -> unified DB has a real
# dash_snapshots row with bounded JSON payload -> keeper reader surfaces it.
# Also checks kill switch, stale/unknown honesty, missing DB no_data, and that
# historical rounds append rather than overwrite.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/dash-snapshots-realrows.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
BACKENDS="$WORK/backends.json"
LEASES="$WORK/leases.json"
COLAB="$WORK/colab-lease.json"
KAGGLE="$WORK/kaggle-lease.json"
MODELSCOPE="$WORK/modelscope-lease.json"
SESSIONS="$WORK/sessions.jsonl"
mkdir -p "$WORK/state"
python3 - "$BACKENDS" "$LEASES" "$COLAB" "$KAGGLE" "$MODELSCOPE" "$SESSIONS" <<'PY'
import json, sys
backends, leases, colab, kaggle, modelscope, sessions = sys.argv[1:]
json.dump({"backends": [
    {"name": "local-a", "local": True, "priority": 10, "session": True, "exec": True, "max_concurrent": 2},
    {"name": "colab-a", "url": "http://127.0.0.1:19001", "priority": 5, "kind": "colab", "session": True, "max_concurrent": 1},
]}, open(backends, "w", encoding="utf-8"))
json.dump({"version": 1, "leases": {"k1": {
    "key": "k1", "agent": "pi", "backend": "local", "mode": "local", "pid": 123,
    "created_at": 1700000000, "heartbeat_at": 1700000005,
    "session_id": "secret-session", "resume_token": "secret-token",
}}}, open(leases, "w", encoding="utf-8"))
json.dump({"version": 1, "leases": [{
    "id": "cl1", "backend": "colab-a", "status": "active", "role": "active",
    "started": 1700000000, "updated": 1700000005, "expires_at": 1700003600,
}]}, open(colab, "w", encoding="utf-8"))
json.dump({"version": 1, "leases": []}, open(kaggle, "w", encoding="utf-8"))
json.dump({"version": 1, "leases": []}, open(modelscope, "w", encoding="utf-8"))
with open(sessions, "w", encoding="utf-8") as f:
    f.write("\n".join([
        '{"ts":1700000000,"id":"s1","kind":"START","trace":"tr-1"}',
        '{"ts":1700000001,"id":"s1","kind":"CONNECT","backend":"colab-a","trace":"tr-1"}',
        '{"ts":1700000005,"id":"s1","kind":"END","backend":"colab-a","code":0,"trace":"tr-1","ms":5000}',
    ]) + "\n")
PY

if [ -e "$DB" ]; then
  echo "FAIL: db must start absent: $DB" >&2
  exit 1
fi
echo "fixture_work=$WORK"
echo "db_before=ABSENT"

run_collect_round() {
  local round="$1" db="$2" log="$3" extra="${4:-}"
  local rc=0
  set +e
  # shellcheck disable=SC2086
  env $extra "$BIN" db collect-dash -once \
    -db "$db" \
    -backends "$BACKENDS" -leases "$LEASES" -colab-lease "$COLAB" \
    -kaggle-lease "$KAGGLE" -modelscope-lease "$MODELSCOPE" \
    -sessions "$SESSIONS" >"$log" 2>&1
  rc=$?
  set -e
  echo "collect_round_${round}_rc=$rc"
  cat "$log"
  if [ "$rc" -ne 0 ]; then
    echo "FAIL: collect round ${round} exited rc=$rc" >&2
    return "$rc"
  fi
}

run_collect_round 1 "$DB" "$WORK/collect-round-1.log"
python3 - "$DB" <<'PY'
import json, sqlite3, sys
db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["backends", "leases", "sessions", "events", "source_observations", "dash_snapshots"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("count %s=%d" % (t, counts[t]))
if counts["backends"] != 2 or counts["leases"] != 2 or counts["sessions"] != 1 or counts["events"] != 3:
    sys.exit("FAIL: domain rows=%r" % counts)
if counts["source_observations"] != 4:
    sys.exit("FAIL: source_observations=%d want 4" % counts["source_observations"])
if counts["dash_snapshots"] != 1:
    sys.exit("FAIL: dash_snapshots has %d rows after one collect round on empty DB (want 1)" % counts["dash_snapshots"])
row = con.execute(
    "SELECT snapshot_id,collected_at,source,instance_id,rev,payload_json,created_at FROM dash_snapshots"
).fetchone()
sid, collected_at, source, instance, rev, payload, created_at = row
print("row dash_snapshots=%r" % (row,))
if not sid or source != "bridge" or not instance or len(rev) != 64:
    sys.exit("FAIL: invalid dash_snapshots identity columns: %r" % (row,))
if collected_at <= 0 or created_at <= 0 or len(payload.encode()) > 65536:
    sys.exit("FAIL: invalid timestamp/oversize payload")
if "secret-token" in payload or "secret-session" in payload or "resume_token" in payload:
    sys.exit("FAIL: dash_snapshots payload leaked legacy credentials: %s" % payload)
p = json.loads(payload)
if p.get("version") != 1 or p.get("observed_at_ms") != collected_at:
    sys.exit("FAIL: payload header=%r want version=1 observed_at_ms=%d" % (p, collected_at))
if (p.get("components") or {}).get("rows") != 2 or (p.get("leases") or {}).get("rows") != 2:
    sys.exit("FAIL: payload domain counts=%r want components=2 leases=2" % (p,))
PY

SNAP="$WORK/snapshot.json"
"$BIN" snapshot -bridge-db "$DB" \
  -disk-path "$WORK" -meminfo "$WORK/meminfo" -state-dir "$WORK/state" \
  -transcripts "$WORK/transcripts" -inbox "$WORK/inbox" >"$SNAP"
python3 - "$SNAP" "$DB" <<'PY'
import json, sqlite3, sys
snap = json.load(open(sys.argv[1], encoding="utf-8"))
ds = snap.get("dash_snapshots") or {}
print("reader dash_snapshots=" + json.dumps(ds, sort_keys=True))
if ds.get("status") != "ok" or not ds.get("latest"):
    sys.exit("FAIL: reader dash_snapshots=%r want status ok with latest" % (ds,))
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[2], uri=True)
sid, payload = con.execute("SELECT snapshot_id,payload_json FROM dash_snapshots").fetchone()
latest = ds["latest"]
if latest.get("snapshot_id") != sid or latest.get("payload") != json.loads(payload):
    sys.exit("FAIL: reader latest=%r does not match DB row %s" % (latest, sid))
if latest.get("source") != "bridge" or len(latest.get("rev", "")) != 64:
    sys.exit("FAIL: reader latest metadata=%r" % (latest,))
PY

sleep 0.02
run_collect_round 2 "$DB" "$WORK/collect-round-2.log"
python3 - "$DB" <<'PY'
import sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
n = con.execute("SELECT COUNT(*) FROM dash_snapshots").fetchone()[0]
print("count_after_round2 dash_snapshots=%d" % n)
if n != 2:
    sys.exit("FAIL: second observed collect round should append history (got %d, want 2)" % n)
PY

# Kill switch: domain collection stays live, snapshot writer is off.
OFF_DB="$WORK/off/bridge.db"
mkdir -p "$WORK/off"
run_collect_round off "$OFF_DB" "$WORK/collect-off.log" "BRIDGE_DASH_SNAPSHOTS_WRITE=0"
python3 - "$OFF_DB" <<'PY'
import sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
b = con.execute("SELECT COUNT(*) FROM backends").fetchone()[0]
n = con.execute("SELECT COUNT(*) FROM dash_snapshots").fetchone()[0]
print("kill_switch backends=%d dash_snapshots=%d" % (b, n))
if b != 2 or n != 0:
    sys.exit("FAIL: kill switch backends=%d dash_snapshots=%d want 2/0" % (b, n))
PY
"$BIN" snapshot -bridge-db "$OFF_DB" \
  -disk-path "$WORK" -meminfo "$WORK/meminfo" -state-dir "$WORK/off/state" \
  -transcripts "$WORK/transcripts" -inbox "$WORK/inbox" >"$WORK/off/snapshot.json"
python3 - "$WORK/off/snapshot.json" <<'PY'
import json, sys
ds = (json.load(open(sys.argv[1], encoding="utf-8")).get("dash_snapshots") or {})
print("kill_switch_reader=" + json.dumps(ds, sort_keys=True))
if ds.get("status") != "no_data" or ds.get("latest"):
    sys.exit("FAIL: kill switch reader=%r want no_data without latest" % (ds,))
PY

# Stale snapshot: old collected_at must be UNKNOWN (stale), never fresh counts.
STALE_DB="$WORK/stale/bridge.db"
mkdir -p "$WORK/stale"
cp "$DB" "$STALE_DB"
python3 - "$STALE_DB" <<'PY'
import sqlite3, sys, time
con = sqlite3.connect(sys.argv[1])
old = int(time.time() * 1000) - 30 * 60 * 1000
con.execute("UPDATE dash_snapshots SET collected_at=?", (old,))
con.commit()
con.close()
PY
"$BIN" snapshot -bridge-db "$STALE_DB" \
  -disk-path "$WORK" -meminfo "$WORK/meminfo" -state-dir "$WORK/stale/state" \
  -transcripts "$WORK/transcripts" -inbox "$WORK/inbox" >"$WORK/stale/snapshot.json"
python3 - "$WORK/stale/snapshot.json" <<'PY'
import json, sys
ds = (json.load(open(sys.argv[1], encoding="utf-8")).get("dash_snapshots") or {})
print("stale_reader=" + json.dumps(ds, sort_keys=True))
if ds.get("status") != "stale" or ds.get("latest"):
    sys.exit("FAIL: stale reader=%r want status stale without latest" % (ds,))
PY

# Missing DB reader must report no_data and must not create sidecars/DB.
MISSING_DB="$WORK/missing/never-created.db"
"$BIN" snapshot -bridge-db "$MISSING_DB" \
  -disk-path "$WORK" -meminfo "$WORK/meminfo" -state-dir "$WORK/missing/state" \
  -transcripts "$WORK/transcripts" -inbox "$WORK/inbox" >"$WORK/missing-snapshot.json"
test ! -e "$MISSING_DB" || { echo "FAIL: reader created missing DB" >&2; exit 1; }
python3 - "$WORK/missing-snapshot.json" <<'PY'
import json, sys
ds = (json.load(open(sys.argv[1], encoding="utf-8")).get("dash_snapshots") or {})
print("missing_db_reader=" + json.dumps(ds, sort_keys=True))
if ds.get("status") != "no_data" or ds.get("latest"):
    sys.exit("FAIL: missing DB reader=%r want no_data without latest" % (ds,))
PY
echo "RESULT=PASS dash_snapshots_realrows_coldstart"
