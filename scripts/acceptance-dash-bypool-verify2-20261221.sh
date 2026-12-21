#!/usr/bin/env bash
# Verification-2 smoke for dash per-pool reconciliation:
#   - beta contains the 7267 settlement (checked by the report, not here);
#   - the three overview pools with a supply mapping (colab/kaggle/local) are
#     reconciled against relay registrations imported through the real
#     `bridge db import-relay` + `bridge db collect-dash` producer path;
#   - session_registry is reconciled against the real acp-transcripts scan;
#   - missing sources are no_data with the number omitted, never a fake 0.
#
# Everything runs under a temp root with HOME/transcripts redirected; no
# production paths, credentials, or deploy.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-bypool-verify2-XXXXXX")"
bin="$work/bridge"
fixture="$work/fixture"
home="$work/home"
mkdir -p "$fixture" "$home" "$work/missing"
dash_pid=""
cleanup() {
  if [ -n "$dash_pid" ]; then
    kill "$dash_pid" 2>/dev/null || true
    wait "$dash_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

echo "== build =="
echo "\$ go build -o $bin ./cmd/bridge"
go build -o "$bin" ./cmd/bridge
echo "build_rc=0"

echo
echo "== fixture: 4 logical sessions, 3 relay groups (6 agents), 4 transcripts =="
python3 - "$fixture" <<'PY'
import json, sys, time
from pathlib import Path
d = Path(sys.argv[1]); now = int(time.time())
d.joinpath("backends.json").write_text(json.dumps({"backends": [
    {"name": "colab-a", "kind": "colab", "provider": "colab", "session": True, "max_concurrent": 4},
    {"name": "kaggle-a", "kind": "kaggle", "provider": "kaggle", "session": True, "max_concurrent": 4},
    {"name": "local-a", "kind": "resident", "local": True, "provider": "local", "session": True, "max_concurrent": 4},
]}))
d.joinpath("leases.json").write_text(json.dumps({"version": 1, "leases": {}}))
for name in ("colab-lease.json", "kaggle-lease.json", "modelscope-lease.json", "modelscope-ai-lease.json"):
    d.joinpath(name).write_text(json.dumps({"version": 1, "leases": []}))
sessions = [("colab-s1", "colab-a", "sid-colab-1", "tr-colab-1"),
            ("colab-s2", "colab-a", "sid-colab-2", "tr-colab-2"),
            ("kaggle-s1", "kaggle-a", "sid-kaggle-1", "tr-kaggle-1"),
            ("local-s1", "local-a", "sid-local-1", "tr-local-1")]
rows = []
for i, (shim, backend, sid, trace) in enumerate(sessions):
    base = now - 20 + i
    rows.extend([
        # shim START carries trace but no sid; ACP CONNECT carries the sid.
        {"ts": base, "id": shim, "kind": "START", "trace": trace},
        {"ts": base + 1, "id": "acp-" + shim, "kind": "CONNECT", "backend": backend, "sid": sid, "trace": trace},
        {"ts": now - 5, "id": "acp-" + shim, "kind": "HEARTBEAT", "backend": backend, "sid": sid, "trace": trace},
    ])
d.joinpath("sessions.jsonl").write_text("".join(json.dumps(r, separators=(",", ":")) + "\n" for r in rows))
# 19001 -> colab 3; 19002 -> kaggle 1 + local 1 (members sorted);
# 19003 -> local 1 (no members, one backend weight). Total 6.
d.joinpath("relay-status.json").write_text(json.dumps({
    "version": 1, "pid": 123, "updated": now, "groups": [
        {"id": "19001", "listen": ":19001", "enabled": True, "agents": 3,
         "members": ["colab-a"], "backends": ["colab-a"], "updated": now},
        {"id": "19002", "listen": ":19002", "enabled": True, "agents": 2,
         "members": ["kaggle-a", "local-a"], "backends": ["kaggle-a", "local-a"], "updated": now},
        {"id": "19003", "listen": ":19003", "enabled": True, "agents": 1,
         "members": [], "backends": ["local-a"], "updated": now},
    ],
}))
tr = d / "acp-transcripts" / "agent-a"; tr.mkdir(parents=True)
for _, _, sid, _ in sessions:
    (tr / (sid + ".jsonl")).write_text(json.dumps({"type": "message", "role": "assistant", "text": "hi"}) + "\n")
PY

collect_flags=(
  -backends "$fixture/backends.json" -leases "$fixture/leases.json"
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json"
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json"
  -sessions "$fixture/sessions.jsonl"
)

db="$fixture/bridge.db"
echo
echo "== producer path: import relay, then real collect-dash =="
echo "\$ $bin db import-relay -db $db -relay-status $fixture/relay-status.json -json"
"$bin" db import-relay -db "$db" -relay-status "$fixture/relay-status.json" -json > "$work/import-relay.json"
cat "$work/import-relay.json"
echo "\$ $bin db collect-dash -once -json -db $db ..."
"$bin" db collect-dash -once -json -db "$db" "${collect_flags[@]}" > "$work/collect.json"
python3 - "$work/collect.json" "$db" <<'PY'
import json, sqlite3, sys
r = json.load(open(sys.argv[1]))
assert r.get("ok") is True, r
print("collect_ok=true sessions_rows=%d events_rows=%d" % (r["sessions"]["rows"], r["events"]["rows"]))
db = sqlite3.connect(sys.argv[2])
rows = {p: (a, o) for p, a, o in db.execute(
    "SELECT pool,relay_agents,relay_observed FROM pool_watermark "
    "WHERE observed_at_ms=(SELECT MAX(observed_at_ms) FROM pool_watermark)")}
print("pool_watermark=" + json.dumps(rows, sort_keys=True))
assert rows["colab"] == (3, 1) and rows["kaggle"] == (1, 1) and rows["resident"] == (2, 1), rows
PY

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

dash_flags=(
  -interval 1 -history 5 -procs 0
  -config "$fixture/backends.json" -leases "$fixture/leases.json"
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json"
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json"
  -state "$work/history.jsonl" -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue ''
  -executor-telemetry-db '' -relay-control '' -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file ''
  -logs-file "$work/logs.json" -sched '' -modelscope-cn-lease '' -lease-params '' -colab-control '' -colab-health ''
  -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false -snapshot-transcripts ''
  -provider-status-dir '' -events-file ''
)

start_dash() {
  local name=$1 dbpath=$2 relay=$3 transcripts=$4 port
  port="$(free_port)"
  HOME="$home" BRIDGE_DB_READ="sessions,events" CODEG_ACP_TRANSCRIPTS="$transcripts" \
    "$bin" dash -listen "127.0.0.1:$port" "${dash_flags[@]}" \
    -bridge-db "$dbpath" -legacy-sqlite-reads -relay-status "$relay" \
    >"$work/dash-$name.out" 2>"$work/dash-$name.err" &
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
echo "== 1. real GET /api/state?full=1: three overview pools vs relay + transcripts =="
port="$(start_dash full "$db" "$fixture/relay-status.json" "$fixture/acp-transcripts")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-full.json"
python3 - "$work/state-full.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
pools = {p["pool"]: p for p in s["overview"]["pools"]}
relay_got = {k: pools[k].get("relay_agents") for k in ("colab", "kaggle", "local")}
print("overview_three_pool_relay=" + json.dumps(relay_got, sort_keys=True))
assert relay_got == {"colab": 3, "kaggle": 1, "local": 2}, relay_got
assert "relay_agents" not in pools["device"] and pools["device"]["supply_status"] == "no_data", pools["device"]
for k in ("colab", "kaggle", "local"):
    assert pools[k]["supply_status"] == "ok", pools[k]

r = s["session_reconcile"]
src = {x["key"]: x for x in r["sources"]}
relay = src["relay_agents"]
print("reconcile_relay=" + json.dumps({k: relay.get(k) for k in ("status", "count", "by_pool", "age_s")}, sort_keys=True))
assert relay["count"] == 6, relay
# 7322 added by_pool to the relay source; unattributed groups are disclosed in
# detail, so by_pool + unattributed must reconcile to the total.
import re
m = re.search(r"unattributed=(\d+)", relay.get("detail", ""))
unattributed = int(m.group(1)) if m else 0
assert sum(relay["by_pool"].values()) + unattributed == relay["count"], relay
assert sum(relay_got.values()) == relay["count"], (relay_got, relay["count"])

tr = s["session_transcripts"]
print("transcripts=" + json.dumps({k: tr.get(k) for k in ("status", "live", "live_by_pool", "detail")}, ensure_ascii=False, sort_keys=True))
assert tr["status"] == "ok" and tr["live"] == 4, tr
assert tr["live_by_pool"] == {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, tr["live_by_pool"]

reg = s["session_registry"]
print("session_registry=" + json.dumps({k: reg.get(k) for k in ("live", "live_by_pool", "event_live", "transcript_added")}, ensure_ascii=False, sort_keys=True))
assert reg["live"] == tr["live"] == 4, (reg.get("live"), tr["live"])
for k in ("colab", "kaggle", "local"):
    assert reg["live_by_pool"][k] == tr["live_by_pool"][k], (k, reg["live_by_pool"], tr["live_by_pool"])
regsrc = src["session_registry"]
assert regsrc["count"] == 4 and regsrc["by_pool"]["local"] == 1, regsrc
print("PASS: three-pool relay numbers sum to relay count; session_registry matches transcripts")
PY
stop_dash

echo
echo "== 2. missing relay producer: no relay_agents, never 0 =="
db_missing="$work/missing/bridge.db"
"$bin" db collect-dash -once -json -db "$db_missing" "${collect_flags[@]}" > "$work/collect-missing.json"
port="$(start_dash missing-relay "$db_missing" "" "$fixture/acp-transcripts")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-relay.json"
python3 - "$work/state-missing-relay.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
pools = {p["pool"]: p for p in s["overview"]["pools"]}
print("missing_relay_pools=" + json.dumps({k: {x: pools[k].get(x) for x in ("supply_status", "relay_agents", "relay_observed")} for k in ("colab", "kaggle", "local")}, sort_keys=True))
for k in ("colab", "kaggle", "local"):
    assert "relay_agents" not in pools[k], (k, pools[k])
    assert pools[k]["supply_status"] == "stale", (k, pools[k])
r = s["session_reconcile"]; src = {x["key"]: x for x in r["sources"]}
relay = src["relay_agents"]
print("missing_relay_source=" + json.dumps({k: relay.get(k) for k in ("status", "count", "by_pool", "detail")}, ensure_ascii=False, sort_keys=True))
assert relay["status"] == "no_data" and "count" not in relay and "by_pool" not in relay, relay
print("PASS: missing relay is no_data and every unobserved pool omits relay_agents")
PY
stop_dash

echo
echo "== 3. missing session source (empty unified DB): no count/by_pool =="
db_empty="$work/missing/empty.db"
"$bin" db import-relay -db "$db_empty" -relay-status "$fixture/relay-status.json" -json > "$work/import-relay-empty.json"
port="$(start_dash missing-sessions "$db_empty" "$fixture/relay-status.json" "$work/no-transcripts")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-sessions.json"
python3 - "$work/state-missing-sessions.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = s["session_reconcile"]; src = {x["key"]: x for x in r["sources"]}
reg = src["session_registry"]
print("missing_registry_source=" + json.dumps({k: reg.get(k) for k in ("status", "count", "by_pool", "detail")}, ensure_ascii=False, sort_keys=True))
assert reg["status"] == "no_data" and "count" not in reg and "by_pool" not in reg, reg
tr = s.get("session_transcripts") or {}
assert tr.get("status") == "no_data", tr
assert not tr.get("live_by_pool"), f"missing transcripts must omit live_by_pool, got {tr.get('live_by_pool')}"
pools = {p["pool"]: p for p in s["overview"]["pools"]}
for k in ("colab", "kaggle", "local", "device"):
    assert "relay_agents" not in pools[k], (k, pools[k])
print("PASS: missing session/transcript source is no_data with count/by_pool omitted")
PY
stop_dash

echo
echo "ALL PASS (three-pool relay/transcript parity + missing!=0)"
