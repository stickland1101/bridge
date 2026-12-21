#!/usr/bin/env bash
# Smoke for lane B embedded reconciler-owner in dash (no new container/service).
# Covers: cold start five owner tables >0, HTTP health, tick logs, graceful stop,
# restart idempotence, sessions/leases/events preservation, switch-off log,
# two-instance single-writer follower + leader failover, startup-failure loudness.
set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${BRIDGE_BIN:-/tmp/bridge-owner-b-new}"
if [[ ! -x "$BIN" ]]; then
  (cd "$REPO" && go build -o "$BIN" ./cmd/bridge) || { echo "build_rc=$? (FAIL)"; exit 1; }
fi
echo "module=cmd/bridge dash embedded reconciler-owner"
echo "bin=$BIN"
echo "git_head=$(git -C "$REPO" rev-parse HEAD)"
echo "script=$0"

TMP="$(mktemp -d /tmp/owner-b-smoke.XXXXXX)"
PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do
    kill -TERM "$p" 2>/dev/null || true
  done
  sleep 0.3
  for p in "${PIDS[@]:-}"; do
    kill -KILL "$p" 2>/dev/null || true
  done
}
trap cleanup EXIT

free_port() {
  python3 - <<'PY'
import socket
s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()
PY
}

ms() { python3 -c 'import time; print(int(time.time()*1000))'; }

seed_home() {
  local home="$1"
  mkdir -p "$home/.config/bridge" "$home/.local/state/bridge/lane-inbox"
  for f in backends.json placement.json sched.json logsources.json; do
    printf '{}\n' > "$home/.config/bridge/$f"
  done
}

seed_dispatch() {
  local state="$1" lane="$2"
  mkdir -p "$state/lane-inbox"
  cat > "$state/dispatches.jsonl" <<JSON
{"dispatch_id":"disp-$lane","execution_ref":"exec-$lane","seq":1,"ts_ms":$(ms),"kind":"started","agent":"pi","lane_id":"$lane","external_id":"ext-$lane"}
JSON
}

wait_http() {
  local port="$1" deadline=$((SECONDS+15))
  while (( SECONDS < deadline )); do
    if curl -fsS --max-time 1 -H 'X-Forwarded-User: smoke' "http://127.0.0.1:$port/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.2
  done
  return 1
}

wait_log() {
  local file="$1" needle="$2" deadline=$((SECONDS+15))
  while (( SECONDS < deadline )); do
    grep -qF -- "$needle" "$file" 2>/dev/null && return 0
    sleep 0.2
  done
  return 1
}

start_dash() {
  local home="$1" port="$2" log="$3" tag="$4"
  shift 4
  (
    cd "$REPO"
    exec env -i PATH="$PATH" HOME="$home" \
      BRIDGE_CONFIG="$home/.config/bridge/backends.json" \
      BRIDGE_OS_RELEASE=/etc/os-release \
      "$@" \
      "$BIN" dash -listen "127.0.0.1:$port" -interval 10 -history 90 -procs 12 \
        -collect-interval 60s -collect-timeout 50s \
        -state "$home/.local/state/bridge/dash-history.jsonl" -queue-state= \
        -events-file "$home/.local/state/bridge/sessions.jsonl" \
        -logs-file "$home/.config/bridge/logsources.json" \
        -placement "$home/.config/bridge/placement.json" \
        -sched "$home/.config/bridge/sched.json" \
        -config "$home/.config/bridge/backends.json" \
        -relay-control "$home/.local/state/bridge/relay-control.json" \
        -relay-status "$home/.local/state/bridge/relay-status.json" \
        -creds-broker-socket "$home/.local/state/bridge/cred-broker/admin.sock" \
        -trust-proxy-auth >"$log" 2>&1
  ) &
  LAST_PID=$!
  PIDS+=("$LAST_PID")
}

stop_dash() {
  local pid="$1"
  kill -TERM "$pid" 2>/dev/null || true
  local rc=0
  wait "$pid" || rc=$?
  LAST_RC=$rc
  # remove from PIDS
  local out=()
  for p in "${PIDS[@]}"; do [[ "$p" == "$pid" ]] || out+=("$p"); done
  PIDS=("${out[@]:-}")
}

table_counts() {
  local db="$1"
  python3 - "$db" <<'PY'
import sqlite3, sys, os
p=sys.argv[1]
if not os.path.exists(p):
    print("db_exists=False lanes=0 lane_events=0 dynconc_ticks=0 dynconc_state=0 dynconc_metrics=0 sessions=0 leases=0 events=0")
    sys.exit(0)
con=sqlite3.connect("file:"+p+"?mode=ro", uri=True)
tables=["lanes","lane_events","dynconc_ticks","dynconc_state","dynconc_metrics","sessions","leases","events"]
parts=["db_exists=True"]
for t in tables:
    try:
        n=con.execute("SELECT COUNT(*) FROM "+t).fetchone()[0]
    except Exception:
        n=-1
    parts.append(f"{t}={n}")
print(" ".join(parts))
PY
}

