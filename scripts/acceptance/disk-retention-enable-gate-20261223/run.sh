#!/usr/bin/env bash
# Fail-first acceptance for enabling control-plane disk retention.
#
# Scope: enable-gate evidence only. It drives the real CLIs on disposable
# trees and records read-only production probes with their exit codes. It
# never writes to the production lane-inbox, heartbeat, state or backup roots.
#
# Exit: 0 = every case passed; 1 = at least one case failed; 3 = Gate0 failed.
set -u

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
cd "$ROOT" || exit 2
TMP=$(mktemp -d "${TMPDIR:-/tmp}/disk-retention-enable-gate.XXXXXX")
trap 'rm -rf "$TMP"' EXIT

PY=python3
DISK_RET="$ROOT/deploy/disk-retention.py"
POLICY="$ROOT/deploy/disk-retention-policy.json"
BACKUPS="$ROOT/deploy/session-backups-retention.py"
TRUE_LINE="$ROOT/scripts/acceptance/disk-retention-enable-gate-20261223/check_true_line.py"
TEL_SMOKE="$ROOT/scripts/acceptance/disk-retention-enable-gate-20261223/testdata/telemetry_rotation_smoke.go"
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/bridge"
BACKUP_ROOT="${XDG_STATE_HOME:-$HOME/.local/state}/colab-lab/session-backups"

FAILED=0
pass_case() { printf 'CASE %-46s PASS %s\n' "$1" "$2"; }
fail_case() { printf 'CASE %-46s FAIL %s\n' "$1" "$2"; FAILED=1; }

summary_field() {
  "$PY" - "$1" "$2" <<'PY'
import json, sys
value = ""
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    try:
        doc = json.loads(line)
    except ValueError:
        continue
    if doc.get("event") == "summary":
        value = doc
if isinstance(value, dict):
    got = value.get(sys.argv[2], "")
    print("true" if got is True else "false" if got is False else got)
PY
}

snap_field() {
  "$PY" - "$1" "$2" <<'PY'
import json, sys
try:
    cur = json.load(open(sys.argv[1], encoding="utf-8"))
except (OSError, ValueError):
    print("")
    raise SystemExit(0)
for part in sys.argv[2].split("."):
    cur = cur.get(part) if isinstance(cur, dict) else None
print("" if cur is None else cur)
PY
}

has_event() {
  "$PY" - "$1" "$2" <<'PY'
import json, sys
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    try:
        if json.loads(line).get("event") == sys.argv[2]:
            raise SystemExit(0)
    except ValueError:
        pass
raise SystemExit(1)
PY
}

# ---------------------------------------------------------------- Gate0
printf '== Gate0 ==\n'
HOST=$(hostname)
printf 'GATE0 host=%s note=12hex-hostname-alone-is-not-sandbox-proof cwd=%s\n' "$HOST" "$PWD"

GIT_OK=$(git rev-parse --is-inside-work-tree 2>/dev/null)
REMOTE=$(git remote get-url origin 2>/dev/null)
BROKER_OK=0
case "$REMOTE" in *code.stickland.top*) BROKER_OK=1 ;; esac
if [ "$BROKER_OK" -eq 0 ] && git config --get-regexp 'url\..*\.insteadOf' 2>/dev/null | grep -q 'code.stickland.top'; then
  BROKER_OK=1
fi
if [ "$GIT_OK" = true ] && [ "$BROKER_OK" -eq 1 ]; then
  printf 'GATE0 git=repo remote=broker(code.stickland.top) insteadOf=checked PASS\n'
else
  printf 'GATE0 git=%s broker=%s FAIL\n' "${GIT_OK:-missing}" "$BROKER_OK"
  exit 3
fi

DF_AVAIL_KIB=$(df -Pk / | awk 'NR==2 {print $4}')
DF_AVAIL_GIB=$(( ${DF_AVAIL_KIB:-0} / 1024 / 1024 ))
printf 'GATE0 df_avail_gib=%d rc=0\n' "$DF_AVAIL_GIB"
if [ "$DF_AVAIL_GIB" -lt 20 ]; then
  printf 'GATE0 df<20GiB FAIL (no writes)\n'
  exit 3
fi
printf 'GATE0 PASS\n'

# ------------------------------------------------------------- build once
mkdir -p "$TMP/bin"
if go build -o "$TMP/bin/bridge" ./cmd/bridge >"$TMP/build.out" 2>"$TMP/build.err"; then
  BUILD_RC=0
