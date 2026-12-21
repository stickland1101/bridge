#!/bin/bash
# Independent cold-start check for the 7571 entrypoint, written by the auditor.
# Usage: manual-entrypoint-check.sh <path-to-7571-worktree>
# Seeds one dispatch-ledger lane, starts the real resident entrypoint, runs the
# real healthcheck, queries the five tables directly, then SIGTERMs it.
set -u
ROOT="${1:?usage: $0 <path-to-7571-worktree>}"
cd "$ROOT" || exit 2
TMP="$(mktemp -d "${TMPDIR:-/tmp}/reconciler-owner-manual.XXXXXX")"
echo "fixture=$TMP"
go build -o "$TMP/bridge" ./cmd/bridge || { echo "BUILD_RC=$?"; exit 1; }
mkdir -p "$TMP/transcripts" "$TMP/inbox" "$TMP/home"
cat > "$TMP/dispatches.jsonl" <<'JSONL'
{"dispatch_id":"disp-manual-audit-2003","execution_ref":"exec-manual-1","seq":1,"ts_ms":1766316000000,"kind":"started","agent":"pi","lane_id":"lane-manual-audit-2003","external_id":"ext-manual-audit-2003"}
JSONL
export HOME="$TMP/home" BRIDGE_BIN="$TMP/bridge" BRIDGE_DB="$TMP/state/bridge.db" \
  BRIDGE_RECONCILER_MODE=shadow BRIDGE_RECONCILER_INTERVAL=2s \
  CODEG_ACP_TRANSCRIPTS="$TMP/transcripts" BRIDGE_LANE_INBOX="$TMP/inbox" \
  BRIDGE_DISPATCH_LEDGER="$TMP/dispatches.jsonl" BRIDGE_TASKS="$TMP/missing-tasks.jsonl" \
  CODEG_DB="$TMP/missing-codeg.db" BRIDGE_LANE_QUEUE="$TMP/missing-lane-queue.db" \
  BRIDGE_PLAN_PATH=""
echo "db_before=$([ -e "$BRIDGE_DB" ] && echo PRESENT || echo ABSENT)"
deploy/docker/entrypoint-reconciler-owner.sh > "$TMP/entrypoint.log" 2>&1 &
pid=$!
for _ in $(seq 1 75); do
  if [ -e "$BRIDGE_DB" ] && deploy/docker/healthcheck-reconciler-owner.sh >/dev/null 2>&1; then break; fi
  kill -0 "$pid" 2>/dev/null || break
  sleep 0.2
done
echo "resident_alive=$(kill -0 "$pid" 2>/dev/null && echo YES || echo NO)"
deploy/docker/healthcheck-reconciler-owner.sh; echo "healthcheck_rc=$?"
python3 - "$BRIDGE_DB" <<'PY'
import sqlite3, sys
c = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
for t in ("lanes", "lane_events", "dynconc_ticks", "dynconc_state", "dynconc_metrics"):
    print("count %s=%d" % (t, c.execute("select count(*) from %s" % t).fetchone()[0]))
print("row lanes=", c.execute("select lane_id,state,source from lanes").fetchall())
print("row lane_events=", c.execute("select lane_id,kind,source from lane_events").fetchall())
PY
echo "counts_rc=$?"
kill -TERM "$pid" 2>/dev/null
wait "$pid"; echo "entrypoint_terminated_rc=$?"
cat "$TMP/entrypoint.log"
