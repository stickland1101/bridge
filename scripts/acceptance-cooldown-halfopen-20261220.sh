#!/usr/bin/env bash
# Acceptance for COOLDOWN-HALFOPEN-DONE (fix/cooldown-halfopen-20261220).
#
# FAIL_TO_PASS: a live-shape resident backend has an expired overflow cooldown
# from two OOM failures; its idle synthetic health poll still reports memory
# pressure with no new OOM kill. Half-open must remain admissible, the idle poll
# must not add failures nor extend cooldown, a real failed probe renews capped,
# probe success clears, and instance-keyed renewal never extends another
# instance's cooldown/quarantine.
#
# PASS_TO_PASS: checkout reprobe/quarantine, spawn placement, and migration
# terminal cooldown guards stay green; a real `bridge sched why` binary smoke
# against a local health service selects the sole healthy backend while
# leaving its expired cooldown untouched.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
export BRIDGE_SESSION_TMP="${BRIDGE_SESSION_TMP:-/tmp/.pi/agent/sessions/tmp}"

echo "== FAIL_TO_PASS internal/sched half-open + instance keying =="
go test ./internal/sched -count=1 -v -run '^(TestOverflowHalfOpenIdleHealthPollDoesNotRenew|TestOverflowHalfOpenProbeFailureRenewsCapped|TestOverflowCooldownOldInstanceDoesNotBlockNewInstance|TestCooldownHalfOpenProbeFailureRenewsAtBase|TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance)$'

echo "== FAIL_TO_PASS internal/preflight live-shape =="
go test ./internal/preflight -count=1 -v -run '^(TestOverflowHalfOpenIdlePollKeepsSoleLiveBackendAdmissible)$'

echo "== PASS_TO_PASS internal/sched + internal/preflight full packages =="
go test ./internal/sched -count=1
go test ./internal/preflight -count=1

echo "== PASS_TO_PASS spawn/checkout/migration regressions (cmd/acp-remote) =="
env -u BRIDGE_SESSION_TMP -u TMPDIR go test ./cmd/acp-remote -count=1 -v -run '^(TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows|TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered|TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable|TestCheckoutGateQuarantinesUnreachableOrigin|TestCheckoutGateAllowsReadyLease|TestMigrationTerminalCooldownBacksOffAndResumes)$'

echo "== REAL SMOKE cmd/bridge binary + local health service =="
SM=$(mktemp -d "${TMPDIR:-/tmp}/lane-cooldown-smoke-XXXXXX")
srv=""
cleanup() {
	if [ -n "$srv" ]; then
		kill "$srv" 2>/dev/null || true
		wait "$srv" 2>/dev/null || true
	fi
	rm -rf "$SM"
}
trap cleanup EXIT HUP INT TERM

