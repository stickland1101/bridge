#!/usr/bin/env bash
# Acceptance for collect-dash cron solidification + dash read-side per-pool reconciliation.
#
# Covers, with a real binary and real processes:
#   1. deploy/collect-dash-cron/install.sh is idempotent (two --enable runs leave one file).
#   2. collect-dash reads ModelScope CN and AI lease sources into bridge.db.
#   3. dash reading bridge.db reconciles each lease pool (legacy rows vs DB rows)
#      and reports ok when they match, mismatch when a pool row is missing.
#   4. a real collect pass changes bridge.db rows (0/absent -> 5 -> 6 leases),
#      with per-kind counts and the source_observations watermark matching.
#   5. the read-only freshness verifier accepts a fresh, repo-matching install
#      and rejects stale/missing/drifted state without modifying bridge.db.
#   6. `install.sh --check` reads the collected DB through the dash container
#      path (docker exec stand-in) and fails closed on cron drift.
#
# Usage: bash scripts/acceptance-collect-cron-solidify-20261220.sh
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/lane-collect-cron-solidify-XXXXXX")"
dash_pid=""
cleanup() {
  if [ -n "$dash_pid" ]; then kill "$dash_pid" 2>/dev/null || true; wait "$dash_pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

bin="$work/bridge"
echo "== build =="
echo "\$ go build -o $bin ./cmd/bridge"
go build -o "$bin" "$repo/cmd/bridge"
echo "build_rc=0"

fixture="$work/fixture"
home="$work/home"
mkdir -p "$fixture" "$home"

echo
echo "== 1. cron installer idempotence =="
cron_dir="$work/etc/cron.d"
dry_cron_dir="$work/dry/etc/cron.d"
cron_log="$work/state/collect-dash.cron.log"
installer="$repo/deploy/collect-dash-cron/install.sh"
bash "$installer" --enable --dry-run --cron-dir "$dry_cron_dir" --log "$cron_log" >"$work/install-dry.out"
echo "dry_run_rc=0"
grep -q '^\[dry-run\] would create:' "$work/install-dry.out"
[ ! -e "$dry_cron_dir" ] || { echo "FAIL: --dry-run created $dry_cron_dir" >&2; exit 1; }
[ ! -e "$cron_log" ] || { echo "FAIL: --dry-run created $cron_log" >&2; exit 1; }
echo "dry_run_output=$(tr '\n' '|' <"$work/install-dry.out")"
for pass in 1 2; do
  bash "$installer" --enable --cron-dir "$cron_dir" --log "$cron_log" >"$work/install-$pass.out"
  echo "\$ bash deploy/collect-dash-cron/install.sh --enable --cron-dir $cron_dir --log $cron_log  # pass $pass"
  echo "rc=0"
done
count="$(find "$cron_dir" -maxdepth 1 -type f | wc -l | tr -d ' ')"
sum1="$(sha256sum "$cron_dir/bridge-collect-dash" | cut -d' ' -f1)"
bash "$installer" --enable --cron-dir "$cron_dir" --log "$cron_log" >/dev/null
sum2="$(sha256sum "$cron_dir/bridge-collect-dash" | cut -d' ' -f1)"
echo "cron_files=$count sha_after_2=$sum1 sha_after_3=$sum2"
[ "$count" = 1 ] || { echo "FAIL: expected one managed cron file, got $count" >&2; exit 1; }
[ "$sum1" = "$sum2" ] || { echo "FAIL: cron file changed across idempotent reinstall" >&2; exit 1; }
cron_cmd="$(grep -vE '^[[:space:]]*(#|$|[A-Za-z_]+=)' "$cron_dir/bridge-collect-dash" | tail -n1)"
echo "cron_line=$cron_cmd"
case "$cron_cmd" in
  *flock*"docker exec bridge-dash"*"collect-dash -once"*) ;;
  *) echo "FAIL: cron line is not the expected collect-dash wiring" >&2; exit 1 ;;
