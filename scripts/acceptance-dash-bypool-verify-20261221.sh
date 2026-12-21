#!/usr/bin/env bash
# Verification smoke for dash per-pool reconciliation and relay agents:
#   - supply watermark (colab/kaggle/resident/modelscope) is read through the
#     real dash HTTP API: per-pool relay_agents, missing/never-observed != 0,
#     per-pool supply freshness (age_s/status);
#   - session_reconcile aggregate age_s reflects the oldest source, not 0;
#   - missing relay-status stays no_data with count/by_pool omitted.
#
# Everything runs under a temp root with HOME redirected; no production
# paths, no credentials, no deploy.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-bypool-verify-XXXXXX")"
bin="$work/bridge"
fixture="$work/fixture"
home="$work/home"
mkdir -p "$fixture" "$home"
dash_pid=""
cleanup() {
  if [ -n "$dash_pid" ]; then kill "$dash_pid" 2>/dev/null || true; wait "$dash_pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

echo "== build =="
echo "\$ go build -o $bin ./cmd/bridge"
go build -o "$bin" "$repo/cmd/bridge"
echo "build_rc=0"

echo
echo "== key packages =="
echo "\$ go test ./internal/supplyread ./internal/keepersnap ./internal/dash -run 'TestViewUnobservedRelayDoesNotSynthesizeZero|TestCollectSupply|TestOverviewSupply|TestSessionReconciliation' -count=1"
go test ./internal/supplyread ./internal/keepersnap ./internal/dash \
  -run 'TestViewUnobservedRelayDoesNotSynthesizeZero|TestCollectSupply|TestOverviewSupply|TestSessionReconciliation' \
  -count=1 -timeout 300s

echo
echo
echo "== fixture: 4 live logical sessions + relay 4 agents; real collect-dash into bridge.db =="
python3 - "$fixture" <<'PY2'
import json, sys, time
from pathlib import Path
d = Path(sys.argv[1])
now = int(time.time())
d.joinpath("backends.json").write_text(json.dumps({"backends": []}))
d.joinpath("leases.json").write_text(json.dumps({"version": 1, "leases": {}}))
for name in ("colab-lease.json", "kaggle-lease.json", "modelscope-lease.json", "modelscope-ai-lease.json"):
    d.joinpath(name).write_text(json.dumps({"version": 1, "leases": []}))
sessions = [("colab-s1", "colab-a", "sid-colab-1", "tr-colab-1"),
            ("colab-s2", "colab-a", "sid-colab-2", "tr-colab-2"),
            ("kaggle-s1", "kaggle-a", "sid-kaggle-1", "tr-kaggle-1"),
            ("local-s1", "local", "sid-local-1", "tr-local-1")]
rows = []
for i, (shim, backend, sid, trace) in enumerate(sessions):
    base = now - 20 + i
    rows.extend([
        {"ts": base, "id": shim, "kind": "START", "trace": trace},
        {"ts": base + 1, "id": "acp-" + shim, "kind": "CONNECT", "backend": backend, "sid": sid, "trace": trace},
        {"ts": now - 5, "id": "acp-" + shim, "kind": "HEARTBEAT", "backend": backend, "sid": sid, "trace": trace},
    ])
d.joinpath("sessions.jsonl").write_text("".join(json.dumps(r, separators=(",", ":")) + "\n" for r in rows))
# relay total 4, but 120s old -> stale source age (freshness must be visible).
d.joinpath("relay-status.json").write_text(json.dumps({
    "version": 1, "updated": now - 120, "groups": [
        {"id": "g1", "enabled": True, "agents": 2, "members": ["colab-a"], "updated": now - 120},
        {"id": "g2", "enabled": True, "agents": 2, "members": ["kaggle-a"], "updated": now - 120},
    ],
}))
PY2
db="$fixture/bridge.db"
echo "\$ $bin db collect-dash -once -json -db $db -sessions $fixture/sessions.jsonl ..."
"$bin" db collect-dash -once -json -db "$db" \
  -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
  -sessions "$fixture/sessions.jsonl" >"$work/collect.json"
python3 - "$work/collect.json" <<'PY2'
import json, sys
r = json.load(open(sys.argv[1]))
assert r.get("ok") is True, r
print("collect_ok=true sessions_rows=%d events_rows=%d" % (r["sessions"]["rows"], r["events"]["rows"]))
PY2

echo
echo "== fixture: per-pool watermark (colab=3, kaggle unobserved, resident=2, modelscope=4) =="
python3 - "$fixture/bridge.db" <<'PY2'
import sqlite3, sys, time
nowms = int(time.time()) * 1000
db = sqlite3.connect(sys.argv[1])
db.execute("""CREATE TABLE IF NOT EXISTS pool_watermark (
  sample_id INTEGER PRIMARY KEY AUTOINCREMENT,
  observed_at_ms INTEGER NOT NULL,
  pool TEXT NOT NULL,
  relay_agents INTEGER NOT NULL DEFAULT 0,
  relay_observed INTEGER NOT NULL DEFAULT 0,
  provider_active INTEGER NOT NULL DEFAULT 0,
  provider_observed INTEGER NOT NULL DEFAULT 0,
  active_minus_agents INTEGER NOT NULL DEFAULT 0,
  cooldown_until_max INTEGER NOT NULL DEFAULT 0,
  successor_state TEXT,
  telemetry_bytes INTEGER NOT NULL DEFAULT 0,
  telemetry_observed INTEGER NOT NULL DEFAULT 0,
  df_free_bytes INTEGER NOT NULL DEFAULT 0,
  df_observed INTEGER NOT NULL DEFAULT 0,
  UNIQUE(pool, observed_at_ms))""")
db.execute("DELETE FROM pool_watermark")
rows = [
    # pool, agents, relay_observed, provider_active, provider_observed, successor
    ("colab", 3, 1, 2, 1, "warm"),
    # relay never observed: relay_agents=0 is only the column default.
    ("kaggle", 0, 0, 0, 0, None),
    ("resident", 2, 1, 2, 1, "none"),
    ("modelscope", 4, 1, 4, 1, None),
]
for pool, agents, obs, active, pobs, succ in rows:
    db.execute("""INSERT INTO pool_watermark
      (observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,
       active_minus_agents,successor_state) VALUES(?,?,?,?,?,?,?,?)""",
      (nowms - 30_000, pool, agents, obs, active, pobs, active - agents, succ))
db.commit(); db.close()
PY2

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

common_flags=(
  -interval 1 -history 5 -procs 0
  -config "$fixture/backends.json" -leases "$fixture/leases.json"
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json"
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json"
  -state "$work/history.jsonl" -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue ''
  -executor-telemetry-db '' -relay-control '' -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file ''
  -logs-file "$work/logs.json" -sched '' -modelscope-cn-lease '' -lease-params '' -colab-control '' -colab-health ''
  -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false -snapshot-transcripts ''
  -provider-status-dir '' -events-file ''
  -bridge-db "$fixture/bridge.db" -legacy-sqlite-reads
)

start_dash() {
  local name=$1 relay=$2 port
  port="$(free_port)"
  HOME="$home" BRIDGE_DB_READ="sessions,events" "$bin" dash -listen "127.0.0.1:$port" "${common_flags[@]}" \
    -relay-status "$relay" >"$work/dash-$name.out" 2>"$work/dash-$name.err" &
  dash_pid=$!
  for _ in $(seq 1 150); do
    if ! kill -0 "$dash_pid" 2>/dev/null; then
      echo "FAIL: dash($name) exited early" >&2; cat "$work/dash-$name.err" >&2; exit 1
    fi
    if curl -fsS "http://127.0.0.1:$port/api/state?full=1" >"$work/state-$name.json" 2>/dev/null; then
      if python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if s.get("session_reconcile") and s.get("overview") else 1)' "$work/state-$name.json" 2>/dev/null; then
        echo "$port"
        return 0
      fi
    fi
    sleep 0.1
  done
  echo "FAIL: dash($name) did not serve state" >&2; cat "$work/dash-$name.err" >&2; exit 1
}

