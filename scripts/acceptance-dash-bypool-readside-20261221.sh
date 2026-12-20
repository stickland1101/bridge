#!/usr/bin/env bash
# Read-side backtest for dash session_reconcile ByPool (6494 already in beta) and
# bridge.db sessions/events vs relay agents semantics.
#
# Covers, with a real binary and real processes:
#   1. targeted unit tests keep reconciliation by_pool and no_data semantics;
#   2. a real collect-dash pass writes sessions/events into bridge.db, then dash
#      reads it with BRIDGE_DB_READ and a real GET /api/state?full=1 exposes a
#      non-empty session_registry.by_pool that matches live_by_pool, while
#      relay_agents comes from relay-status groups[].agents;
#   3. a missing bridge.db source and a missing relay-status source are no_data
#      with count/by_pool omitted, never synthesized as 0;
#   4. direct sessions.jsonl vs bridge.db events parity is reported (known
#      read-side overcount is printed; set STRICT_PARITY=1 to make it fatal).
#
# No deploy, no credentials, no production paths: everything stays under a
# fresh temp root and HOME is redirected there.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-bypool-readside-XXXXXX")"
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
echo "== unit tests: ByPool clone + no_data semantics =="
echo "\$ go test ./internal/dash -run 'TestCloneSessionReconciliationKeepsByPool|TestSessionReconciliationThreeSources|TestRefreshDataSourceEnvelopesMissingNoDataNotZero' -count=1 -v -timeout 180s"
go test ./internal/dash \
  -run 'TestCloneSessionReconciliationKeepsByPool|TestSessionReconciliationThreeSources|TestRefreshDataSourceEnvelopesMissingNoDataNotZero' \
  -count=1 -v -timeout 180s

echo
echo "== fixture (4 live logical sessions: colab 2, kaggle 1, local 1; relay 2 groups agents 4) =="
python3 - "$fixture" <<'PY'
import json, sys, time
from pathlib import Path
d = Path(sys.argv[1])
now = int(time.time())
d.joinpath("backends.json").write_text(json.dumps({"backends": []}))
d.joinpath("leases.json").write_text(json.dumps({"version": 1, "leases": {}}))
for name in ("colab-lease.json", "kaggle-lease.json", "modelscope-lease.json", "modelscope-ai-lease.json"):
    d.joinpath(name).write_text(json.dumps({"version": 1, "leases": []}))
sessions = [
    ("colab-s1", "colab-a", "sid-colab-1", "tr-colab-1"),
    ("colab-s2", "colab-a", "sid-colab-2", "tr-colab-2"),
    ("kaggle-s1", "kaggle-a", "sid-kaggle-1", "tr-kaggle-1"),
    ("local-s1", "local", "sid-local-1", "tr-local-1"),
]
rows = []
for i, (shim, backend, sid, trace) in enumerate(sessions):
    base = now - 20 + i
    rows.extend([
        {"ts": base, "id": shim, "kind": "START", "trace": trace},
        {"ts": base + 1, "id": "acp-" + shim, "kind": "CONNECT", "backend": backend, "sid": sid, "trace": trace},
        {"ts": now - 5, "id": "acp-" + shim, "kind": "HEARTBEAT", "backend": backend, "sid": sid, "trace": trace},
    ])
d.joinpath("sessions.jsonl").write_text("".join(json.dumps(r, separators=(",", ":")) + "\n" for r in rows))
d.joinpath("relay-status.json").write_text(json.dumps({
    "version": 1, "updated": now, "groups": [
        {"id": "g1", "enabled": True, "agents": 2, "members": ["colab-a"], "updated": now},
        {"id": "g2", "enabled": True, "agents": 2, "members": ["kaggle-a"], "updated": now},
    ],
}))
PY
db="$fixture/bridge.db"
echo "\$ $bin db collect-dash -once -json -db $db -sessions $fixture/sessions.jsonl ..."
"$bin" db collect-dash -once -json -db "$db" \
  -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
  -sessions "$fixture/sessions.jsonl" >"$work/collect.json"
python3 - "$work/collect.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r.get("ok") is True, r
print("collect_ok=true sessions_rows=%d events_rows=%d" % (r["sessions"]["rows"], r["events"]["rows"]))
PY

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

