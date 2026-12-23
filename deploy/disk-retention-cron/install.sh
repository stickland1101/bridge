#!/usr/bin/env bash
# Idempotent installer for the unified disk-retention cron/systemd wiring
# (checked-in source carries the active apply schedule; installer/CLI default
# remains safe dry-run and swaps in the commented dry-run preview line).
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
#       --apply-ack keeper-reviewed-dryrun
#
# --apply activates the checked-in apply schedule (instead of the default
# dry-run line) and requires --apply-ack matching policy apply_gate.ack.
# --check --apply always requires a fresh apply heartbeat (even without
# --require-fresh): a fresh heartbeat JSON must prove a real apply run
# (schema v1, mode=apply, apply_gate=passed); a fresh dry-run/blocked
# heartbeat is rejected. --require-fresh also applies the freshness check to
# dry-run checks; --max-heartbeat-age-minutes defaults to 45.
# With --systemd-dir the installer activates the user timer when it manages the
# real owner directory (${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user), and
# --check --apply verifies the timer is enabled+active. --no-activate keeps the
# old write-units-only behavior; --activate forces activation for a custom dir
# (tests/smoke) and --require-active-timer forces the check.
#
# With --systemd-dir DIR the same installer manages the systemd owner units
# (bridge-disk-retention.service + .timer) instead of cron: idempotent atomic
# enable, read-only check (rejects an active --apply), status and disable.
#
# Only the single managed target is touched (<cron-dir>/bridge-disk-retention,
# --cron-file FILE, or --systemd-dir owner units). Re-running --enable without
# --apply atomically renders the dry-run preview line (no --apply), so there is
# never a duplicate schedule line or implicit --apply activation. --dry-run
# makes no filesystem changes. --check is read-only: target must match the
# expected rendering (dry-run by default; --apply --apply-ack for apply mode)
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
REQUIRE_ACTIVE_TIMER=0
ACTIVATE=""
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
    --require-active-timer) REQUIRE_ACTIVE_TIMER=1 ;;
    --activate) ACTIVATE=1 ;;
    --no-activate) ACTIVATE=0 ;;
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


def commented_schedule(line):
    m = re.match(r"^\s*#\s*(.*)$", line)
    if not m:
        return ""
    cand = m.group(1).strip()
    fields = cand.split()
    # 5 schedule fields + user + command; avoid matching prose comments.
    if len(fields) < 7 or "=" in fields[0]:
        return ""
    return cand


active = [i for i, line in enumerate(lines) if schedule(line)]
if len(active) != 1:
    print("cron 源必须恰好 1 条活跃调度行，实际 %d" % len(active),
          file=sys.stderr)
    sys.exit(1)
target = active[0]
line = lines[target]
if mode not in ("dry-run", "apply"):
    sys.exit(2)


def find_commented(want_apply):
    out = []
    for j, value in enumerate(lines):
        if j == target:
            continue
        cand = commented_schedule(value)
        if not cand or "disk-retention.py" not in cand:
            continue
        if ("--apply" in cand) == want_apply:
            out.append((j, cand))
    return out


if mode == "dry-run":
    if "--apply" in line:
        cand = find_commented(False)
        if not cand:
            print("cron 源没有可回退的 dry-run 行", file=sys.stderr)
            sys.exit(1)
        lines[target] = "# " + line
        target, line = cand[0]
        lines[target] = line
elif mode == "apply":
    if "--apply" not in line:
        cand = find_commented(True)
        if not cand:
            print("cron 源没有可启用的 --apply 行", file=sys.stderr)
            sys.exit(1)
        lines[target] = "# " + line
        target, line = cand[0]
        lines[target] = line
    line = re.sub(r"--apply-ack\s+\S+", "--apply-ack " + ack, line)
    if "--apply-ack" not in line:
        line = line.replace("--apply", "--apply --apply-ack " + ack, 1)
    lines[target] = line
sys.stdout.write("\n".join(lines) + "\n")
PY
}

