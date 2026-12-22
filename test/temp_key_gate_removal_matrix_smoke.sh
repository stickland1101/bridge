#!/usr/bin/env bash
# Real-start smoke for the S3 removal matrix: probe consecutive failures must
# clear the pool row and the generated models.json provider, auth isolation must
# drop only the projection and keep the row, and isolation grace must then
# remove the row + projection. Uses a throwaway key and a mock upstream only.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
D=${SMOKE_DIR:-$(mktemp -d)}
mkdir -p "$D"/{bin,store,db,agent}
cd "$ROOT"

go build -o "$D/bin/bridge" ./cmd/bridge
head -c 32 /dev/urandom > "$D/master.key"
chmod 600 "$D/master.key"
printf 'admin:apw\n' > "$D/auth"
chmod 600 "$D/auth"
printf '{"providers":{}}\n' > "$D/agent/models.json"
printf '{}\n' > "$D/config.json"

cat > "$D/upstream.py" <<'PY'
import json
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        n=int(self.headers.get('Content-Length','0')); body=json.loads(self.rfile.read(n) or b'{}')
        if 'tools' in body:
            msg={"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"bridge_health_probe","arguments":"{\"ping\":\"ok\"}"}}]}
        else:
            msg={"role":"assistant","content":"OK"}
        raw=json.dumps({"choices":[{"message":msg}]}).encode()
        self.send_response(200); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(raw))); self.end_headers(); self.wfile.write(raw)
HTTPServer(('127.0.0.1',18994),H).serve_forever()
PY
python3 "$D/upstream.py" & UP=$!
BRIDGE_DB_WRITE=1 BRIDGE_PI_CRED_STORE="$D/store" BRIDGE_PI_CRED_KEY_FILE="$D/master.key" \
BRIDGE_TEMP_KEY_TTL=1h BRIDGE_TEMP_KEY_GATE_SHADOW=false BRIDGE_TEMP_KEY_GATE_INTERVAL=100ms \
"$D/bin/bridge" dash -listen 127.0.0.1:18869 -auth-file "$D/auth" -config "$D/config.json" \
  -creds-store "$D/store" -creds-key-file "$D/master.key" \
  -creds-db "$D/db/bridge.db" -bridge-db "$D/db/bridge.db" \
  -temp-keys-models "$D/agent/models.json" >"$D/dash.log" 2>&1 & DASH=$!
trap 'kill $DASH $UP 2>/dev/null || true; wait 2>/dev/null || true' EXIT

for _ in $(seq 1 150); do
  curl -sf -u admin:apw http://127.0.0.1:18869/api/state >/dev/null && break
  sleep 0.2
done
curl -sf -u admin:apw http://127.0.0.1:18869/api/state >/dev/null

add_key() {
  local name=$1
  local out
  out=$(curl -sf -u admin:apw -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
    -d "{\"name\":\"$name\",\"secret\":\"sk-SMOKE-THROWAWAY\",\"base_url\":\"http://127.0.0.1:18994/v1\",\"model\":\"m1\"}" \
    http://127.0.0.1:18869/api/temp-keys)
  grep -q "cred://ai/$name" <<<"$out"
}

db_exec() {
  python3 - "$D/db/bridge.db" "$1" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1], timeout=10)
con.execute(sys.argv[2])
con.commit()
con.close()
PY
}

db_state() {
  python3 - "$D/db/bridge.db" "$1" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1], timeout=10)
row = con.execute("select state from temp_key_pool where name=?", (sys.argv[2],)).fetchone()
con.close()
print(row[0] if row else "")
PY
}

models_has() {
  grep -q "temp-key-$1" "$D/agent/models.json"
}

add_key probesmoke
db_exec "update temp_key_pool set probe_status='upstream_down', consecutive_failures=3 where name='probesmoke'"
removed=0
for _ in $(seq 1 100); do
  if [ -z "$(db_state probesmoke)" ] && ! models_has probesmoke; then removed=1; break; fi
  sleep 0.1
done
if [ "$removed" != 1 ]; then
  echo "SMOKE_PROBE_REMOVE_FAIL state=$(db_state probesmoke)" >&2
  exit 1
fi
echo "SMOKE_PROBE_REMOVE_OK rc=0 db_row=false models=false"

add_key authsmoke
db_exec "update temp_key_pool set probe_status='auth_disabled', consecutive_failures=1 where name='authsmoke'"
isolated=0
for _ in $(seq 1 100); do
  if [ "$(db_state authsmoke)" = isolated ] && ! models_has authsmoke; then isolated=1; break; fi
  sleep 0.1
done
if [ "$isolated" != 1 ]; then
  echo "SMOKE_AUTH_ISOLATE_FAIL state=$(db_state authsmoke)" >&2
  exit 1
fi
echo "SMOKE_AUTH_ISOLATE_OK rc=0 db_row=true models=false"

db_exec "update temp_key_pool set isolated_at_ms=strftime('%s','now')*1000-7200000 where name='authsmoke'"
grace_removed=0
for _ in $(seq 1 100); do
  if [ -z "$(db_state authsmoke)" ] && ! models_has authsmoke; then grace_removed=1; break; fi
  sleep 0.1
done
if [ "$grace_removed" != 1 ]; then
  echo "SMOKE_AUTH_GRACE_REMOVE_FAIL state=$(db_state authsmoke)" >&2
  exit 1
fi
echo "SMOKE_AUTH_GRACE_REMOVE_OK rc=0 db_row=false models=false"
echo "SMOKE_DIR=$D"