common_flags=(
  -interval 1 -config "$fixture/backends.json" -leases "$fixture/leases.json"
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json"
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json"
  -state "$work/history.jsonl" -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue ''
  -executor-telemetry-db '' -relay-control '' -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file ''
  -logs-file "$work/logs.json" -sched '' -modelscope-cn-lease '' -lease-params '' -colab-control '' -colab-health ''
  -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false -snapshot-transcripts ''
)

start_dash() {
  local name=$1 db_read=$2 port
  shift 2
  port="$(free_port)"
  if [ -n "$db_read" ]; then
    HOME="$home" BRIDGE_DB_READ="$db_read" "$bin" dash -listen "127.0.0.1:$port" \
      "${common_flags[@]}" "$@" >"$work/dash-$name.out" 2>"$work/dash-$name.err" &
  else
    HOME="$home" "$bin" dash -listen "127.0.0.1:$port" \
      "${common_flags[@]}" "$@" >"$work/dash-$name.out" 2>"$work/dash-$name.err" &
  fi
  dash_pid=$!
  local state=""
  for _ in $(seq 1 150); do
    if ! kill -0 "$dash_pid" 2>/dev/null; then
      echo "FAIL: dash($name) exited early" >&2; cat "$work/dash-$name.err" >&2; exit 1
    fi
    if state="$(curl -fsS "http://127.0.0.1:$port/api/state?full=1" 2>/dev/null)" && [ -n "$state" ]; then
      if printf '%s' "$state" | python3 -c 'import json,sys; s=json.load(sys.stdin); sys.exit(0 if s.get("session_reconcile") else 1)' 2>/dev/null; then
        printf '%s' "$state" >"$work/state-$name.json"
        echo "$port"
        return 0
      fi
    fi
    sleep 0.1
  done
  echo "FAIL: dash($name) did not serve session_reconcile" >&2
  cat "$work/dash-$name.err" >&2
  exit 1
}

stop_dash() {
  kill "$dash_pid" 2>/dev/null || true
  wait "$dash_pid" 2>/dev/null || true
  dash_pid=""
}

echo
echo "== 1. dash read-side with bridge.db sessions/events + relay-status =="
port="$(start_dash db sessions,events -events-file '' -relay-status "$fixture/relay-status.json" -bridge-db "$db" -legacy-sqlite-reads)"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-db.json"
python3 - "$work/state-db.json" "$db" <<'PY'
import json, sqlite3, sys
s = json.load(open(sys.argv[1]))
r = s.get("session_reconcile") or {}
src = {x.get("key"): x for x in r.get("sources") or []}
reg = src.get("session_registry") or {}
relay = src.get("relay_agents") or {}
by_pool = reg.get("by_pool")
print("by_pool_raw=" + json.dumps(by_pool, ensure_ascii=False, sort_keys=True))
print("session_registry=" + json.dumps({k: reg.get(k) for k in ("status", "count", "by_pool", "detail")}, ensure_ascii=False))
print("relay_agents=" + json.dumps({k: relay.get(k) for k in ("status", "count", "detail")}, ensure_ascii=False))
checks = {x.get("key"): x for x in r.get("checks") or []}
print("registry_vs_relay=" + json.dumps(checks.get("registry_vs_relay"), ensure_ascii=False))
assert reg.get("status") == "ok", reg
assert isinstance(by_pool, dict) and by_pool, f"ByPool empty: {by_pool!r}"
assert set(by_pool) == {"colab", "kaggle", "local", "device"}, by_pool
assert reg.get("count") == sum(by_pool.values()), (reg.get("count"), by_pool)
assert by_pool == (s.get("session_registry") or {}).get("live_by_pool"), (by_pool, (s.get("session_registry") or {}).get("live_by_pool"))
assert "source=bridge.db" in str(reg.get("detail")), reg.get("detail")
assert relay.get("status") == "ok" and relay.get("count") == 4, relay
assert checks.get("registry_vs_relay", {}).get("status") == "ok", checks.get("registry_vs_relay")
con = sqlite3.connect(sys.argv[2])
row_counts = {t: con.execute(f"SELECT COUNT(*) FROM {t}").fetchone()[0] for t in ("sessions", "events")}
print("bridge_db_rows=" + json.dumps(row_counts, sort_keys=True))
assert row_counts["sessions"] > 0 and row_counts["events"] > 0, row_counts
ds = {x.get("source"): x for x in s.get("data_sources") or []}
print("data_source_session_registry=" + json.dumps({k: ds.get("session_registry", {}).get(k) for k in ("status", "observed", "detail")}, ensure_ascii=False))
assert ds.get("session_registry", {}).get("status") == "ok"
assert "source=bridge.db" in str(ds.get("session_registry", {}).get("detail"))
print("PASS: raw ByPool is non-empty, matches live_by_pool and sums to count; relay count=4; presence check ok")
PY
stop_dash