esac
bash "$installer" --disable --cron-dir "$cron_dir" --log "$cron_log" >/dev/null
[ ! -e "$cron_dir/bridge-collect-dash" ] || { echo "FAIL: --disable left the managed file" >&2; exit 1; }

tmp_crontab="$work/tmp-crontab"
for pass in 1 2; do
  bash "$installer" --enable --cron-file "$tmp_crontab" --log "$cron_log" >"$work/file-install-$pass.out"
  file_sum="$(sha256sum "$tmp_crontab" | cut -d' ' -f1)"
  echo "temp_crontab_pass=$pass sha256=$file_sum"
done
file_lines="$(grep -cE '^[[:space:]]*[^#[:space:]][^=]*collect-dash -once' "$tmp_crontab")"
[ "$file_lines" = 1 ] || { echo "FAIL: temp crontab has $file_lines schedule lines" >&2; exit 1; }
bash "$installer" --enable --dry-run --cron-file "$tmp_crontab" --log "$cron_log" >"$work/file-dry.out"
grep -q '^\[dry-run\] would unchanged:' "$work/file-dry.out"
bash "$installer" --uninstall --cron-file "$tmp_crontab" --log "$cron_log" >/dev/null
[ ! -e "$tmp_crontab" ] || { echo "FAIL: --uninstall left temp crontab" >&2; exit 1; }
echo "temp_crontab_schedule_lines=$file_lines uninstall_rc=0"
echo "PASS: installer is idempotent, dry-run is write-free, and --disable/--uninstall removes only the managed target"

echo
echo "== 2. collect-dash reads CN + AI ModelScope leases =="
python3 - "$fixture" <<'PY'
import json, sys
from pathlib import Path
d = Path(sys.argv[1])
future = 4102444800
def lease(i, backend, kind=None):
    row = {"id": i, "backend": backend, "status": "active", "role": "active",
           "started": 1700000000, "updated": 1700000005, "expires_at": future}
    if kind:
        row["kind"] = kind
    return row
d.joinpath("backends.json").write_text(json.dumps({"backends": []}))
d.joinpath("leases.json").write_text(json.dumps({"version": 1, "leases": {}}))
d.joinpath("sessions.jsonl").write_text("")
d.joinpath("colab-lease.json").write_text(json.dumps({"version": 1, "leases": [
    lease("c1", "colab-a"), lease("c2", "colab-b")]}))
d.joinpath("colab-lease-extra.json").write_text(json.dumps({"version": 1, "leases": [
    lease("c1", "colab-a"), lease("c2", "colab-b"), lease("c3", "colab-c")]}))
d.joinpath("kaggle-lease.json").write_text(json.dumps({"version": 1, "leases": [
    lease("k1", "kaggle-a", "kaggle")]}))
d.joinpath("modelscope-lease.json").write_text(json.dumps({"version": 1, "leases": [
    lease("m1", "ms-cn-a", "modelscope")]}))
d.joinpath("modelscope-ai-lease.json").write_text(json.dumps({"version": 1, "leases": [
    lease("m2", "ms-ai-a", "modelscope")]}))
PY
db="$fixture/bridge.db"
collect_cmd=("$bin" db collect-dash -once -json -db "$db"
  -backends "$fixture/backends.json" -leases "$fixture/leases.json"
  -colab-lease "$fixture/colab-lease.json" -kaggle-lease "$fixture/kaggle-lease.json"
  -modelscope-lease "$fixture/modelscope-lease.json" -modelscope-ai-lease "$fixture/modelscope-ai-lease.json"
  -sessions "$fixture/sessions.jsonl")
echo "\$ ${collect_cmd[*]}"
"${collect_cmd[@]}" >"$work/collect.json" 2>"$work/collect.err"
collect_rc=$?
echo "collect_rc=$collect_rc stdout=$(cat "$work/collect.json")"
[ -s "$work/collect.err" ] && echo "collect_stderr=$(cat "$work/collect.err")"
[ "$collect_rc" = 0 ] || { echo "FAIL: collect-dash rc=$collect_rc" >&2; exit 1; }
python3 - "$work/collect.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
if not r.get("ok") or r.get("leases", {}).get("rows") != 5:
    raise SystemExit(f"FAIL: collect result {r} want ok leases=5 (2 colab + 1 kaggle + 1 CN + 1 AI)")
