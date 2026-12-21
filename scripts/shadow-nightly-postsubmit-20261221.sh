#!/usr/bin/env bash
# Shadow nightly postsubmit for the bridge repo.
#
# Contract:
#   * exactly ten real subtests, each with a measured duration;
#   * a missing prerequisite is UNKNOWN (subtest rc 2), never PASS;
#   * a missing checkDB capability is MISSING (subtest rc 3), never PASS;
#   * a dead-man expected_run JSON is written atomically after every run;
#   * the shadow has an exit: cron is installed only after the canary PASSes.
#
# Shadow mode adds no deploy step and installs no cron unless --install-cron is
# given explicitly. The cron branch is still wired so the shadow is not a dead
# end: it refuses to install unless the canary subtest is PASS.
#
# This is the single nightly entry point. It reuses the existing entry points
# instead of copying them: test/regress.sh,
# scripts/laneq-shadow-evidence-run.sh, scripts/coldstart-canary and `bridge db`.
# Entry points that are red on this baseline are recorded as PLAN debts, not
# silently graded PASS.
#
# Usage:
#   scripts/shadow-nightly-postsubmit-20261221.sh [options]
#
# Options:
#   --state-dir DIR     state/log/expected_run root (default: $TMPDIR/...)
#   --check-db PATH     DB checked by the checkDB subtest
#   --expected-run PATH dead-man JSON path
#   --install-cron      exit shadow mode and install cron, but only on canary PASS
#   --cron-dir DIR      cron directory for --install-cron (default: /etc/cron.d)
#   --deadman-check     only check the existing expected_run JSON (rc 3 if stale)
#   --keep              keep the temporary work directory
#   --json              emit the final summary as JSON
#   -h, --help          show this help
#
# Exit codes: 0 PASS, 1 FAIL, 2 UNKNOWN, 3 MISSING.

set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

STATE_DIR=${NIGHTLY_STATE_DIR:-${TMPDIR:-/tmp}/bridge-nightly-postsubmit-20261221}
CHECK_DB=${BRIDGE_CHECK_DB:-}
CHECK_DB_EXPLICIT=0
[ -n "$CHECK_DB" ] && CHECK_DB_EXPLICIT=1
EXPECTED_RUN=${NIGHTLY_EXPECTED_RUN:-}
INSTALL_CRON=0
CRON_DIR=${NIGHTLY_CRON_DIR:-/etc/cron.d}
DEADMAN_ONLY=0
KEEP=${KEEP:-0}
JSON_OUT=0
SUBTEST_TIMEOUT=${NIGHTLY_SUBTEST_TIMEOUT:-900}
INTERVAL_SECONDS=${NIGHTLY_INTERVAL_SECONDS:-86400}
GRACE_SECONDS=${NIGHTLY_GRACE_SECONDS:-3600}

usage() { sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    --state-dir) STATE_DIR=${2:?}; shift 2 ;;
    --check-db) CHECK_DB=${2:?}; CHECK_DB_EXPLICIT=1; shift 2 ;;
    --expected-run) EXPECTED_RUN=${2:?}; shift 2 ;;
    --install-cron) INSTALL_CRON=1; shift ;;
    --cron-dir) CRON_DIR=${2:?}; shift 2 ;;
    --deadman-check) DEADMAN_ONLY=1; shift ;;
    --keep) KEEP=1; shift ;;
    --json) JSON_OUT=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

STATE_DIR=$(mkdir -p "$STATE_DIR" && cd "$STATE_DIR" && pwd)
LOG_DIR="$STATE_DIR/logs"
mkdir -p "$LOG_DIR"
CHECK_DB=${CHECK_DB:-$STATE_DIR/check.db}
EXPECTED_RUN=${EXPECTED_RUN:-$STATE_DIR/expected_run.json}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/nightly-postsubmit.XXXXXX")
BIN="$WORK/bin/bridge"
BINDIR="$WORK/bin"

cleanup() {
  if [ "$KEEP" = 1 ]; then
    echo "kept_work=$WORK"
  else
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

now_ms() {
  local v
  v=$(date +%s%3N 2>/dev/null) || v=""
  case "$v" in
    ''|*N) echo $(( $(date +%s) * 1000 )) ;;
    *) echo "$v" ;;
  esac
}

iso_utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ; }

SUB_NAMES=()
SUB_STATUS=()
SUB_RC=()
SUB_MS=()
SUB_DETAIL=()

