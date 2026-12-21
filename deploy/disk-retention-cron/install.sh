#!/usr/bin/env bash
# Idempotent installer for the unified disk-retention cron wiring
# (deploy/cron/bridge-disk-retention.cron, dry-run by default).
#
# Usage:
#   sudo bash deploy/disk-retention-cron/install.sh --enable
#   bash deploy/disk-retention-cron/install.sh --enable --dry-run
#   sudo bash deploy/disk-retention-cron/install.sh --status
#   sudo bash deploy/disk-retention-cron/install.sh --check
#   sudo bash deploy/disk-retention-cron/install.sh --disable
#   sudo bash deploy/disk-retention-cron/install.sh --uninstall
#   sudo bash deploy/disk-retention-cron/install.sh --enable --cron-dir DIR --log FILE
#   bash deploy/disk-retention-cron/install.sh --enable --cron-file FILE --log FILE
#   bash deploy/disk-retention-cron/install.sh --enable --systemd-dir DIR
#   bash deploy/disk-retention-cron/install.sh --check --systemd-dir DIR
#   sudo bash deploy/disk-retention-cron/install.sh --enable --apply \
#       --apply-ack keeper-reviewed-dryrun
#   sudo bash deploy/disk-retention-cron/install.sh --check --apply \
#       --apply-ack keeper-reviewed-dryrun --require-fresh
#
# --apply activates the checked-in apply schedule (instead of the default
# dry-run line) and requires --apply-ack matching policy apply_gate.ack.
# --require-fresh makes --check fail when the per-run heartbeat is missing or
# older than --max-heartbeat-age-minutes (default 45), so "installed but never
# ran / stopped running" is not silently reported as OK.
#
# With --systemd-dir DIR the same installer manages the systemd owner units
# (bridge-disk-retention.service + .timer) instead of cron: idempotent atomic
# enable, read-only check (rejects an active --apply), status and disable.
#
# Only the single managed target is touched (<cron-dir>/bridge-disk-retention,
# or --cron-file FILE). Re-running --enable atomically overwrites that target
# with the checked-in dry-run content, so there is never a duplicate schedule
# line or implicit --apply activation. --dry-run makes no filesystem changes.
# --check is read-only: target must match the checked-in source (still dry-run)
# and, unless --no-smoke is given, runs the policy tool against a temp missing
# root with injected disk-full bytes to prove rc=0 dry-run reporting + metadata.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
NAME=bridge-disk-retention
SRC="$HERE/../cron/bridge-disk-retention.cron"
TOOL="$HERE/../disk-retention.py"
POLICY="$HERE/../disk-retention-policy.json"
CRON_DIR=/etc/cron.d
CRON_FILE=""
SYSTEMD_DIR=""
LOG=/home/collin/.local/state/bridge/disk-retention.log
LOG_USER=${LOG_USER:-collin}
ACTION=""
DRY_RUN=0
SMOKE=1
APPLY=0
APPLY_ACK=""
HEARTBEAT=""
REQUIRE_FRESH=0
MAX_HEARTBEAT_AGE_MIN=45

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --enable) ACTION=enable ;;
    --disable|--uninstall) ACTION=disable ;;
    --status) ACTION=status ;;
    --check) ACTION=check ;;
    --dry-run) DRY_RUN=1 ;;
    --no-smoke) SMOKE=0 ;;
    --apply) APPLY=1 ;;
    --apply-ack) APPLY_ACK=${2:?--apply-ack 需要确认串}; shift ;;
    --apply-ack=*) APPLY_ACK=${1#*=} ;;
    --heartbeat) HEARTBEAT=${2:?--heartbeat 需要文件}; shift ;;
    --heartbeat=*) HEARTBEAT=${1#*=} ;;
    --require-fresh) REQUIRE_FRESH=1 ;;
    --max-heartbeat-age-minutes) MAX_HEARTBEAT_AGE_MIN=${2:?需要分钟数}; shift ;;
    --max-heartbeat-age-minutes=*) MAX_HEARTBEAT_AGE_MIN=${1#*=} ;;
    --cron-dir) CRON_DIR=${2:?--cron-dir 需要目录}; shift ;;
    --cron-dir=*) CRON_DIR=${1#*=} ;;
    --cron-file|--crontab-file) CRON_FILE=${2:?--cron-file 需要文件}; shift ;;
    --cron-file=*|--crontab-file=*) CRON_FILE=${1#*=} ;;
    --systemd-dir) SYSTEMD_DIR=${2:?--systemd-dir 需要目录}; shift ;;
    --systemd-dir=*) SYSTEMD_DIR=${1#*=} ;;
    --log) LOG=${2:?--log 需要文件}; shift ;;
    --log=*) LOG=${1#*=} ;;
    --source) SRC=${2:?--source 需要文件}; shift ;;
    --source=*) SRC=${1#*=} ;;
    --tool) TOOL=${2:?--tool 需要文件}; shift ;;
    --tool=*) TOOL=${1#*=} ;;
    --policy) POLICY=${2:?--policy 需要文件}; shift ;;
    --policy=*) POLICY=${1#*=} ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

if [ -z "$ACTION" ]; then
  if [ "$DRY_RUN" = 1 ]; then
    ACTION=enable
  else
    usage >&2
    exit 2
  fi
fi
[ -r "$SRC" ] || { echo "找不到 cron 源文件: $SRC" >&2; exit 1; }

policy_ack() {
  [ -r "$POLICY" ] || return 0
  python3 -c 'import json,sys
try:
    d=json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    d={}
print((d.get("apply_gate") or {}).get("ack") or "")' "$POLICY" 2>/dev/null || true
}

require_apply_ack() {
  local want
  [ -n "$APPLY_ACK" ] || {
    echo "--apply 需要 --apply-ack（policy apply_gate.ack）" >&2
    exit 2
  }
  want=$(policy_ack)
  if [ -n "$want" ] && [ "$APPLY_ACK" != "$want" ]; then
    echo "apply ack 不匹配 policy apply_gate.ack" >&2
    exit 2
  fi
}

render_cron() {
  local mode=$1 ack=$2
  python3 - "$SRC" "$mode" "$ack" <<'PY'
import re
import sys

src, mode, ack = sys.argv[1:4]
lines = open(src, encoding="utf-8").read().splitlines()


def schedule(line):
    stripped = line.strip()
    if not stripped or stripped.startswith("#"):
        return False
    return "=" not in stripped.split(None, 1)[0]


active = [i for i, line in enumerate(lines) if schedule(line)]
if len(active) != 1:
    print("cron 源必须恰好 1 条活跃调度行，实际 %d" % len(active),
          file=sys.stderr)
    sys.exit(1)
target = active[0]
line = lines[target]
if mode == "dry-run":
    if "--apply" in line:
        print("cron 源活跃行已含 --apply；dry-run 模式拒绝", file=sys.stderr)
        sys.exit(1)
elif mode == "apply":
    if "--apply" not in line:
        cand = [j for j, value in enumerate(lines)
                if value.lstrip().startswith("#") and "--apply" in value
                and "disk-retention.py" in value]
        if not cand:
            print("cron 源没有可启用的 --apply 行", file=sys.stderr)
            sys.exit(1)
        lines[target] = "# " + line
        target = cand[0]
        line = lines[target].lstrip()[1:].lstrip()
    line = re.sub(r"--apply-ack\s+\S+", "--apply-ack " + ack, line)
    if "--apply-ack" not in line:
        line = line.replace("--apply", "--apply --apply-ack " + ack, 1)
    lines[target] = line
else:
    sys.exit(2)
sys.stdout.write("\n".join(lines) + "\n")
PY
}

check_heartbeat() {
  local hb=$HEARTBEAT line=${1:-} now mtime age max
  if [ -z "$hb" ] && [ -n "$line" ]; then
    hb=$(printf '%s\n' "$line" | sed -n 's/.*--heartbeat[ =]\([^ ]*\).*/\1/p')
  fi
  if [ "$REQUIRE_FRESH" != 1 ]; then
    if [ -n "$hb" ] && [ -f "$hb" ]; then
      now=$(date +%s); mtime=$(stat -c %Y "$hb" 2>/dev/null || echo "$now")
      echo "heartbeat: $hb age=$((now - mtime))s"
    fi
    return 0
  fi
  [ -n "$hb" ] || { echo "heartbeat missing: 未配置 --heartbeat" >&2; return 1; }
  [ -f "$hb" ] || { echo "heartbeat missing: $hb（从未真跑）" >&2; return 1; }
  now=$(date +%s); mtime=$(stat -c %Y "$hb" 2>/dev/null || echo 0)
  age=$((now - mtime)); max=$((MAX_HEARTBEAT_AGE_MIN * 60))
  if [ "$age" -gt "$max" ]; then
    echo "heartbeat stale: $hb age=${age}s > ${max}s" >&2
    return 1
  fi
  echo "heartbeat fresh: $hb age=${age}s"
}

if [ -n "$CRON_FILE" ]; then
  TARGET=$CRON_FILE
else
  TARGET="$CRON_DIR/$NAME"
fi

need_root_for_default_target() {
  if [ "$DRY_RUN" = 1 ]; then
    return 0
  fi
  if [ -z "$CRON_FILE" ] && [ "$CRON_DIR" = /etc/cron.d ] && [ "$(id -u)" != 0 ]; then
    echo "写入 $TARGET 需要 root；或用 --cron-dir/--cron-file 指向可写目标。" >&2
    exit 1
  fi
}

command_line() {
  local file=${1:-$SRC}
  grep -vE '^[[:space:]]*(#|$|[A-Za-z_]+=)' "$file" | tail -n 1
}

run_smoke() {
  if [ "$SMOKE" != 1 ]; then
    return 0
  fi
  [ -r "$TOOL" ] || { echo "找不到保留工具: $TOOL" >&2; return 1; }
  [ -r "$POLICY" ] || { echo "找不到策略文件: $POLICY" >&2; return 1; }
  command -v python3 >/dev/null 2>&1 || { echo "找不到 python3" >&2; return 1; }
  tmpd=$(mktemp -d "${TMPDIR:-/tmp}/disk-retention-check.XXXXXX")
  out="$tmpd/out.jsonl"
  rc=0
  python3 "$TOOL" \
      --config "$POLICY" --root "$tmpd/missing-tree" \
      --index "$tmpd/index.jsonl" --lock "$tmpd/lock" \
      --state "$tmpd/state.json" --heartbeat "$tmpd/heartbeat.json" \
      --disk-free-bytes 0 --lane-inbox-root "$tmpd/lane-inbox" \
      >"$out" 2>&1 || rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "dry-run smoke 失败 rc=$rc" >&2
    sed -n '1,20p' "$out" >&2 || true
    rm -rf "$tmpd"
    return 1
  fi
  if ! python3 - "$out" "$tmpd/lane-inbox" <<'PY'
import glob
import json
import os
import sys

events = []
with open(sys.argv[1], "r", encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.strip()
        if not line:
            continue
        try:
            events.append(json.loads(line))
        except Exception:
            pass
sums = [e for e in events if e.get("event") == "summary"]
if not sums:
    print("dry-run smoke: no summary event", file=sys.stderr)
    sys.exit(1)
s = sums[-1]
if s.get("mode") != "dry-run" or s.get("tier") != "critical" \
        or s.get("reclaimed_bytes") != 0:
    print("dry-run smoke: unexpected summary %r" % (s,), file=sys.stderr)
    sys.exit(1)
for key in ("watermark", "retention", "protection", "limit_hits",
            "alert_triggered", "alert_written"):
    if key not in s:
        print("dry-run smoke: missing summary field %s" % key, file=sys.stderr)
        sys.exit(1)
if s.get("alert_triggered") is not True or s.get("alert_written") is not True:
    print("dry-run smoke: watermark alert did not trigger %r" % (s,),
          file=sys.stderr)
    sys.exit(1)
alerts = glob.glob(os.path.join(sys.argv[2], "disk-watermark-alerts",
                                "*-blocked-*.json"))
if len(alerts) != 1:
    print("dry-run smoke: expected 1 alert event, got %r" % (alerts,),
          file=sys.stderr)
    sys.exit(1)
heartbeat = json.load(open(os.path.join(os.path.dirname(sys.argv[2]),
                                       "heartbeat.json"), encoding="utf-8"))
if heartbeat.get("schema") != "bridge-disk-retention-heartbeat/v1" \
        or (heartbeat.get("watermark") or {}).get("tier") != "critical":
    print("dry-run smoke: bad heartbeat %r" % (heartbeat,), file=sys.stderr)
    sys.exit(1)
PY
  then
    echo "dry-run smoke 输出校验失败" >&2
    rm -rf "$tmpd"
    return 1
  fi
  rm -rf "$tmpd"
  echo "dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)"
}

# --- systemd owner path (same installer, mutually exclusive with cron) -----
SYSTEMD_UNITS="bridge-disk-retention.service bridge-disk-retention.timer"

systemd_src() { echo "$HERE/../systemd/$1"; }

systemd_render_service() {
  local mode=$1 ack=$2 src
  src=$(systemd_src bridge-disk-retention.service)
  if [ "$mode" = apply ]; then
    awk -v ack="$ack" '
      /^ExecStart=/ {
        if ($0 !~ /--apply/) $0 = $0 " --apply --apply-ack " ack
        else sub(/--apply-ack [^ ]+/, "--apply-ack " ack)
      }
      { print }
    ' "$src"
  else
    cat "$src"
  fi
}

systemd_enable() {
  local u src dst state tmp content
  for u in $SYSTEMD_UNITS; do
    src=$(systemd_src "$u")
    dst="$SYSTEMD_DIR/$u"
    [ -r "$src" ] || { echo "找不到 systemd 源文件: $src" >&2; exit 1; }
    content=$(cat "$src")
    if [ "$u" = bridge-disk-retention.service ] && [ "$APPLY" = 1 ]; then
      content=$(systemd_render_service apply "$APPLY_ACK")
    fi
    if [ "$DRY_RUN" = 1 ]; then
      if [ -f "$dst" ]; then
        if [ "$(cat "$dst")" = "$content" ]; then state=unchanged; else state=update; fi
      else
        state=create
      fi
      echo "[dry-run] would $state: $dst"
      continue
    fi
    install -d -m 0755 "$SYSTEMD_DIR"
    tmp=$(mktemp "$SYSTEMD_DIR/.${u}.XXXXXX")
    printf '%s\n' "$content" >"$tmp"
    chmod 0644 "$tmp"
    if [ -f "$dst" ] && cmp -s "$tmp" "$dst"; then
      rm -f "$tmp"
      echo "已安装（无变化，幂等）：$dst"
    else
      mv -f "$tmp" "$dst"
      echo "已安装（幂等覆盖）：$dst"
    fi
  done
  if [ "$DRY_RUN" = 1 ]; then
    echo "[dry-run] would run: systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer"
  else
    echo "下一步（user unit）：systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer"
  fi
}

systemd_disable() {
  local u dst
  for u in $SYSTEMD_UNITS; do
    dst="$SYSTEMD_DIR/$u"
    if [ "$DRY_RUN" = 1 ]; then
      if [ -e "$dst" ]; then
        echo "[dry-run] would remove: $dst"
      else
        echo "[dry-run] nothing to remove: $dst"
      fi
    elif [ -e "$dst" ]; then
      rm -f "$dst"
      echo "已移除：$dst"
    else
      echo "未安装：$dst（无需移除）"
    fi
  done
  if [ "$DRY_RUN" = 1 ]; then
    echo "[dry-run] would run: systemctl --user disable --now bridge-disk-retention.timer"
  else
    echo "下一步（user unit）：systemctl --user disable --now bridge-disk-retention.timer"
  fi
}

systemd_status() {
  local u src dst expected
  for u in $SYSTEMD_UNITS; do
    src=$(systemd_src "$u")
    dst="$SYSTEMD_DIR/$u"
    expected=$src
    if [ "$u" = bridge-disk-retention.service ] \
        && grep -qE '^ExecStart=.*--apply' "$dst" 2>/dev/null; then
      expected=$(systemd_render_service apply "$(sed -n 's/.*--apply-ack \([^ ]*\).*/\1/p' "$dst" | tail -1)")
    fi
    if [ -f "$dst" ]; then
      if [ "$expected" = "$src" ] && cmp -s "$src" "$dst"; then
        echo "installed: $dst（与仓库源一致）"
      elif [ "$expected" != "$src" ] && [ "$(cat "$dst")" = "$expected" ]; then
        echo "installed: $dst（apply 模式）"
      else
        echo "drift: $dst（重跑 --enable 覆盖）"
      fi
    else
      echo "not installed: $dst"
    fi
  done
  echo "== timer =="
  if [ -f "$SYSTEMD_DIR/bridge-disk-retention.timer" ]; then
    systemctl --user list-timers bridge-disk-retention.timer --no-pager 2>/dev/null \
      || echo "（无法查询 user timer；可能尚未 daemon-reload）"
  else
    echo "(timer 未安装)"
  fi
}

systemd_check() {
  local u src dst svc line ack expected
  svc="$SYSTEMD_DIR/bridge-disk-retention.service"
  for u in $SYSTEMD_UNITS; do
    dst="$SYSTEMD_DIR/$u"
    [ -f "$dst" ] || { echo "not installed: $dst" >&2; exit 1; }
  done
  line=$(grep -E '^ExecStart=' "$svc" | tail -1)
  if [ "$APPLY" = 1 ]; then
    require_apply_ack
    case "$line" in
      *--apply*) ;;
      *) echo "unsafe: apply 模式但 systemd ExecStart 未启用 --apply" >&2; exit 1 ;;
    esac
    ack=$(printf '%s\n' "$line" | sed -n 's/.*--apply-ack[ =]\([^ ]*\).*/\1/p')
    if [ -z "$ack" ] || { [ -n "$(policy_ack)" ] && [ "$ack" != "$(policy_ack)" ]; }; then
      echo "unsafe: systemd --apply-ack 缺失或与 policy 不一致" >&2
      exit 1
    fi
    expected=$(systemd_render_service apply "$ack")
  else
    if printf '%s\n' "$line" | grep -q -- '--apply'; then
      echo "unsafe: systemd ExecStart 包含 --apply，默认必须先 dry-run" >&2
      exit 1
    fi
    expected=$(systemd_render_service dry-run "")
  fi
  for u in $SYSTEMD_UNITS; do
    src=$(systemd_src "$u")
    dst="$SYSTEMD_DIR/$u"
    if [ "$u" = bridge-disk-retention.service ]; then
      if [ "$(cat "$dst")" != "$expected" ]; then
        echo "drift: $dst 与期望内容不一致（重跑 --enable 覆盖）" >&2
        exit 1
      fi
    elif ! cmp -s "$src" "$dst"; then
      echo "drift: $dst 与仓库源不一致（重跑 --enable 覆盖）" >&2
      exit 1
    fi
  done
  echo "installed: $SYSTEMD_DIR/bridge-disk-retention.{service,timer}（模式 $([ "$APPLY" = 1 ] && echo apply || echo dry-run)）"
  check_heartbeat "$line" || exit 1
  if [ "$SMOKE" = 1 ]; then
    echo "== dry-run smoke =="
    run_smoke
  fi
}