print("PASS: collect-dash leases=5 including CN and AI ModelScope")
PY

start_dash() {
  local colab_path=$1 port auth
  port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
  auth="$work/auth"
  printf 'admin:pw\n' >"$auth"
  chmod 600 "$auth"
  HOME="$home" BRIDGE_DB_READ=leases \
    "$bin" dash -listen "127.0.0.1:$port" -interval 1 -auth-file "$auth" \
    -config "$fixture/backends.json" -leases "$fixture/leases.json" \
    -colab-lease "$colab_path" -kaggle-lease "$fixture/kaggle-lease.json" \
    -modelscope-lease "$fixture/modelscope-lease.json" \
    -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
    -events-file "$fixture/sessions.jsonl" \
    -bridge-db "$db" -legacy-sqlite-reads \
    -state "$work/dash-history-$port.jsonl" -tasks "" -queue-state "" \
    >"$work/dash-$port.out" 2>"$work/dash-$port.err" &
  dash_pid=$!
  local state=""
  for _ in $(seq 1 200); do
    if ! kill -0 "$dash_pid" 2>/dev/null; then
      echo "FAIL: dash exited early" >&2; cat "$work/dash-$port.err" >&2; exit 1
    fi
    if state="$(curl -fsS -u admin:pw "http://127.0.0.1:$port/api/state?full=1" 2>"$work/curl.err")" && [ -n "$state" ]; then
      if printf '%s' "$state" | python3 -c 'import json,sys; s=json.load(sys.stdin); sys.exit(0 if (s.get("three_pool") or {}).get("lease_reconcile") else 1)' 2>/dev/null; then
        printf '%s' "$state" >"$work/state-$port.json"
        echo "$port"
        return 0
      fi
    fi
    sleep 0.1
  done
  echo "FAIL: dash did not serve three_pool.lease_reconcile" >&2
  cat "$work/dash-$port.err" >&2
  exit 1
}

stop_dash() {
  kill "$dash_pid" 2>/dev/null || true
  wait "$dash_pid" 2>/dev/null || true
  dash_pid=""
}

echo
echo "== 3a. dash read-side per-pool reconcile: matching fixture =="
port="$(start_dash "$fixture/colab-lease.json")"
echo "dash_port=$port"
python3 - "$work/state-$port.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = (s.get("three_pool") or {}).get("lease_reconcile") or {}
pools = {p.get("pool"): p for p in r.get("pools") or []}
want = {"colab": (2, 2), "kaggle": (1, 1), "modelscope": (2, 2)}
if r.get("status") != "ok":
    raise SystemExit(f"FAIL: reconcile status={r.get('status')} want ok: {json.dumps(r, ensure_ascii=False)}")
for name, (legacy, db) in want.items():
    p = pools.get(name) or {}
    if p.get("status") != "ok" or p.get("legacy_rows") != legacy or p.get("db_rows") != db:
        raise SystemExit(f"FAIL: pool {name}={p} want ok legacy={legacy} db={db}")
print("PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2")
PY
stop_dash

echo
echo "== 3b. dash read-side per-pool reconcile: one legacy colab row missing in DB =="
port="$(start_dash "$fixture/colab-lease-extra.json")"
echo "dash_port=$port"
python3 - "$work/state-$port.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
r = (s.get("three_pool") or {}).get("lease_reconcile") or {}
pools = {p.get("pool"): p for p in r.get("pools") or []}
if r.get("status") != "mismatch":
    raise SystemExit(f"FAIL: reconcile status={r.get('status')} want mismatch: {json.dumps(r, ensure_ascii=False)}")