stop_dash() {
  kill "$dash_pid" 2>/dev/null || true
  wait "$dash_pid" 2>/dev/null || true
  dash_pid=""
}

echo
echo "== 1. real GET /api/state?full=1: per-pool relay agents + freshness =="
port="$(start_dash with-relay "$fixture/relay-status.json")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-with-relay.json"
python3 - "$work/state-with-relay.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
pools = {p["pool"]: p for p in s["overview"]["pools"]}
print("overview_pools=" + json.dumps({k: {x: v.get(x) for x in ("supply_status", "relay_agents", "relay_observed", "supply_age_s")} for k, v in pools.items()}, ensure_ascii=False, sort_keys=True))
assert pools["colab"]["relay_agents"] == 3 and pools["colab"]["supply_status"] == "ok", pools["colab"]
assert isinstance(pools["colab"]["supply_age_s"], (int, float)) and pools["colab"]["supply_age_s"] <= 120, pools["colab"]
assert "relay_agents" not in pools["kaggle"], f"unobserved relay must not be 0: {pools['kaggle']}"
assert pools["kaggle"]["supply_status"] == "stale", pools["kaggle"]
assert pools["local"]["relay_agents"] == 2 and pools["local"]["supply_status"] == "ok", pools["local"]
assert "relay_agents" not in pools["device"] and pools["device"]["supply_status"] == "no_data", pools["device"]