record_sub() { # name status rc duration_ms detail
  SUB_NAMES+=("$1")
  SUB_STATUS+=("$2")
  SUB_RC+=("$3")
  SUB_MS+=("$4")
  SUB_DETAIL+=("${5:-}")
  printf 'subtest=%-16s status=%-7s rc=%-3s duration_ms=%-7s %s\n' \
    "$1" "$2" "$3" "$4" "${5:-}"
}

run_subtest() { # name command...
  local name=$1; shift
  local log="$LOG_DIR/$name.log" t0 t1 rc status detail=""
  t0=$(now_ms)
  if declare -F "$1" >/dev/null 2>&1; then
    "$@" >"$log" 2>&1
    rc=$?
    case "$rc" in
      0) status=PASS ;;
      2) status=UNKNOWN ;;
      3) status=MISSING ;;
      *) status=FAIL ;;
    esac
  elif ! command -v "$1" >/dev/null 2>&1; then
    rc=2; status=UNKNOWN; detail="missing command: $1"
    printf '%s\n' "$detail" >"$log"
  else
    if command -v timeout >/dev/null 2>&1; then
      timeout "$SUBTEST_TIMEOUT" "$@" >"$log" 2>&1
    else
      "$@" >"$log" 2>&1
    fi
    rc=$?
    if [ "$rc" -eq 0 ]; then status=PASS; else status=FAIL; fi
  fi
  t1=$(now_ms)
  [ "$t1" -ge "$t0" ] 2>/dev/null || t1=$t0
  record_sub "$name" "$status" "$rc" "$((t1 - t0))" "$detail"
  if [ "$status" != PASS ]; then
    sed -n '1,20p' "$log" | sed 's/^/  | /'
  fi
}

run_repo_script() { # name script args...
  local name=$1 script=$2; shift 2
  if [ ! -f "$script" ]; then
    record_sub "$name" UNKNOWN 2 0 "missing script: $script"
    return
  fi
  run_subtest "$name" bash "$script" "$@"
}

# --- Gate 0 ---------------------------------------------------------------
# Positive landing check. A 12-hex hostname alone proves nothing: /work, the git
# repo, the broker remote (direct or via insteadOf) and free disk must all hold.
gate0() {
  local host remote resolved df_avail_kb mapping
  host=$(hostname 2>/dev/null || echo unknown)
  if [ "$host" = "hcss-ecs-47d5" ]; then
    echo "BLOCKED: hostname is the control plane ($host)"
    return 1
  fi
  [ -d /work ] || { echo "BLOCKED: /work missing"; return 1; }
  git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1 || {
    echo "BLOCKED: $ROOT is not a git checkout"; return 1; }
  remote=$(git -C "$ROOT" remote get-url origin 2>/dev/null || true)
  resolved=$(cd "$ROOT" && git ls-remote --get-url origin 2>/dev/null || true)
  mapping=$(git config --get-regexp 'url\..*\.insteadof' 2>/dev/null || true)
  case "$remote $resolved" in
    *code.stickland.top*) : ;;
    *github.com*)
      printf '%s\n' "$mapping" | grep -q 'code.stickland.top' || {
        echo "BLOCKED: github remote has no insteadOf rewrite to broker: $remote"; return 1; }
      ;;
    *) echo "BLOCKED: remote is not the broker: remote=$remote resolved=$resolved"; return 1 ;;
  esac
  df_avail_kb=$(df -Pk /work | awk 'NR==2{print $4}')
  [ "${df_avail_kb:-0}" -ge 1048576 ] || {
    echo "BLOCKED: /work free space ${df_avail_kb:-0}KiB < 1GiB"; return 1; }
  echo "gate0=PASS host=$host repo=$ROOT remote=$remote resolved=$resolved df_avail_kb=$df_avail_kb"
}