p = pools.get("colab") or {}
if p.get("status") != "mismatch" or p.get("legacy_rows") != 3 or p.get("db_rows") != 2:
    raise SystemExit(f"FAIL: colab={p} want mismatch legacy=3 db=2")
if (pools.get("kaggle") or {}).get("status") != "ok":
    raise SystemExit(f"FAIL: unrelated kaggle pool should stay ok: {pools.get('kaggle')}")
print("PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok")
PY
stop_dash

echo
echo "== 4. bridge.db row counts change across real collect passes =="
row_db="$work/rowcount/bridge.db"
mkdir -p "$work/rowcount"
[ ! -e "$row_db" ] || { echo "FAIL: rowcount db already exists: $row_db" >&2; exit 1; }
collect_rowcount() {
  local colab=$1 out=$2
  "$bin" db collect-dash -once -json -db "$row_db" \
    -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
    -colab-lease "$colab" -kaggle-lease "$fixture/kaggle-lease.json" \
    -modelscope-lease "$fixture/modelscope-lease.json" \
    -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
    -sessions "$fixture/sessions.jsonl" >"$out"
}
collect_rowcount "$fixture/colab-lease.json" "$work/rowcount-1.json"
collect_rowcount "$fixture/colab-lease-extra.json" "$work/rowcount-2.json"
python3 - "$row_db" "$work/rowcount-1.json" "$work/rowcount-2.json" <<'PY'
import json, sqlite3, sys
db = sys.argv[1]
p1 = json.load(open(sys.argv[2]))
p2 = json.load(open(sys.argv[3]))
con = sqlite3.connect(db)
q = lambda sql: con.execute(sql).fetchone()[0]
counts = {t: q(f"SELECT COUNT(*) FROM {t}") for t in ("backends", "leases", "sessions", "events")}
obs = dict(con.execute("SELECT source,row_count FROM source_observations").fetchall())
kinds = dict(con.execute("SELECT kind,COUNT(*) FROM leases GROUP BY kind").fetchall())
distinct = q("SELECT COUNT(DISTINCT lease_id) FROM leases")
print(f"pass1_leases={p1['leases']['rows']} pass2_leases={p2['leases']['rows']}")
print(f"db_counts={counts} db_lease_kinds={kinds} distinct_lease_ids={distinct} observations={obs}")
if p1["leases"]["rows"] != 5 or p2["leases"]["rows"] != 6:
    raise SystemExit(f"FAIL: collect lease rows want 5 then 6, got {p1['leases']['rows']} then {p2['leases']['rows']}")
if counts != {"backends": 0, "leases": 6, "sessions": 0, "events": 0}:
    raise SystemExit(f"FAIL: db counts {counts}")
if kinds != {"colab": 3, "kaggle": 1, "modelscope": 2}:
    raise SystemExit(f"FAIL: db lease kinds {kinds} want colab=3 kaggle=1 modelscope=2")
if distinct != 6:
    raise SystemExit(f"FAIL: duplicate lease rows, distinct={distinct}")
if obs.get("leases") != 6:
    raise SystemExit(f"FAIL: leases observation {obs.get('leases')} want 6")
print("PASS: bridge.db absent->5->6 leases; per-kind 3/1/2; no duplicates; observation=6")
PY

echo
echo "== 5. read-only freshness verifier: cron source match + bridge.db observations =="
verify="$repo/scripts/verify-collect-cron-freshness.py"
verify_cron="$work/verify-cron/bridge-collect-dash"
bash "$installer" --enable --cron-file "$verify_cron" --log "$work/verify-cron/collect-dash.cron.log" >/dev/null
db_sum_before="$(sha256sum "$row_db" | cut -d' ' -f1)"
echo "\$ python3 scripts/verify-collect-cron-freshness.py --db $row_db --cron-file $verify_cron --max-age 3600 --json"
python3 "$verify" --db "$row_db" --cron-file "$verify_cron" --max-age 3600 --json >"$work/verify-ok.json"
echo "rc=0 $(cat "$work/verify-ok.json")"
db_sum_after="$(sha256sum "$row_db" | cut -d' ' -f1)"
[ "$db_sum_before" = "$db_sum_after" ] || { echo "FAIL: verifier modified bridge.db" >&2; exit 1; }
python3 - "$work/verify-ok.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
if not r.get("ok"):
    raise SystemExit(f"FAIL: verifier expected ok: {r}")