else
  BUILD_RC=$?
fi
printf 'BUILD bridge rc=%d (not a smoke by itself)\n' "$BUILD_RC"

# --------------------------------------------------- apply gate fail-first
apply_gate_case() {
  name=$1; shift
  d="$TMP/$name"
  mkdir -p "$d/root"
  "$PY" "$DISK_RET" --config "$POLICY" --root "$d/root" \
    --index "$d/index.jsonl" --lock "$d/lock" --state "$d/state.json" \
    --heartbeat "$d/heartbeat.json" --lane-inbox-root "$d/lane-inbox" \
    --bridge-db "$d/bridge.db" --disk-free-gib 8.0 --apply "$@" \
    >"$TMP/$name.out" 2>"$TMP/$name.err"
  rc=$?
  gate=$(summary_field "$TMP/$name.out" apply_gate)
  halted=$(summary_field "$TMP/$name.out" halted)
  writes=$(find "$d" -mindepth 1 ! -path "$d/root" | wc -l)
  if [ "$rc" -eq 2 ] && [ "$gate" = blocked ] && [ "$halted" = true ] && [ "$writes" -eq 0 ]; then
    pass_case "$name" "rc=2 gate=blocked halted=true writes=0"
  else
    fail_case "$name" "expected rc=2 gate=blocked halted=true writes=0; got rc=$rc gate=$gate halted=$halted writes=$writes"
  fi
}

printf '\n== apply-gate fail-first (zero writes) ==\n'
apply_gate_case apply-gate-missing-ack
apply_gate_case apply-gate-wrong-ack --apply-ack not-the-policy-ack

d="$TMP/escape-switch"
mkdir -p "$d/root"
BRIDGE_DISK_RETENTION_DISABLED=1 "$PY" "$DISK_RET" --config "$POLICY" \
  --root "$d/root" --index "$d/index.jsonl" --lock "$d/lock" \
  --state "$d/state.json" --heartbeat "$d/heartbeat.json" \
  --lane-inbox-root "$d/lane-inbox" --bridge-db "$d/bridge.db" \
  --disk-free-gib 8.0 --apply --apply-ack keeper-reviewed-dryrun \
  >"$TMP/escape.out" 2>"$TMP/escape.err"
rc=$?
halted=$(summary_field "$TMP/escape.out" halted)
writes=$(find "$d" -mindepth 1 ! -path "$d/root" | wc -l)
if [ "$rc" -eq 0 ] && has_event "$TMP/escape.out" escape && [ "$halted" = true ] && [ "$writes" -eq 0 ]; then
  pass_case escape-switch "rc=0 escape=on halted=true writes=0"
else
  fail_case escape-switch "expected rc=0 escape=on halted=true writes=0; got rc=$rc halted=$halted writes=$writes"
fi

# ------------------------------------------- session-backups gate fail-first
make_backups() {
  root=$1
  mkdir -p "$root"
  for i in 1 2 3 4 5; do
    snap="2026010${i}-00000${i}"
    mkdir -p "$root/$snap"
    printf 'payload-%s\n' "$i" >"$root/$snap/data"
    touch -d "2026-01-0${i} 00:00:00 UTC" "$root/$snap" "$root/$snap/data"
  done
  ln -s "20260105-000005" "$root/latest"
}

count_backups() {
  find "$1" -mindepth 1 -maxdepth 1 -type d 2>/dev/null \
    | grep -cE '/[0-9]{8}-[0-9]{6}$' || true
}

backup_case() {
  name=$1; marker_mode=$2; expected_rc=$3; expected_count=$4; max_age=${5:-24}
  d="$TMP/$name"
  make_backups "$d/root"
  case "$marker_mode" in
    absent) ;;
    empty) : >"$d/root/SETTLED-SESSIONS-MIGRATED" ;;
    symlink) ln -s /dev/null "$d/root/SETTLED-SESSIONS-MIGRATED" ;;
    open) printf 'settled sessions migrated\n' >"$d/root/SETTLED-SESSIONS-MIGRATED" ;;
  esac
  "$PY" "$BACKUPS" --root "$d/root" --max-count 2 --max-age-hours "$max_age" \
    --max-total-bytes 1048576 --apply >"$TMP/$name.out" 2>"$TMP/$name.err"
  rc=$?
  count=$(count_backups "$d/root")
  newest=$([ -d "$d/root/20260105-000005" ] && echo kept || echo missing)
  if [ "$rc" -eq "$expected_rc" ] && [ "$count" -eq "$expected_count" ]; then
    pass_case "$name" "rc=$rc dirs=$count newest=$newest"
  else
    fail_case "$name" "expected rc=$expected_rc dirs=$expected_count; got rc=$rc dirs=$count newest=$newest"
  fi
}