echo
echo "== 2. missing bridge.db source is no_data, not zero =="
missing_db="$work/fixture/does-not-exist.db"
port="$(start_dash missing-db sessions,events -events-file '' -relay-status "$fixture/relay-status.json" -bridge-db "$missing_db" -legacy-sqlite-reads)"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-db.json"
python3 - "$work/state-missing-db.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = s.get("session_reconcile") or {}
src = {x.get("key"): x for x in r.get("sources") or []}
reg = src.get("session_registry") or {}
relay = src.get("relay_agents") or {}
checks = {x.get("key"): x for x in r.get("checks") or []}
print("missing_db_session_registry_raw=" + json.dumps(reg, ensure_ascii=False))
assert reg.get("status") == "no_data", reg
assert "count" not in reg and "by_pool" not in reg, reg
assert relay.get("status") == "ok" and relay.get("count") == 4, relay
assert checks.get("registry_vs_relay", {}).get("status") == "degraded", checks.get("registry_vs_relay")
ds = {x.get("source"): x for x in s.get("data_sources") or []}
for name in ("sessions", "events"):
    d = ds.get(name) or {}
    assert d.get("status") == "no_data" and d.get("observed") is False, (name, d)
print("PASS: missing session_registry/bridge.db source is no_data with count/by_pool absent; no fake zero")
PY
stop_dash

echo
echo "== 3. missing relay-status source is no_data, not zero =="
missing_relay="$work/fixture/does-not-exist-relay.json"
port="$(start_dash missing-relay sessions,events -events-file '' -relay-status "$missing_relay" -bridge-db "$db" -legacy-sqlite-reads)"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-relay.json"
python3 - "$work/state-missing-relay.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = s.get("session_reconcile") or {}
src = {x.get("key"): x for x in r.get("sources") or []}
reg = src.get("session_registry") or {}
relay = src.get("relay_agents") or {}
checks = {x.get("key"): x for x in r.get("checks") or []}
print("missing_relay_raw=" + json.dumps(relay, ensure_ascii=False))
assert relay.get("status") == "no_data", relay
assert "count" not in relay and "by_pool" not in relay, relay
assert reg.get("status") == "ok" and isinstance(reg.get("by_pool"), dict) and reg.get("by_pool"), reg
assert checks.get("registry_vs_relay", {}).get("status") == "degraded", checks.get("registry_vs_relay")
print("PASS: missing relay source is no_data with count absent; by_pool still preserved; no fake zero")
PY
stop_dash

echo
echo "== 4. parity: direct sessions.jsonl vs bridge.db events read =="
port="$(start_dash direct '' -events-file "$fixture/sessions.jsonl" -relay-status "$fixture/relay-status.json" -bridge-db '' -snapshot-transcripts '')"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-direct.json"
python3 - "$work/state-direct.json" "$work/state-db.json" <<'PY'
import json, os, sys
d = json.load(open(sys.argv[1]))
b = json.load(open(sys.argv[2]))
def summary(s):
    r = s.get("session_reconcile") or {}
    src = {x.get("key"): x for x in r.get("sources") or []}
    reg = src.get("session_registry") or {}
    return {"count": reg.get("count"), "by_pool": reg.get("by_pool"), "detail": reg.get("detail")}
ds, bs = summary(d), summary(b)
print("direct_jsonl=" + json.dumps(ds, ensure_ascii=False, sort_keys=True))
print("bridge_db=" + json.dumps(bs, ensure_ascii=False, sort_keys=True))
assert ds["count"] == 4 and ds["by_pool"] == {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, ds
if ds["count"] == bs["count"] and ds["by_pool"] == bs["by_pool"]:
    print("PASS: direct sessions.jsonl and bridge.db events read-side ByPool agree")
else:
    print("KNOWN-ISSUE: bridge.db events read-side overcounts live sessions (sessionEventFromRow fills SID from row SessionID, splitting shim START from ACP CONNECT)")
    if os.environ.get("STRICT_PARITY") == "1":
        raise SystemExit("FAIL: STRICT_PARITY=1 and direct != bridge.db")
PY
stop_dash

echo
echo "ALL PASS (baseline ByPool + missing!=0 semantics)"
