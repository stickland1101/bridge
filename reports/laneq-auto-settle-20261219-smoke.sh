#!/usr/bin/env bash
set -u
BR=${BR:-/tmp/laneqsettle-bridge}
D=$(mktemp -d /tmp/laneqsettle-smoke.XXXXXX)
echo "SMOKE_DIR=$D"
mkdir -p "$D/state" "$D/inbox/lane-smoke" "$D/transcripts/pool-a"
cat > "$D/fake_server.py" <<'PY'
import json, os, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def _send(self, obj, code=200):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def do_GET(self):
        if self.path.startswith("/v1/health"):
            self._send({"ok": True, "name": "fake", "session": True,
                        "max_sessions": 1, "sessions": 0, "max_jobs": 4})
        else:
            self._send({"error": "not found"}, 404)
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n)
        try:
            req = json.loads(raw or b"{}")
        except Exception:
            req = {}
        did = req.get("dispatch_id") or "unknown"
        self._send({"external_id": "ext-" + did, "session_id": "sess-" + did,
                    "detail": "fake dispatch accepted"})

srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(sys.argv[1], "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$D/fake_server.py" "$D/port" &
SRV_PID=$!
for i in $(seq 1 50); do [ -s "$D/port" ] && break; sleep 0.1; done
PORT=$(cat "$D/port")
echo "FAKE_SERVER_PID=$SRV_PID PORT=$PORT"
cat > "$D/backends.json" <<JSON
{"backends":[{"name":"fake","url":"http://127.0.0.1:$PORT","session":true,"exec":true,
"max_concurrent":4,"env_tier":"prod","agents":["pi"]}],"health_ttl_s":1}
JSON
export BRIDGE_LANE_DISPATCH_TOKEN=smoke-token
DB="$D/q.db"; LEDGER="$D/dispatch-ledger.jsonl"
echo '--- enqueue #1 ---'
"$BR" laneq enqueue -db "$DB" -ledger "$LEDGER" -dispatch-id d-smoke-1 -agent pi -dir /tmp -lane-id lane-smoke -prompt 'smoke first'; echo "rc=$?"
echo '--- enqueue #2 ---'
"$BR" laneq enqueue -db "$DB" -ledger "$LEDGER" -dispatch-id d-smoke-2 -agent pi -dir /tmp -lane-id lane-smoke -prompt 'smoke second'; echo "rc=$?"
"$BR" laneq serve -db "$DB" -ledger "$LEDGER" -config "$D/backends.json" \
  -dispatch-url "http://127.0.0.1:$PORT/dispatch" -interval 1s -max-batch 4 \
  -inbox-root "$D/inbox" -inbox-watermark "$D/state/inbox-watermark.json" \
  -settle-transcripts "$D/transcripts" -settle-after 5s -settle-zombie-after 10m \
  -settle-spawn-after 10m -settle-blocked-grace 10m > "$D/serve.log" 2>&1 &
SERVE_PID=$!
echo "SERVE_PID=$SERVE_PID"
cleanup() { kill "$SERVE_PID" "$SRV_PID" 2>/dev/null; wait 2>/dev/null; }
trap cleanup EXIT

wait_state() { # dispatch-id state timeout-s
  local want_id="$1" want_state="$2" timeout="$3" i
  for i in $(seq 1 $((timeout*5))); do
    if "$BR" laneq list -db "$DB" -ledger "$LEDGER" -json 2>/dev/null | python3 -c '
import json,sys
d=json.load(sys.stdin).get("tickets",[]); wid,ws=sys.argv[1],sys.argv[2]
for t in d:
    if t.get("dispatch_id")==wid and t.get("state")==ws: sys.exit(0)
sys.exit(1)' "$want_id" "$want_state"; then return 0; fi
    sleep 0.2
  done
  return 1
}
wait_dispatched() { # dispatch-id timeout
  local want_id="$1" timeout="$2" i
  for i in $(seq 1 $((timeout*5))); do
    if "$BR" laneq list -db "$DB" -ledger "$LEDGER" -json 2>/dev/null | python3 -c '
import json,sys
d=json.load(sys.stdin).get("tickets",[]); wid=sys.argv[1]
for t in d:
    if t.get("dispatch_id")==wid and t.get("state")=="dispatched": sys.exit(0)
sys.exit(1)' "$want_id"; then return 0; fi
    sleep 0.2
  done
  return 1
}
write_evidence() { # dispatch-id
  local did="$1" ext="ext-$1"
  cat > "$D/transcripts/pool-a/$ext.jsonl" <<JSONL
{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash"}}
{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"smoke finished"}}}
{"k":"turn_end","p":{"stopReason":"end_turn"}}
JSONL
  printf '{"external_id":"%s","kind":"done","seq":1}\n' "$ext" > "$D/inbox/lane-smoke/1-done-20261218T000000Z.json"
}

wait_dispatched d-smoke-1 15 || { echo "TIMEOUT waiting d-smoke-1 dispatched"; cat "$D/serve.log"; exit 1; }
echo '--- d-smoke-1 dispatched; writing transcript+inbox ---'
write_evidence d-smoke-1
wait_state d-smoke-1 completed 15 || { echo "TIMEOUT waiting d-smoke-1 completed"; cat "$D/serve.log"; exit 1; }
echo '--- d-smoke-1 auto-settled completed ---'
wait_dispatched d-smoke-2 45 || { echo "TIMEOUT waiting d-smoke-2 dispatched (refill)"; cat "$D/serve.log"; exit 1; }
echo '--- d-smoke-2 dispatched by refill; writing transcript+inbox ---'
write_evidence d-smoke-2
wait_state d-smoke-2 completed 15 || { echo "TIMEOUT waiting d-smoke-2 completed"; cat "$D/serve.log"; exit 1; }
echo '--- d-smoke-2 auto-settled completed ---'
sleep 1
echo '--- laneq list -json ---'
"$BR" laneq list -db "$DB" -ledger "$LEDGER" -json
echo '--- serve.log (settle/tick lines) ---'
grep -E 'settle|tick|dispatch' "$D/serve.log" | tail -40
echo '--- events for d-smoke-1 ---'
"$BR" laneq list -db "$DB" -ledger "$LEDGER" -json >/dev/null
python3 - "$DB" <<'PY'
import sqlite3, sys
db=sqlite3.connect(sys.argv[1])
for row in db.execute("select ticket_id,kind,detail from events order by id"):
    print(row)
PY
echo "SMOKE_OK"
