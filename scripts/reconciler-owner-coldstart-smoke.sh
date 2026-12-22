#!/usr/bin/env bash
# Cold-start empty-directory deploy-form smoke for reconciler-owner.
#
# Uses the real deploy/docker entrypoint (same args/env shape as the default
# compose service) and the real built bridge binary. Starts from an empty temp
# dir with bridge.db absent, launches the DEFAULT resident loop (no -once),
# waits for a real shadow tick, verifies healthcheck while still alive, stops it
# cleanly with SIGTERM, then proves the accepted lane + pipeline tables (including train_changes) have real rows.
# Docker is not required; this exercises the entrypoint + binary + DB path, not
# the Docker daemon itself.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/reconciler-owner-coldstart.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
TRANSCRIPTS="$WORK/transcripts"
INBOX="$WORK/inbox"
HOME_DIR="$WORK/home"
mkdir -p "$TRANSCRIPTS" "$INBOX" "$HOME_DIR"
DISPATCH_LEDGER="$WORK/dispatches.jsonl"
cat >"$DISPATCH_LEDGER" <<'JSONL'
{"dispatch_id":"disp-coldstart-20261221","execution_ref":"exec-coldstart-1","seq":1,"ts_ms":1766316000000,"kind":"started","agent":"pi","lane_id":"lane-coldstart-smoke-20261221","external_id":"ext-coldstart-20261221"}
JSONL

if [ -e "$DB" ]; then
  echo "FAIL: db must start absent: $DB" >&2
  exit 1
fi
echo "fixture_work=$WORK"
echo "db_before=ABSENT"

LOG="$WORK/resident.log"
HOME="$HOME_DIR" \
BRIDGE_BIN="$BIN" \
BRIDGE_RECONCILER_MODE=shadow \
BRIDGE_DB="$DB" \
CODEG_ACP_TRANSCRIPTS="$TRANSCRIPTS" \
BRIDGE_LANE_INBOX="$INBOX" \
BRIDGE_DISPATCH_LEDGER="$DISPATCH_LEDGER" \
BRIDGE_TASKS="$WORK/missing-tasks.jsonl" \
CODEG_DB="$WORK/missing-codeg.db" \
BRIDGE_LANE_QUEUE="$WORK/missing-lane-queue.db" \
BRIDGE_PLAN_PATH="" \
  "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$LOG" 2>&1 &
pid=$!
echo "entrypoint_default_resident_pid=$pid"

hc_rc=1
deadline=$((SECONDS + 15))
while [ "$SECONDS" -lt "$deadline" ]; do
  if [ -e "$DB" ] && HOME="$HOME_DIR" BRIDGE_BIN="$BIN" BRIDGE_DB="$DB" \
      "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh" >/dev/null 2>&1; then
    hc_rc=0
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    break
  fi
  sleep 0.2
done
if kill -0 "$pid" 2>/dev/null; then
  echo "resident_alive_after_tick=YES"
else
  echo "resident_alive_after_tick=NO"
fi
set +e
HOME="$HOME_DIR" BRIDGE_BIN="$BIN" BRIDGE_DB="$DB" \
  "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh"
hc_rc=$?
set -e
echo "healthcheck_rc=$hc_rc"
if [ "$hc_rc" -ne 0 ]; then
  cat "$LOG" >&2 || true
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  exit "$hc_rc"
fi

kill -TERM "$pid"
set +e
wait "$pid"
tick_rc=$?
set -e
echo "entrypoint_terminated_rc=$tick_rc"
cat "$LOG"
if [ "$tick_rc" -ne 0 ]; then
  exit "$tick_rc"
fi

python3 - "$DB" <<'PY'
import sqlite3
import sys

db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "lane_events", "lane_queue", "lane_bindings", "dynconc_ticks", "dynconc_state", "dynconc_metrics", "changes", "trains", "train_changes", "pipeline_events"]
counts = {}
for table in tables:
    counts[table] = con.execute("SELECT COUNT(*) FROM %s" % table).fetchone()[0]
for table in tables:
    print("count %s=%d" % (table, counts[table]))
if any(n < 1 for n in counts.values()):
    sys.exit("FAIL: at least one acceptance table has zero rows: %r" % counts)
lane = con.execute(
    "SELECT lane_id, state, source FROM lanes WHERE lane_id=?",
    ("lane-coldstart-smoke-20261221",),
).fetchone()
print("row lanes=%r" % (lane,))
event = con.execute(
    "SELECT lane_id, kind, source, reason FROM lane_events ORDER BY event_id LIMIT 1"
).fetchone()
print("row lane_events=%r" % (event,))
queue_row = con.execute(
    "SELECT ticket_id, dispatch_id, lane_id, state FROM lane_queue ORDER BY ticket_id LIMIT 1"
).fetchone()
print("row lane_queue=%r" % (queue_row,))
binding_row = con.execute(
    "SELECT lane_id, lease_id, lease_epoch, session_id FROM lane_bindings ORDER BY lane_id LIMIT 1"
).fetchone()
print("row lane_bindings=%r" % (binding_row,))
tick = con.execute(
    "SELECT tick_id, mode, desired, clamped FROM dynconc_ticks ORDER BY at_ms DESC LIMIT 1"
).fetchone()
print("row dynconc_ticks=%r" % (tick,))
state = con.execute(
    "SELECT id, target, breaker_level FROM dynconc_state WHERE id=1"
).fetchone()
print("row dynconc_state(id,target,breaker_level)=%r" % (state,))
groups = con.execute(
    "SELECT group_name, known, source FROM dynconc_metrics ORDER BY group_name"
).fetchall()
print("rows dynconc_metrics=%r" % (groups,))
change = con.execute(
    "SELECT change_id, lane_id, state, source FROM changes ORDER BY change_id LIMIT 1"
).fetchone()
print("row changes=%r" % (change,))
train = con.execute(
    "SELECT train_id, change_id, lane_id, state, source FROM trains ORDER BY train_id LIMIT 1"
).fetchone()
print("row trains=%r" % (train,))
train_change = con.execute(
    "SELECT train_id, change_id, lane_id, state, phase, source, payload_json FROM train_changes ORDER BY train_id LIMIT 1"
).fetchone()
print("row train_changes=%r" % (train_change,))
if train_change is None or train_change[1] != (train[1] if train else None) or train_change[0] != ("train:" + train_change[1]):
    sys.exit("FAIL: train_changes relation does not link train/change: %r vs %r" % (train_change, train))
events = con.execute(
    "SELECT event_key, kind, lane_id FROM pipeline_events ORDER BY event_id"
).fetchall()
print("rows pipeline_events=%r" % (events,))
PY
