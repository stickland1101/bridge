#!/usr/bin/env bash
# Relay-supply R6 smoke: real collect-dash writes pool_watermark, then the real
# `bridge db supply` CLI must render a missing/unobserved pool as UNKNOWN and
# the -max-age gate must refuse it. No production config is read or changed.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
TMP=$(mktemp -d "${TMPDIR:-/tmp}/relay-supply-r6.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bridge"
STATE="$TMP/state"
DB="$STATE/bridge.db"
UNOBS="$STATE/unobserved.db"
MISSING="$STATE/missing.db"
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

echo "== real collect-dash writes a real watermark row =="
BRIDGE_STATE_DIR="$STATE" "$BIN" db collect-dash -once -json \
  -db "$DB" -backends "$TMP/backends.json" -leases "$TMP/leases.json" \
  -colab-lease "$TMP/colab.json" -kaggle-lease "$TMP/kaggle.json" \
  -modelscope-lease "$TMP/modelscope.json" \
  -sessions "$TMP/sessions.jsonl" -relay-status "$TMP/relay-status.json" >"$TMP/collect.json"
echo "collect_rc=0"

"$BIN" db supply -db "$DB" >"$TMP/fresh.out"
cat "$TMP/fresh.out"
grep -q 'colab=3' "$TMP/fresh.out"
grep -q 'kaggle=3' "$TMP/fresh.out"
grep -q 'resident=3' "$TMP/fresh.out"
"$BIN" db supply -db "$DB" -max-age 5m >"$TMP/fresh-age.out"
echo "fresh_max_age_rc=0"

echo "== unobserved relay is UNKNOWN, not zero =="
python3 - "$DB" "$UNOBS" <<'PY'
import sqlite3, sys
src, dst = sys.argv[1], sys.argv[2]
s = sqlite3.connect(src)
d = sqlite3.connect(dst)
s.backup(d)
d.execute("UPDATE pool_watermark SET relay_observed=0 WHERE pool='kaggle'")
d.commit()
d.close(); s.close()
PY
"$BIN" db supply -db "$UNOBS" >"$TMP/unobserved.out"
cat "$TMP/unobserved.out"
grep -q 'kaggle=UNKNOWN' "$TMP/unobserved.out"
if grep -q 'kaggle=0' "$TMP/unobserved.out"; then
  echo "unobserved kaggle was rendered as 0" >&2
  exit 1
fi
set +e
"$BIN" db supply -db "$UNOBS" -max-age 5m >"$TMP/unobserved-age.out" 2>"$TMP/unobserved-age.err"
rc=$?
set -e
cat "$TMP/unobserved-age.out" "$TMP/unobserved-age.err"
test "$rc" -eq 1
grep -q 'kaggle' "$TMP/unobserved-age.err"
grep -q 'UNKNOWN' "$TMP/unobserved-age.err"
echo "unobserved_max_age_rc=$rc"

echo "== a missing pool row is stale, not omitted =="
python3 - "$DB" "$MISSING" <<'PY'
import sqlite3, sys
src, dst = sys.argv[1], sys.argv[2]
s = sqlite3.connect(src)
d = sqlite3.connect(dst)
s.backup(d)
d.execute("DELETE FROM pool_watermark WHERE pool='kaggle' AND observed_at_ms=(SELECT MAX(observed_at_ms) FROM pool_watermark)")
d.commit()
d.close(); s.close()
PY
"$BIN" db supply -db "$MISSING" >"$TMP/missing.out"
cat "$TMP/missing.out"
grep -q 'kaggle=UNKNOWN' "$TMP/missing.out"
set +e
"$BIN" db supply -db "$MISSING" -max-age 5m >"$TMP/missing-age.out" 2>"$TMP/missing-age.err"
rc=$?
set -e
cat "$TMP/missing-age.out" "$TMP/missing-age.err"
test "$rc" -eq 1
grep -q 'kaggle' "$TMP/missing-age.err"
grep -q 'no row' "$TMP/missing-age.err"
echo "missing_max_age_rc=$rc"

echo "SMOKE_RC=0"
