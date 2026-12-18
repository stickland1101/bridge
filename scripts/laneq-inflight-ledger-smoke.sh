#!/usr/bin/env bash
# laneq 全链路冒烟（6240 §5.2 / §7 形状）：真跑 bridge 二进制，多进程 serve -once。
#
#   场景 A：health 静态 free=2 → complete A 后立即补位 C，且只补 1 个（不超派 D）。
#   场景 B：health 已反映活跃会话 → complete A 后补位 C，不双扣、不超派 D。
#   场景 C：多进程 ledger → accepted/completed 的 A/B 不被下一进程 reap 成
#           abandoned，settled 终结记录存在，重复 enqueue 返回原票，
#           fake 执行端只收到一次 A。
#
# 用法：scripts/laneq-inflight-ledger-smoke.sh
# 依赖：bash、go、python3；BRIDGE_BIN 可指定已构建的 bridge 二进制。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/laneq-smoke.XXXXXX")
FAKE_PID=""
cleanup() {
	if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; fi
	if [ "${KEEP:-0}" = "1" ]; then echo "kept: $WORK" >&2; else rm -rf "$WORK"; fi
}
trap cleanup EXIT

fail() {
	echo "SMOKE FAIL: $*" >&2
	exit 1
}

# ---- 构建/定位二进制 -------------------------------------------------------
BIN=${BRIDGE_BIN:-$WORK/bridge}
if [ -z "${BRIDGE_BIN:-}" ]; then
	(cd "$ROOT" && GOCACHE=${GOCACHE:-$WORK/gocache} CGO_ENABLED=0 go build -o "$BIN" ./cmd/bridge)
fi
[ -x "$BIN" ] || fail "bridge 二进制不可执行: $BIN"
export BRIDGE_LANE_DISPATCH_TOKEN=smoke-token

# ---- fake 执行端（health + dispatch） -------------------------------------
cat >"$WORK/fake_exec.py" <<'PY'
import json, os, sys, threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

log_path = sys.argv[1]
port_path = sys.argv[2]
state = {"sessions": 0, "max": 2, "reflect": os.environ.get("REFLECT", "0") == "1"}
lock = threading.Lock()

class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _json(self, code, obj):
        raw = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        if self.path == "/v1/health":
            with lock:
                s, m = state["sessions"], state["max"]
            self._json(200, {"ok": True, "session": True, "sessions": s,
                             "max_sessions": m, "free_sessions": max(0, m - s),
                             "active": 0, "queued": 0, "max_jobs": m,
                             "host": "fake-local-not-prod"})
        elif self.path == "/test/sessions":
            with lock:
                self._json(200, {"sessions": state["sessions"]})
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n) if n else b""
        if self.path == "/dispatch":
            req = json.loads(body or b"{}")
            with lock:
                if state["reflect"]:
                    state["sessions"] += 1
                with open(log_path, "a") as f:
                    f.write(json.dumps({"dispatch_id": req.get("dispatch_id"),
                                        "ticket_id": req.get("ticket_id"),
                                        "backend": req.get("backend")}) + "\n")
            self._json(200, {"external_id": "ext-" + str(req.get("dispatch_id")),
                             "detail": "fake accepted"})
        elif self.path == "/test/end":
            with lock:
                if state["sessions"] > 0:
                    state["sessions"] -= 1
                cur = state["sessions"]
            self._json(200, {"sessions": cur})
        else:
            self._json(404, {"error": "not found"})

srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(port_path, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY

start_fake() { # $1 = reflect(0|1)
	REFLECT=$1 python3 "$WORK/fake_exec.py" "$REQLOG" "$D/port" &
	FAKE_PID=$!
	for _ in $(seq 1 100); do [ -s "$D/port" ] && break; sleep 0.05; done
	[ -s "$D/port" ] || fail "fake 执行端未启动"
	PORT=$(cat "$D/port")
	URL="http://127.0.0.1:$PORT"
}

stop_fake() {
	kill "$FAKE_PID" 2>/dev/null || true
	wait "$FAKE_PID" 2>/dev/null || true
	FAKE_PID=""
}

# ---- 场景脚手架 -----------------------------------------------------------
new_scenario() { # $1 = 名字（目录）, $2 = reflect
	D="$WORK/$1"
	mkdir -p "$D/wd"
	# 每个场景独立 HOME：colab-inflight.json 等运行态文件在 $HOME 下，
	# 共享会把上一场景的 60s 预留带进下一场景。
	export HOME="$D"
	DB="$D/laneq.db"
	LEDGER="$D/dispatches.jsonl"
	REQLOG="$D/requests.jsonl"
	: >"$REQLOG"
	start_fake "$2"
	cat >"$D/backends.json" <<EOF
{"backends":[{"name":"colab-a","url":"$URL","priority":10,"session":true,"exec":true}],"health_ttl_s":30}
EOF
	CONFIG="$D/backends.json"
	python3 - "$URL" <<'PY'
import sys, urllib.request
print("health:", urllib.request.urlopen(sys.argv[1] + "/v1/health").read().decode())
PY
}

laneq() { "$BIN" laneq -db "$DB" -ledger "$LEDGER" -max-depth 2 "$@"; }
serve_once() { laneq serve -once -dispatch-url "$URL/dispatch" -config "$CONFIG" -inbox-root ""; }
enq() { # $1 = dispatch_id, 其余参数透传给 enqueue
	local id=$1
	shift
	laneq enqueue -dispatch-id "$id" -agent pi -dir "$D/wd" -prompt "smoke $id" "$@"
}
count_requests() { # $1 = dispatch_id
	python3 - "$REQLOG" "$1" <<'PY'
import json, sys
n = 0
for line in open(sys.argv[1]):
    if json.loads(line)["dispatch_id"] == sys.argv[2]:
        n += 1
print(n)
PY
}
end_session() {
	python3 - "$URL" <<'PY'
import sys, urllib.request
urllib.request.urlopen(urllib.request.Request(sys.argv[1] + "/test/end", method="POST")).read()
PY
}
ticket_of() { awk 'NR==1 && $1=="ticket:" {print $2}' "$1"; }

echo "== laneq inflight/ledger smoke =="
echo "work=$WORK bin=$BIN"

# ---- 场景 A：health 静态（还没反映派发） -----------------------------------
echo
echo "== A: static health (free=2) =="
new_scenario a 0
enq smoke-a01 >"$D/a.txt"
enq smoke-b01 >"$D/b.txt"
serve_once >"$D/serve1.txt" 2>&1
cat "$D/serve1.txt"
[ "$(count_requests smoke-a01)" = 1 ] || fail "A 首轮应派出 smoke-a01"
[ "$(count_requests smoke-b01)" = 1 ] || fail "A 首轮应派出 smoke-b01"
enq smoke-c01 -priority 1 >"$D/c.txt"
enq smoke-d01 -priority 0 >"$D/d.txt"
laneq complete smoke-a01 -detail "smoke done A" >"$D/complete-a.txt"
cat "$D/complete-a.txt"
serve_once >"$D/serve2.txt" 2>&1
cat "$D/serve2.txt"
[ "$(count_requests smoke-c01)" = 1 ] || fail "A: complete 后应立即补位 smoke-c01（不被 60s TTL 卡住）"
[ "$(count_requests smoke-d01)" = 0 ] || fail "A: 只剩 1 个空位却超派了 smoke-d01"
stop_fake

# ---- 场景 B：health 已反映活跃会话（不双扣） -------------------------------
echo
echo "== B: health reflects sessions =="
new_scenario b 1
enq smoke-a01 >"$D/a.txt"
enq smoke-b01 >"$D/b.txt"
serve_once >"$D/serve1.txt" 2>&1
cat "$D/serve1.txt"
[ "$(count_requests smoke-a01)" = 1 ] || fail "B 首轮应派出 smoke-a01"
[ "$(count_requests smoke-b01)" = 1 ] || fail "B 首轮应派出 smoke-b01"
enq smoke-c01 -priority 1 >"$D/c.txt"
enq smoke-d01 -priority 0 >"$D/d.txt"
laneq complete smoke-a01 -detail "smoke done A" >"$D/complete-a.txt"
cat "$D/complete-a.txt"
end_session # 会话真的结束一条：health 从 2 回到 1
serve_once >"$D/serve2.txt" 2>&1
cat "$D/serve2.txt"
[ "$(count_requests smoke-c01)" = 1 ] || fail "B: health 已反映时 complete 后应补位 smoke-c01（不双扣）"
[ "$(count_requests smoke-d01)" = 0 ] || fail "B: health 满员时超派了 smoke-d01"
stop_fake

# ---- 场景 C：多进程 ledger owner/幂等 --------------------------------------
echo
echo "== C: multi-process ledger owner/idempotency =="
new_scenario c 0
enq smoke-a01 >"$D/a.txt"
enq smoke-b01 >"$D/b.txt"
TICKET_A=$(ticket_of "$D/a.txt")
[ -n "$TICKET_A" ] || fail "C: 没解析到 smoke-a01 的 ticket id"
serve_once >"$D/serve1.txt" 2>&1 # 进程 P1：写 started(PID=P1) + accepted
cat "$D/serve1.txt"
laneq complete smoke-a01 -detail "smoke done A" >"$D/complete-a.txt"
laneq complete smoke-b01 -detail "smoke done B" >"$D/complete-b.txt"
enq smoke-c01 >"$D/c.txt"
serve_once >"$D/serve2.txt" 2>&1 # 进程 P2：旧代码在这里 reap 掉 A/B
cat "$D/serve2.txt"
[ "$(count_requests smoke-c01)" = 1 ] || fail "C: 新进程应派出 smoke-c01"

python3 - "$LEDGER" <<'PY' || exit 1
import json, sys
events = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
bad = [e for e in events if e.get("kind") == "abandoned"]
if bad:
    print("SMOKE FAIL: accepted/completed 行被误标 abandoned:", bad[:2], file=sys.stderr)
    sys.exit(1)
for did in ("smoke-a01", "smoke-b01"):
    kinds = [e["kind"] for e in events if e.get("dispatch_id") == did]
    if "settled" not in kinds:
        print(f"SMOKE FAIL: {did} 缺 settled 终结记录: {kinds}", file=sys.stderr)
        sys.exit(1)
print("ledger ok: no abandoned; settled present for smoke-a01/smoke-b01")
PY

DUP=$("$BIN" laneq -db "$DB" -ledger "$LEDGER" -max-depth 2 enqueue -dispatch-id smoke-a01 -agent pi -dir "$D/wd" -prompt "dup A" 2>&1)
echo "$DUP"
grep -q '已存在，返回原票' <<<"$DUP" || fail "C: 重复 enqueue smoke-a01 应返回原票"
grep -q "ticket: $TICKET_A" <<<"$DUP" || fail "C: 重复 enqueue 应返回原 ticket $TICKET_A"
[ "$(count_requests smoke-a01)" = 1 ] || fail "C: fake 执行端应只收到一次 smoke-a01"

STATUS_A=$("$BIN" dispatch show smoke-a01 -ledger "$LEDGER" -json | python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])')
echo "dispatch show smoke-a01 status=$STATUS_A"
[ "$STATUS_A" = "settled" ] || fail "C: dispatch show smoke-a01 应为 settled，实际 $STATUS_A"
stop_fake

echo
echo "SMOKE PASS"
