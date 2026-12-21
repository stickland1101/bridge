#!/usr/bin/env bash
# P0 owner-entrypoint-race-a acceptance smoke: deploy-form entrypoint + env on a
# cold empty DB, default-enabled, single-writer race, restart idempotency,
# disabled escape hatch, and sessions/leases/events non-regression.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/owner-race-a-smoke.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
TRANSCRIPTS="$WORK/transcripts"
INBOX="$WORK/inbox"
HOME_DIR="$WORK/home"
mkdir -p "$TRANSCRIPTS" "$INBOX/lane-race-a-smoke-20261221" "$HOME_DIR"
DISPATCH_LEDGER="$WORK/dispatches.jsonl"
cat >"$DISPATCH_LEDGER" <<'JSONL'
{"dispatch_id":"disp-race-a-1","execution_ref":"exec-race-a-1","seq":1,"ts_ms":1766316000000,"kind":"started","agent":"pi","lane_id":"lane-race-a-smoke-20261221","external_id":"ext-race-a-1"}
JSONL
cat >"$INBOX/lane-race-a-smoke-20261221/0001-milestone-20261221T150000Z.json" <<'JSON'
{"event_id":"evt-race-a-ms-1","external_id":"ext-race-a-1","summary":"checkpoint owner-entrypoint-race-a smoke","branch":"fix/owner-entrypoint-race-a-20261221","commit":"pending","marker":"OWNER-ENTRYPOINT-RACE-A-DONE","model":"pi"}
JSON
cat >"$TRANSCRIPTS/ext-race-a-1.jsonl" <<'JSONL'
{"k":"turn_end","p":{"stopReason":"end_turn"}}
checkpoint OWNER-ENTRYPOINT-RACE-A-DONE
JSONL

[ ! -e "$DB" ] || { echo "FAIL: db must start absent" >&2; exit 1; }
echo "fixture_work=$WORK"
echo "db_before=ABSENT"

common_env=(
  "HOME=$HOME_DIR"
  "BRIDGE_BIN=$BIN"
  "BRIDGE_RECONCILER_ENABLED=1"
  "BRIDGE_RECONCILER_MODE=shadow"
  "BRIDGE_RECONCILER_INTERVAL=60s"
  "BRIDGE_RECONCILER_HEALTH_MAX_AGE=3m"
  "BRIDGE_DB=$DB"
  "CODEG_ACP_TRANSCRIPTS=$TRANSCRIPTS"
  "BRIDGE_LANE_INBOX=$INBOX"
  "BRIDGE_DISPATCH_LEDGER=$DISPATCH_LEDGER"
  "BRIDGE_TASKS=$WORK/missing-tasks.jsonl"
  "CODEG_DB=$WORK/missing-codeg.db"
  "BRIDGE_LANE_QUEUE=$WORK/missing-lane-queue.db"
  "BRIDGE_PLAN_PATH="
)

run_owner() { env "${common_env[@]}" "$@"; }
health() { env "${common_env[@]}" "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh"; }

LOG1="$WORK/resident1.log"
env "${common_env[@]}" "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$LOG1" 2>&1 &
pid1=$!
deadline=$((SECONDS + 20))
while [ "$SECONDS" -lt "$deadline" ]; do
  if health >/dev/null 2>&1; then break; fi
  kill -0 "$pid1" 2>/dev/null || { cat "$LOG1" >&2; exit 1; }
  sleep 0.2
done
health
echo "first_resident_healthcheck_rc=$?"

set +e
env "${common_env[@]}" BRIDGE_RECONCILER_ONCE=1 "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$WORK/second.log" 2>&1
second_rc=$?
set -e
echo "second_owner_once_rc=$second_rc"
cat "$WORK/second.log"
if [ "$second_rc" -ne 1 ] || ! grep -q 'single-writer lock busy' "$WORK/second.log"; then
  echo "FAIL: second owner must fail closed" >&2
  kill -TERM "$pid1" 2>/dev/null || true
  exit 1
fi

kill -TERM "$pid1"
set +e
wait "$pid1"
first_sigterm_rc=$?
set -e
echo "first_resident_sigterm_rc=$first_sigterm_rc"
echo "first_tick_log_lines:"
grep 'reconciler-owner shadow tick' "$LOG1"

python3 - "$DB" <<'PY'
import sqlite3, sys
db = sys.argv[1]
con = sqlite3.connect(db)
con.execute("INSERT INTO sessions(session_id,lane_id,state,started_at,heartbeat_at) VALUES(?,?,?,?,?)",
            ("sess-race-a-1", "lane-race-a-smoke-20261221", "active", 1766316000000, 1766316001000))
con.execute("INSERT INTO leases(lease_id,kind,source,state,requested_at,updated_at) VALUES(?,?,?,?,?,?)",
            ("lease-race-a-1", "resident", "bridge", "active", 1766316000000, 1766316001000))
