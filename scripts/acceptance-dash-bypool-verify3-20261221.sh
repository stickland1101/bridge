#!/usr/bin/env bash
# Verification-3 smoke for dash per-pool reconciliation on deployed f71f9ec:
#   - real `bridge db collect-dash` producer path (unified DB);
#   - real dash process + real HTTP GET /api/state?full=1;
#   - session_registry by_pool must match the acp-transcripts scan by_pool;
#   - a missing transcript directory must be no_data and omit live_by_pool
#     (a fake 0 reads as "observed zero sessions").
#
# Everything runs under a temp root with HOME and transcripts redirected; no
# production paths, credentials, or deploy.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-bypool-verify3-XXXXXX")"
bin="$work/bridge"
fixture="$work/fixture"
home="$work/home"
mkdir -p "$fixture" "$home"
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
echo "== fixture: 4 logical sessions, 4 transcripts, 3 relay groups (6 agents) =="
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
echo "== producer path: real collect-dash =="
echo "\$ $bin db collect-dash -once -json -db $db ..."
"$bin" db collect-dash -once -json -db "$db" "${collect_flags[@]}" > "$work/collect.json"
python3 - "$work/collect.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r.get("ok") is True, r
# DB rows are a lifecycle snapshot, not live sessions: printed as its own scope.
print("collect_ok=true sessions_rows=%d events_rows=%d" % (r["sessions"]["rows"], r["events"]["rows"]))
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
      if python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if s.get("session_reconcile") and s.get("session_registry") else 1)' "$work/state-$name.json" 2>/dev/null; then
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
echo "== 1. real GET /api/state?full=1: registry by_pool vs transcripts by_pool =="
port="$(start_dash full "$db" "$fixture/relay-status.json" "$fixture/acp-transcripts")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-full.json"
python3 - "$work/state-full.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
tr = s["session_transcripts"]
print("transcripts=" + json.dumps({k: tr.get(k) for k in ("status", "live", "live_by_pool", "age_s", "detail")}, ensure_ascii=False, sort_keys=True))
assert tr["status"] == "ok" and tr["live"] == 4, tr
assert tr["live_by_pool"] == {"colab": 2, "device": 0, "kaggle": 1, "local": 1}, tr["live_by_pool"]

reg = s["session_registry"]
print("session_registry=" + json.dumps({k: reg.get(k) for k in ("live", "live_by_pool", "event_live", "transcript_added")}, ensure_ascii=False, sort_keys=True))
src = {x["key"]: x for x in s["session_reconcile"]["sources"]}
rsrc = src["session_registry"]
print("reconcile_registry=" + json.dumps({k: rsrc.get(k) for k in ("status", "count", "by_pool", "age_s")}, ensure_ascii=False, sort_keys=True))
assert reg["live"] == tr["live"] == 4, (reg.get("live"), tr["live"])
for k in ("colab", "kaggle", "local"):
    assert reg["live_by_pool"][k] == tr["live_by_pool"][k], (k, reg["live_by_pool"], tr["live_by_pool"])
assert rsrc["count"] == 4 and rsrc["by_pool"]["local"] == 1, rsrc
print("PASS: session_registry matches transcripts per pool (4 = 4; colab 2, kaggle 1, local 1)")
PY
stop_dash

echo
echo "== 2. missing transcript dir: no_data and live_by_pool omitted, never 0 =="
port="$(start_dash missing-transcripts "$db" "$fixture/relay-status.json" "$work/no-transcripts")"
echo "\$ curl -fsS 'http://127.0.0.1:$port/api/state?full=1'  # saved state-missing-transcripts.json"
python3 - "$work/state-missing-transcripts.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
tr = s.get("session_transcripts") or {}
print("missing_transcripts=" + json.dumps({k: tr.get(k) for k in ("status", "known", "live", "live_by_pool", "detail")}, ensure_ascii=False, sort_keys=True))
assert tr.get("status") == "no_data", tr
assert not tr.get("live_by_pool"), f"missing transcripts must omit live_by_pool, got {tr.get('live_by_pool')}"
print("PASS: missing transcript dir is no_data with live_by_pool omitted")
PY
stop_dash

echo
echo "ALL PASS (by_pool parity + missing!=0)"
