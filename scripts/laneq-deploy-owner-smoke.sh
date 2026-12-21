#!/usr/bin/env bash
# laneq deploy-owner 真二进制冒烟：真实 entrypoint 拉起 bridge laneq sink
# （shadow 记账）与 pause-aware bridge laneq serve（loopback /healthz），
# 校验 shadow 记账、pause 零新派发、resume 回滚后补派、SIGTERM 收敛。
#
# 用法：scripts/laneq-deploy-owner-smoke.sh
# 依赖：bash、go、python3、curl；仅使用合成 token 与本地 fake 后端健康端点，
# 不接触真实凭据/生产 codeg/生产队列。BRIDGE_BIN 可指定已构建二进制。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/laneq-owner-smoke.XXXXXX")
FAKE_PID=""
OWNER_PID=""

cleanup() {
  if [ -n "$OWNER_PID" ]; then kill -TERM "$OWNER_PID" 2>/dev/null || true; fi
  if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; fi
  if [ "${KEEP:-0}" = "1" ]; then echo "kept: $WORK" >&2; else rm -rf "$WORK"; fi
}
trap cleanup EXIT

fail() {
  echo "SMOKE FAIL: $*" >&2
  exit 1
}

BIN=${BRIDGE_BIN:-$WORK/bridge}
if [ -z "${BRIDGE_BIN:-}" ]; then
  (cd "$ROOT" && CGO_ENABLED=0 go build -o "$BIN" ./cmd/bridge)
fi
[ -x "$BIN" ] || fail "bridge 二进制不可执行: $BIN"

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
HEALTH_PORT=$(free_port)
while [ "$HEALTH_PORT" = "$SINK_PORT" ]; do HEALTH_PORT=$(free_port); done

mkdir -p "$WORK/home" "$WORK/state" "$WORK/wd" "$WORK/locks"
D="$WORK"