r = s["session_reconcile"]
src = {x["key"]: x for x in r["sources"]}
reg, relay = src["session_registry"], src["relay_agents"]
print("session_registry=" + json.dumps({k: reg.get(k) for k in ("status", "count", "by_pool", "age_s", "error", "detail")}, ensure_ascii=False, sort_keys=True))
print("relay_agents=" + json.dumps({k: relay.get(k) for k in ("status", "count", "by_pool", "age_s", "stale")}, ensure_ascii=False, sort_keys=True))
print("reconcile_age_s=" + json.dumps(r.get("age_s")))
# by_pool must add up to count; exact count is beta's known shim/ACP split
# (dash-bypool2 fixes it, this branch only verifies the invariant).
assert reg["count"] == sum(reg["by_pool"].values()), reg
assert set(reg["by_pool"]) == {"colab", "device", "kaggle", "local"}, reg["by_pool"]
assert relay["count"] == 4 and 118 <= relay["age_s"] <= 122 and relay["stale"] is True, relay
# 7322 added by_pool to the relay source; it must still reconcile to the total.
assert relay["by_pool"] == {"colab": 2, "kaggle": 2}, relay
assert sum(relay["by_pool"].values()) == relay["count"], relay
assert r["age_s"] == relay["age_s"], f"aggregate age must be the oldest source, not 0: {r.get('age_s')}"
print("PASS: per-pool supply values carry freshness; missing relay pool omitted; reconcile age=oldest source")
PY
stop_dash

echo
echo "== 2. missing relay-status is no_data, not zero =="
port="$(start_dash missing-relay '')"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-relay.json"
python3 - "$work/state-missing-relay.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = s["session_reconcile"]
src = {x["key"]: x for x in r["sources"]}
relay, reg = src["relay_agents"], src["session_registry"]
pools = {p["pool"]: p for p in s["overview"]["pools"]}
print("missing_relay_raw=" + json.dumps(relay, ensure_ascii=False, sort_keys=True))
assert relay["status"] == "no_data" and "count" not in relay and "by_pool" not in relay, relay
assert reg["status"] == "ok" and reg["count"] == sum(reg["by_pool"].values()), reg
assert "relay_agents" not in pools["kaggle"], pools["kaggle"]
print("PASS: missing relay source is no_data with count omitted; unobserved pool still has no 0")
PY
stop_dash

echo
echo "ALL PASS (per-pool relay agents + missing!=0 + freshness)"