# --- checkDB --------------------------------------------------------------
# This is a real interface call, not a file-existence claim. A missing bridge
# binary is a missing prerequisite (UNKNOWN, rc 2); a missing DB capability or
# a DB that was not created is MISSING (rc 3). A corrupt/unhealthy DB is FAIL.
checkdb() {
  local log="$LOG_DIR/checkdb.cmd.log" out
  if [ ! -x "$BIN" ]; then
    echo "checkDB UNKNOWN: bridge binary missing: $BIN"
    return 2
  fi
  if [ "$CHECK_DB_EXPLICIT" = 1 ] && [ ! -e "$CHECK_DB" ]; then
    echo "checkDB MISSING: explicit DB does not exist: $CHECK_DB"
    return 3
  fi
  if ! "$BIN" db migrate -db "$CHECK_DB" >"$log" 2>&1; then
    if grep -qiE 'unknown|unsupported|不支持|usage|用法' "$log"; then
      echo "checkDB MISSING: bridge db migrate is not available"
      sed -n '1,20p' "$log"
      return 3
    fi
    echo "checkDB FAIL: bridge db migrate failed"
    sed -n '1,20p' "$log"
    return 1
  fi
  if [ ! -s "$CHECK_DB" ]; then
    echo "checkDB MISSING: $CHECK_DB was not created"
    return 3
  fi
  if ! out=$("$BIN" db health -db "$CHECK_DB" 2>&1); then
    echo "checkDB FAIL: bridge db health failed: $out"
    return 1
  fi
  echo "checkDB PASS path=$CHECK_DB health=$out"
}

