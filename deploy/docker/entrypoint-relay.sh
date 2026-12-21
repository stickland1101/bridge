#!/bin/sh
# 分发端（relay）容器入口。
#
# 只做三件事：读密钥、把环境变量拼成 relay 参数、exec 成 PID 1。
# 密钥支持明文 RELAY_TOKEN 或 RELAY_TOKEN_FILE（Docker secret / 挂载文件）。
#
# 合并模式优先：策略目录里有带 listen.relay 的策略时，直接跑合并 relay
# （executor relay -all），不再走旧的单后端 relay。见下。
set -eu

log() { printf '%s relay-entrypoint: %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }
die() { log "ERROR: $*"; exit 1; }

# --- 合并模式优先：策略目录里有 listen.relay 即为合并部署 ---
# 2026-11-29 事故：旧入口丢弃 Cmd、只跑单后端 relay，从不加载 colab group；
# 用它重建 bridge-relay 后 19002-19005 与 18881 全灭。入口必须认出合并部署
# 并让路，而不是静默降级。策略目录可由 RELAY_POLICY_DIR 覆盖；控制/状态
# 文件路径可由 RELAY_CONTROL / RELAY_STATUS 覆盖。合并模式下密钥走各策略
# 的 token_file，不需要 RELAY_TOKEN。
POLICY_DIR="${RELAY_POLICY_DIR:-${HOME:-/home/bridge}/.config/bridge/executors}"
BIN="${BRIDGE_BIN:-/usr/local/bin/bridge}"

# 2026-12-16 事故：镜像默认 uid 10001 读不了宿主 0700 策略目录，旧入口把
# 目录访问错误吞掉（grep 2>/dev/null）后静默降级为单后端。只要策略目录
# 存在/被显式指定，就必须可读且可遍历；文件不可读也必须立即失败退出，
# 绝不能继续走下面的单后端分支。
fail_policy_dir() {
  uid=$(id -u 2>/dev/null || echo '?')
  die "$*（policy_dir=$POLICY_DIR uid=$uid）；拒绝静默降级为单后端。合并部署请保持 user 1000:1000（compose.control.yml 已固定）"
}

merged=0
if [ -d "$POLICY_DIR" ]; then
  if [ ! -r "$POLICY_DIR" ] || [ ! -x "$POLICY_DIR" ] || ! ls -A "$POLICY_DIR" >/dev/null 2>&1; then
    fail_policy_dir "strategy executors directory is unreadable"
  fi
  # 显式配置策略目录（控制面固定）即要求合并模式；由 Go 解析完整策略，
  # 空目录/坏策略也不能回退成单后端。只有缺省路径才自动检测模式。
  if [ -n "${RELAY_POLICY_DIR:-}" ]; then
    merged=1
  fi
  for f in "$POLICY_DIR"/*.json; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    case "${f##*/}" in *.bak*) continue ;; esac
    [ ! -d "$f" ] || continue
    if [ ! -f "$f" ] || [ ! -r "$f" ]; then
      fail_policy_dir "policy file is unreadable: $f"
    fi
    if [ "$merged" -eq 0 ]; then
      if grep -q '"relay"[[:space:]]*:[[:space:]]*[0-9]' "$f"; then
        merged=1
      elif [ "$?" -ne 1 ]; then
        fail_policy_dir "cannot read policy file: $f"
      fi
    fi
  done
else
  # [ -d ] 为假也可能是父目录不可遍历。仅允许真正缺失的默认路径回退。
  access_err=$(LC_ALL=C ls -ld "$POLICY_DIR" 2>&1 >/dev/null || true)
  if [ -z "${RELAY_POLICY_DIR:-}" ]; then
    case "$access_err" in
      *': No such file or directory') access_err=missing-default ;;
    esac
  fi
  if [ "$access_err" != missing-default ]; then
    fail_policy_dir "cannot access policy directory: ${access_err:-not a directory}"
  fi
fi

if [ "$merged" -eq 1 ]; then
  CONTROL="${RELAY_CONTROL:-/home/bridge/.local/state/bridge/relay-control.json}"
  STATUS="${RELAY_STATUS:-/home/bridge/.local/state/bridge/relay-status.json}"
  set -- executor relay -all -dir "$POLICY_DIR" -control "$CONTROL" -status "$STATUS"
  if [ -n "${RELAY_MAX_CONNS:-}" ]; then
    set -- "$@" -max-conns "$RELAY_MAX_CONNS"
  fi
  log "using policies in $POLICY_DIR, starting executor relay -all"
  exec "$BIN" "$@"
fi

token="${RELAY_TOKEN:-}"
if [ -z "$token" ] && [ -n "${RELAY_TOKEN_FILE:-}" ]; then
  [ -r "$RELAY_TOKEN_FILE" ] || die "RELAY_TOKEN_FILE not readable: $RELAY_TOKEN_FILE"
  token=$(tr -d '\r\n' < "$RELAY_TOKEN_FILE")
fi
[ -n "$token" ] || die "set RELAY_TOKEN or RELAY_TOKEN_FILE (>=24 chars)"
[ "${#token}" -ge 24 ] || die "RELAY_TOKEN too short: ${#token} chars (need >=24)"
export RELAY_TOKEN="$token"

listen="${RELAY_LISTEN:-:8780}"
backends="${RELAY_BACKENDS:-${RELAY_BACKEND:-agent=:19001}}"

set -- relay -listen "$listen" -token-env RELAY_TOKEN
if [ -n "${RELAY_MAX_CONNS:-}" ]; then
  set -- "$@" -max-conns "$RELAY_MAX_CONNS"
fi

# 后端列表接受逗号、分号、空白分隔；每个 name=addr 透传一个 -backend。
old_ifs=$IFS
IFS=', ;'
count=0
for spec in $backends; do
  [ -n "$spec" ] || continue
  case "$spec" in
    *=*) ;;
    *) IFS=$old_ifs; die "bad RELAY_BACKENDS entry '$spec' (want name=addr)" ;;
  esac
  set -- "$@" -backend "$spec"
  count=$((count + 1))
done
IFS=$old_ifs
[ "$count" -gt 0 ] || die "RELAY_BACKENDS is empty"

log "starting listen=$listen backends=$count max_conns=${RELAY_MAX_CONNS:-default} token_len=${#token}"
exec "$BIN" "$@"