if r["cron"]["state"] != "installed" or not r["cron"]["ok"]:
    raise SystemExit(f"FAIL: cron={r['cron']}")
if r["db"]["state"] != "ok":
    raise SystemExit(f"FAIL: db={r['db']}")
want = {"components": 0, "leases": 6, "sessions": 0, "events": 0}
got = {k: v["observed_rows"] for k, v in r["db"]["domains"].items()}
if got != want:
    raise SystemExit(f"FAIL: observed rows {got} want {want}")
if any(v["status"] != "ok" for v in r["db"]["domains"].values()):
    raise SystemExit(f"FAIL: domain status {r['db']['domains']}")
print("PASS: cron installed from repo; four domains observed and fresh; read-only sha256 unchanged")
PY

echo
echo "-- stale (now far in the future) must fail --"
stale_rc=0
python3 "$verify" --db "$row_db" --cron-file "$verify_cron" --max-age 60 --now-ms 4102444800000 --json >"$work/verify-stale.json" || stale_rc=$?
echo "stale_rc=$stale_rc $(cat "$work/verify-stale.json")"
[ "$stale_rc" = 1 ] || { echo "FAIL: stale verifier rc=$stale_rc want 1" >&2; exit 1; }
python3 - "$work/verify-stale.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
if r.get("ok"):
    raise SystemExit("FAIL: stale verifier reported ok")
bad = {k: v["status"] for k, v in r["db"]["domains"].items() if v["status"] != "stale"}
if bad:
    raise SystemExit(f"FAIL: domains not stale: {bad}")
print("PASS: stale observations fail with per-domain stale status")
PY

echo
echo "-- missing DB must stay missing and fail --"
missing_db="$work/verify-missing/bridge.db"
missing_rc=0
python3 "$verify" --db "$missing_db" --cron-file "$verify_cron" --json >"$work/verify-missing.json" || missing_rc=$?
echo "missing_rc=$missing_rc $(cat "$work/verify-missing.json")"
[ "$missing_rc" = 1 ] || { echo "FAIL: missing-db verifier rc=$missing_rc want 1" >&2; exit 1; }
[ ! -e "$missing_db" ] || { echo "FAIL: verifier created missing DB $missing_db" >&2; exit 1; }
python3 - "$work/verify-missing.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
if r.get("ok") or r["db"]["state"] != "missing":
    raise SystemExit(f"FAIL: missing-db report {r}")
if any(v["status"] != "no_data" for v in r["db"]["domains"].values()):
    raise SystemExit(f"FAIL: missing DB should be no_data, got {r['db']['domains']}")
print("PASS: missing DB reports no_data, exits 1, and is not created")
PY

echo
echo "-- drifted cron must fail --"
printf '\n# drift\n' >>"$verify_cron"
drift_rc=0
python3 "$verify" --db "$row_db" --cron-file "$verify_cron" --max-age 3600 --json >"$work/verify-drift.json" || drift_rc=$?
echo "drift_rc=$drift_rc $(cat "$work/verify-drift.json")"
[ "$drift_rc" = 1 ] || { echo "FAIL: drift verifier rc=$drift_rc want 1" >&2; exit 1; }
python3 - "$work/verify-drift.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
if r.get("ok") or r["cron"]["state"] != "drift":
    raise SystemExit(f"FAIL: drift cron report {r['cron']}")
print("PASS: drifted cron fails")
PY

