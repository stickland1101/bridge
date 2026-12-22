#!/usr/bin/env bash
# Failing-first cold-start fixture for real changes / trains / train_changes / pipeline_events rows.
#
# Deploy form: empty directory with bridge.db absent -> one reconciler-owner
# round via the real Docker entrypoint -> real bridge binary. lane-inbox seeds a
# done event with branch/commit/marker; the owner must materialize real
# changes/trains rows plus append-only pipeline_events in the same pass, and
# its reconciliation check must be OK. A second owner round must be idempotent
# (no duplicate rows/history; updated_at/event_id stable). The
# BRIDGE_OWNER_PIPELINE=0 escape switch is exercised on a separate fresh DB and
# must keep owner baseline lanes but write zero pipeline rows.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/pipeline-tables-realrows.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

DB="$WORK/state/bridge.db"
TRANSCRIPTS="$WORK/transcripts"
INBOX="$WORK/inbox"
HOME_DIR="$WORK/home"
LANE_ID="lane-pipeline-realrows-20261222"
COMMIT="0123456789abcdef0123456789abcdef01234567"
mkdir -p "$TRANSCRIPTS" "$INBOX/$LANE_ID" "$HOME_DIR"
DISPATCH_LEDGER="$WORK/dispatches.jsonl"
NOW_MS="$(date +%s%3N)"
cat >"$DISPATCH_LEDGER" <<JSONL
{"dispatch_id":"disp-pipeline-realrows-20261222","execution_ref":"exec-pipeline-realrows-1","seq":1,"ts_ms":$NOW_MS,"kind":"started","agent":"pi","lane_id":"$LANE_ID","external_id":"ext-pipeline-realrows-20261222"}
JSONL
cat >"$INBOX/$LANE_ID/0001-milestone-20261222T000000Z.json" <<JSON
{"event_id":"evt-pipeline-realrows-0","external_id":"ext-pipeline-realrows-20261222","summary":"pipeline smoke started","branch":"fix/pipeline-smoke-20261222","commit":"$COMMIT","marker":"PIPELINE-SMOKE-DONE","model":"pi"}
JSON
cat >"$INBOX/$LANE_ID/0002-done-20261222T000001Z.json" <<JSON
{"event_id":"evt-pipeline-realrows-1","external_id":"ext-pipeline-realrows-20261222","summary":"pipeline tables real rows smoke","branch":"fix/pipeline-smoke-20261222","commit":"$COMMIT","marker":"PIPELINE-SMOKE-DONE","model":"pi"}
JSON

if [ -e "$DB" ]; then
  echo "FAIL: db must start absent: $DB" >&2
  exit 1
fi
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
    "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$log" 2>&1
  rc=$?
  set -e
  echo "owner_${label}_command=deploy/docker/entrypoint-reconciler-owner.sh (BRIDGE_RECONCILER_ONCE=1 env form)"
  echo "owner_${label}_rc=$rc"
  echo "--- raw log $label ---"
  cat "$log"
  echo "--- end raw log $label ---"
  if [ "$rc" -ne 0 ]; then
    echo "FAIL: owner ${label} exited rc=$rc" >&2
    return "$rc"
  fi
}

run_owner_round round1 env

python3 - "$DB" "$LANE_ID" "$COMMIT" <<'PY'
import sqlite3
import sys

db, lane_id, commit = sys.argv[1], sys.argv[2], sys.argv[3]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "lane_events", "dynconc_ticks", "dynconc_state", "dynconc_metrics", "lane_queue", "lane_bindings", "changes", "trains", "train_changes", "pipeline_events"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("round1_count_%s=%d" % (t, counts[t]))
if any(counts[t] < 1 for t in tables):
    sys.exit("FAIL: round1 union tables must all have real rows: %r" % counts)
if counts["lanes"] != 1 or counts["changes"] != 1 or counts["trains"] != 1 or counts["train_changes"] != 1:
    sys.exit("FAIL: round1 counts want lanes/changes/trains/train_changes=1: %r" % counts)
if counts["pipeline_events"] < 2:
    sys.exit("FAIL: pipeline_events must have change+train history: %r" % counts)
c = con.execute(
    "SELECT change_id,repo,branch,lane_id,head_sha,marker,state,source,created_at_ms,updated_at_ms "
    "FROM changes ORDER BY change_id LIMIT 1"
).fetchone()
print("round1_row_changes=%r" % (c,))
want = (lane_id, lane_id, commit, "PIPELINE-SMOKE-DONE", "reconciler-owner")
if c is None or (c[0], c[3], c[4], c[5], c[7]) != want:
    sys.exit("FAIL: bad changes row: %r" % (c,))
tr = con.execute(
    "SELECT train_id,change_id,repo,branch,lane_id,head_sha,marker,state,phase,source "
    "FROM trains ORDER BY train_id LIMIT 1"
).fetchone()
print("round1_row_trains=%r" % (tr,))
if tr is None or tr[1] != lane_id or tr[3] != "fix/pipeline-smoke-20261222" or tr[4] != lane_id or tr[5] != commit or tr[6] != "PIPELINE-SMOKE-DONE" or tr[8] != "observed":
    sys.exit("FAIL: bad trains row: %r" % (tr,))