con.execute("INSERT INTO events(event_id,occurred_at,received_at,source,level,kind,lane_id,message) VALUES(?,?,?,?,?,?,?,?)",
            ("evt-race-a-legacy-1", 1766316000000, 1766316001000, "bridge", "info", "smoke", "lane-race-a-smoke-20261221", "seed"))
con.execute("INSERT INTO lane_queue(ticket_id,dispatch_id,lane_id,state,enqueued_at,updated_at) VALUES(?,?,?,?,?,?)",
            ("ticket-race-a-1", "disp-race-a-1", "lane-race-a-smoke-20261221", "completed", 1766316000000, 1766316001000))
con.execute("INSERT INTO lane_bindings(lane_id,lease_id,lease_epoch,session_id,updated_at_ms) VALUES(?,?,?,?,?)",
            ("lane-race-a-smoke-20261221", "lease-race-a-1", 1, "sess-race-a-1", 1766316001000))
con.commit()
con.close()
PY
python3 - "$DB" "$WORK/pre_restart_counts.json" <<'PY'
import json, sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
tables = ["lanes", "lane_events", "dynconc_state", "lane_inbox", "lane_evaluations",
          "lane_queue", "lane_bindings", "sessions", "leases", "events"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
json.dump(counts, open(sys.argv[2], "w"))
PY
echo "seeded_sessions_leases_events=1,1,1_lane_queue_lane_bindings=1,1"

LOG2="$WORK/resident2.log"
env "${common_env[@]}" "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$LOG2" 2>&1 &
pid2=$!
deadline=$((SECONDS + 20))
while [ "$SECONDS" -lt "$deadline" ]; do
  if grep -q 'reconciler-owner shadow tick' "$LOG2" && health >/dev/null 2>&1; then break; fi
  kill -0 "$pid2" 2>/dev/null || { cat "$LOG2" >&2; exit 1; }
  sleep 0.2
done
kill -TERM "$pid2"
set +e
wait "$pid2"
restart_sigterm_rc=$?
set -e
echo "restart_sigterm_rc=$restart_sigterm_rc"
grep 'reconciler-owner shadow tick' "$LOG2"

python3 - "$DB" "$WORK/pre_restart_counts.json" <<'PY'
import json, sqlite3, sys
db, pre_path = sys.argv[1], sys.argv[2]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "lane_events", "dynconc_ticks", "dynconc_state", "dynconc_metrics",
          "lane_inbox", "lane_evaluations", "lane_queue", "lane_bindings",
          "sessions", "leases", "events"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("count %s=%d" % (t, counts[t]))
for t in ["lanes", "lane_queue", "lane_events", "lane_bindings", "dynconc_ticks",
          "dynconc_state", "lane_evaluations", "lane_inbox", "dynconc_metrics",
          "sessions", "leases", "events"]:
    if counts[t] < 1:
        sys.exit("FAIL: zero rows in %s: %r" % (t, counts))
pre = json.load(open(pre_path))
for t in ["lanes", "lane_events", "dynconc_state", "lane_inbox", "lane_evaluations",
          "lane_queue", "lane_bindings", "sessions", "leases", "events"]:
    if counts[t] != pre[t]:
        sys.exit("FAIL: restart changed %s: pre=%d post=%d" % (t, pre[t], counts[t]))
if counts["lanes"] != 1 or counts["lane_inbox"] != 1 or counts["dynconc_state"] != 1:
    sys.exit("FAIL: unexpected singleton counts: %r" % counts)
distinct_ticks = con.execute("SELECT COUNT(DISTINCT tick_id) FROM dynconc_ticks").fetchone()[0]
print("distinct_dynconc_ticks=%d" % distinct_ticks)
if distinct_ticks != counts["dynconc_ticks"] or distinct_ticks < 2:
    sys.exit("FAIL: restart tick ids invalid: distinct=%d counts=%r" % (distinct_ticks, counts))
if (counts["sessions"], counts["leases"], counts["events"]) != (1, 1, 1):
    sys.exit("FAIL: sessions/leases/events regressed: %r" % counts)
print("restart_idempotent=PASS")
PY

# Escape hatch: disabled owner runs no tick, creates no DB, healthcheck healthy.
DISABLED_DB="$WORK/disabled/state/bridge.db"
set +e
env HOME="$HOME_DIR" BRIDGE_BIN="$BIN" BRIDGE_RECONCILER_ENABLED=0 BRIDGE_RECONCILER_ONCE=1 \
  BRIDGE_DB="$DISABLED_DB" "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$WORK/disabled.log" 2>&1
disabled_once_rc=$?
set -e
echo "disabled_once_rc=$disabled_once_rc"
cat "$WORK/disabled.log"
if [ "$disabled_once_rc" -ne 0 ] || [ -e "$DISABLED_DB" ]; then
  echo "FAIL: disabled escape hatch must be no-op with no DB" >&2
  exit 1
fi
env HOME="$HOME_DIR" BRIDGE_BIN="$BIN" BRIDGE_RECONCILER_ENABLED=0 BRIDGE_DB="$DISABLED_DB" \
  "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh"
echo "disabled_healthcheck_rc=$?"
echo "SMOKE_PASS"