if [ -n "$SYSTEMD_DIR" ]; then
  case "$ACTION" in
    enable) systemd_enable ;;
    disable) systemd_disable ;;
    status) systemd_status ;;
    check) systemd_check ;;
  esac
  exit 0
fi

case "$ACTION" in
  enable)
    mode=dry-run
    [ "$APPLY" = 1 ] && mode=apply
    if [ "$mode" = apply ]; then
      require_apply_ack
    fi
    expected=$(render_cron "$mode" "${APPLY_ACK:-$(policy_ack)}") || exit 1
    if [ "$DRY_RUN" = 1 ]; then
      if [ -f "$TARGET" ]; then
        if [ "$(cat "$TARGET")" = "$expected" ]; then
          state=unchanged
        else
          state=update
        fi
      else
        state=create
      fi
      echo "[dry-run] would $state: $TARGET（模式 $mode）"
      if [ -e "$LOG" ]; then
        echo "[dry-run] log exists: $LOG"
      else
        echo "[dry-run] would create log: $LOG"
      fi
      printf '%s\n' "$expected" | command_line /dev/stdin
      exit 0
    fi
    need_root_for_default_target
    target_dir=$(dirname "$TARGET")
    install -d -m 0755 "$target_dir"
    tmp=$(mktemp "$target_dir/.${NAME}.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    printf '%s\n' "$expected" >"$tmp"
    chmod 0644 "$tmp"
    if [ -f "$TARGET" ] && cmp -s "$tmp" "$TARGET"; then
      rm -f "$tmp"
      trap - EXIT
      state="已安装（无变化，幂等）"
    else
      mv -f "$tmp" "$TARGET"
      trap - EXIT
      state="已安装（幂等覆盖，不会重复）"
    fi
    if [ ! -e "$LOG" ]; then
      mkdir -p "$(dirname "$LOG")"
      : >"$LOG"
      if [ "$(id -u)" = 0 ] && id "$LOG_USER" >/dev/null 2>&1; then
        chown "$LOG_USER": "$LOG" 2>/dev/null || true
      fi
      chmod 0644 "$LOG" 2>/dev/null || true
    fi
    echo "$state：$TARGET（模式 $mode）"
    command_line "$TARGET"
    echo "日志：$LOG"
    ;;
  disable)
    if [ "$DRY_RUN" = 1 ]; then
      if [ -e "$TARGET" ]; then
        echo "[dry-run] would remove: $TARGET"
      else
        echo "[dry-run] nothing to remove: $TARGET"
      fi
      echo "[dry-run] log kept: $LOG"
      exit 0
    fi
    need_root_for_default_target
    if [ -e "$TARGET" ]; then
      rm -f "$TARGET"
      echo "已移除：$TARGET（日志保留：$LOG）"
    else
      echo "未安装：$TARGET（无需移除；日志保留：$LOG）"
    fi
    ;;
  check)
    echo "== cron =="
    if [ ! -f "$TARGET" ]; then
      echo "not installed: $TARGET" >&2
      exit 1
    fi
    mode=dry-run
    [ "$APPLY" = 1 ] && mode=apply
    if [ "$mode" = apply ]; then
      require_apply_ack
    fi
    line=$(command_line "$TARGET")
    if [ "$mode" = dry-run ]; then
      case "$line" in
        *--apply*)
          echo "unsafe: 活跃调度行包含 --apply，默认必须先 dry-run" >&2
          exit 1
          ;;
      esac
    else
      case "$line" in
        *--apply*) ;;
        *)
          echo "unsafe: apply 模式但活跃调度行未启用 --apply" >&2
          exit 1
          ;;
      esac
      ack=$(printf '%s\n' "$line" | sed -n 's/.*--apply-ack[ =]\([^ ]*\).*/\1/p')
      if [ -z "$ack" ] || { [ -n "$(policy_ack)" ] && [ "$ack" != "$(policy_ack)" ]; }; then
        echo "unsafe: 活跃调度行 --apply-ack 缺失或与 policy 不一致" >&2
        exit 1
      fi
    fi
    expected=$(render_cron "$mode" "${APPLY_ACK:-$(policy_ack)}") || exit 1
    if [ "$(cat "$TARGET")" != "$expected" ]; then
      echo "drift: $TARGET 与期望内容不一致（重跑 --enable 覆盖）" >&2
      exit 1
    fi
    if [ "$mode" = apply ]; then
      echo "installed: $TARGET（apply 模式；ack 已核对）"
    else
      echo "installed: $TARGET (与仓库源一致；默认 dry-run)"
    fi
    echo "$line"
    check_heartbeat "$line" || exit 1
    if [ "$SMOKE" = 1 ]; then
      echo "== dry-run smoke =="
      run_smoke
    fi
    ;;
  status)
    echo "== cron =="
    line=""
    if [ -f "$TARGET" ]; then
      line=$(command_line "$TARGET")
      mode=dry-run
      case "$line" in *--apply*) mode=apply ;; esac
      expected=$(render_cron "$mode" "$(printf '%s\n' "$line" | sed -n 's/.*--apply-ack[ =]\([^ ]*\).*/\1/p')") || expected=""
      if [ -n "$expected" ] && [ "$(cat "$TARGET")" = "$expected" ]; then
        if [ "$mode" = apply ]; then
          echo "installed: $TARGET（apply 模式）"
        else
          echo "installed: $TARGET (与仓库源一致；默认 dry-run)"
        fi
      else
        echo "drift: $TARGET 与期望内容不一致（重跑 --enable 覆盖）"
      fi
      echo "$line"
    else
      echo "not installed: $TARGET"
    fi
    check_heartbeat "$line"
    echo "== log =="
    if [ -f "$LOG" ]; then
      ls -l "$LOG"
      tail -n 3 "$LOG" || true
    else
      echo "(无日志：$LOG)"
    fi
    ;;
esac