kv() { # extract key value from table_counts line
  local line="$1" key="$2"
  echo "$line" | tr ' ' '\n' | awk -F= -v k="$key" '$1==k{print $2}'
}

FAILS=0
check() {
  local desc="$1"; shift
  if "$@"; then
    echo "PASS: $desc"
  else
    echo "FAIL: $desc"
    FAILS=$((FAILS+1))
  fi
}

# ---------- Scenario 1: cold start default-on, five tables >0 + HTTP + stop ----------
S1="$TMP/cold"
mkdir -p "$S1/.config/bridge" "$S1/.local/state/bridge"
seed_dispatch "$S1/.local/state/bridge" "lane-embedded-coldstart-20261221"
seed_home "$S1"
P1=$(free_port); L1="$TMP/s1.log"
echo "=== scenario=default-on-cold-start port=$P1 state=$S1 ==="
start_dash "$S1" "$P1" "$L1" default; PID1=$LAST_PID
check "s1 dash /healthz responds 200" wait_http "$P1"
check "s1 embedded tick log present" wait_log "$L1" "reconciler-owner embedded shadow tick"
check "s1 shadow mode logged" grep -q "mode=shadow" "$L1"
stop_dash "$PID1"; RC1=$LAST_RC
C1=$(table_counts "$S1/.local/state/bridge/bridge.db")
echo "s1_stop_rc=$RC1"
echo "s1_counts: $C1"
echo "s1_log_ticks:"; grep -E 'dash-owner|dash: listening|dash: .*listen' "$L1" | sed -n '1,12p'
check "s1 dash exit rc=0 on SIGTERM" test "$RC1" = "0"
check "s1 graceful stop log" grep -q "stopped gracefully: db=" "$L1"
check "s1 leader lock exists" test -f "$S1/.local/state/bridge/bridge.db.owner-leader.lock"
for t in lanes lane_events dynconc_ticks dynconc_state dynconc_metrics; do
  check "s1 $t > 0" test "$(kv "$C1" "$t")" -ge 1
done

# ---------- Scenario 2: seed existing sessions/leases/events then restart idempotence ----------
python3 - "$S1/.local/state/bridge/bridge.db" <<'PY'
import sqlite3, sys
p=sys.argv[1]; con=sqlite3.connect(p); now=1766316000000
con.execute("INSERT OR REPLACE INTO sessions(session_id,lane_id,state,started_at,heartbeat_at) VALUES(?,?,?,?,?)",
            ("sess-reg-b","lane-reg-b","active",now,now))
con.execute("INSERT OR REPLACE INTO leases(lease_id,kind,source,state,requested_at,updated_at) VALUES(?,?,?,?,?,?)",
            ("lease-reg-b","resident","bridge","active",now,now))
con.execute("INSERT OR REPLACE INTO events(event_id,occurred_at,received_at,source,level,kind,message,dedupe_key) VALUES(?,?,?,?,?,?,?,?)",
            ("evt-reg-b",now,now,"bridge","info","regression","existing event preserved","dedupe-reg-b"))
con.commit(); con.close()
PY
SEED=$(table_counts "$S1/.local/state/bridge/bridge.db")
echo "s2_seeded_counts: $SEED"
P2=$(free_port); L2="$TMP/s2.log"
echo "=== scenario=restart-idempotence port=$P2 same_state=$S1 ==="
start_dash "$S1" "$P2" "$L2" default; PID2=$LAST_PID
check "s2 dash /healthz responds 200" wait_http "$P2"
check "s2 tick log present after restart" wait_log "$L2" "reconciler-owner embedded shadow tick"
stop_dash "$PID2"; RC2=$LAST_RC
C2=$(table_counts "$S1/.local/state/bridge/bridge.db")
echo "s2_stop_rc=$RC2"
echo "s2_counts: $C2"
check "s2 dash exit rc=0" test "$RC2" = "0"
for t in lanes lane_events dynconc_state; do
  check "s2 restart idempotence $t stable ($(kv "$SEED" "$t") == $(kv "$C2" "$t"))" test "$(kv "$C2" "$t")" = "$(kv "$SEED" "$t")"
done
check "s2 dynconc_ticks did not shrink" test "$(kv "$C2" dynconc_ticks)" -ge "$(kv "$SEED" dynconc_ticks)"
check "s2 dynconc_metrics did not shrink" test "$(kv "$C2" dynconc_metrics)" -ge "$(kv "$SEED" dynconc_metrics)"
check "s2 sessions preserved =1" test "$(kv "$C2" sessions)" = "1"
check "s2 leases preserved =1" test "$(kv "$C2" leases)" = "1"
check "s2 events preserved =1" test "$(kv "$C2" events)" = "1"