echo
echo "== 6. installer --check: cron source + dash DB read =="
fake_docker="$work/fake-docker"
cat >"$fake_docker" <<EOF
#!/usr/bin/env bash
set -euo pipefail
case "\${1:-}" in
  inspect) echo true ;;
  exec) shift 3; exec "$bin" "\$@" ;;
  *) echo "fake docker: unexpected \$*" >&2; exit 2 ;;
esac
EOF
chmod +x "$fake_docker"
check_cron="$work/check-cron/bridge-collect-dash"
bash "$installer" --enable --cron-file "$check_cron" --log "$work/check-cron/collect-dash.cron.log" >/dev/null
echo "\$ bash deploy/collect-dash-cron/install.sh --check --cron-file $check_cron --docker $fake_docker --dash-db $row_db"
bash "$installer" --check --cron-file "$check_cron" --docker "$fake_docker" \
  --dash-db "$row_db" --dash-bridge /usr/local/bin/bridge >"$work/check.out"
echo "rc=0 $(tr '\n' '|' <"$work/check.out")"
grep -q '^dash db read: ok' "$work/check.out"
printf '\n# drift\n' >>"$check_cron"
drift_check_rc=0
bash "$installer" --check --cron-file "$check_cron" --docker "$fake_docker" \
  --dash-db "$row_db" >"$work/check-drift.out" 2>&1 || drift_check_rc=$?
echo "drift_check_rc=$drift_check_rc $(tr '\n' '|' <"$work/check-drift.out")"
[ "$drift_check_rc" = 1 ] || { echo "FAIL: drifted cron --check rc=$drift_check_rc want 1" >&2; exit 1; }
grep -q '^drift:' "$work/check-drift.out"
echo "PASS: --check matched repo cron, read dash DB via docker exec, and failed closed on drift"

echo
echo "== 7. rebuilt-host fixture: one external scheduler, installed command collects new rows =="
# A rebuilt host starts with no cron/systemd schedule. deploy-ensure must
# restore exactly one external scheduler (cron fallback when the user manager
# is absent), the installed line must collect new rows into a fresh DB, and
# the escape switch must survive sudo's env_reset. Deploy entrypoints must not
# also enable dash's in-process collector (single collector).
for f in deploy/docker/compose.control.yml deploy/docker/run-control-docker.sh \
         deploy/systemd/bridge-dash.service deploy/dash-keepalive.sh \
         deploy/docker/containers.spec.json; do
  if grep -q -- '-collect-interval\|-collect-timeout\|BRIDGE_DASH_COLLECT_' "$repo/$f"; then
    echo "FAIL: $f enables dash in-process collect alongside external scheduler" >&2
    exit 1
  fi
done
rebuild="$work/rebuild"
mkdir -p "$rebuild/bin" "$rebuild/cron.d" "$rebuild/systemd" "$rebuild/state"
cat >"$rebuild/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" = --user ] && shift
case "${1:-}" in
  show-environment) exit 1 ;;
  *) exit 0 ;;
esac
EOF
cat >"$rebuild/bin/sudo" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
unset BRIDGE_COLLECT_DASH_CRON_DISABLED
exec "$@"
EOF
cat >"$rebuild/bin/flock" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = -n ] && shift 2
exec "$@"
EOF
cat >"$rebuild/bin/docker" <<EOF
#!/usr/bin/env bash
set -euo pipefail
case "\${1:-}" in
  inspect) echo true ;;
  exec)
    shift 3
    exec "$bin" "\$@" -db "$rebuild/bridge.db" \
      -backends "$fixture/backends.json" -leases "$fixture/leases.json" \
      -colab-lease "$fixture/colab-lease-extra.json" \
      -kaggle-lease "$fixture/kaggle-lease.json" \
      -modelscope-lease "$fixture/modelscope-lease.json" \
      -modelscope-ai-lease "$fixture/modelscope-ai-lease.json" \
      -sessions "$fixture/sessions.jsonl" ;;
  *) echo "rebuild fake docker: unexpected \$*" >&2; exit 2 ;;