printf '\n== session-backups fail-first (migration gate) ==\n'
backup_case session-backups-gate-absent absent 3 5
backup_case session-backups-gate-empty empty 3 5
backup_case session-backups-gate-symlink symlink 3 5
backup_case session-backups-gate-open open 0 2 8760

# ------------------------------------------------ telemetry rotation smoke
printf '\n== telemetry rotation real-call smoke ==\n'
if go run "$TEL_SMOKE" >"$TMP/tel.out" 2>"$TMP/tel.err"; then
  TEL_RC=0
else
  TEL_RC=$?
fi
printf 'SMOKE telemetry-rotation rc=%d %s\n' "$TEL_RC" "$(tr '\n' ' ' <"$TMP/tel.out" | cut -c1-240)"
if [ "$TEL_RC" -eq 0 ]; then
  pass_case telemetry-rotation-real-call "rc=0 record-order-ok corruption=detected"
else
  fail_case telemetry-rotation-real-call "rc=$TEL_RC $(tr '\n' ' ' <"$TMP/tel.err" | cut -c1-200)"
fi

go test ./internal/telemetry -run 'TestJSONLRotation' -count=1 >"$TMP/tel-test.out" 2>&1
printf 'TEST internal/telemetry rc=%d %s\n' "$?" "$(tail -n 1 "$TMP/tel-test.out")"

# -------------------------------------- watermark alert true-line + consumer
write_lane_event() {
  # root lane seq kind external_id marker minutes_ago
  "$PY" - "$@" <<'PY'
import datetime as dt, json, os, sys
root, lane, seq, kind, external, marker, mins = sys.argv[1:8]
seq, mins = int(seq), int(mins)
now = dt.datetime.now(dt.timezone.utc).replace(microsecond=0)
ts = now - dt.timedelta(minutes=mins)
lane_dir = os.path.join(root, lane)
os.makedirs(lane_dir, exist_ok=True)
name = "%d-%s-%s.json" % (seq, kind, ts.strftime("%Y%m%dT%H%M%SZ"))
doc = {"v": 1, "lane_id": lane, "seq": seq, "kind": kind,
       "external_id": external, "marker": marker,
       "summary": "acceptance fixture", "ts": ts.isoformat().replace("+00:00", "Z")}
with open(os.path.join(lane_dir, name), "w", encoding="utf-8") as fh:
    json.dump(doc, fh)
print(os.path.join(lane_dir, name))
PY
}

run_snapshot() {
  # name inbox status
  name=$1
  "$TMP/bin/bridge" snapshot -state-dir "$TMP/$name/state" \
    -inbox "$2" -disk-alert-status "$3" \
    >"$TMP/$name.json" 2>"$TMP/$name.err"
  SNAP_RC=$?
  SNAP_STATE=$(snap_field "$TMP/$name.json" disk_alert.state)
  SNAP_SOURCE=$(snap_field "$TMP/$name.json" disk_alert.source)
}

printf '\n== watermark alert true-line + consumer ==\n'
d="$TMP/wm-true"
mkdir -p "$d/root"
"$PY" "$DISK_RET" --config "$POLICY" --root "$d/root" \
  --index "$d/index.jsonl" --lock "$d/lock" --state "$d/state.json" \
  --heartbeat "$d/heartbeat.json" --lane-inbox-root "$d/lane-inbox" \
  --bridge-db "$d/bridge.db" --disk-free-gib 8.0 >"$TMP/wm.out" 2>"$TMP/wm.err"
wm_rc=$?
wm_written=$(summary_field "$TMP/wm.out" alert_written)
"$PY" "$TRUE_LINE" --root "$d/lane-inbox" --lane disk-watermark-alerts \
  --external-id disk-retention --marker DISK-WATERMARK-CRITICAL-ALERT \
  --kind blocked >"$TMP/true-line.out" 2>&1
tl_rc=$?
run_snapshot wm-consumer "$d/lane-inbox" "$d/no-status.json"
if [ "$wm_rc" -eq 0 ] && [ "$wm_written" = true ] && [ "$tl_rc" -eq 0 ] \
   && [ "$SNAP_RC" -eq 0 ] && [ "$SNAP_STATE" = critical ] && [ "$SNAP_SOURCE" = lane-inbox ]; then
  pass_case watermark-true-line "retention_rc=0 alert_written=true true_line_rc=0 snapshot_rc=0 state=critical source=lane-inbox"