tc = con.execute(
    "SELECT train_id,change_id,repo,branch,lane_id,head_sha,marker,state,phase,source,payload_json "
    "FROM train_changes ORDER BY train_id LIMIT 1"
).fetchone()
print("round1_row_train_changes=%r" % (tc,))
if tc is None or tc[0] != "train:" + lane_id or tc[1] != lane_id or tc[2] != "bridge" or tc[3] != "fix/pipeline-smoke-20261222" or tc[4] != lane_id or tc[5] != commit or tc[6] != "PIPELINE-SMOKE-DONE" or tc[7] != tr[7] or tc[8] != "observed" or tc[9] != "reconciler-owner":
    sys.exit("FAIL: bad train_changes relation row: %r" % (tc,))
import json as _json
try:
    payload = _json.loads(tc[10])
except Exception as exc:
    sys.exit("FAIL: train_changes payload_json invalid: %r (%s)" % (tc[10], exc))
if payload.get("train_id") != tc[0] or payload.get("change_id") != tc[1] or payload.get("repo") != "bridge" or payload.get("branch") != "fix/pipeline-smoke-20261222":
    sys.exit("FAIL: train_changes payload mismatch: %r" % (payload,))
ev = con.execute(
    "SELECT event_id,event_key,change_id,train_id,lane_id,kind,from_state,to_state,source "
    "FROM pipeline_events ORDER BY event_id"
).fetchall()
print("round1_rows_pipeline_events=%r" % (ev,))
kinds = [r[5] for r in ev]
if "change_observed" not in kinds or "train_observed" not in kinds:
    sys.exit("FAIL: missing observed event kinds: %r" % (kinds,))
PY

run_owner_round round2 env

python3 - "$DB" <<'PY'
import sqlite3
import sys

db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "changes", "trains", "train_changes", "pipeline_events"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("round2_count_%s=%d" % (t, counts[t]))
# The first tick after lane_queue/lane_bindings appear mirrors the queue
# ticket metadata back into lanes; one change_updated/train_updated pair is
# expected here. Row cardinality must never grow.
if counts["lanes"] != 1 or counts["changes"] != 1 or counts["trains"] != 1 or counts["train_changes"] != 1 or counts["pipeline_events"] not in (2, 4):
    sys.exit("FAIL: round2 row cardinality invalid: %r" % counts)
c = con.execute("SELECT change_id,created_at_ms,updated_at_ms FROM changes").fetchone()
ev = con.execute("SELECT event_id,event_key,created_at_ms FROM pipeline_events ORDER BY event_id").fetchall()
print("round2_changes_meta=%r" % (c,))
print("round2_events_meta=%r" % (ev,))
if counts["pipeline_events"] == 4:
    kinds = [r[0] for r in con.execute("SELECT kind FROM pipeline_events ORDER BY event_id").fetchall()]
    if kinds != ["change_observed", "train_observed", "change_updated", "train_updated"]:
        sys.exit("FAIL: unexpected round2 event kinds: %r" % (kinds,))
PY

run_owner_round round3 env

python3 - "$DB" <<'PY'
import sqlite3
import sys

db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "changes", "trains", "train_changes", "pipeline_events"]
counts3 = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("round3_count_%s=%d" % (t, counts3[t]))
if counts3["lanes"] != 1 or counts3["changes"] != 1 or counts3["trains"] != 1 or counts3["train_changes"] != 1 or counts3["pipeline_events"] not in (2, 4):
    sys.exit("FAIL: round3 duplicated rows/history: %r" % counts3)
ev = con.execute("SELECT event_id,event_key,created_at_ms FROM pipeline_events ORDER BY event_id").fetchall()
print("round3_events_meta=%r" % (ev,))
keys = [r[1] for r in ev]
if len(keys) != len(set(keys)):
    sys.exit("FAIL: duplicate pipeline event keys: %r" % (keys,))
PY

run_owner_round round4 env

python3 - "$DB" <<'PY'
import sqlite3
import sys

db = sys.argv[1]
con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
tables = ["lanes", "changes", "trains", "train_changes", "pipeline_events"]
counts4 = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("round4_count_%s=%d" % (t, counts4[t]))
ev = con.execute("SELECT event_id,event_key,created_at_ms FROM pipeline_events ORDER BY event_id").fetchall()
if counts4["lanes"] != 1 or counts4["changes"] != 1 or counts4["trains"] != 1 or counts4["train_changes"] != 1 or counts4["pipeline_events"] not in (2, 4):
    sys.exit("FAIL: round4 duplicated rows/history: %r" % counts4)
if len(ev) != counts4["pipeline_events"] or len({r[1] for r in ev}) != len(ev):
    sys.exit("FAIL: round4 invalid pipeline event history: %r" % (ev,))
print("round4_rows_pipeline_events=%r" % (ev,))
PY