cat > "$SM/health_server.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/v1/health":
            self.send_response(404); self.end_headers(); return
        body = json.dumps({
            "ok": True, "name": "res-a", "session": True, "active": 0,
            "max_jobs": 4, "sessions": 0, "max_sessions": 4,
            "mem_total_mb": 8000, "mem_avail_mb": 400,
            "load1": 0.1, "cpu": 4, "runtime_kind": "resident",
            "runtime_id": "res-a-1", "pressure_full10": 95,
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, fmt, *args):
        pass
srv = HTTPServer(("127.0.0.1", 0), H)
with open(sys.argv[1], "w") as f:
    f.write(str(srv.server_port))
srv.serve_forever()
PY
python3 "$SM/health_server.py" "$SM/port" >"$SM/health-server.log" 2>&1 &
srv=$!
for _ in $(seq 1 100); do [ -s "$SM/port" ] && break; sleep 0.05; done
[ -s "$SM/port" ] || { echo "smoke health server did not start"; exit 1; }
port=$(cat "$SM/port")

printf '{"backends":[{"name":"res-a","url":"http://127.0.0.1:%s","kind":"resident","priority":100,"session":true,"exec":true,"max_concurrent":4}],"health_ttl_s":1,"health_debounce":1}\n' "$port" > "$SM/backends.json"
printf '{"mode":"observe","colab":{"failure_threshold":2,"failure_cooldown_s":300}}\n' > "$SM/sched.json"
expired=$(python3 - "$SM/colab-health.json" <<'PY'
import json, sys, time
expired = int(time.time()) - 5
with open(sys.argv[1], "w") as f:
    json.dump({"version": 1, "backends": {"res-a": {
        "instance_id": "res-a-1",
        "overflow_failures": 2,
        "overflow_cooldown_until": expired,
        "cooldown_until": expired,
        "overflow_last_error": "exit_code=137 memory_overflow: oom_killed",
        "overflow_evidence": "exit_code=137 mem_avail_mb=400 mem_total_mb=8000 pressure_full10=95 reason=dispatch_failure",
        "overflow_updated_at": expired,
    }}}, f)
print(expired)
PY
)

go build -o "$SM/bridge" ./cmd/bridge
mkdir -p "$SM/state" "$SM/executors"
HOME="$SM" BRIDGE_SCHED="$SM/sched.json" BRIDGE_LEASES="$SM/leases.json" \
BRIDGE_COLAB_LEASE="$SM/colab-lease.json" BRIDGE_COLAB_CONTROL="$SM/colab-control.json" \
BRIDGE_COLAB_HEALTH="$SM/colab-health.json" BRIDGE_STATE_DIR="$SM/state" \
BRIDGE_EXECUTOR_DEAD="$SM/executor-dead.json" BRIDGE_EXECUTORS="$SM/executors" \
BRIDGE_PLACEMENT="$SM/placement.json" \
"$SM/bridge" sched why sid:cooldown-smoke -config "$SM/backends.json" -agent pi -cwd /tmp > "$SM/why1.out" 2> "$SM/why1.err"
sleep 1
HOME="$SM" BRIDGE_SCHED="$SM/sched.json" BRIDGE_LEASES="$SM/leases.json" \
BRIDGE_COLAB_LEASE="$SM/colab-lease.json" BRIDGE_COLAB_CONTROL="$SM/colab-control.json" \
BRIDGE_COLAB_HEALTH="$SM/colab-health.json" BRIDGE_STATE_DIR="$SM/state" \
BRIDGE_EXECUTOR_DEAD="$SM/executor-dead.json" BRIDGE_EXECUTORS="$SM/executors" \
BRIDGE_PLACEMENT="$SM/placement.json" \
"$SM/bridge" sched why sid:cooldown-smoke -config "$SM/backends.json" -agent pi -cwd /tmp > "$SM/why2.out" 2> "$SM/why2.err"

python3 - "$SM" "$expired" <<'PY'
import json, sys
sm, expired = sys.argv[1], int(sys.argv[2])
for name in ("why1.out", "why2.out"):
    out = open(f"{sm}/{name}").read()
    if "would be:   remote / res-a" not in out:
        raise SystemExit(f"{name}: sole live backend not selected:\n{out}")
    if "memory_overflow" in out:
        raise SystemExit(f"{name}: half-open backend rejected with overflow:\n{out}")
row = json.load(open(f"{sm}/colab-health.json"))["backends"]["res-a"]
if row.get("overflow_failures") != 2:
    raise SystemExit(f"idle poll changed overflow_failures: {row}")
if row.get("overflow_cooldown_until") != expired or row.get("cooldown_until") != expired:
    raise SystemExit(f"idle poll renewed expired cooldown: {row} expired={expired}")
print(f"SMOKE_SELECTED=res-a SMOKE_OVERFLOW_FAILURES=2 SMOKE_COOLDOWN_UNCHANGED=1 SMOKE_EXPIRED={expired}")
PY
echo "smoke_rc=0"
echo "acceptance_rc=0"
