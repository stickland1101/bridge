#!/usr/bin/env bash
# laneq shadow -> cutover preflight gate (read-only draft; fail-first).
#
# This is the checklist gate that must be GO before switching shadow dual-run
# traffic to the resident owner. It is intentionally red until real evidence
# exists; it never creates a DB, service or config file.
#
# Required inputs (point them at the shadow-dual-run state, never at the
# production defaults unless you really are auditing production):
#   BRIDGE_LANE_QUEUE       lane queue SQLite path
#   BRIDGE_DISPATCH_LEDGER  dispatch ledger JSONL path
# Optional:
#   LANEQ_CUTOVER_MIN_BACKUP   keeper standby tickets required (default 6)
#   LANEQ_CUTOVER_REFILL_LIMIT_MS  refill latency budget (default 60000 = 1 min)
#
# Checks:
#   keeper_backup_tickets  queued, unexpired, dependency-ready tickets >= 6
#                          ("keeper 备票": enough standby work to keep the
#                          shadow owner busy without touching a real dispatch)
#   double_dispatch_zero   dispatch ledger has zero dispatch_id with a second
#                          `started` before a terminal row (双派零)
#   refill_within_1min     latest completion-triggered refill latency <= 60s
#                          and no refill pending longer than 60s (补位<=1min)
#
# Exit: 0 GO (all PASS); 1 NO-GO (any FAIL); 2 NO-GO (no FAIL but UNKNOWN);
#       3 BLOCKED (Gate0: cwd not under /work, not a git worktree, disk < 20GiB).
set -u
export LC_ALL=C

PASS_N=0; FAIL_N=0; UNKNOWN_N=0
record() {
  local st="$1" id="$2"; shift 2
  printf '%-7s %-26s %s\n' "$st" "$id" "$*"
  case "$st" in PASS) PASS_N=$((PASS_N+1));; FAIL) FAIL_N=$((FAIL_N+1));; UNKNOWN) UNKNOWN_N=$((UNKNOWN_N+1));; esac
}
blocked() { printf 'BLOCKED: %s\n' "$*"; exit 3; }

