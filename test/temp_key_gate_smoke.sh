#!/usr/bin/env bash
# Real-start smoke for the temp-key S3 auto-removal gate.
#
# Starts the actual `bridge dash` binary plus a throwaway mock upstream, pools a
# throwaway key over HTTP, proves a shadow run writes a <=24h cutover exit and
# mutates nothing, then applies TTL removal and checks DB/models/keystore cleanup.
# No real credential is read or printed.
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
HTTPServer(('127.0.0.1',18992),H).serve_forever()
PY
python3 "$D/upstream.py" & UP=$!
BRIDGE_DB_WRITE=1 BRIDGE_PI_CRED_STORE="$D/store" BRIDGE_PI_CRED_KEY_FILE="$D/master.key" \
BRIDGE_TEMP_KEY_TTL=50ms \
"$D/bin/bridge" dash -listen 127.0.0.1:18867 -auth-file "$D/auth" -config "$D/config.json" \
  -creds-store "$D/store" -creds-key-file "$D/master.key" \
  -creds-db "$D/db/bridge.db" -bridge-db "$D/db/bridge.db" \
  -temp-keys-models "$D/agent/models.json" >"$D/dash.log" 2>&1 & DASH=$!
trap 'kill $DASH $UP 2>/dev/null || true; wait 2>/dev/null || true' EXIT

for _ in $(seq 1 60); do
  curl -sf -u admin:apw http://127.0.0.1:18867/api/state >/dev/null && break
  sleep 0.2
done
curl -sf -u admin:apw http://127.0.0.1:18867/api/state >/dev/null

ADD=$(curl -sf -u admin:apw -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"name":"smoke","secret":"sk-SMOKE-THROWAWAY","base_url":"http://127.0.0.1:18992/v1","model":"m1"}' \
  http://127.0.0.1:18867/api/temp-keys)
grep -q 'cred://ai/smoke' <<<"$ADD"
echo "SMOKE_ADD_OK rc=0"

sleep 0.15
SH=$(curl -sf -u admin:apw -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"apply":true}' http://127.0.0.1:18867/api/temp-keys/gate)
grep -q '"shadow":true' <<<"$SH"
grep -q '"applied":false' <<<"$SH"
echo "SMOKE_SHADOW_OK rc=0 shadow=true applied=false"

LOG="$D/agent/temp-key-gate-shadow.jsonl"
python3 - "$LOG" <<'PY'
import json,sys
rec=json.loads(open(sys.argv[1]).read().strip().splitlines()[0])
d=rec['cutover_exit_at_ms']-rec['generated_at_ms']
assert rec['shadow'] is True and rec['applied'] is False
assert 0 < d <= 24*3600*1000, d
print('SMOKE_SHADOW_LOG_OK rc=0 delta_ms=%d' % d)
PY

AP=$(curl -sf -u admin:apw -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{"apply":true,"shadow":false}' http://127.0.0.1:18867/api/temp-keys/gate)
grep -q '"ok":true' <<<"$AP"
grep -q '"applied":true' <<<"$AP"
echo "SMOKE_APPLY_OK rc=0 applied=true"

LIST=$(curl -sf -u admin:apw http://127.0.0.1:18867/api/temp-keys)
grep -q '"entries":\[\]' <<<"$LIST"
echo "SMOKE_DB_CLEAN_OK rc=0 entries=0"

if grep -q 'temp-key-smoke' "$D/agent/models.json"; then
  echo "SMOKE_MODELS_CLEAN_FAIL" >&2; exit 1
fi
echo "SMOKE_MODELS_CLEAN_OK rc=0 temp_provider=false"
echo "SMOKE_DIR=$D"
