#!/usr/bin/env bash
# Real cred-broker smoke for the single-window manifest conversion route.
# Starts the broker binary with an ephemeral 0600 master key and a local
# loopback mock of POST /app-manifests/{code}/conversions. The generated RSA
# key and PEM live only in the mock process and encrypted broker state.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BASE_TMP="${TMPDIR:-/tmp}"
SMOKE_DIR=$(mktemp -d "$BASE_TMP/cred-manifest-smoke-XXXXXX")
chmod 700 "$SMOKE_DIR"
BROKER_PID=""
MOCK_PID=""
cleanup() {
  if [ -n "$BROKER_PID" ]; then kill "$BROKER_PID" 2>/dev/null || true; wait "$BROKER_PID" 2>/dev/null || true; fi
  if [ -n "$MOCK_PID" ]; then kill "$MOCK_PID" 2>/dev/null || true; wait "$MOCK_PID" 2>/dev/null || true; fi
  rm -rf "$SMOKE_DIR"
}
trap cleanup EXIT

cd "$ROOT"
go build -o "$SMOKE_DIR/cred-broker" ./cmd/cred-broker

mkdir -p "$SMOKE_DIR/state" "$SMOKE_DIR/home"
python3 - "$SMOKE_DIR/master.key" <<'PY'
import os, sys
path = sys.argv[1]
fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
with os.fdopen(fd, "wb") as f:
    f.write(os.urandom(32))
PY

python3 - "$SMOKE_DIR" <<'PY' >"$SMOKE_DIR/mock.log" 2>&1 &
import json, os, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from cryptography.hazmat.primitives.asymmetric import rsa
from cryptography.hazmat.primitives import serialization

outdir = sys.argv[1]
key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
pem = key.private_bytes(
    serialization.Encoding.PEM,
    serialization.PrivateFormat.TraditionalOpenSSL,
    serialization.NoEncryption(),
).decode()

class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0") or "0")
        if n:
            self.rfile.read(n)
        hit = {
            "method": "POST",
            "path": self.path,
            "has_authorization": bool(self.headers.get("Authorization")),
        }
        with open(os.path.join(outdir, "mock-hits.jsonl"), "a") as f:
            f.write(json.dumps(hit, separators=(",", ":")) + "\n")
        if self.path != "/app-manifests/smoke-code/conversions":
            self.send_response(404)
            self.end_headers()
            return
        body = json.dumps({"id": 424242, "pem": pem}).encode()
        self.send_response(201)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass

srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(os.path.join(outdir, "mock.port"), "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
MOCK_PID=$!

for _ in $(seq 1 100); do
  [ -s "$SMOKE_DIR/mock.port" ] && break
  sleep 0.1
done
if [ ! -s "$SMOKE_DIR/mock.port" ]; then
  echo "mock_start_failed"
  exit 1
fi
MOCK_PORT=$(cat "$SMOKE_DIR/mock.port")
DATA_PORT=$(python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
)

cat >"$SMOKE_DIR/broker.json" <<JSON
{
  "data_addr": "127.0.0.1:$DATA_PORT",
  "admin_socket": "$SMOKE_DIR/broker.sock",
  "state_dir": "$SMOKE_DIR/state",
  "keystore": true,
  "key_file": "$SMOKE_DIR/master.key",
  "manifest_wizard": true,
  "manifest_api_base": "http://127.0.0.1:$MOCK_PORT"
}
JSON
chmod 600 "$SMOKE_DIR/broker.json"

BRIDGE_DB="$SMOKE_DIR/state/bridge.db" \
BRIDGE_CRED_EVENTS_SPOOL="$SMOKE_DIR/state/spool.jsonl" \
HOME="$SMOKE_DIR/home" \
  "$SMOKE_DIR/cred-broker" -config "$SMOKE_DIR/broker.json" >"$SMOKE_DIR/broker.log" 2>&1 &
BROKER_PID=$!

for _ in $(seq 1 150); do
  if [ -S "$SMOKE_DIR/broker.sock" ]; then break; fi
  if ! kill -0 "$BROKER_PID" 2>/dev/null; then
    echo "broker_exited_early"
    sed -n '1,40p' "$SMOKE_DIR/broker.log"
    exit 1
  fi
  sleep 0.1
done
if [ ! -S "$SMOKE_DIR/broker.sock" ]; then
  echo "broker_socket_missing"
  exit 1
fi
grep -q 'manifest wizard enabled' "$SMOKE_DIR/broker.log"

RESP=$(curl -sS --unix-socket "$SMOKE_DIR/broker.sock" \
  -H 'Content-Type: application/json' \
  -d '{"actor":"smoke-admin","code":"smoke-code"}' \
  -w $'\nHTTP_CODE:%{http_code}' \
  http://localhost/v1/keystore/app-manifests/convert)
BODY=${RESP%$'\n'HTTP_CODE:*}
HTTP_CODE=${RESP##*$'\n'HTTP_CODE:}
if [ "$HTTP_CODE" != "200" ]; then
  echo "conversion_http_code=$HTTP_CODE"
  echo "conversion_response=$BODY"
  exit 1
fi
printf '%s' "$BODY" | grep -q '"ok":true'
printf '%s' "$BODY" | grep -q '"app_id":424242'
printf '%s' "$BODY" | grep -q '"kind":"git_app"'
if printf '%s' "$BODY" | grep -q 'PRIVATE KEY'; then
  echo "response_leaked_pem"
  exit 1
fi
if grep -rq 'PRIVATE KEY' "$SMOKE_DIR/state" "$SMOKE_DIR/broker.log"; then
  echo "state_or_log_leaked_pem"
  exit 1
fi

DATA_CODE=$(curl -sS -o /dev/null -w '%{http_code}' \
  -H 'Content-Type: application/json' \
  -d '{"actor":"smoke-admin","code":"smoke-code"}' \
  "http://127.0.0.1:$DATA_PORT/v1/keystore/app-manifests/convert")
[ "$DATA_CODE" = "404" ]

python3 - "$SMOKE_DIR/mock-hits.jsonl" <<'PY'
import json, sys
hits = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
assert hits == [{"method": "POST", "path": "/app-manifests/smoke-code/conversions", "has_authorization": False}], hits
PY

echo "SMOKE_RESPONSE=$BODY"
echo "SMOKE_CONVERSION_HTTP=$HTTP_CODE"
echo "SMOKE_DATA_PLANE_ROUTE_HTTP=$DATA_CODE"
echo "SMOKE_MOCK_HITS=1"
echo "SMOKE_MOCK_PATH=/app-manifests/smoke-code/conversions"
echo "SMOKE_MOCK_AUTHORIZATION_HEADER=false"
echo "SMOKE_PEM_IN_RESPONSE=false"
echo "SMOKE_PEM_IN_STATE_OR_LOG=false"
echo "SMOKE_RC=0"