esac
EOF
chmod +x "$rebuild/bin/systemctl" "$rebuild/bin/sudo" "$rebuild/bin/flock" "$rebuild/bin/docker"
wrapper="$repo/deploy/collect-dash-cron/deploy-ensure.sh"
rebuild_args=(bash "$wrapper" --systemd-dir "$rebuild/systemd" --cron-dir "$rebuild/cron.d"
  --log "$rebuild/state/collect-dash.cron.log" --sudo "$rebuild/bin/sudo")
echo "\$ deploy-ensure.sh (no scheduler yet; systemd unavailable -> cron fallback)"
PATH="$rebuild/bin:$PATH" BRIDGE_COLLECT_DASH_CRON_DISABLED=0 "${rebuild_args[@]}" >"$rebuild/ensure1.out"
PATH="$rebuild/bin:$PATH" BRIDGE_COLLECT_DASH_CRON_DISABLED=0 "${rebuild_args[@]}" >"$rebuild/ensure2.out"
count="$(find "$rebuild/cron.d" -maxdepth 1 -type f | wc -l | tr -d ' ')"
lines="$(grep -cE '^[[:space:]]*[^#[:space:]][^=]*collect-dash -once' "$rebuild/cron.d/bridge-collect-dash")"
echo "rebuild_cron_files=$count schedule_lines=$lines"
[ "$count" = 1 ] && [ "$lines" = 1 ] || { echo "FAIL: rebuild scheduler not single/idempotent" >&2; exit 1; }
[ ! -e "$rebuild/systemd/bridge-collect-dash.timer" ] || { echo "FAIL: timer written in cron fallback" >&2; exit 1; }
cron_cmd="$(grep -vE '^[[:space:]]*(#|$|[A-Za-z_]+=)' "$rebuild/cron.d/bridge-collect-dash" | tail -n1)"
cron_cmd="${cron_cmd#* root }"
cron_cmd="${cron_cmd//\/usr\/bin\/flock/$rebuild/bin/flock}"
cron_cmd="${cron_cmd//\/usr\/bin\/docker/$rebuild/bin/docker}"
cron_cmd="${cron_cmd//\/home\/collin\/.local\/state\/bridge\/collect-dash.cron.log/$rebuild/state/collect-dash.cron.log}"
echo "\$ installed cron command (paths redirected to test stand-ins)"
PATH="$rebuild/bin:$PATH" bash -c "$cron_cmd"
PATH="$rebuild/bin:$PATH" bash -c "$cron_cmd"
python3 - "$rebuild/bridge.db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
leases = con.execute("SELECT COUNT(*) FROM leases").fetchone()[0]
distinct = con.execute("SELECT COUNT(DISTINCT lease_id) FROM leases").fetchone()[0]
obs = con.execute("SELECT row_count FROM source_observations WHERE source='leases'").fetchone()[0]
print(f"rebuild_db leases={leases} distinct={distinct} leases_observation={obs}")
if leases != 6 or distinct != 6 or obs != 6:
    raise SystemExit("FAIL: installed rebuild command did not collect 6 unique leases")
print("PASS: rebuilt-host installed schedule command collected new rows")
PY
echo "\$ escape through wrapper + sudo env_reset removes scheduler"
PATH="$rebuild/bin:$PATH" BRIDGE_COLLECT_DASH_CRON_DISABLED=1 "${rebuild_args[@]}" >"$rebuild/escape.out"
[ ! -e "$rebuild/cron.d/bridge-collect-dash" ] || { echo "FAIL: escape left scheduler installed" >&2; exit 1; }
PATH="$rebuild/bin:$PATH" BRIDGE_COLLECT_DASH_CRON_DISABLED=0 "${rebuild_args[@]}" >"$rebuild/restore.out"
[ -e "$rebuild/cron.d/bridge-collect-dash" ] || { echo "FAIL: unset escape did not restore scheduler" >&2; exit 1; }
echo "PASS: rebuilt host gets exactly one external scheduler; escape works through sudo; single collector guarded"

echo
echo "ALL PASS"