# ---------- Scenario 3: switch off ----------
S3="$TMP/off"
mkdir -p "$S3/.config/bridge" "$S3/.local/state/bridge"
seed_home "$S3"
seed_dispatch "$S3/.local/state/bridge" "lane-embedded-off-20261221"
P3=$(free_port); L3="$TMP/s3.log"
echo "=== scenario=switch-off BRIDGE_DASH_OWNER=off port=$P3 state=$S3 ==="
start_dash "$S3" "$P3" "$L3" off BRIDGE_DASH_OWNER=off; PID3=$LAST_PID
check "s3 dash /healthz responds 200" wait_http "$P3"
sleep 1
stop_dash "$PID3"; RC3=$LAST_RC
C3=$(table_counts "$S3/.local/state/bridge/bridge.db")
echo "s3_stop_rc=$RC3"
echo "s3_counts: $C3"
grep -F "disabled by BRIDGE_DASH_OWNER=off" "$L3" || true
check "s3 explicit disabled log line" grep -q "disabled by BRIDGE_DASH_OWNER=off; embedded reconciler-owner will not start" "$L3"
check "s3 no embedded tick log" bash -c "! grep -q 'reconciler-owner embedded shadow tick' '$L3'"
check "s3 leader lock not created" test ! -e "$S3/.local/state/bridge/bridge.db.owner-leader.lock"
for t in lanes lane_events dynconc_ticks dynconc_state dynconc_metrics; do
  check "s3 $t = 0 (owner did not run)" test "$(kv "$C3" "$t")" = "0"
done

# ---------- Scenario 4: two instances single writer + failover ----------
S4="$TMP/leader"
mkdir -p "$S4/.config/bridge" "$S4/.local/state/bridge"
seed_home "$S4"
seed_dispatch "$S4/.local/state/bridge" "lane-embedded-leader-20261221"
P4A=$(free_port); P4B=$(free_port); L4A="$TMP/s4a.log"; L4B="$TMP/s4b.log"
echo "=== scenario=two-instance-single-writer ports=$P4A,$P4B state=$S4 ==="
start_dash "$S4" "$P4A" "$L4A" default; PID4A=$LAST_PID
check "s4 instance A health" wait_http "$P4A"
check "s4 instance A leader tick" wait_log "$L4A" "reconciler-owner embedded shadow tick"
start_dash "$S4" "$P4B" "$L4B" default; PID4B=$LAST_PID
check "s4 instance B health" wait_http "$P4B"
check "s4 instance B follower log" wait_log "$L4B" "follower: leader lock busy"
sleep 1.2
check "s4 instance B no tick while follower" bash -c "! grep -q 'reconciler-owner embedded shadow tick' '$L4B'"
stop_dash "$PID4A"; RC4A=$LAST_RC
echo "s4_instance_a_stop_rc=$RC4A"
check "s4 instance B acquires leadership after A stops" wait_log "$L4B" "leader acquired: db="
check "s4 instance B tick after failover" wait_log "$L4B" "reconciler-owner embedded shadow tick"
stop_dash "$PID4B"; RC4B=$LAST_RC
C4=$(table_counts "$S4/.local/state/bridge/bridge.db")
echo "s4_instance_b_stop_rc=$RC4B"
echo "s4_counts: $C4"
echo "s4_b_log_follower_and_failover:"; grep -E 'follower|leader acquired|embedded shadow tick' "$L4B" | sed -n '1,8p'
check "s4 single writer lanes=1 (no double write)" test "$(kv "$C4" lanes)" = "1"
check "s4 single writer lane_events=1 (no duplicate events)" test "$(kv "$C4" lane_events)" = "1"

# ---------- Scenario 5: invalid switch loud fail ----------
S5="$TMP/invalid"
seed_home "$S5"
P5=$(free_port); L5="$TMP/s5.log"
echo "=== scenario=invalid-switch BRIDGE_DASH_OWNER=bogus port=$P5 ==="
(
  cd "$REPO"
  env -i PATH="$PATH" HOME="$S5" BRIDGE_DASH_OWNER=bogus "$BIN" dash \
    -listen "127.0.0.1:$P5" -interval 10 -history 90 -procs 8 \
    -state "$S5/.local/state/bridge/dash-history.jsonl" -queue-state= \
    -trust-proxy-auth >"$L5" 2>&1
) &
PID5=$!
RC5=0
wait "$PID5" || RC5=$?
C5=$(table_counts "$S5/.local/state/bridge/bridge.db")
echo "s5_rc=$RC5"
echo "s5_counts: $C5"
echo "s5_log:"; sed -n '1,5p' "$L5"
check "s5 invalid switch exit nonzero" test "$RC5" -ne 0
check "s5 loud startup failure log" grep -q "embedded reconciler-owner startup failed" "$L5"
for t in lanes lane_events dynconc_ticks dynconc_state dynconc_metrics; do
  check "s5 $t = 0" test "$(kv "$C5" "$t")" = "0"
done

echo "=== summary failures=$FAILS tmp=$TMP ==="
if [[ "$FAILS" -ne 0 ]]; then
  exit 1
fi
exit 0
