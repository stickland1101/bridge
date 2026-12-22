#!/usr/bin/env bash
# Relay supply R5 smoke: a long stale outage must hold the watermark_stale
# alert for the configured window after the latest stale checkpoint, and the
# hold anchor must not slide forward on every recovery poll.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
TMP=$(mktemp -d /tmp/relay-supply-r5-smoke.XXXXXX)
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bridge"
STATE="$TMP/state"
DB="$STATE/bridge.db"
HOLD_MS=120000
mkdir -p "$STATE" "$TMP/tr"

echo "== build =="
(cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
echo "build_rc=0"

now=$(date +%s)
cat >"$TMP/backends.json" <<JSON
{"backends":[
 {"name":"colab-a","kind":"colab","session":true},
 {"name":"kaggle-a","kind":"kaggle","session":true},
 {"name":"local-a","local":true,"session":true}
]}
JSON
cat >"$TMP/leases.json" <<'JSON'
{"version":1,"leases":{}}
JSON
for f in colab kaggle modelscope; do
  printf '{"version":1,"leases":[]}\n' >"$TMP/$f.json"
done
printf '{"ts":%s,"id":"s1","kind":"START"}\n' "$now" >"$TMP/sessions.jsonl"
cat >"$TMP/relay-status.json" <<JSON
{"version":1,"updated":$now,"groups":[
 {"id":"18881","enabled":true,"agents":3,"members":["colab-a","colab-a-1","colab-a-2"],"backends":["colab-a"],"updated":$now},
 {"id":"18882","enabled":true,"agents":3,"members":["kaggle-a","kaggle-a-1","kaggle-a-2"],"backends":["kaggle-a"],"updated":$now},
 {"id":"18883","enabled":true,"agents":3,"members":["local-a","local-a-1","local-a-2"],"backends":["local-a"],"updated":$now}
]}
JSON

collect() {
  BRIDGE_STATE_DIR="$STATE" BRIDGE_SUPPLY_STALE_HOLD_MS="$HOLD_MS" "$BIN" db collect-dash -once -json \
    -db "$DB" -backends "$TMP/backends.json" -leases "$TMP/leases.json" \
    -colab-lease "$TMP/colab.json" -kaggle-lease "$TMP/kaggle.json" \
    -modelscope-lease "$TMP/modelscope.json" \
    -sessions "$TMP/sessions.jsonl" -relay-status "$TMP/relay-status.json" >/dev/null
}

supply_json() {
  "$BIN" db supply -db "$DB" -json
}

assert_stale_open() {
  python3 - "$1" "$2" <<'PY'
import json, sys
s = json.loads(sys.argv[1])
key = "watermark_stale:supply"
found = [a for a in s.get("open_alerts") or [] if a["dedupe_key"] == key]
assert found, ("missing open stale alert", s)
if sys.argv[2] != "-":
    want = int(sys.argv[2])
    got = found[0]["last_seen_at_ms"]
    assert got == want, ("hold anchor moved", got, want)
print("stale_open_rc=0 last_seen_at_ms=%d" % found[0]["last_seen_at_ms"])
PY
}

assert_stale_closed() {
  python3 - "$1" <<'PY'
import json, sys
s = json.loads(sys.argv[1])
keys = [a["dedupe_key"] for a in s.get("open_alerts") or []]
assert "watermark_stale:supply" not in keys, ("stale alert did not close", keys)
print("stale_closed_rc=0 open_alerts=%s" % keys)
PY
}

echo "== seed a round, then backdate it by 2h =="
collect
python3 - "$DB" <<'PY'
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("UPDATE pool_watermark SET observed_at_ms = observed_at_ms - 2*60*60*1000")
db.commit()
PY
echo backdate_rc=0

echo "== resume after the gap: stale alert opens =="
collect
assert_stale_open "$(supply_json)" -

echo "== simulate a long outage with a fresh stale checkpoint =="
anchor=$(python3 - "$DB" <<'PY'
import sqlite3, sys, time
db = sqlite3.connect(sys.argv[1])
now = int(time.time() * 1000)
anchor = now - 10_000
db.execute("UPDATE supply_alerts SET opened_at_ms=?, last_seen_at_ms=? WHERE dedupe_key='watermark_stale:supply' AND state='open'",
           (now - 2*60*60*1000, anchor))
db.commit()
print(anchor)
PY
)
echo "anchor_backdated_rc=0"

echo "== first recovery poll must hold, not close =="
collect
assert_stale_open "$(supply_json)" "$anchor"

echo "== second recovery poll must not slide the anchor =="
collect
assert_stale_open "$(supply_json)" "$anchor"

echo "== hold expiry closes the alert =="
python3 - "$DB" <<'PY'
import sqlite3, sys, time
db = sqlite3.connect(sys.argv[1])
db.execute("UPDATE supply_alerts SET last_seen_at_ms=? WHERE dedupe_key='watermark_stale:supply' AND state='open'",
           (int(time.time() * 1000) - 3*60*1000,))
db.commit()
PY
collect
assert_stale_closed "$(supply_json)"
echo "SMOKE_RC=0"