# Reader + same-batch reconciliation interface through the real binary/healthcheck.
status_json="$("$BIN" reconciler-owner status -db "$DB" -max-age 3m -json)"
echo "read_status_json=$status_json"
STATUS_JSON="$status_json" python3 - <<'PY'
import json
import os
import sys
s = json.loads(os.environ["STATUS_JSON"])
c = s.get("counts") or {}
print("read_status_counts=%r" % (c,))
for t in ("lanes", "lane_events", "dynconc_ticks", "dynconc_state", "dynconc_metrics", "lane_queue", "lane_bindings", "changes", "trains", "train_changes", "pipeline_events"):
    if int(c.get(t, 0)) < 1:
        sys.exit("FAIL: status reader missing %s: %r" % (t, c))
if s.get("status") != "ok" or s.get("fresh") is not True:
    sys.exit("FAIL: status not fresh/ok: %r" % (s,))
PY

set +e
HOME="$HOME_DIR" BRIDGE_BIN="$BIN" BRIDGE_DB="$DB" \
  "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh" >"$WORK/healthcheck.log" 2>&1
hc_rc=$?
set -e
echo "healthcheck_rc=$hc_rc"
cat "$WORK/healthcheck.log"
if [ "$hc_rc" -ne 0 ]; then
  echo "FAIL: healthcheck rejected pipeline materialized DB" >&2
  exit 1
fi

# Escape hatch: fresh empty DB, pipeline switch off. Owner baseline must still
# write lanes, but changes/trains/train_changes/pipeline_events must stay empty.
ESC_DB="$WORK/escape/state/bridge.db"
ESC_TRANSCRIPTS="$WORK/escape/transcripts"
ESC_INBOX="$WORK/escape/inbox"
ESC_LOGS="$WORK/escape/logs"
mkdir -p "$ESC_TRANSCRIPTS" "$ESC_INBOX/$LANE_ID" "$ESC_LOGS" "$WORK/escape/home"
cp "$INBOX/$LANE_ID/"*.json "$ESC_INBOX/$LANE_ID/"
[ ! -e "$ESC_DB" ] || { echo "FAIL: escape db must start absent" >&2; exit 1; }
set +e
HOME="$WORK/escape/home" \
BRIDGE_BIN="$BIN" \
BRIDGE_RECONCILER_ENABLED=1 \
BRIDGE_RECONCILER_MODE=shadow \
BRIDGE_RECONCILER_ONCE=1 \
BRIDGE_OWNER_PIPELINE=0 \
BRIDGE_DB="$ESC_DB" \
CODEG_ACP_TRANSCRIPTS="$ESC_TRANSCRIPTS" \
BRIDGE_LANE_INBOX="$ESC_INBOX" \
BRIDGE_DISPATCH_LEDGER="$DISPATCH_LEDGER" \
BRIDGE_TASKS="$WORK/missing-tasks.jsonl" \
CODEG_DB="$WORK/missing-codeg.db" \
BRIDGE_LANE_QUEUE="$WORK/missing-lane-queue.db" \
BRIDGE_PLAN_PATH="" \
  "$ROOT/deploy/docker/entrypoint-reconciler-owner.sh" >"$ESC_LOGS/escape.log" 2>&1
esc_rc=$?
set -e
echo "escape_command=deploy/docker/entrypoint-reconciler-owner.sh with BRIDGE_OWNER_PIPELINE=0"
echo "escape_rc=$esc_rc"
echo "--- raw log escape ---"
cat "$ESC_LOGS/escape.log"
echo "--- end raw log escape ---"
if [ "$esc_rc" -ne 0 ]; then
  echo "FAIL: escape run exited rc=$esc_rc" >&2
  exit 1
fi
python3 - "$ESC_DB" <<'PY'
import sqlite3
import sys
con = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
tables = ["lanes", "lane_queue", "lane_bindings", "changes", "trains", "train_changes", "pipeline_events"]
counts = {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
for t in tables:
    print("escape_count_%s=%d" % (t, counts[t]))
if counts["lanes"] != 1 or counts["lane_queue"] < 1 or counts["lane_bindings"] < 1:
    sys.exit("FAIL: escape switch lost baseline lane/queue/binding rows: %r" % counts)
if counts["changes"] != 0 or counts["trains"] != 0 or counts["train_changes"] != 0 or counts["pipeline_events"] != 0:
    sys.exit("FAIL: BRIDGE_OWNER_PIPELINE=0 still wrote pipeline rows: %r" % counts)
print("escape_switch=PASS")
PY
set +e
HOME="$WORK/escape/home" BRIDGE_BIN="$BIN" BRIDGE_DB="$ESC_DB" BRIDGE_OWNER_PIPELINE=0 \
  "$ROOT/deploy/docker/healthcheck-reconciler-owner.sh" >"$ESC_LOGS/escape-healthcheck.log" 2>&1
esc_hc_rc=$?
set -e
echo "escape_healthcheck_rc=$esc_hc_rc"
cat "$ESC_LOGS/escape-healthcheck.log"
if [ "$esc_hc_rc" -ne 0 ]; then
  echo "FAIL: healthcheck rejected deliberate pipeline escape state" >&2
  exit 1
fi

echo "RESULT=PASS pipeline_tables_realrows_coldstart"