else
  fail_case watermark-true-line "got retention_rc=$wm_rc alert_written=$wm_written true_line_rc=$tl_rc snapshot_rc=$SNAP_RC state=$SNAP_STATE source=$SNAP_SOURCE"
fi
printf 'SMOKE true-line %s\n' "$(cat "$TMP/true-line.out")"

d="$TMP/wm-done-only"
write_lane_event "$d/lane-inbox" disk-watermark-alerts 1 done disk-watermark-governor DISK-WATERMARK-RECOVERED 5 >/dev/null
run_snapshot wm-done-only "$d/lane-inbox" "$d/no-status.json"
if [ "$SNAP_RC" -eq 0 ] && [ "$SNAP_STATE" != critical ]; then
  pass_case watermark-done-only-not-critical "snapshot_rc=0 state=$SNAP_STATE (not critical)"
else
  fail_case watermark-done-only-not-critical "expected non-critical; got snapshot_rc=$SNAP_RC state=$SNAP_STATE source=$SNAP_SOURCE"
fi

d="$TMP/wm-multiwriter"
write_lane_event "$d/lane-inbox" disk-watermark-alerts 1 blocked disk-watermark-governor DISK-WATERMARK-CRITICAL-ALERT 60 >/dev/null
write_lane_event "$d/lane-inbox" disk-watermark-alerts 2 blocked disk-retention DISK-WATERMARK-CRITICAL-ALERT 40 >/dev/null
write_lane_event "$d/lane-inbox" disk-watermark-alerts 3 done disk-watermark-governor DISK-WATERMARK-RECOVERED 20 >/dev/null
run_snapshot wm-multiwriter "$d/lane-inbox" "$d/no-status.json"
if [ "$SNAP_RC" -eq 0 ] && [ "$SNAP_STATE" = critical ] && [ "$SNAP_SOURCE" = lane-inbox ]; then
  pass_case watermark-done-does-not-mask "snapshot_rc=0 state=critical source=lane-inbox"
else
  fail_case watermark-done-does-not-mask "expected critical/lane-inbox; got snapshot_rc=$SNAP_RC state=$SNAP_STATE source=$SNAP_SOURCE"
fi

# ------------------------------------------------ read-only prod probes
printf '\n== production read-only probes (no writes; absent state is UNKNOWN, not PASS) ==\n'
probe() {
  name=$1; shift
  "$@" >"$TMP/prod-$name.out" 2>"$TMP/prod-$name.err"
  rc=$?
  detail=$(tr '\n' ' ' <"$TMP/prod-$name.out" | cut -c1-220)
  printf 'PROD_QUERY %-30s rc=%-3d %s\n' "$name" "$rc" "$detail"
}

probe df-root df -B1 /
probe heartbeat-stat stat -c 'size=%s mtime=%Y path=%n' "$STATE_DIR/disk-retention-heartbeat.json"
probe heartbeat-json "$PY" -c 'import json,sys,time; p=sys.argv[1]; d=json.load(open(p)); print("age_s=%d mode=%s tier=%s apply_gate=%s alert_written=%s" % (int(time.time()-d.get("ts",0)), d.get("mode"), d.get("tier"), d.get("apply_gate"), d.get("alert_written")))' "$STATE_DIR/disk-retention-heartbeat.json"
probe systemd-active systemctl is-active bridge-disk-retention.timer
probe systemd-enabled systemctl is-enabled bridge-disk-retention.timer
probe cron-line bash -c 'crontab -l 2>/dev/null | grep -c bridge-disk-retention'
probe backups-dryrun "$PY" "$BACKUPS" --root "$BACKUP_ROOT" --max-count 3 --max-age-hours 24 --max-total-bytes 1073741824
if [ "$BUILD_RC" -eq 0 ]; then
  probe snapshot-prod "$TMP/bin/bridge" snapshot -state-dir "$TMP/prod-snap-state" -inbox "$STATE_DIR/lane-inbox" -disk-alert-status "$STATE_DIR/disk-watermark-governor.json"
else
  printf 'PROD_QUERY %-30s rc=%-3d %s\n' snapshot-prod "$BUILD_RC" "skipped: bridge build failed"
fi

printf '\nACCEPT_RC=%d\n' "$FAILED"
exit "$FAILED"
