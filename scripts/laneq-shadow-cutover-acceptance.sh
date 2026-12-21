#!/usr/bin/env bash
# Read-only shadow cutover acceptance gate for laneq (fail-first).
#
# Resolves the laneq-cutover review UNKNOWNs against the current checkout and
# fails closed until real shadow dual-run evidence exists. It never opens a
# queue read-write, creates a DB/service/config file, or starts serve/sink.
#
# Required runtime inputs (all explicit, isolated paths):
#   BRIDGE_LANE_QUEUE          shadow queue SQLite path
#   BRIDGE_DISPATCH_LEDGER     shadow dispatch ledger JSONL path
#   BRIDGE_LANE_SINK_LEDGER    shadow sink accounting JSONL path
# Optional:
#   LANEQ_CUTOVER_MIN_BACKUP          ready keeper standby tickets (default 6)
#   LANEQ_CUTOVER_REFILL_LIMIT_MS      refill latency budget (default 60000)
#   LANEQ_CUTOVER_MIN_SHADOW_RECORDS   successful shadow sink rows (default 1)
#
# Checks:
#   contract.serve_wiring             compose/systemd/entrypoint/Dockerfile wiring
#   contract.serve_fail_closed        shadow isolation + loopback + pre-DB check
#   contract.single_instance          serve <queue>.serve.lock + flock exit 2
#   contract.pause_rollback           persisted Pause/Resume + Engine pause recheck
#   contract.health_shutdown          /healthz shadow/paused contract + markers
#   contract.regression_tests         focused regression tests present
#   runtime.queue_isolation           queue path is explicit and non-production
#   runtime.keeper_backup_tickets     queued+unexpired+dep-ready tickets >= 6
#   runtime.pause_rolled_back         queue is not left paused
#   runtime.refill_within_1min        latest completion refill <= 60s, none stuck
#   runtime.double_dispatch_zero      execution-scoped duplicate detection
#   runtime.shadow_sink_evidence      sink ledger proves mode=shadow dispatch rows
#
# Exit: 0 GO (all PASS); 1 NO-GO (any FAIL); 2 NO-GO (no FAIL but UNKNOWN);
#       3 BLOCKED (Gate0: isolated /work checkout, lease/broker rewrite, disk).
set -u
export LC_ALL=C

PASS_N=0; FAIL_N=0; UNKNOWN_N=0
record() {
  local st="$1" id="$2"; shift 2
  printf '%-7s %-32s %s\n' "$st" "$id" "$*"
  case "$st" in
    PASS) PASS_N=$((PASS_N + 1)) ;;
    FAIL) FAIL_N=$((FAIL_N + 1)) ;;
    UNKNOWN) UNKNOWN_N=$((UNKNOWN_N + 1)) ;;
  esac
}
blocked() { printf 'BLOCKED: %s\n' "$*"; exit 3; }