check_heartbeat() {
  local hb=$HEARTBEAT line=${1:-} now mtime age max require_fresh
  if [ -z "$hb" ] && [ -n "$line" ]; then
    hb=$(printf '%s\n' "$line" | sed -n 's/.*--heartbeat[ =]\([^ ]*\).*/\1/p')
  fi
  # systemd ExecStart uses the %h specifier; this shell must expand it before
  # testing the file, otherwise a real apply heartbeat is never found.
  hb=${hb//%h/$HOME}
  require_fresh=$REQUIRE_FRESH
  [ "$APPLY" = 1 ] && require_fresh=1
  if [ "$require_fresh" != 1 ]; then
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
  if [ "$APPLY" = 1 ]; then
    if ! python3 - "$hb" <<'PY'
import json
import sys

try:
    with open(sys.argv[1], "r", encoding="utf-8") as fh:
        doc = json.load(fh)
except Exception as exc:
    print("apply heartbeat invalid: %s" % exc, file=sys.stderr)
    sys.exit(1)
if not isinstance(doc, dict):
    print("apply heartbeat invalid: not an object", file=sys.stderr)
    sys.exit(1)
problems = []
if doc.get("schema") != "bridge-disk-retention-heartbeat/v1":
    problems.append("schema=%r" % (doc.get("schema"),))
if doc.get("mode") != "apply":
    problems.append("mode=%r" % (doc.get("mode"),))
if doc.get("apply_gate") != "passed":
    problems.append("apply_gate=%r" % (doc.get("apply_gate"),))
if doc.get("halted") is True or str(doc.get("escape", "")).lower() == "on":
    problems.append("halted/escape")
if problems:
    print("apply heartbeat invalid: " + ", ".join(problems), file=sys.stderr)
    sys.exit(1)
PY
    then
      echo "heartbeat not apply: $hb（需新 apply heartbeat: mode=apply, apply_gate=passed）" >&2
      return 1
    fi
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
  if ! python3 - "$out" "$tmpd/lane-inbox" "$POLICY" <<'PY'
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
            "alert_triggered", "alert_written", "shadow"):
    if key not in s:
        print("dry-run smoke: missing summary field %s" % key, file=sys.stderr)
        sys.exit(1)
# Prove the consumer loaded the exact policy file passed via --config (not a
# stale/default copy), and that the new classes/license values are effective.
ret = s.get("retention") or {}
src = str(ret.get("source") or "")
if not src.startswith("policy:") or \
        os.path.realpath(src[len("policy:"):]) != os.path.realpath(sys.argv[3]):
    print("dry-run smoke: policy source mismatch %r" % src, file=sys.stderr)
    sys.exit(1)
if ((ret.get("session_backups") or {}).get("max_count") != 3
        or (ret.get("lane_inbox") or {}).get("settled_after_hours") != 72
        or ((ret.get("bridge_db") or {}).get("lane_events") or {}).get(
            "max_age_days") != 30
        or ((ret.get("bridge_db") or {}).get("lane_inbox") or {}).get(
            "max_age_days") != 30):
    print("dry-run smoke: loaded policy values mismatch %r" % (ret,),
          file=sys.stderr)
    sys.exit(1)
shadow = s.get("shadow") or {}
if not shadow.get("exit_date") or not shadow.get("owner") \
        or not shadow.get("cutover_condition"):
    print("dry-run smoke: shadow exit metadata missing %r" % (shadow,),
          file=sys.stderr)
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

systemd_owner_dir() { printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"; }

same_path() { [ "$(realpath -m "$1")" = "$(realpath -m "$2")" ]; }

# Default: activate only when managing the real user unit directory. Custom
# --systemd-dir targets (tests, staging) stay write-only unless --activate.
activation_wanted() {
  [ "$ACTIVATE" = 0 ] && return 1
  [ "$ACTIVATE" = 1 ] && return 0
  same_path "$SYSTEMD_DIR" "$(systemd_owner_dir)"
}

systemd_src() { echo "$HERE/../systemd/$1"; }

systemd_render_service() {
  local mode=$1 ack=$2 src
  src=$(systemd_src bridge-disk-retention.service)
  python3 - "$src" "$mode" "$ack" <<'PY'
import re
import sys

src, mode, ack = sys.argv[1:4]
lines = open(src, encoding="utf-8").read().splitlines()
active = [i for i, line in enumerate(lines) if line.startswith("ExecStart=")]
if len(active) != 1:
    print("systemd 源必须恰好 1 条 ExecStart=", file=sys.stderr)
    sys.exit(1)
if mode not in ("dry-run", "apply"):
    sys.exit(2)
target = active[0]
line = lines[target]


def commented_exec():
    out = []
    for j, value in enumerate(lines):
        if j == target:
            continue
        m = re.match(r"^\s*#\s*ExecStart=(.*)$", value)
        if m:
            out.append((j, "ExecStart=" + m.group(1).strip()))
    return out


if mode == "dry-run":
    if "--apply" in line:
        cand = [x for x in commented_exec() if "--apply" not in x[1]]
        if not cand:
            print("systemd 源没有可回退的 dry-run ExecStart", file=sys.stderr)
            sys.exit(1)
        lines[target] = "# " + line
        target, line = cand[0]
        lines[target] = line
elif mode == "apply":
    if "--apply" not in line:
        cand = [x for x in commented_exec() if "--apply" in x[1]
                and "disk-retention.py" in x[1]]
        if not cand:
            print("systemd 源没有可启用的 --apply ExecStart",
                  file=sys.stderr)
            sys.exit(1)
        lines[target] = "# " + line
        target, line = cand[0]
        lines[target] = line
    line = re.sub(r"--apply-ack\s+\S+", "--apply-ack " + ack, line)
    if "--apply-ack" not in line:
        line = line.replace("--apply", "--apply --apply-ack " + ack, 1)
    lines[target] = line
sys.stdout.write("\n".join(lines) + "\n")
PY
}

systemd_enable() {
  local u src dst state tmp content mode ack
  mode=dry-run
  [ "$APPLY" = 1 ] && mode=apply
  if [ "$mode" = apply ]; then
    require_apply_ack
  fi
  ack=${APPLY_ACK:-$(policy_ack)}
  for u in $SYSTEMD_UNITS; do
    src=$(systemd_src "$u")
    dst="$SYSTEMD_DIR/$u"
    [ -r "$src" ] || { echo "找不到 systemd 源文件: $src" >&2; exit 1; }
    content=$(cat "$src")
    if [ "$u" = bridge-disk-retention.service ]; then
      content=$(systemd_render_service "$mode" "$ack") || exit 1
    fi
    if [ "$DRY_RUN" = 1 ]; then
      if [ -f "$dst" ]; then
        if [ "$(cat "$dst")" = "$content" ]; then state=unchanged; else state=update; fi
      else
        state=create
      fi
      echo "[dry-run] would $state: $dst（模式 $mode）"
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
    if activation_wanted; then
      echo "[dry-run] would run: systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer"
    else
      echo "[dry-run] timer activation skipped（自定义 --systemd-dir；--activate 可强制）"
    fi
  elif activation_wanted; then
    command -v systemctl >/dev/null 2>&1 || {
      echo "ERROR: 找不到 systemctl，无法激活 timer（用 --no-activate 只写 units）" >&2
      exit 1
    }
    echo "激活 user timer：systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer"
    systemctl --user daemon-reload || {
      echo "ERROR: systemctl --user daemon-reload 失败；units 已写但 timer 未激活" >&2
      exit 1
    }
    systemctl --user enable --now bridge-disk-retention.timer || {
      echo "ERROR: systemctl --user enable --now bridge-disk-retention.timer 失败；units 已写但 timer 未激活" >&2
      exit 1
    }
    echo "已激活：bridge-disk-retention.timer"
  else
    echo "下一步（user unit）：systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer"
  fi
}

systemd_disable() {
  local u dst
  if [ "$DRY_RUN" != 1 ] && activation_wanted && command -v systemctl >/dev/null 2>&1; then
    systemctl --user disable --now bridge-disk-retention.timer 2>/dev/null || true
  fi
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
    if activation_wanted; then
      echo "[dry-run] would run: systemctl --user disable --now bridge-disk-retention.timer"
    else
      echo "[dry-run] timer deactivation skipped（自定义 --systemd-dir；--activate 可强制）"
    fi
  elif activation_wanted; then
    echo "已停用：bridge-disk-retention.timer（若 user manager 可用）"
  else
    echo "下一步（user unit）：systemctl --user disable --now bridge-disk-retention.timer"
  fi
}

systemd_status() {
  local u src dst expected mode line ack
  for u in $SYSTEMD_UNITS; do
    src=$(systemd_src "$u")
    dst="$SYSTEMD_DIR/$u"
    expected=$src
    if [ "$u" = bridge-disk-retention.service ] && [ -f "$dst" ]; then
      line=$(grep -E '^ExecStart=' "$dst" | tail -1 || true)
      mode=dry-run
      case "$line" in *--apply*) mode=apply ;; esac
      ack=$(printf '%s\n' "$line" | sed -n 's/.*--apply-ack[ =]\([^ ]*\).*/\1/p')
      expected=$(systemd_render_service "$mode" "$ack" 2>/dev/null) || expected=""
    fi
    if [ -f "$dst" ]; then
      if [ -n "$expected" ] && [ "$(cat "$dst")" = "$expected" ]; then
        if [ "$u" = bridge-disk-retention.service ]; then
          echo "installed: $dst（${mode} 模式，与期望一致）"
        else
          echo "installed: $dst（与期望一致）"
        fi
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
  if [ "$APPLY" = 1 ]; then
    if [ "$REQUIRE_ACTIVE_TIMER" = 1 ] || activation_wanted; then
      command -v systemctl >/dev/null 2>&1 || {
        echo "unsafe: 找不到 systemctl，无法证明 timer 已启用" >&2
        exit 1
      }
      systemctl --user is-enabled --quiet bridge-disk-retention.timer || {
        echo "unsafe: bridge-disk-retention.timer 未 enabled（apply 不会运行）" >&2
        exit 1
      }
      systemctl --user is-active --quiet bridge-disk-retention.timer || {
        echo "unsafe: bridge-disk-retention.timer 未 active（apply 不会运行）" >&2
        exit 1
      }
      echo "timer active: bridge-disk-retention.timer"
    fi
  fi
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
