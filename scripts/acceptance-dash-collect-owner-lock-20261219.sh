#!/usr/bin/env bash
# Black-box acceptance: collect-dash must publish through the state-owner
# single-writer socket (not grab a direct SQLite writer lock), while dash
# still starts and serves /api/state from the collected unified DB.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/lane-dash-ownerlock-smoke-XXXXXX")"
owner_pid=""
dash_pid=""
cleanup() {
  if [ -n "$dash_pid" ]; then kill "$dash_pid" 2>/dev/null || true; wait "$dash_pid" 2>/dev/null || true; fi
  if [ -n "$owner_pid" ]; then kill "$owner_pid" 2>/dev/null || true; wait "$owner_pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

bin="$work/bridge"
go build -o "$bin" "$repo/cmd/bridge"

fixture="$work/fixture"
home="$work/home"
sockdir="$work/sock"
mkdir -p "$fixture" "$home" "$sockdir"
chmod 700 "$sockdir"

python3 - "$fixture" <<'PY'
import json, sys
from pathlib import Path
d = Path(sys.argv[1])
(d / "backends.json").write_text(json.dumps({"backends": [
    {"name": "local-a", "local": True, "priority": 10, "session": True, "exec": True, "max_concurrent": 2},
    {"name": "colab-a", "url": "http://127.0.0.1:19001", "priority": 5, "kind": "colab", "session": True, "max_concurrent": 1},
    {"name": "kaggle-a", "url": "http://127.0.0.1:19002", "priority": 1, "kind": "kaggle", "session": True, "max_concurrent": 1},
]}, ensure_ascii=False))
(d / "leases.json").write_text(json.dumps({"version": 1, "leases": {
    "k1": {"key": "k1", "agent": "pi", "backend": "local-a", "mode": "local", "pid": 123,
           "created_at": 1797624900, "heartbeat_at": 1797624905,
           "session_id": "secret-session", "resume_token": "secret-token"},
    "k2": {"key": "k2", "agent": "pi", "backend": "local-a", "mode": "local", "pid": 124,
           "created_at": 1797624900, "heartbeat_at": 1797624906},
}}))
(d / "colab-lease.json").write_text(json.dumps({"version": 1, "leases": [{
    "id": "cl1", "backend": "colab-a", "status": "active", "role": "active",
    "started": 1797624900, "updated": 1797624905, "expires_at": 1797628500,
}]}))
(d / "kaggle-lease.json").write_text(json.dumps({"version": 1, "leases": []}))
(d / "modelscope-lease.json").write_text(json.dumps({"version": 1, "leases": []}))
lines = []
base = 1797624900
lines.append(json.dumps({"ts": base, "id": "s-long", "kind": "START", "backend": "colab-a", "trace": "tr-long"}))
for i in range(300):
    lines.append(json.dumps({"ts": base + 1 + i, "id": "s-long", "kind": "HEARTBEAT",
                             "backend": "colab-a", "trace": "tr-long", "ms": 1000 + i,
                             "reason": "heartbeat-" + ("x" * 40)}))
lines.append(json.dumps({"ts": base, "id": "s-short", "kind": "START", "backend": "kaggle-a", "trace": "tr-short"}))
lines.append(json.dumps({"ts": base + 2, "id": "s-short", "kind": "END", "backend": "kaggle-a",
                         "trace": "tr-short", "code": 0, "ms": 2000}))
(d / "sessions.jsonl").write_text("\n".join(lines) + "\n")
PY

db="$fixture/run.db"
sock="$sockdir/owner.sock"

echo "== start owner =="
"$bin" db serve -db "$db" -socket "$sock" >"$work/owner.out" 2>"$work/owner.err" &
owner_pid=$!
for _ in $(seq 1 100); do
  [ -S "$sock" ] && break
  if ! kill -0 "$owner_pid" 2>/dev/null; then
    echo "FAIL: owner exited early" >&2
    cat "$work/owner.err" >&2
    exit 1
  fi
  sleep 0.05
done
[ -S "$sock" ] || { echo "FAIL: owner socket not ready" >&2; cat "$work/owner.err" >&2; exit 1; }
echo "owner_socket=$sock"

echo "== FAIL_TO_PASS: collect-dash through owner socket =="
set +e
BRIDGE_DB_SOCKET="$sock" "$bin" db collect-dash -once -json \
  -db "$db" \
  -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
  -modelscope-lease "$fixture/modelscope-lease.json" -sessions "$fixture/sessions.jsonl" \
  >"$work/collect.json" 2>"$work/collect.err"
collect_rc=$?
set -e
echo "collect_rc=$collect_rc"
echo "collect_stdout=$(cat "$work/collect.json")"
if [ -s "$work/collect.err" ]; then echo "collect_stderr=$(cat "$work/collect.err")"; fi
if [ "$collect_rc" -ne 0 ]; then
  echo "FAIL: collect-dash failed under active owner" >&2
  exit 1
fi
python3 - "$work/collect.json" "$db" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
want = {"components": 3, "leases": 3, "sessions": 2, "events": 303}
if not res.get("ok"):
    raise SystemExit(f"FAIL: ok != true: {res}")
if res.get("target") != sys.argv[2]:
    raise SystemExit(f"FAIL: target={res.get('target')!r} want {sys.argv[2]!r}")
for domain, rows in want.items():
    got = res.get(domain, {}).get("rows")
    obs = res.get(domain, {}).get("observation") or {}
    if got != rows or not res[domain].get("present") or obs.get("row_count") != rows:
        raise SystemExit(f"FAIL: {domain} rows={got} obs={obs} want {rows}")
print("PASS: collect-dash published 3/3/2/303 through socket")
PY

echo "== invariant: direct writer still fenced =="
set +e
"$bin" db migrate -db "$db" -json >"$work/migrate.json" 2>"$work/migrate.err"
migrate_rc=$?
set -e
echo "direct_writer_rc=$migrate_rc"
echo "direct_writer_stdout=$(cat "$work/migrate.json")"
if [ -s "$work/migrate.err" ]; then echo "direct_writer_stderr=$(cat "$work/migrate.err")"; fi
if [ "$migrate_rc" -eq 0 ] || ! grep -q "sqlite writer ownership conflict" "$work/migrate.json" "$work/migrate.err"; then
  echo "FAIL: direct writer was not fenced while owner is active" >&2
  exit 1
fi
echo "PASS: single-writer lock still fences direct writers"

echo "== PASS_TO_PASS: dash startup + /api/state =="
port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
auth="$work/auth"
printf 'admin:pw\n' >"$auth"
chmod 600 "$auth"
HOME="$home" BRIDGE_DB_READ=components,leases,sessions,events \
  "$bin" dash -listen "127.0.0.1:$port" -interval 1 -auth-file "$auth" \
  -config "$fixture/backends.json" -leases "$fixture/leases.json" \
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json" \
  -modelscope-lease "$fixture/modelscope-lease.json" -events-file "$fixture/sessions.jsonl" \
  -bridge-db "$db" -bridge-db-socket "$sock" -legacy-sqlite-reads \
  -state "$work/dash-history.jsonl" -tasks "" -queue-state "" \
  >"$work/dash.out" 2>"$work/dash.err" &
dash_pid=$!
state=""
for _ in $(seq 1 100); do
  if ! kill -0 "$dash_pid" 2>/dev/null; then
    echo "FAIL: dash exited early" >&2
    cat "$work/dash.err" >&2
    exit 1
  fi
  set +e
  state="$(curl -fsS -u admin:pw "http://127.0.0.1:$port/api/state?full=1" 2>"$work/curl.err")"
  curl_rc=$?
  set -e
  if [ "$curl_rc" -eq 0 ] && [ -n "$state" ]; then
    if printf '%s' "$state" | python3 -c 'import json,sys; s=json.load(sys.stdin); d={e.get("source"):e for e in (s.get("data_sources") or [])}; sys.exit(0 if all((d.get(x) or {}).get("status")=="ok" for x in ("components","leases","sessions","events")) else 1)' 2>/dev/null; then break; fi
  fi
  sleep 0.1
done
if [ -z "$state" ]; then
  echo "FAIL: /api/state did not respond" >&2
  cat "$work/dash.err" >&2
  cat "$work/curl.err" >&2
  exit 1
fi
printf '%s' "$state" >"$work/state.json"
python3 - "$work/state.json" <<'PY'
import json, sys
snap = json.load(open(sys.argv[1]))
items = snap.get("data_sources") or []
ds = {e.get("source"): e for e in items if isinstance(e, dict)}
want = {"components": 3, "leases": 3, "sessions": 2, "events": 303}
for domain, rows in want.items():
    d = ds.get(domain) or {}
    if d.get("status") != "ok" or not d.get("observed") or d.get("detail") != f"rows={rows}":
        raise SystemExit(f"FAIL: data_sources[{domain}]={d} want rows={rows} all={json.dumps(ds, ensure_ascii=False)}")
print(f"PASS: /api/state rev={snap.get('rev')} state_bytes={len(json.dumps(snap, ensure_ascii=False))}")
for d in ("components", "leases", "sessions", "events"):
    print(f"data_sources[{d}]={json.dumps(ds[d], ensure_ascii=False, sort_keys=True)}")
PY

kill "$dash_pid" 2>/dev/null || true
wait "$dash_pid" 2>/dev/null || true
dash_pid=""
kill "$owner_pid" 2>/dev/null || true
wait "$owner_pid" 2>/dev/null || true
owner_pid=""

echo "== DB row counts after owner stop =="
python3 - "$db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
counts = {t: con.execute(f"SELECT count(*) FROM {t}").fetchone()[0]
          for t in ("backends", "leases", "sessions", "events", "source_observations")}
print("counts", counts)
want = {"backends": 3, "leases": 3, "sessions": 2, "events": 303, "source_observations": 4}
if counts != want:
    raise SystemExit(f"FAIL: counts={counts} want={want}")
print("PASS: unified DB contents match one real collection pass")
PY

echo "== PASS_TO_PASS: missing sources stay no_data (not 0) + aggregate envelope =="
mfixture="$work/missing-fixture"
mhome="$work/missing-home"
msock="$work/missing-sock"
mkdir -p "$mfixture" "$mhome" "$msock"
chmod 700 "$msock"
printf '{"backends":[]}' >"$mfixture/backends.json"
printf '{"version":1,"leases":{}}' >"$mfixture/leases.json"
for name in colab-lease kaggle-lease modelscope-lease; do
  printf '{"version":1,"leases":[]}' >"$mfixture/$name.json"
done
: >"$mfixture/sessions.jsonl"
mdb="$mfixture/run.db"
msocket="$msock/owner.sock"

"$bin" db serve -db "$mdb" -socket "$msocket" >"$mhome/owner.out" 2>"$mhome/owner.err" &
owner_pid=$!
for _ in $(seq 1 100); do
  [ -S "$msocket" ] && break
  if ! kill -0 "$owner_pid" 2>/dev/null; then
    echo "FAIL: missing-case owner exited early" >&2
    cat "$mhome/owner.err" >&2
    exit 1
  fi
  sleep 0.05
done
[ -S "$msocket" ] || { echo "FAIL: missing-case owner socket not ready" >&2; cat "$mhome/owner.err" >&2; exit 1; }

BRIDGE_DB_SOCKET="$msocket" "$bin" db collect-dash -once -json \
  -db "$mdb" \
  -backends "$mfixture/no-backends.json" -leases "$mfixture/no-leases.json" \
  -colab-lease "$mfixture/no-colab.json" -kaggle-lease "$mfixture/no-kaggle.json" \
  -modelscope-lease "$mfixture/no-modelscope.json" -sessions "$mfixture/no-sessions.jsonl" \
  >"$mhome/collect.json" 2>"$mhome/collect.err"
python3 - "$mhome/collect.json" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
if not res.get("ok"):
    raise SystemExit(f"FAIL: missing-source collect not ok: {res}")
for domain in ("components", "leases", "sessions", "events"):
    d = res.get(domain) or {}
    if d.get("present") is not False or d.get("rows") != 0 or d.get("observation") is not None:
        raise SystemExit(f"FAIL: missing-source {domain} must stay absent/no observation: {d}")
skipped = " ".join(res.get("skipped") or [])
for label in ("components", "leases", "sessions", "events", "colab-leases", "kaggle-leases", "modelscope-leases"):
    if label not in skipped:
        raise SystemExit(f"FAIL: skipped missing label {label}: {res.get('skipped')}")
print("PASS: missing-source collect kept all domains unobserved (no fake 0/observation)")
PY

kill "$owner_pid" 2>/dev/null || true
wait "$owner_pid" 2>/dev/null || true
owner_pid=""
python3 - "$mdb" <<'PY'
import sqlite3, sys
con = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
counts = {t: con.execute(f"SELECT count(*) FROM {t}").fetchone()[0]
          for t in ("backends", "leases", "sessions", "events", "source_observations")}
print("missing_counts", counts)
if any(counts.values()):
    raise SystemExit(f"FAIL: missing sources wrote data/observations: {counts}")
print("PASS: missing sources wrote zero rows and zero observations")
PY

port2="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
auth2="$mhome/auth"
printf 'admin:pw\n' >"$auth2"
chmod 600 "$auth2"
HOME="$mhome" BRIDGE_DB_READ=components,leases,sessions,events \
  "$bin" dash -listen "127.0.0.1:$port2" -interval 1 -auth-file "$auth2" \
  -config "$mfixture/backends.json" -leases "$mfixture/leases.json" \
  -colab-lease "$mfixture/colab-lease.json" -kaggle-lease "$mfixture/kaggle-lease.json" \
  -modelscope-lease "$mfixture/modelscope-lease.json" -events-file "$mfixture/sessions.jsonl" \
  -bridge-db "$mdb" -legacy-sqlite-reads \
  -state "$mhome/dash-history.jsonl" -tasks "" -queue-state "" \
  >"$mhome/dash.out" 2>"$mhome/dash.err" &
dash_pid=$!
mstate=""
for _ in $(seq 1 100); do
  if ! kill -0 "$dash_pid" 2>/dev/null; then
    echo "FAIL: missing-case dash exited early" >&2
    cat "$mhome/dash.err" >&2
    exit 1
  fi
  if curl -fsS -u admin:pw "http://127.0.0.1:$port2/api/state?full=1" >"$mhome/state.json" 2>"$mhome/curl.err"; then
    if python3 - "$mhome/state.json" <<'PY' 2>/dev/null
import json, sys
snap = json.load(open(sys.argv[1]))
ds = {e.get("source"): e for e in (snap.get("data_sources") or []) if isinstance(e, dict)}
sys.exit(0 if all((ds.get(x) or {}).get("status") == "no_data" for x in ("components", "leases", "sessions", "events")) else 1)
PY
    then
      mstate="ready"
      break
    fi
  fi
  sleep 0.1
done
if [ "$mstate" != "ready" ]; then
  echo "FAIL: missing-case /api/state never showed no_data" >&2
  cat "$mhome/state.json" >&2
  cat "$mhome/dash.err" >&2
  exit 1
fi
python3 - "$mhome/state.json" <<'PY'
import json, sys
snap = json.load(open(sys.argv[1]))
ds = {e.get("source"): e for e in (snap.get("data_sources") or []) if isinstance(e, dict)}
for domain in ("components", "leases", "sessions", "events"):
    d = ds.get(domain) or {}
    if d.get("status") != "no_data" or d.get("observed") is not False or d.get("detail") != "未观测" or "age_s" in d:
        raise SystemExit(f"FAIL: missing data_sources[{domain}] not no_data/no fake zero/age: {d}")
ov = snap.get("overview") or {}
ovds = {e.get("source"): e for e in (ov.get("data_sources") or []) if isinstance(e, dict)}
if ov.get("data_source_missing") is not True:
    raise SystemExit(f"FAIL: aggregate overview data_source_missing not true: {ov}")
for domain in ("components", "leases", "sessions", "events"):
    d = ovds.get(domain) or {}
    if d.get("status") != "no_data" or d.get("observed") is not False:
        raise SystemExit(f"FAIL: aggregate envelope {domain} not no_data: {d}")
print(f"PASS: missing /api/state data_sources no_data + aggregate envelope rev={snap.get('rev')} state_bytes={len(json.dumps(snap, ensure_ascii=False))}")
for d in ("components", "leases", "sessions", "events"):
    print(f"missing_data_sources[{d}]={json.dumps(ds[d], ensure_ascii=False, sort_keys=True)}")
PY

kill "$dash_pid" 2>/dev/null || true
wait "$dash_pid" 2>/dev/null || true
dash_pid=""

echo "ACCEPTANCE_PASS"