cat >"$D/fake_backend.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def do_GET(self):
        if self.path.startswith("/v1/health"):
            body = json.dumps({
                "ok": True, "name": "fake", "session": True,
                "max_sessions": 1, "sessions": 0, "free_sessions": 1,
                "max_jobs": 4,
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        else:
            self.send_response(404)
            self.end_headers()
    def do_POST(self):
        self.send_response(404)
        self.end_headers()

srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(sys.argv[1], "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$D/fake_backend.py" "$D/backend.port" &
FAKE_PID=$!
for _ in $(seq 1 100); do [ -s "$D/backend.port" ] && break; sleep 0.05; done
[ -s "$D/backend.port" ] || fail "fake backend 未启动"
BACKEND_PORT=$(cat "$D/backend.port")

cat >"$D/backends.json" <<EOF
{"backends":[{"name":"fake","url":"http://127.0.0.1:$BACKEND_PORT","session":true,"exec":true,"max_concurrent":1,"env_tier":"prod","agents":["pi"]}],"health_ttl_s":1}
EOF

TOKEN="synthetic-smoke-token-NOT-REAL"
cat >"$D/laneq.env" <<EOF
# synthetic smoke env (never a real credential)
BRIDGE_LANE_DISPATCH_TOKEN=$TOKEN
BRIDGE_LANE_SINK_MODE=shadow
BRIDGE_LANE_SINK_LEDGER=$D/sink-ledger.jsonl
BRIDGE_LANE_SINK_LOCK_ROOT=$D/locks
BRIDGE_LANE_SINK_SETTINGS=$D/missing-settings.json
EOF
chmod 0600 "$D/laneq.env"

echo "== laneq deploy-owner smoke =="
echo "work=$WORK bin=$BIN sink=127.0.0.1:$SINK_PORT health=127.0.0.1:$HEALTH_PORT backend=127.0.0.1:$BACKEND_PORT"

env -i PATH="$PATH" HOME="$D/home" \
  LANEQ_ENV_FILE="$D/laneq.env" \
  BRIDGE_BIN="$BIN" \
  BRIDGE_CONFIG="$D/backends.json" \
  BRIDGE_STATE_DIR="$D/state" \
  BRIDGE_LANE_INTERVAL=1s \
  BRIDGE_LANE_SINK_LISTEN="127.0.0.1:$SINK_PORT" \
  BRIDGE_LANE_HEALTH_LISTEN="127.0.0.1:$HEALTH_PORT" \
  BRIDGE_LANE_DISPATCH_URL="http://127.0.0.1:$SINK_PORT/dispatch" \
  BRIDGE_LANE_QUEUE="$D/queue.db" \
  BRIDGE_DISPATCH_LEDGER="$D/dispatch.jsonl" \
  "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" >"$D/entrypoint.log" 2>&1 &
OWNER_PID=$!

laneq() {
  env HOME="$D/home" BRIDGE_LANE_QUEUE="$D/queue.db" BRIDGE_DISPATCH_LEDGER="$D/dispatch.jsonl" \
    "$BIN" laneq "$@"
}

wait_health() { # name url timeout_s
  local name="$1" url="$2" timeout="$3" i
  for ((i = 0; i < timeout * 5; i++)); do
    if curl -fsS --max-time 1 "$url" >"$D/$name.health.json" 2>/dev/null; then
      return 0
    fi
    if ! kill -0 "$OWNER_PID" 2>/dev/null; then
      cat "$D/entrypoint.log" >&2
      fail "$name 未就绪且 entrypoint 已退出"
    fi
    sleep 0.2
  done
  return 1
}

wait_health sink "http://127.0.0.1:$SINK_PORT/healthz" 15 || { cat "$D/entrypoint.log" >&2; fail "sink /healthz 未就绪"; }
wait_health serve "http://127.0.0.1:$HEALTH_PORT/healthz" 15 || { cat "$D/entrypoint.log" >&2; fail "serve /healthz 未就绪"; }
echo "--- sink /healthz ---"
cat "$D/sink.health.json"
echo "--- serve /healthz (initial) ---"
cat "$D/serve.health.json"

BRIDGE_LANE_HEALTH_LISTEN="127.0.0.1:$HEALTH_PORT" BRIDGE_LANE_SINK_LISTEN="127.0.0.1:$SINK_PORT" \
  "$ROOT/deploy/docker/healthcheck-laneq.sh" || { cat "$D/entrypoint.log" >&2; fail "healthcheck-laneq 失败"; }
echo "healthcheck-laneq: OK"

wait_ticket_state() { # dispatch_id state timeout_s
  local did="$1" want="$2" timeout="$3" i out
  for ((i = 0; i < timeout * 5; i++)); do
    out=$(laneq list -json 2>/dev/null || true)
    if printf '%s' "$out" | python3 -c '
import json, sys
d = json.load(sys.stdin).get("tickets", [])
did, want = sys.argv[1], sys.argv[2]
sys.exit(0 if any(t.get("dispatch_id") == did and t.get("state") == want for t in d) else 1)
' "$did" "$want"; then return 0; fi
    sleep 0.2
  done
  return 1
}

sink_records_for() { # dispatch_id
  python3 - "$D/sink-ledger.jsonl" "$1" <<'PY'
import json, sys
p, did = sys.argv[1], sys.argv[2]
n = 0
try:
    lines = open(p).read().splitlines()
except FileNotFoundError:
    lines = []
for line in lines:
    try:
        r = json.loads(line)
    except Exception:
        continue
    if r.get("dispatch_id") == did and r.get("mode") == "shadow" and r.get("outcome") == "shadow":
        n += 1
print(n)
PY
}

wait_sink_shadow() { # dispatch_id timeout_s
  local did="$1" timeout="$2" i
  for ((i = 0; i < timeout * 5; i++)); do
    if [ "$(sink_records_for "$did")" -ge 1 ]; then return 0; fi
    sleep 0.2
  done
  return 1
}

echo "--- enqueue smoke-1 and wait shadow dispatch ---"
laneq enqueue -dispatch-id smoke-1 -agent pi -dir /work/bridge -prompt "smoke shadow ticket 1"
wait_ticket_state smoke-1 dispatched 15 || { cat "$D/entrypoint.log" >&2; laneq list -json || true; fail "smoke-1 未 dispatched"; }
wait_sink_shadow smoke-1 10 || { cat "$D/entrypoint.log" >&2; cat "$D/sink-ledger.jsonl" 2>/dev/null || true; fail "smoke-1 未写入 shadow 记账"; }
echo "--- sink-ledger smoke-1 record ---"
python3 - "$D/sink-ledger.jsonl" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    r = json.loads(line)
    if r.get("dispatch_id") == "smoke-1":
        print(json.dumps({k: r.get(k) for k in ("seq","dispatch_id","ticket_id","mode","outcome","http_status","project","lock_result","detail")}, ensure_ascii=False))
PY

laneq complete smoke-1 -detail "smoke completed 1"
wait_ticket_state smoke-1 completed 10 || fail "smoke-1 未 completed"

echo "--- pause owner ---"
laneq pause -pause-reason "smoke pause rollback"
for ((i = 0; i < 50; i++)); do
  curl -fsS --max-time 1 "http://127.0.0.1:$HEALTH_PORT/healthz" >"$D/serve.health.json" 2>/dev/null || true
  if python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("paused") is True else 1)' "$D/serve.health.json" 2>/dev/null; then break; fi
  sleep 0.2
done
python3 -c 'import json,sys; h=json.load(open(sys.argv[1])); print("paused:", h.get("paused"), "ticks:", h.get("ticks"), "ok:", h.get("ok"))' "$D/serve.health.json"
python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("paused") is True else 1)' "$D/serve.health.json" || fail "health 未反映 paused=true"

echo "--- enqueue smoke-2 while paused; expect no new shadow dispatch ---"
laneq enqueue -dispatch-id smoke-2 -agent pi -dir /work/bridge -prompt "smoke shadow ticket 2"
sleep 3
wait_ticket_state smoke-2 queued 1 || { laneq list -json || true; fail "paused 期间 smoke-2 状态被改变"; }
N2=$(sink_records_for smoke-2)
[ "$N2" = "0" ] || { cat "$D/sink-ledger.jsonl"; fail "paused 期间仍派发了 smoke-2"; }
echo "paused: smoke-2 state=queued sink_records=$N2"

echo "--- resume rollback; expect smoke-2 shadow dispatch ---"
laneq resume -resume-reason "smoke resume rollback"
wait_ticket_state smoke-2 dispatched 15 || { cat "$D/entrypoint.log" >&2; laneq list -json || true; fail "resume 后 smoke-2 未 dispatched"; }
wait_sink_shadow smoke-2 10 || { cat "$D/entrypoint.log" >&2; cat "$D/sink-ledger.jsonl" 2>/dev/null || true; fail "resume 后 smoke-2 未写入 shadow 记账"; }
curl -fsS --max-time 2 "http://127.0.0.1:$HEALTH_PORT/healthz" >"$D/serve.health.final.json"
echo "--- serve /healthz final ---"
cat "$D/serve.health.final.json"

echo "--- SIGTERM entrypoint; expect clean exit and no surviving children ---"
CHILDREN=$(pgrep -P "$OWNER_PID" || true)
[ -n "$CHILDREN" ] || fail "未找到 entrypoint 子进程"
kill -TERM "$OWNER_PID"
set +e
wait "$OWNER_PID"
OWNER_RC=$?
set -e
OWNER_PID=""
[ "$OWNER_RC" = "0" ] || { cat "$D/entrypoint.log" >&2; fail "entrypoint SIGTERM 退出码=$OWNER_RC"; }
for pid in $CHILDREN; do
  if kill -0 "$pid" 2>/dev/null; then fail "子进程仍存活 pid=$pid"; fi
done
if curl -fsS --max-time 1 "http://127.0.0.1:$HEALTH_PORT/healthz" >/dev/null 2>&1; then
  fail "entrypoint 退出后 health 端口仍可达"
fi
if curl -fsS --max-time 1 "http://127.0.0.1:$SINK_PORT/healthz" >/dev/null 2>&1; then
  fail "entrypoint 退出后 sink 端口仍可达"
fi
for role in "laneq-owner: shutdown reason=shutdown" "laneq serve: shutdown reason=shutdown" "laneq sink: shutdown reason=shutdown"; do
  grep -Fq "$role" "$D/entrypoint.log" || { cat "$D/entrypoint.log" >&2; fail "缺少 shutdown marker: $role"; }
done
echo "entrypoint rc=0 children_stopped=yes ports_closed=yes shutdown_markers=owner,serve,sink"

echo "--- sink-ledger summary ---"
python3 - "$D/sink-ledger.jsonl" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    r = json.loads(line)
    print(json.dumps({k: r.get(k) for k in ("seq","dispatch_id","mode","outcome","http_status","project","lock_result")}, ensure_ascii=False))
PY

if kill -0 "$FAKE_PID" 2>/dev/null; then kill "$FAKE_PID" 2>/dev/null || true; wait "$FAKE_PID" 2>/dev/null || true; fi
FAKE_PID=""
echo "SMOKE_OK"