# ---- Gate0 (read-only) ----
PWD_NOW="$PWD"
case "$PWD_NOW" in /work/*) ;; *) blocked "cwd is not under /work ($PWD_NOW)";; esac
ROOT="$(git -C "$PWD_NOW" rev-parse --show-toplevel 2>/dev/null || true)"
[ -n "$ROOT" ] || blocked "cwd is not inside a git worktree"
case "$ROOT" in /work/*) ;; *) blocked "git root is not under /work ($ROOT)";; esac
[ "$(git -C "$ROOT" rev-parse --is-inside-work-tree 2>/dev/null || true)" = "true" ] || blocked "git worktree verification failed"
AVAIL_KB="$(df -Pk /work 2>/dev/null | awk 'NR==2{print $4}')"
case "${AVAIL_KB:-}" in ''|*[!0-9]*) blocked "cannot read free space for /work";; esac
[ "$AVAIL_KB" -ge $((20*1024*1024)) ] || blocked "free space below 20GiB ($AVAIL_KB KB)"
record PASS gate0 "host=$(hostname 2>/dev/null || true) root=$ROOT avail_work_kb=$AVAIL_KB (>=20971520)"

QUEUE="${BRIDGE_LANE_QUEUE:-}"
LEDGER="${BRIDGE_DISPATCH_LEDGER:-}"
MIN_BACKUP="${LANEQ_CUTOVER_MIN_BACKUP:-6}"
REFILL_LIMIT_MS="${LANEQ_CUTOVER_REFILL_LIMIT_MS:-60000}"
case "$MIN_BACKUP" in ''|*[!0-9]*) MIN_BACKUP=6;; esac
case "$REFILL_LIMIT_MS" in ''|*[!0-9]*) REFILL_LIMIT_MS=60000;; esac
[ -n "$QUEUE" ] || record UNKNOWN keeper_backup_tickets "BRIDGE_LANE_QUEUE is not set"
[ -n "$QUEUE" ] || record UNKNOWN refill_within_1min "BRIDGE_LANE_QUEUE is not set"
[ -n "$LEDGER" ] || record UNKNOWN double_dispatch_zero "BRIDGE_DISPATCH_LEDGER is not set"

if [ -n "$QUEUE" ]; then
  QOUT="$(python3 - "$QUEUE" "$MIN_BACKUP" "$REFILL_LIMIT_MS" <<'PY' 2>&1
import os, sqlite3, sys, time
path, min_backup, refill_limit = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
if not os.path.exists(path):
    print("MISSING queue DB not provisioned: " + path)
    sys.exit(0)
try:
    db = sqlite3.connect("file:%s?mode=ro" % path, uri=True, timeout=5)
    db.row_factory = sqlite3.Row
    now = int(time.time() * 1000)
    terminal = ("completed", "cancelled", "expired", "failed")
    qmarks = ",".join("?" * len(terminal))
    row = db.execute(
        "SELECT COUNT(*) AS n FROM tickets t WHERE t.state='queued' "
        "AND t.deadline_ms > ? AND (t.next_attempt_at_ms=0 OR t.next_attempt_at_ms<=?) "
        "AND NOT EXISTS (SELECT 1 FROM ticket_deps d JOIN tickets dep ON dep.ticket_id=d.depends_on "
        "WHERE d.ticket_id=t.ticket_id AND dep.state NOT IN (%s))" % qmarks,
        (now, now) + terminal,
    ).fetchone()
    n = int(row["n"])
    print("BACKUP %d %d" % (n, min_backup))
    meta = dict(db.execute("SELECT key,value FROM meta").fetchall())
    pending = int(meta.get("refill_pending", "0") or 0)
    req = int(meta.get("refill_requested_at_ms", "0") or 0)
    last = int(meta.get("last_refill_at_ms", "0") or 0)
    if pending and req and now - req > refill_limit:
        print("REFILL_STUCK pending=1 age_ms=%d limit_ms=%d" % (now - req, refill_limit))
    elif req > 0 and last >= req:
        latency = last - req
        print("REFILL_LATENCY %d %d" % (latency, refill_limit))
    else:
        print("REFILL_NOEVIDENCE pending=%d requested_ms=%d last_ms=%d" % (pending, req, last))
except Exception as exc:
    print("ERROR %s" % exc)
PY
)"
  printf '%s\n' "$QOUT" | while IFS= read -r line; do printf '        %s\n' "$line"; done
  case "$QOUT" in
    *"MISSING "*) record UNKNOWN keeper_backup_tickets "queue DB not provisioned"; record UNKNOWN refill_within_1min "queue DB not provisioned";;
    *"ERROR "*) record FAIL keeper_backup_tickets "queue DB unreadable"; record FAIL refill_within_1min "queue DB unreadable";;
    *)
      BACKUP_LINE="$(printf '%s\n' "$QOUT" | awk '$1=="BACKUP"{print; exit}')"
      HAVE="${BACKUP_LINE#BACKUP }"; HAVE="${HAVE%% *}"
      if [ -n "$HAVE" ] && [ "$HAVE" -ge "$MIN_BACKUP" ]; then
        record PASS keeper_backup_tickets "ready standby tickets=$HAVE (>= $MIN_BACKUP)"
      else
        record FAIL keeper_backup_tickets "ready standby tickets=${HAVE:-unknown} (want >= $MIN_BACKUP)"
      fi
      REFILL_LINE="$(printf '%s\n' "$QOUT" | awk '$1 ~ /^REFILL_/{print; exit}')"
      case "$REFILL_LINE" in
        "REFILL_LATENCY "*) LAT="${REFILL_LINE#REFILL_LATENCY }"; LAT="${LAT%% *}"
          if [ "$LAT" -le "$REFILL_LIMIT_MS" ]; then
            record PASS refill_within_1min "latest refill latency=${LAT}ms (<= $REFILL_LIMIT_MS)"
          else
            record FAIL refill_within_1min "latest refill latency=${LAT}ms (> $REFILL_LIMIT_MS)"
          fi;;
        "REFILL_STUCK "*) record FAIL refill_within_1min "${REFILL_LINE#REFILL_STUCK }";;
        *) record UNKNOWN refill_within_1min "no refill evidence yet (${REFILL_LINE#REFILL_NOEVIDENCE })";;
      esac;;
  esac
fi

if [ -n "$LEDGER" ]; then
  LOUT="$(python3 - "$LEDGER" <<'PY' 2>&1
import json, os, sys
path = sys.argv[1]
if not os.path.exists(path):
    print("MISSING dispatch ledger not provisioned: " + path)
    sys.exit(0)
terminal = {"receipt", "settled", "abandoned", "unknown"}
open_started = {}
accepted_ext = {}
viol = []
lines = 0
for p in (path + ".1", path):  # rotated file is older
    if not os.path.exists(p):
        continue
    with open(p, encoding="utf-8", errors="replace") as f:
        for ln, raw in enumerate(f, 1):
            try:
                e = json.loads(raw)
            except Exception:
                continue
            lines += 1
            did = (e.get("dispatch_id") or "").strip()
            if not did:
                continue
            kind = e.get("kind") or ""
            if kind == "started":
                if did in open_started:
                    viol.append("%s second started while seq=%s open (line %d)" % (did, open_started[did], ln))
                else:
                    open_started[did] = e.get("seq") or ln
            elif kind in terminal:
                open_started.pop(did, None)
            elif kind == "accepted":
                ext = (e.get("external_id") or "").strip()
                prev = accepted_ext.get(did)
                if prev and ext and prev != ext:
                    viol.append("%s accepted external_id changed %s -> %s (line %d)" % (did, prev, ext, ln))
                if ext:
                    accepted_ext[did] = ext
print("LEDGER lines=%d open_started=%d violations=%d" % (lines, len(open_started), len(viol)))
for v in viol[:20]:
    print("  " + v)
PY
)"
  printf '%s\n' "$LOUT" | while IFS= read -r line; do printf '        %s\n' "$line"; done
  case "$LOUT" in
    *"MISSING "*) record UNKNOWN double_dispatch_zero "dispatch ledger not provisioned";;
    *"violations=0"*) record PASS double_dispatch_zero "no duplicate started/accepted dispatch_id";;
    *) record FAIL double_dispatch_zero "duplicate dispatch evidence found";;
  esac
fi

printf '\nSUMMARY pass=%d fail=%d unknown=%d\n' "$PASS_N" "$FAIL_N" "$UNKNOWN_N"
if [ "$FAIL_N" -gt 0 ]; then printf 'DECISION: NO-GO (fail=%d unknown=%d)\n' "$FAIL_N" "$UNKNOWN_N"; exit 1; fi
if [ "$UNKNOWN_N" -gt 0 ]; then printf 'DECISION: NO-GO (fail=0 unknown=%d)\n' "$UNKNOWN_N"; exit 2; fi
printf 'DECISION: GO (pass=%d fail=0 unknown=0)\n' "$PASS_N"
exit 0
