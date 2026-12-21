#!/usr/bin/env bash
# Isolated shadow owner smoke:
#   seed >=6 ready tickets from synthetic PLAN/ledger candidates,
#   list them, run `bridge laneq serve -once` against a loopback shadow sink,
#   and prove the sink only recorded shadow mode (fake codeg was never hit).
# Never touches production state or real credentials.
#
# Usage: scripts/laneq-shadow-owner-smoke.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/laneq-shadow-owner-smoke.XXXXXX")
BACKEND_PID=""
CODEG_PID=""
SINK_PID=""

cleanup() {
  for pid in "$SINK_PID" "$CODEG_PID" "$BACKEND_PID"; do
    [ -n "$pid" ] && kill "$pid" 2>/dev/null || true
  done
  if [ "${KEEP:-0}" = "1" ]; then echo "kept: $WORK" >&2; else rm -rf "$WORK"; fi
}
trap cleanup EXIT

fail() { echo "SMOKE FAIL: $*" >&2; exit 1; }

mkdir -p "$WORK/bin" "$WORK/work" "$WORK/locks" "$WORK/prompts"
BIN="$WORK/bin/bridge"
SEED_BIN="$WORK/bin/laneq-shadow-seed"
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$BIN" ./cmd/bridge)
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$SEED_BIN" ./cmd/laneq-shadow-seed)

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}
SINK_PORT=$(free_port)
BACKEND_PORT=$(free_port)
CODEG_PORT=$(free_port)
while [ "$BACKEND_PORT" = "$SINK_PORT" ] || [ "$BACKEND_PORT" = "$CODEG_PORT" ]; do BACKEND_PORT=$(free_port); done
while [ "$CODEG_PORT" = "$SINK_PORT" ] || [ "$CODEG_PORT" = "$BACKEND_PORT" ]; do CODEG_PORT=$(free_port); done

cat >"$WORK/fake_backend.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path.startswith("/v1/health"):
            body = json.dumps({"ok": True, "name": "fake", "session": True,
                               "max_sessions": 1, "sessions": 0, "free_sessions": 1,
                               "max_jobs": 4}).encode()
            self.send_response(200); self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
        else:
            self.send_response(404); self.end_headers()
srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$WORK/fake_backend.py" "$WORK/backend.port" &
BACKEND_PID=$!

cat >"$WORK/fake_codeg.py" <<'PY'
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
hits = sys.argv[1]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _hit(self):
        with open(hits, "a") as f: f.write(self.command + " " + self.path + "\n")
        self.send_response(500); self.end_headers()
    do_GET = _hit
    do_POST = _hit
srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
open(sys.argv[2], "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$WORK/fake_codeg.py" "$WORK/codeg-hits.log" "$WORK/codeg.port" &
CODEG_PID=$!
for _ in $(seq 1 100); do [ -s "$WORK/backend.port" ] && [ -s "$WORK/codeg.port" ] && break; sleep 0.05; done
[ -s "$WORK/backend.port" ] && [ -s "$WORK/codeg.port" ] || fail "fake servers did not start"
BACKEND_PORT=$(cat "$WORK/backend.port")
CODEG_PORT=$(cat "$WORK/codeg.port")

cat >"$WORK/backends.json" <<EOF
{"backends":[{"name":"fake","url":"http://127.0.0.1:$BACKEND_PORT","session":true,"exec":true,"max_concurrent":1,"env_tier":"prod","agents":["pi"]}],"health_ttl_s":1}
EOF

cat >"$WORK/PLAN.md" <<'EOF'
# synthetic shadow PLAN
- [ ] shadow owner wiring
- [ ] ready ticket seed
- [ ] healthz loopback
- [ ] restart self-heal
- [x] already complete
- [ ] shadow evidence
- [ ] cutover preflight
- [ ] single project canary
- [ ] full rollout spec
EOF
cat >"$WORK/candidates.jsonl" <<'EOF'
{"dispatch_id":"candidate-ledger-a","title":"ledger candidate a"}
{"ticket_id":"candidate-ledger-b","prompt_ref":"reports/candidate-b"}
EOF

STATE="$WORK/state/laneq-shadow"
TOKEN="synthetic-shadow-owner-smoke-token-NOT-REAL"
CLEAN_ENV=(env -u BRIDGE_DB -u BRIDGE_DB_READ -u BRIDGE_DB_WRITE -u BRIDGE_DB_DUAL_WRITE -u BRIDGE_DB_ENABLE -u BRIDGE_LANE_ALLOW_REAL)

echo "== laneq shadow owner smoke =="
echo "work=$WORK state=$STATE sink=127.0.0.1:$SINK_PORT backend=127.0.0.1:$BACKEND_PORT codeg=127.0.0.1:$CODEG_PORT"

"$SEED_BIN" -root "$WORK" -plan "$WORK/PLAN.md" -ledger "$WORK/candidates.jsonl" \
  -min 6 -max 6 -workdir "${LANEQ_SMOKE_WORKDIR:-/work/bridge}" -json >"$WORK/seed.json"
SEED_RC=$?
echo "seed_rc=$SEED_RC"
cat "$WORK/seed.json"
[ "$SEED_RC" -eq 0 ] || fail "seed rc=$SEED_RC"

"${CLEAN_ENV[@]}" "$BIN" laneq list -db "$STATE/lane-queue.db" -ledger "$STATE/dispatches.jsonl" -json >"$WORK/list-before.json"
LIST_RC=$?
echo "list_before_rc=$LIST_RC"
python3 - "$WORK/list-before.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
tickets = d.get("tickets") or []
queued = [t for t in tickets if t.get("state") == "queued"]
assert len(queued) >= 6, f"queued={len(queued)} want>=6"
assert all(str(t.get("dispatch_id", "")).startswith("shadow-seed-") for t in queued), "unexpected seeded id"
print(f"list_before: tickets={len(tickets)} queued={len(queued)}")
PY

"${CLEAN_ENV[@]}" BRIDGE_LANE_DISPATCH_TOKEN="$TOKEN" \
  "$BIN" laneq sink -sink-listen "127.0.0.1:$SINK_PORT" -sink-mode shadow \
  -sink-ledger "$STATE/laneq-sink.jsonl" -sink-settings "$WORK/missing-settings.json" \
  -sink-lock-root "$WORK/locks" -sink-prompt-root "$WORK/prompts" \
  -sink-codeg-base-url "http://127.0.0.1:$CODEG_PORT/api" -quiet >"$WORK/sink.log" 2>&1 &
SINK_PID=$!
for _ in $(seq 1 100); do
  if curl -fsS --max-time 1 "http://127.0.0.1:$SINK_PORT/healthz" >"$WORK/sink.health.json" 2>/dev/null; then break; fi
  kill -0 "$SINK_PID" 2>/dev/null || { cat "$WORK/sink.log" >&2; fail "sink exited before healthz"; }
  sleep 0.1
done
curl -fsS --max-time 1 "http://127.0.0.1:$SINK_PORT/healthz" >"$WORK/sink.health.json" || { cat "$WORK/sink.log" >&2; fail "sink healthz not ready"; }
echo "sink_health_rc=0 $(cat "$WORK/sink.health.json")"

set +e
"${CLEAN_ENV[@]}" BRIDGE_LANE_DISPATCH_TOKEN="$TOKEN" \
  "$BIN" laneq serve -once -db "$STATE/lane-queue.db" -ledger "$STATE/dispatches.jsonl" \
  -dispatch-url "http://127.0.0.1:$SINK_PORT/dispatch" -dispatch-token-env BRIDGE_LANE_DISPATCH_TOKEN \
  -config "$WORK/backends.json" -settle=false -inbox-root "" -interval 1s -quiet \
  >"$WORK/serve-once.out" 2>"$WORK/serve-once.err"
SERVE_RC=$?
set -e
echo "serve_once_rc=$SERVE_RC"
cat "$WORK/serve-once.out"
cat "$WORK/serve-once.err" >&2
[ "$SERVE_RC" -eq 0 ] || fail "serve -once rc=$SERVE_RC"

"${CLEAN_ENV[@]}" "$BIN" laneq list -db "$STATE/lane-queue.db" -ledger "$STATE/dispatches.jsonl" -json >"$WORK/list-after.json"
LIST2_RC=$?
echo "list_after_rc=$LIST2_RC"
python3 - "$WORK/list-before.json" "$WORK/list-after.json" <<'PY'
import json, sys
before = json.load(open(sys.argv[1]))
after = json.load(open(sys.argv[2]))
b = {t["dispatch_id"]: t for t in before.get("tickets") or []}
a = {t["dispatch_id"]: t for t in after.get("tickets") or []}
assert set(b) <= set(a), f"seeded tickets disappeared: {set(b) - set(a)}"
assert any(t.get("state") == "dispatched" for t in a.values()), "serve -once dispatched nothing"
assert sum(1 for t in a.values() if t.get("state") == "queued") >= 5, "standby depth after one tick < 5"
print(f"list_after: tickets={len(a)} dispatched={sum(1 for t in a.values() if t.get('state')=='dispatched')} queued={sum(1 for t in a.values() if t.get('state')=='queued')}")
PY

"${CLEAN_ENV[@]}" "$BIN" laneq status -db "$STATE/lane-queue.db" -ledger "$STATE/dispatches.jsonl" \
  -sink-ledger "$STATE/laneq-sink.jsonl" >"$WORK/status.out"
STATUS_RC=$?
echo "status_rc=$STATUS_RC"
cat "$WORK/status.out"

python3 - "$STATE/laneq-sink.jsonl" "$WORK/codeg-hits.log" <<'PY'
import json, os, sys
sink, codeg_hits = sys.argv[1], sys.argv[2]
records = []
with open(sink) as f:
    for line in f:
        line = line.strip()
        if line:
            records.append(json.loads(line))
assert records, "shadow sink ledger is empty"
non_shadow = [r for r in records if r.get("mode") != "shadow" or r.get("outcome") != "shadow"]
assert not non_shadow, f"non-shadow sink records: {non_shadow}"
assert all(r.get("http_status") == 200 for r in records), f"shadow sink non-200: {records}"
assert not os.path.exists(codeg_hits) or os.path.getsize(codeg_hits) == 0, f"fake codeg was hit: {open(codeg_hits).read()}"
print(f"shadow_evidence: records={len(records)} all_mode=shadow all_outcome=shadow all_http=200 codeg_hits=0")
PY

echo "SMOKE_OK shadow_owner_isolated seed_rc=$SEED_RC list_before_rc=$LIST_RC serve_once_rc=$SERVE_RC list_after_rc=$LIST2_RC status_rc=$STATUS_RC"
