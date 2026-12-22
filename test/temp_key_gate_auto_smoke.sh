#!/usr/bin/env bash
# Real-start smoke for the temp-key S3 autonomous apply sweep.
#
# Starts the actual `bridge dash` binary and a throwaway mock upstream, pools a
# throwaway key, then waits for the background sweep (no gate HTTP request) to
# remove it after its short TTL. No real credential is read or printed.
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
HTTPServer(('127.0.0.1',18993),H).serve_forever()
PY
python3 "$D/upstream.py" & UP=$!
BRIDGE_DB_WRITE=1 BRIDGE_PI_CRED_STORE="$D/store" BRIDGE_PI_CRED_KEY_FILE="$D/master.key" \
BRIDGE_TEMP_KEY_TTL=1s BRIDGE_TEMP_KEY_GATE_SHADOW=false BRIDGE_TEMP_KEY_GATE_INTERVAL=100ms \
"$D/bin/bridge" dash -listen 127.0.0.1:18868 -auth-file "$D/auth" -config "$D/config.json" \
  -creds-store "$D/store" -creds-key-file "$D/master.key" \
  -creds-db "$D/db/bridge.db" -bridge-db "$D/db/bridge.db" \
  -temp-keys-models "$D/agent/models.json" >"$D/dash.log" 2>&1 & DASH=$!
trap 'kill $DASH $UP 2>/dev/null || true; wait 2>/dev/null || true' EXIT

for _ in $(seq 1 150); do
  curl -sf -u admin:apw http://127.0.0.1:18868/api/state >/dev/null && break
  sleep 0.2
done
curl -sf -u admin:apw http://127.0.0.1:18868/api/state >/dev/null
for _ in $(seq 1 50); do
  curl -s -o /dev/null http://127.0.0.1:18993/ && break
  sleep 0.1
done

ADD=$(curl -sf -u admin:apw -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"name":"autosmoke","secret":"sk-SMOKE-THROWAWAY","base_url":"http://127.0.0.1:18993/v1","model":"m1"}' \
  http://127.0.0.1:18868/api/temp-keys)
grep -q 'cred://ai/autosmoke' <<<"$ADD"
echo "SMOKE_AUTO_ADD_OK rc=0"

waited=0
for _ in $(seq 1 50); do
  LIST=$(curl -sf -u admin:apw http://127.0.0.1:18868/api/temp-keys)
  if grep -q '"entries":\[\]' <<<"$LIST"; then
    echo "SMOKE_AUTO_TTL_REMOVE_OK rc=0 waited_ms=$waited"
    break
  fi
  sleep 0.1
  waited=$((waited + 100))
done
if ! grep -q '"entries":\[\]' <<<"${LIST:-}"; then
  echo "SMOKE_AUTO_TTL_REMOVE_FAIL after ${waited}ms" >&2
  exit 1
fi

if grep -q 'temp-key-autosmoke' "$D/agent/models.json"; then
  echo "SMOKE_AUTO_MODELS_CLEAN_FAIL" >&2
  exit 1
fi
echo "SMOKE_AUTO_MODELS_CLEAN_OK rc=0 temp_provider=false"
echo "SMOKE_DIR=$D"