# ---- Gate0: isolated checkout, positive lease, broker-backed remotes, disk ----
PWD_NOW="$PWD"
case "$PWD_NOW" in /work/*) ;; *) blocked "cwd is not under /work ($PWD_NOW)" ;; esac
ROOT="$(git -C "$PWD_NOW" rev-parse --show-toplevel 2>/dev/null || true)"
[ -n "$ROOT" ] || blocked "cwd is not inside a git worktree"
case "$ROOT" in /work/*) ;; *) blocked "git root is not under /work ($ROOT)" ;; esac
[ "$(git -C "$ROOT" rev-parse --is-inside-work-tree 2>/dev/null || true)" = "true" ] \
  || blocked "git worktree verification failed for $ROOT"
BASE_REPO=/work/bridge
[ -d "$BASE_REPO" ] || blocked "$BASE_REPO checkout is missing"
[ "$(git -C "$BASE_REPO" rev-parse --is-inside-work-tree 2>/dev/null || true)" = "true" ] \
  || blocked "$BASE_REPO is not a git worktree"
[ "$ROOT" != "$BASE_REPO" ] || blocked "refusing shared checkout $BASE_REPO; use an isolated /work/bridge-* clone"
[ -n "${BRIDGE_CRED_LEASE:-}" ] || blocked "BRIDGE_CRED_LEASE is not set (no positive credential lease)"
BASE_ORIGIN="$(git -C "$BASE_REPO" remote get-url origin 2>/dev/null || true)"
CUR_ORIGIN="$(git -C "$ROOT" remote get-url origin 2>/dev/null || true)"
REWRITES="$(git -C "$BASE_REPO" config --get-regexp '^url\..*\.insteadof$' 2>/dev/null || true)"
case "$BASE_ORIGIN" in *code.stickland.top*) ;; *) blocked "/work/bridge origin is not broker-backed (code.stickland.top)" ;; esac
case "$CUR_ORIGIN" in *code.stickland.top*) ;; *) blocked "checkout origin is not broker-backed (code.stickland.top)" ;; esac
printf '%s\n' "$REWRITES" | grep -Fq 'url.https://code.stickland.top/' \
  || blocked "insteadOf rewrite to code.stickland.top broker is missing"
printf '%s\n' "$REWRITES" | grep -Fq 'https://github.com/' \
  || blocked "insteadOf rewrite for GitHub is missing"
AVAIL_KB="$(df -Pk /work 2>/dev/null | awk 'NR==2{print $4}')"
case "${AVAIL_KB:-}" in ''|*[!0-9]*) blocked "cannot read free space for /work" ;; esac
[ "$AVAIL_KB" -ge $((20 * 1024 * 1024)) ] || blocked "free space below 20GiB ($AVAIL_KB KB)"
record PASS gate0 "host=$(hostname 2>/dev/null || true) root=$ROOT base=/work/bridge lease=set broker_host=code.stickland.top insteadof_github=yes avail_work_kb=$AVAIL_KB (>=20971520)"

# ---- Static contracts in the current checkout ----
has() { grep -Fq -- "$2" "$ROOT/$1" 2>/dev/null; }

if has deploy/docker/compose.control.yml 'profiles: ["laneq"]' \
   && has deploy/docker/compose.control.yml 'entrypoint-laneq-owner.sh' \
   && has deploy/docker/Dockerfile 'COPY deploy/docker/entrypoint-laneq-owner.sh /usr/local/bin/entrypoint-laneq-owner.sh' \
   && has deploy/docker/Dockerfile 'COPY deploy/docker/healthcheck-laneq.sh /usr/local/bin/healthcheck-laneq' \
   && has deploy/systemd/bridge-laneq-sink.service 'ExecStart=/usr/local/bin/bridge laneq sink -sink-listen 127.0.0.1:8791 -sink-mode shadow' \
   && has deploy/systemd/bridge-laneq-owner.service 'ExecStart=/usr/local/bin/bridge laneq serve' \
   && has deploy/systemd/bridge-laneq-owner.service '-dispatch-url http://127.0.0.1:8791/dispatch' \
   && has deploy/docker/entrypoint-laneq-owner.sh 'wait -n "$sink_pid" "$owner_pid"'; then
  record PASS contract.serve_wiring "compose profile laneq + entrypoint + Dockerfile + systemd shadow/loopback wiring present"
else
  record FAIL contract.serve_wiring "resident owner wiring incomplete"
fi

if has cmd/bridge/laneq.go 'ValidateShadowQueueIsolation(' \
   && has cmd/bridge/laneq.go 'ValidateShadowSinkIsolation(' \
   && has internal/lanequeue/shadow_isolation.go 'productionStatePath' \
   && has deploy/docker/entrypoint-laneq-owner.sh 'for iso_var in BRIDGE_LANE_QUEUE BRIDGE_DISPATCH_LEDGER BRIDGE_LANE_SINK_LEDGER' \
   && has deploy/docker/entrypoint-laneq-owner.sh 'validate_loopback_addr "BRIDGE_LANE_SINK_LISTEN"' \
   && has deploy/docker/entrypoint-laneq-owner.sh 'validate_loopback_addr "BRIDGE_LANE_HEALTH_LISTEN"' \
   && awk '/disp.Check\(\)/{a=NR} /store, err := lanequeue\.Open/{b=NR} END{exit !(a>0 && b>0 && a<b)}' "$ROOT/cmd/bridge/laneq.go"; then
  record PASS contract.serve_fail_closed "shadow guards + loopback-only + token-env + dispatcher Check before SQLite Open"
else
  record FAIL contract.serve_fail_closed "serve/entrypoint fail-closed contract incomplete"
fi

if has cmd/bridge/laneq.go 'store.Path() + ".serve.lock"' \
   && has cmd/bridge/laneq.go 'fslock.TryLock(lockFile, true)' \
   && has cmd/bridge/laneq.go '已有进程持有单实例锁' \
   && grep -A3 -F '已有进程持有单实例锁' "$ROOT/cmd/bridge/laneq.go" | grep -Fq 'os.Exit(2)'; then
  record PASS contract.single_instance "serve holds <queue>.serve.lock with flock and exits 2 on a second owner"
else
  record FAIL contract.single_instance "serve single-instance lock contract incomplete"
fi

if has internal/lanequeue/control.go 'func (s *Store) Pause(' \
   && has internal/lanequeue/control.go 'func (s *Store) Resume(' \
   && has internal/lanequeue/dispatcher.go 'pauseNow, err := e.Store.Paused(ctx)' \
   && has internal/lanequeue/dispatcher.go 'pause, err := e.Store.Paused(ctx)' \
   && has internal/lanequeue/control_test.go 'TestPauseBlocksDispatchAndResumeRollsBack' \
   && has internal/lanequeue/pause_rollback_test.go 'TestPauseLandingMidTickStopsNewDispatch'; then
  record PASS contract.pause_rollback "persisted Pause/Resume + tick-level and per-claim pause recheck + rollback tests"
else
  record FAIL contract.pause_rollback "pause/rollback contract incomplete"
fi

if has internal/laneqsink/sink.go '"paused"' \
   && has internal/laneqsink/sink.go 'Paused: s.cfg.Paused' \
   && has deploy/docker/healthcheck-laneq.sh 'serve.get("paused") is not False' \
   && has deploy/docker/healthcheck-laneq.sh 'sink.get("mode") != "shadow"' \
   && has cmd/bridge/laneq.go 'shutdown reason=shutdown' \
   && has deploy/docker/entrypoint-laneq-owner.sh 'shutdown reason=shutdown'; then
  record PASS contract.health_shutdown "sink/serve health exposed and parsed; owner/serve/sink emit shutdown markers"
else
  record FAIL contract.health_shutdown "health/shutdown observability contract incomplete"
fi

if has internal/lanequeue/shadow_isolation_test.go 'TestShadowQueueIsolationGuard' \
   && has internal/lanequeue/shadow_isolation_test.go 'TestShadowSinkIsolationGuard' \
   && has internal/laneqsink/health_test.go 'TestHealthExposesModeAndPaused' \
   && has internal/lanequeue/pause_rollback_test.go 'TestPauseLandingMidTickStopsNewDispatch' \
   && has deploy/test_laneq_deploy_owner.py 'class HealthcheckGuardTest'; then
  record PASS contract.regression_tests "isolation/health/pause/deploy regression tests present"
else
  record FAIL contract.regression_tests "focused regression tests missing"
fi

# ---- Runtime evidence (read-only; UNKNOWN until real shadow data is supplied) ----
QUEUE="${BRIDGE_LANE_QUEUE:-}"
LEDGER="${BRIDGE_DISPATCH_LEDGER:-}"
SINK_LEDGER="${BRIDGE_LANE_SINK_LEDGER:-}"
MIN_BACKUP="${LANEQ_CUTOVER_MIN_BACKUP:-6}"
REFILL_LIMIT_MS="${LANEQ_CUTOVER_REFILL_LIMIT_MS:-60000}"
MIN_SHADOW="${LANEQ_CUTOVER_MIN_SHADOW_RECORDS:-1}"
case "$MIN_BACKUP" in ''|*[!0-9]*) MIN_BACKUP=6 ;; esac
[ "$MIN_BACKUP" -ge 1 ] || MIN_BACKUP=6
case "$REFILL_LIMIT_MS" in ''|*[!0-9]*) REFILL_LIMIT_MS=60000 ;; esac
[ "$REFILL_LIMIT_MS" -ge 1 ] || REFILL_LIMIT_MS=60000
case "$MIN_SHADOW" in ''|*[!0-9]*) MIN_SHADOW=1 ;; esac
[ "$MIN_SHADOW" -ge 1 ] || MIN_SHADOW=1

if [ -n "$QUEUE" ]; then
  while IFS=$'\t' read -r st id detail; do
    [ -n "$st" ] && record "$st" "$id" "$detail"
  done < <(python3 - "$QUEUE" "$MIN_BACKUP" "$REFILL_LIMIT_MS" <<'PY' 2>&1
import os, sqlite3, sys, time, urllib.parse

path, min_backup, refill_limit = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
PROD_PREFIXES = (
    "/home/collin/.local/state/bridge",
    "/home/bridge/.local/state/bridge",
    "/root/.local/state/bridge",
    "/tmp/bridge-state",
)

def emit(status, check_id, detail):
    detail = " ".join(str(detail).replace("\t", " ").splitlines())
    print(f"{status}\t{check_id}\t{detail}")

def is_prod(p):
    real = os.path.realpath(os.path.abspath(p))
    for prefix in PROD_PREFIXES:
        if real == prefix or real.startswith(prefix + os.sep):
            return True
    return False

if is_prod(path):
    emit("FAIL", "runtime.queue_isolation", f"refusing production/shared queue path: {path}")
    emit("FAIL", "runtime.keeper_backup_tickets", "refused production/shared queue path")
    emit("FAIL", "runtime.pause_rolled_back", "refused production/shared queue path")
    emit("FAIL", "runtime.refill_within_1min", "refused production/shared queue path")
    sys.exit(0)
emit("PASS", "runtime.queue_isolation", f"isolated queue path={path}")

if not os.path.exists(path):
    emit("UNKNOWN", "runtime.keeper_backup_tickets", f"queue DB not provisioned: {path}")
    emit("UNKNOWN", "runtime.pause_rolled_back", f"queue DB not provisioned: {path}")
    emit("UNKNOWN", "runtime.refill_within_1min", f"queue DB not provisioned: {path}")
    sys.exit(0)

def fail_queue(msg):
    emit("FAIL", "runtime.keeper_backup_tickets", msg)
    emit("FAIL", "runtime.pause_rolled_back", msg)
    emit("FAIL", "runtime.refill_within_1min", msg)
    sys.exit(0)

try:
    uri = "file:" + urllib.parse.quote(os.path.abspath(path), safe="/") + "?mode=ro"
    db = sqlite3.connect(uri, uri=True, timeout=5)
    db.row_factory = sqlite3.Row
    now = int(time.time() * 1000)
    terminal = ("completed", "cancelled", "expired", "failed")
    marks = ",".join("?" * len(terminal))
    row = db.execute(
        "SELECT COUNT(*) AS n FROM tickets t WHERE t.state='queued' "
        "AND t.deadline_ms > ? AND (t.next_attempt_at_ms=0 OR t.next_attempt_at_ms<=?) "
        "AND NOT EXISTS (SELECT 1 FROM ticket_deps d JOIN tickets dep ON dep.ticket_id=d.depends_on "
        f"WHERE d.ticket_id=t.ticket_id AND dep.state NOT IN ({marks}))",
        (now, now) + terminal,
    ).fetchone()
    backup_n = int(row["n"])
    if backup_n >= min_backup:
        emit("PASS", "runtime.keeper_backup_tickets", f"ready standby tickets={backup_n} want>={min_backup}")
    else:
        emit("FAIL", "runtime.keeper_backup_tickets", f"ready standby tickets={backup_n} want>={min_backup}")

    meta = {str(r["key"]): str(r["value"]) for r in db.execute("SELECT key,value FROM meta")}
    paused = (meta.get("queue_paused", "0") or "0").strip() == "1"
    if paused:
        emit("FAIL", "runtime.pause_rolled_back", f"queue is paused reason={meta.get('pause_reason', '')!r}; resume rollback first")
    else:
        emit("PASS", "runtime.pause_rolled_back", "queue_paused=0")

    def as_int(key, default=0):
        raw = (meta.get(key, "") or "").strip()
        if raw == "":
            return default
        try:
            return int(raw)
        except ValueError:
            raise ValueError(f"meta {key} is not an integer: {raw!r}")

    pending = as_int("refill_pending", 0)
    requested = as_int("refill_requested_at_ms", 0)
    last = as_int("last_refill_at_ms", 0)
    if pending == 1:
        if requested <= 0:
            emit("UNKNOWN", "runtime.refill_within_1min", "refill_pending=1 but refill_requested_at_ms is missing")
        elif now - requested > refill_limit:
            emit("FAIL", "runtime.refill_within_1min", f"refill pending stuck age_ms={now - requested} limit_ms={refill_limit}")
        else:
            emit("UNKNOWN", "runtime.refill_within_1min", f"refill pending in progress age_ms={now - requested} limit_ms={refill_limit}")
    elif requested > 0 and last >= requested:
        latency = last - requested
        if latency > refill_limit:
            emit("FAIL", "runtime.refill_within_1min", f"latest refill latency_ms={latency} limit_ms={refill_limit}")
        else:
            emit("PASS", "runtime.refill_within_1min", f"latest refill latency_ms={latency} limit_ms={refill_limit} last_refill_age_ms={now - last}")
    elif requested == 0 and last == 0:
        emit("UNKNOWN", "runtime.refill_within_1min", "no completion-triggered refill evidence in queue meta")
    else:
        emit("FAIL", "runtime.refill_within_1min", f"inconsistent refill meta pending={pending} requested_at_ms={requested} last_refill_at_ms={last}")
except Exception as exc:
    fail_queue(f"queue DB error: {exc}")
PY
  )
else
  record UNKNOWN runtime.queue_isolation "BRIDGE_LANE_QUEUE is not set"
  record UNKNOWN runtime.keeper_backup_tickets "BRIDGE_LANE_QUEUE is not set"
  record UNKNOWN runtime.pause_rolled_back "BRIDGE_LANE_QUEUE is not set"
  record UNKNOWN runtime.refill_within_1min "BRIDGE_LANE_QUEUE is not set"
fi

if [ -n "$LEDGER" ]; then
  while IFS=$'\t' read -r st id detail; do
    [ -n "$st" ] && record "$st" "$id" "$detail"
  done < <(python3 - "$LEDGER" <<'PY' 2>&1
import json, os, sys

path = sys.argv[1]
PROD_PREFIXES = (
    "/home/collin/.local/state/bridge",
    "/home/bridge/.local/state/bridge",
    "/root/.local/state/bridge",
    "/tmp/bridge-state",
)

def emit(status, check_id, detail):
    detail = " ".join(str(detail).replace("\t", " ").splitlines())
    print(f"{status}\t{check_id}\t{detail}")

def is_prod(p):
    real = os.path.realpath(os.path.abspath(p))
    for prefix in PROD_PREFIXES:
        if real == prefix or real.startswith(prefix + os.sep):
            return True
    return False

if is_prod(path):
    emit("FAIL", "runtime.double_dispatch_zero", f"refusing production/shared dispatch ledger: {path}")
    sys.exit(0)
emit("PASS", "runtime.ledger_isolation", f"isolated dispatch ledger path={path}")

files = [p for p in (path + ".1", path) if os.path.exists(p)]
if not files:
    emit("UNKNOWN", "runtime.double_dispatch_zero", f"dispatch ledger not provisioned: {path}")
    sys.exit(0)

lines = 0
malformed = 0
open_state = {}
violations = []
for p in files:
    with open(p, encoding="utf-8", errors="replace") as f:
        for ln, raw in enumerate(f, 1):
            raw = raw.strip()
            if not raw:
                continue
            lines += 1
            try:
                e = json.loads(raw)
                if not isinstance(e, dict):
                    raise ValueError("event is not an object")
            except Exception:
                malformed += 1
                continue
            did = str(e.get("dispatch_id") or "").strip()
            if not did:
                continue
            kind = str(e.get("kind") or "")
            if kind == "started":
                if did in open_state:
                    violations.append(f"{did} second started while seq={open_state[did]['seq']} open (line {ln})")
                else:
                    open_state[did] = {"seq": e.get("seq") or ln, "accepted_ext": ""}
            elif kind == "accepted":
                if did in open_state:
                    ext = str(e.get("external_id") or "").strip()
                    prev = open_state[did]["accepted_ext"]
                    if prev and ext and prev != ext:
                        violations.append(f"{did} accepted external_id changed {prev} -> {ext} (line {ln})")
                    elif ext:
                        open_state[did]["accepted_ext"] = ext
            elif kind in ("receipt", "abandoned", "settled"):
                open_state.pop(did, None)

if lines == 0:
    emit("UNKNOWN", "runtime.double_dispatch_zero", "dispatch ledger has no events")
elif malformed > 0 or violations:
    sample = "; ".join(violations[:5])
    emit("FAIL", "runtime.double_dispatch_zero", f"lines={lines} malformed={malformed} violations={len(violations)} open_started={len(open_state)} {sample}".strip())
else:
    emit("PASS", "runtime.double_dispatch_zero", f"lines={lines} malformed=0 violations=0 open_started={len(open_state)}")
PY
  )
else
  record UNKNOWN runtime.double_dispatch_zero "BRIDGE_DISPATCH_LEDGER is not set"
fi

if [ -n "$SINK_LEDGER" ]; then
  while IFS=$'\t' read -r st id detail; do
    [ -n "$st" ] && record "$st" "$id" "$detail"
  done < <(python3 - "$SINK_LEDGER" "$MIN_SHADOW" <<'PY' 2>&1
import json, os, sys

path, min_shadow = sys.argv[1], int(sys.argv[2])
PROD_PREFIXES = (
    "/home/collin/.local/state/bridge",
    "/home/bridge/.local/state/bridge",
    "/root/.local/state/bridge",
    "/tmp/bridge-state",
)

def emit(status, check_id, detail):
    detail = " ".join(str(detail).replace("\t", " ").splitlines())
    print(f"{status}\t{check_id}\t{detail}")

def is_prod(p):
    real = os.path.realpath(os.path.abspath(p))
    for prefix in PROD_PREFIXES:
        if real == prefix or real.startswith(prefix + os.sep):
            return True
    return False

if is_prod(path):
    emit("FAIL", "runtime.shadow_sink_evidence", f"refusing production/shared sink ledger: {path}")
    sys.exit(0)
emit("PASS", "runtime.sink_isolation", f"isolated sink ledger path={path}")

if not os.path.exists(path):
    emit("UNKNOWN", "runtime.shadow_sink_evidence", f"sink ledger not provisioned: {path}")
    sys.exit(0)

records = 0
malformed = 0
non_shadow = 0
shadow_ok = 0
with open(path, encoding="utf-8", errors="replace") as f:
    for raw in f:
        raw = raw.strip()
        if not raw:
            continue
        records += 1
        try:
            rec = json.loads(raw)
            if not isinstance(rec, dict):
                raise ValueError("record is not an object")
        except Exception:
            malformed += 1
            continue
        if str(rec.get("mode") or "") != "shadow":
            non_shadow += 1
        if (str(rec.get("mode") or "") == "shadow"
                and str(rec.get("outcome") or "") == "shadow"
                and rec.get("http_status") == 200):
            shadow_ok += 1

if malformed > 0 or non_shadow > 0:
    emit("FAIL", "runtime.shadow_sink_evidence", f"records={records} malformed={malformed} non_shadow={non_shadow} shadow_ok={shadow_ok}")
elif shadow_ok == 0:
    emit("UNKNOWN", "runtime.shadow_sink_evidence", f"records={records} shadow_ok=0 want>={min_shadow}")
elif shadow_ok < min_shadow:
    emit("FAIL", "runtime.shadow_sink_evidence", f"records={records} shadow_ok={shadow_ok} want>={min_shadow}")
else:
    emit("PASS", "runtime.shadow_sink_evidence", f"records={records} shadow_ok={shadow_ok} want>={min_shadow} non_shadow=0 malformed=0")
PY
  )
else
  record UNKNOWN runtime.shadow_sink_evidence "BRIDGE_LANE_SINK_LEDGER is not set"
fi

printf '\nSUMMARY pass=%d fail=%d unknown=%d\n' "$PASS_N" "$FAIL_N" "$UNKNOWN_N"
if [ "$FAIL_N" -gt 0 ]; then
  printf 'DECISION: NO-GO (fail=%d unknown=%d)\n' "$FAIL_N" "$UNKNOWN_N"
  exit 1
fi
if [ "$UNKNOWN_N" -gt 0 ]; then
  printf 'DECISION: NO-GO (fail=0 unknown=%d)\n' "$UNKNOWN_N"
  exit 2
fi
printf 'DECISION: GO (pass=%d fail=0 unknown=0)\n' "$PASS_N"
exit 0