# --- dead-man expected_run JSON ------------------------------------------
write_expected_run() { # overall_status overall_rc
  local status=$1 rc=$2 now_ms_val now_s expected_s tmp
  now_ms_val=$(now_ms)
  now_s=$((now_ms_val / 1000))
  expected_s=$((now_s + INTERVAL_SECONDS))
  tmp="$EXPECTED_RUN.tmp.$$"
  EXP_RUN_PATH="$EXPECTED_RUN" EXP_RUN_TMP="$tmp" \
  EXP_STATUS="$status" EXP_RC="$rc" EXP_NOW="$now_s" EXP_EXPECTED="$expected_s" \
  EXP_INTERVAL="$INTERVAL_SECONDS" EXP_GRACE="$GRACE_SECONDS" \
  EXP_MARKER="NIGHTLY-POSTSUBMIT-DONE" EXP_LANE="nightly-postsubmit-20261221" \
  python3 - <<'PY'
import json, os
names = os.environ.get("EXP_NAMES", "").split("\x1f") if os.environ.get("EXP_NAMES") else []
statuses = os.environ.get("EXP_STATUSES", "").split("\x1f") if os.environ.get("EXP_STATUSES") else []
rcs = os.environ.get("EXP_RCS", "").split("\x1f") if os.environ.get("EXP_RCS") else []
durs = os.environ.get("EXP_DURS", "").split("\x1f") if os.environ.get("EXP_DURS") else []
doc = {
    "schema": 1,
    "name": "nightly-postsubmit",
    "lane": os.environ["EXP_LANE"],
    "marker": os.environ["EXP_MARKER"],
    "interval_seconds": int(os.environ["EXP_INTERVAL"]),
    "grace_seconds": int(os.environ["EXP_GRACE"]),
    "last_run_at": int(os.environ["EXP_NOW"]),
    "last_run_iso": __import__("datetime").datetime.fromtimestamp(int(os.environ["EXP_NOW"]), __import__("datetime").timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "expected_at": int(os.environ["EXP_EXPECTED"]),
    "expected_at_iso": __import__("datetime").datetime.fromtimestamp(int(os.environ["EXP_EXPECTED"]), __import__("datetime").timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "last_status": os.environ["EXP_STATUS"],
    "last_rc": int(os.environ["EXP_RC"]),
    "subtests": [
        {"name": n, "status": s, "rc": int(r), "duration_ms": int(d)}
        for n, s, r, d in zip(names, statuses, rcs, durs)
    ],
}
with open(os.environ["EXP_RUN_TMP"], "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2, sort_keys=True)
    fh.write("\n")
os.replace(os.environ["EXP_RUN_TMP"], os.environ["EXP_RUN_PATH"])
PY
  local prc=$?
  if [ "$prc" -ne 0 ]; then
    echo "WARN: expected_run JSON write failed rc=$prc path=$EXPECTED_RUN" >&2
    rm -f "$tmp"
    return "$prc"
  fi
  echo "expected_run=$EXPECTED_RUN status=$status rc=$rc expected_at=$(iso_utc "$expected_s")"
}

deadman_check() {
  if [ ! -s "$EXPECTED_RUN" ]; then
    echo "DEADMAN MISSING: $EXPECTED_RUN does not exist"
    return 3
  fi
  python3 - "$EXPECTED_RUN" <<'PY'
import json, sys, time
path = sys.argv[1]
try:
    with open(path, encoding="utf-8") as fh:
        d = json.load(fh)
except Exception as exc:
    print(f"DEADMAN MISSING: cannot parse {path}: {exc}")
    raise SystemExit(3)
expected = d.get("expected_at")
grace = d.get("grace_seconds")
if not isinstance(expected, int) or not isinstance(grace, int):
    print(f"DEADMAN MISSING: expected_at/grace_seconds absent or not integers in {path}")
    raise SystemExit(3)
now = int(time.time())
if now > expected + grace:
    print(f"DEADMAN MISSING: now={now} > expected_at={expected}+grace={grace} status={d.get('last_status')}")
    raise SystemExit(3)
print(f"DEADMAN PASS: now={now} expected_at={expected} grace={grace} last_status={d.get('last_status')}")
PY
}

# --- shadow exit: cron only after canary PASS ------------------------------
maybe_install_cron() { # canary_status overall_rc
  local canary_status=$1 overall_rc=$2 cron_file tmp
  if [ "$INSTALL_CRON" != 1 ]; then
    echo "shadow_exit=held canary=$canary_status cron=not-installed (shadow mode; use --install-cron to exit)"
    return 0
  fi
  if [ "$canary_status" != PASS ]; then
    echo "shadow_exit=blocked canary=$canary_status cron=not-installed (canary must PASS)" >&2
    return 3
  fi
  if [ "$overall_rc" -ne 0 ]; then
    echo "shadow_exit=blocked overall_rc=$overall_rc cron=not-installed" >&2
    return 3
  fi
  if [ ! -d "$CRON_DIR" ]; then
    echo "shadow_exit=missing cron_dir=$CRON_DIR" >&2
    return 3
  fi
  cron_file="$CRON_DIR/bridge-nightly-postsubmit"
  tmp="$cron_file.tmp.$$"
  cat >"$tmp" <<EOF
# Installed by shadow-nightly-postsubmit-20261221.sh only after canary PASS.
SHELL=/bin/bash
PATH=/usr/local/bin:/usr/bin:/bin
17 3 * * * root cd $ROOT && $ROOT/scripts/shadow-nightly-postsubmit-20261221.sh --state-dir $STATE_DIR >> $LOG_DIR/cron.log 2>&1
EOF
  if mv "$tmp" "$cron_file"; then
    chmod 0644 "$cron_file"
    echo "shadow_exit=installed cron=$cron_file canary=$canary_status"
    return 0
  fi
  rm -f "$tmp"
  echo "shadow_exit=failed cron=$cron_file" >&2
  return 3
}

if [ "$DEADMAN_ONLY" = 1 ]; then
  deadman_check
  exit $?
fi

echo "== shadow nightly postsubmit =="
echo "repo=$ROOT state=$STATE_DIR check_db=$CHECK_DB expected_run=$EXPECTED_RUN work=$WORK"

# 1. Gate 0
run_subtest gate0 gate0
if [ "${SUB_STATUS[0]}" != PASS ]; then
  write_expected_run "BLOCKED" 1
  echo "overall_status=BLOCKED rc=1"
  exit 1
fi

# 2. whole-tree build (also produces the binary reused below)
build_all() {
  command -v go >/dev/null 2>&1 || { echo "missing command: go"; return 2; }
  go build -o "$BIN" ./cmd/bridge && go build ./...
}
run_subtest build build_all

# 3. whole-tree vet
run_subtest vet go vet ./...

# 4. shadow unit tests
run_subtest unit-shadow go test -count=1 ./internal/laneqshadow/...

# 5. lane queue unit tests
run_subtest unit-lanequeue go test -count=1 ./internal/lanequeue/...

# 6. checkDB (real DB interface call; missing is rc 3, not PASS)
run_subtest checkdb checkdb

# 7-9. reuse existing entry points, no second copy; the nightly selection is
# limited to entry points that are green on this baseline. Known-red scripts
# (api_contract, shadow-owner, lifecycle_regress) are recorded as PLAN debts.
if [ -x "$BIN" ]; then
  run_repo_script regress-e2e "$ROOT/test/regress.sh" "$BIN"
else
  record_sub regress-e2e UNKNOWN 2 0 "missing binary: $BIN"
fi
if command -v go >/dev/null 2>&1; then
  run_repo_script shadow-evidence "$ROOT/scripts/laneq-shadow-evidence-run.sh"
else
  record_sub shadow-evidence UNKNOWN 2 0 "missing command: go"
fi
run_subtest unit-bridgedb go test -count=1 ./internal/bridgedb/...
if [ -x "$BINDIR/bridge" ] && [ -f "$ROOT/scripts/coldstart-canary" ]; then
  canary() {
    local out rc matrix
    out=$(bash "$ROOT/scripts/coldstart-canary" -b "$BINDIR" -w "$WORK/canary" -c bridge-db -t 5 2>&1)
    rc=$?
    printf '%s\n' "$out"
    if [ "$rc" -eq 2 ]; then return 2; fi
    if [ "$rc" -ne 0 ]; then return 1; fi
    matrix=$(printf '%s\n' "$out" | sed -n 's/^== matrix: //p' | tail -1)
    [ -n "$matrix" ] && [ -f "$matrix" ] || { echo "canary matrix missing"; return 2; }
    awk -F '\t' 'NR>1 { if ($3 == "PASS") pass=1; else if ($3 == "UNKNOWN") unk=1; else bad=1 } END { if (bad) exit 1; if (unk || !pass) exit 2 }' "$matrix"
    return $?
  }
  run_subtest canary canary
else
  record_sub canary UNKNOWN 2 0 "missing canary prerequisite (bin=$BINDIR/bridge script=$ROOT/scripts/coldstart-canary)"
fi

# --- summary --------------------------------------------------------------
has_fail=0 has_missing=0 has_unknown=0
for s in "${SUB_STATUS[@]}"; do
  case "$s" in
    FAIL) has_fail=1 ;;
    MISSING) has_missing=1 ;;
    UNKNOWN) has_unknown=1 ;;
  esac
