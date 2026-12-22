#!/usr/bin/env bash
# Fail-first smoke for the pipeline_events retention gate.
#
# The owner is the real writer of pipeline_events. This fixture starts from an
# empty DB through the real Docker entrypoint, grows real history rows, then
# asserts that a bounded owner round actually shrinks the table while keeping
# the newest change/train event required by ReconcilePipeline. It finally
# asserts that BRIDGE_OWNER_PIPELINE_RETENTION=0 leaves the table untouched.
# Before the gate was wired the bounded round was a no-op, so the first
# assertion fails (unbounded growth / not connected).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/pipeline-events-retention.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
OWNER_ENTRYPOINT="${BRIDGE_OWNER_ENTRYPOINT:-$ROOT/deploy/docker/entrypoint-reconciler-owner.sh}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
TRANSCRIPTS="$WORK/transcripts"
INBOX="$WORK/inbox"
HOME_DIR="$WORK/home"
LANE_ID="lane-pipeline-retention-smoke"
COMMIT="0123456789abcdef0123456789abcdef01234567"
mkdir -p "$TRANSCRIPTS" "$INBOX/$LANE_ID" "$HOME_DIR"
DISPATCH_LEDGER="$WORK/dispatches.jsonl"
NOW_MS="$(date +%s%3N)"
cat >"$DISPATCH_LEDGER" <<JSONL
{"dispatch_id":"disp-pipeline-retention-smoke","execution_ref":"exec-pipeline-retention-1","seq":1,"ts_ms":$NOW_MS,"kind":"started","agent":"pi","lane_id":"$LANE_ID","external_id":"ext-pipeline-retention-smoke"}
JSONL
cat >"$INBOX/$LANE_ID/0001-done-20261223T000000Z.json" <<JSON
{"event_id":"evt-pipeline-retention-0","external_id":"ext-pipeline-retention-smoke","summary":"pipeline retention smoke","branch":"fix/pipeline-retention-smoke-20261223","commit":"$COMMIT","marker":"PIPELINE-RETENTION-SMOKE-DONE","model":"pi"}
JSON
echo "fixture_work=$WORK"
echo "db_before=ABSENT"

run_owner_round() {
  local label="$1"; shift
  local log="$WORK/owner-${label}.log"
  local rc=0
  set +e
  HOME="$HOME_DIR" \
  BRIDGE_BIN="$BIN" \
  BRIDGE_RECONCILER_ENABLED=1 \
  BRIDGE_RECONCILER_MODE=shadow \
  BRIDGE_RECONCILER_ONCE=1 \
  BRIDGE_DB="$DB" \
  CODEG_ACP_TRANSCRIPTS="$TRANSCRIPTS" \
  BRIDGE_LANE_INBOX="$INBOX" \
  BRIDGE_DISPATCH_LEDGER="$DISPATCH_LEDGER" \
  BRIDGE_TASKS="$WORK/missing-tasks.jsonl" \
  CODEG_DB="$WORK/missing-codeg.db" \
  BRIDGE_LANE_QUEUE="$WORK/missing-lane-queue.db" \
  BRIDGE_PLAN_PATH="" \
  "$@" \
    "$OWNER_ENTRYPOINT" >"$log" 2>&1
  rc=$?
  set -e
  echo "owner_${label}_rc=$rc"
  echo "--- raw log $label ---"
  cat "$log"
  echo "--- end raw log $label ---"
  if [ "$rc" -ne 0 ]; then
    echo "FAIL: owner ${label} exited rc=$rc" >&2
    return "$rc"
  fi
}

count_events() {
  python3 - "$DB" <<'PY'
import sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
print(con.execute("SELECT COUNT(*) FROM pipeline_events").fetchone()[0])
PY
}

append_events() {
  local round="$1" n="$2"
  python3 - "$DB" "$round" "$n" <<'PY'
import sqlite3, sys, time
db, round_no, n = sys.argv[1], sys.argv[2], int(sys.argv[3])
con = sqlite3.connect(db)
change, train = con.execute("SELECT c.change_id, t.train_id FROM changes c JOIN trains t ON t.change_id=c.change_id LIMIT 1").fetchone()
base = int(time.time() * 1000)
for i in range(n):
    kind = "change_updated" if i % 2 == 0 else "train_updated"
    con.execute(
        "INSERT INTO pipeline_events(event_key,change_id,train_id,lane_id,kind,from_state,to_state,source,reason,payload_json,created_at_ms) "
        "VALUES(?,?,?,?,?,?,?,?,?,?,?)",
        ("smoke-retention:%s:%s:%d" % (round_no, kind, i), change, train, change,
         kind, "running", "running", "reconciler-owner", "retention smoke", "{}", base + i))
con.commit()
PY
}

check_latest_protected() {
  python3 - "$DB" <<'PY'
import sqlite3, sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
for kind in ("change_updated", "train_updated"):
    row = con.execute(
        "SELECT event_id,kind FROM pipeline_events WHERE kind=? ORDER BY event_id DESC LIMIT 1",
        (kind,)).fetchone()
    if row is None:
        sys.exit("FAIL: retention removed every %s event" % kind)
    print("latest_%s=%r" % (kind, row))
PY
}

run_owner_round round1 env
append_events grow1 20
before="$(count_events)"
echo "events_before_retention=$before"
if [ "$before" -lt 20 ]; then
  echo "FAIL: fixture did not grow real pipeline_events: $before" >&2
  exit 1
fi

run_owner_round round2 env BRIDGE_OWNER_PIPELINE_RETENTION_MAX_ROWS=5
after="$(count_events)"
echo "events_after_retention=$after"
if [ "$after" -gt 5 ] || [ "$after" -lt 2 ]; then
  echo "FAIL: retention gate did not bound pipeline_events (before=$before after=$after)" >&2
  exit 1
fi
if ! grep -Eq 'errors=0' "$WORK/owner-round2.log"; then
  echo "FAIL: bounded owner round reported reconcile errors" >&2
  exit 1
fi
check_latest_protected

append_events grow2 10
escape_before="$(count_events)"
run_owner_round escape env BRIDGE_OWNER_PIPELINE_RETENTION=0
escape_after="$(count_events)"
echo "escape_before=$escape_before escape_after=$escape_after"
if [ "$escape_before" -ne "$escape_after" ]; then
  echo "FAIL: BRIDGE_OWNER_PIPELINE_RETENTION=0 still pruned events" >&2
  exit 1
fi

# Same dual-limit policy through the explicit DB CLI exit.
"$BIN" db prune-pipeline-events -db "$DB" -max-rows 5 -dry-run -json >"$WORK/prune-dry.json"
dry_after="$(count_events)"
echo "cli_dry_run_after=$dry_after"
if [ "$dry_after" -ne "$escape_after" ]; then
  echo "FAIL: CLI dry-run changed pipeline_events ($escape_after -> $dry_after)" >&2
  exit 1
fi
"$BIN" db prune-pipeline-events -db "$DB" -max-rows 5 -json >"$WORK/prune-apply.json"
cli_after="$(count_events)"
echo "cli_apply_after=$cli_after"
cat "$WORK/prune-dry.json"
cat "$WORK/prune-apply.json"
if [ "$cli_after" -gt 5 ] || [ "$cli_after" -lt 2 ]; then
  echo "FAIL: CLI prune did not bound pipeline_events: $cli_after" >&2
  exit 1
fi

echo "RESULT=PASS pipeline_events_retention_gate"
