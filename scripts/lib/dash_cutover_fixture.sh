#!/usr/bin/env bash
# Shared isolated fixture for the fail-first dash cutover verification scripts.
# Callers must set: repo, work, bin.  Nothing here touches production paths;
# HOME/state are redirected under $work and the fixture DB is a temp SQLite file.

dash_cutover_free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

dash_cutover_make_fixture() {
  fixture="$work/fixture"
  home="$work/home"
  mkdir -p "$fixture" "$home" "$work/state"
  python3 - "$fixture" <<'PY'
import json, sys, time
from pathlib import Path
d = Path(sys.argv[1])
d.joinpath("backends.json").write_text(json.dumps({"backends": []}))
d.joinpath("leases.json").write_text(json.dumps({"version": 1, "leases": {}}))
for name in ("colab-lease.json", "kaggle-lease.json", "modelscope-lease.json", "modelscope-ai-lease.json"):
    d.joinpath(name).write_text(json.dumps({"version": 1, "leases": []}))
d.joinpath("sessions.jsonl").write_text("")
# Fresh observed-empty provider status + readable empty event log give the
# legacy side a real observed zero (not missing-source UNKNOWN), so an empty
# collected DB row can converge to match instead of comparing UNKNOWN.
status_dir = d / "provider-status"
status_dir.mkdir(exist_ok=True)
now = int(time.time())
for pool in ("colab", "kaggle"):
    status_dir.joinpath(pool + ".json").write_text(json.dumps({
        "provider": pool, "kind": "leased", "updated_at": now,
        "backends": [], "events": [],
    }))
PY
  "$bin" db collect-dash -once -json -db "$fixture/bridge.db" \
    -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
    -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
    -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
    -sessions "$fixture/sessions.jsonl" >"$work/collect.json" 2>"$work/collect.err"
  echo "fixture_collect_rc=$? db=$fixture/bridge.db"
}

# dash_cutover_start [extra dash args...]
dash_cutover_start() {
  port="$(dash_cutover_free_port)"
  local ledger=""
  local prev=""
  for arg in "$@"; do
    if [ "$prev" = "--dash-db-read-shadow-ledger" ]; then ledger="$arg"; fi
    prev="$arg"
  done
  HOME="$home" BRIDGE_STATE_DIR="$work/state" BRIDGE_DASH_DB_READ_ENABLE="${BRIDGE_DASH_DB_READ_ENABLE:-1}" \
    "$bin" dash -listen "127.0.0.1:$port" -interval 1 -history 5 -procs 0 \
    -config "$fixture/backends.json" -leases "$fixture/leases.json" \
    -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
    -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
    -state "$work/history.jsonl" -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue '' \
    -executor-telemetry-db '' -relay-control '' -executors '' -executor-dead '' -proxy-status '' -enroll-store '' \
    -admin-file '' -logs-file "$work/logs.json" -sched '' -modelscope-cn-lease '' -lease-params '' \
    -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false \
    -snapshot-transcripts '' -provider-status-dir "$fixture/provider-status" -events-file "$fixture/sessions.jsonl" \
    -bridge-db "$fixture/bridge.db" -legacy-sqlite-reads \
    -relay-status "$fixture/relay-status.json" "$@" >"$work/dash.out" 2>"$work/dash.err" &
  dash_pid=$!
  for _ in $(seq 1 150); do
    if ! kill -0 "$dash_pid" 2>/dev/null; then
      wait "$dash_pid" 2>/dev/null; early_rc=$?
      echo "dash_exited_early rc=$early_rc" >&2
      sed -n '1,20p' "$work/dash.err" >&2
      [ "$early_rc" -eq 0 ] && early_rc=1
      return "$early_rc"
    fi
    if curl -fsS "http://127.0.0.1:$port/healthz" >/dev/null 2>&1; then
      if [ -n "$ledger" ]; then
        # First Refresh runs asynchronously; wait for its ledger row so the
        # immediate stop in the fail-first script cannot race the writer.
        for _ in $(seq 1 70); do
          [ -s "$ledger" ] && break
          kill -0 "$dash_pid" 2>/dev/null || break
          sleep 0.1
        done
      fi
      echo "dash_started pid=$dash_pid port=$port"
      return 0
    fi
    sleep 0.1
  done
  echo "dash_start_timeout" >&2
  return 1
}

dash_cutover_stop() {
  if [ -n "${dash_pid:-}" ]; then
    kill "$dash_pid" 2>/dev/null || true
    wait "$dash_pid" 2>/dev/null || true
    dash_pid=""
  fi
}

# Print the db_read_shadow object from the real /api/state endpoint.
dash_cutover_shadow() {
  curl -fsS "http://127.0.0.1:$port/api/state?full=1" >"$work/state.json"
  python3 - "$work/state.json" >"$work/shadow.json" <<'PY'
import json, sys
state = json.load(open(sys.argv[1]))
rep = state.get("db_read_shadow")
if not isinstance(rep, dict):
    print("db_read_shadow missing from /api/state", file=sys.stderr)
    sys.exit(1)
print(json.dumps(rep, sort_keys=True))
PY
}