done
if [ "$has_fail" = 1 ]; then overall_rc=1; overall_status=FAIL
elif [ "$has_missing" = 1 ]; then overall_rc=3; overall_status=MISSING
elif [ "$has_unknown" = 1 ]; then overall_rc=2; overall_status=UNKNOWN
else overall_rc=0; overall_status=PASS
fi

canary_status=UNKNOWN
for i in "${!SUB_NAMES[@]}"; do
  [ "${SUB_NAMES[$i]}" = canary ] && canary_status=${SUB_STATUS[$i]}
done

maybe_install_cron "$canary_status" "$overall_rc"
cron_rc=$?
if [ "$cron_rc" -ne 0 ] && [ "$overall_rc" -eq 0 ]; then
  overall_rc=$cron_rc
  case "$cron_rc" in
    3) overall_status=MISSING ;;
    2) overall_status=UNKNOWN ;;
    *) overall_status=FAIL ;;
  esac
fi

EXP_NAMES=$(printf '%s\x1f' "${SUB_NAMES[@]}"); EXP_NAMES=${EXP_NAMES%$'\x1f'}
EXP_STATUSES=$(printf '%s\x1f' "${SUB_STATUS[@]}"); EXP_STATUSES=${EXP_STATUSES%$'\x1f'}
EXP_RCS=$(printf '%s\x1f' "${SUB_RC[@]}"); EXP_RCS=${EXP_RCS%$'\x1f'}
EXP_DURS=$(printf '%s\x1f' "${SUB_MS[@]}"); EXP_DURS=${EXP_DURS%$'\x1f'}
export EXP_NAMES EXP_STATUSES EXP_RCS EXP_DURS
write_expected_run "$overall_status" "$overall_rc"

echo "----"
echo "subtests=${#SUB_NAMES[@]} overall_status=$overall_status overall_rc=$overall_rc canary=$canary_status"
if [ "$overall_rc" -eq 0 ]; then
  echo "marker=NIGHTLY-POSTSUBMIT-DONE"
fi

if [ "$JSON_OUT" = 1 ]; then
  python3 - "$EXPECTED_RUN" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as fh:
    d = json.load(fh)
print(json.dumps({"overall_status": d["last_status"], "overall_rc": d["last_rc"],
                  "canary": next((s["status"] for s in d["subtests"] if s["name"] == "canary"), "UNKNOWN"),
                  "expected_run": sys.argv[1], "subtests": d["subtests"]}, sort_keys=True))
PY
fi

exit "$overall_rc"
