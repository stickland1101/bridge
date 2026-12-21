#!/usr/bin/env bash
# 启动/守护 Colab 专用的第二条 bridge relay（应急/回滚用）。
#
# 推荐部署已改为“单进程多 group”：bridge executor relay -all 同时托管
# 18880(agent) 与 18881(colab)，容器名仍是 bridge-relay。本脚本只在需要
# 把 colab relay 单独拉起来做隔离/回滚时使用；不要和合并容器同时抢 18881。
# 详见 docs/relay-groups.md。
#
#   deploy/colab-relay.sh start     # 后台启动（幂等）
#   deploy/colab-relay.sh stop
#   deploy/colab-relay.sh status
#   deploy/colab-relay.sh token     # 打印 token 文件路径（不打印 token 本身）
#
# 注意：端口/backend 名/密钥路径现在由执行端策略决定，本脚本只做后台化与
# pidfile，不再自己拼 relay 参数：
#
#   ~/.config/bridge/executors/<name>.json  →  bridge executor apply
#                                           →  bridge executor relay -name colab
#
# 曾经这里用 `-token-env BRIDGE_TOKEN`：环境变量在进程启动时冻结，租约重建
# 轮换 token 后就永远验签不过（端口有人守着、注册永远 401，2026-11-22 事故）。
# 现在一律走 `-token-file`，每轮验签前重读文件。
#
# 关键约束：
#   * 独立 token（默认 ~/.config/bridge/colab.token，0600，≥24 字符）
#   * 只监听 127.0.0.1:18881；backend colab=127.0.0.1:19002（由策略给出）
#   * 绝不重启 :18880 的主 relay，也不碰现有 agent 后端
set -euo pipefail

if [ -z "${BRIDGE_BIN:-}" ]; then
  # 优先用带 executor 子命令的新二进制（/usr/local/bin 里可能还是旧版）
  for c in "$HOME/.local/bin/bridge" /usr/local/bin/bridge; do
    [ -x "$c" ] && { BRIDGE_BIN="$c"; break; }
  done
fi
BRIDGE_BIN="${BRIDGE_BIN:-bridge}"
TOKEN_FILE="${TOKEN_FILE:-$HOME/.config/bridge/colab.token}"
LISTEN="${LISTEN:-127.0.0.1:18881}"
BACKEND="${BACKEND:-colab=127.0.0.1:19002}"
RUN_DIR="${RUN_DIR:-$HOME/.local/state/bridge}"
PIDFILE="$RUN_DIR/colab-relay.pid"
POLICY_NAME="${POLICY_NAME:-colab}"
LOG="${LOG:-$RUN_DIR/colab-relay.log}"

mkdir -p "$RUN_DIR"
chmod 700 "$RUN_DIR" 2>/dev/null || true

ensure_token() {
  if [ ! -s "$TOKEN_FILE" ]; then
    mkdir -p "$(dirname "$TOKEN_FILE")"
    umask 077
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TOKEN_FILE"
    echo "已生成 token：$TOKEN_FILE"
  fi
  chmod 600 "$TOKEN_FILE" 2>/dev/null || true
  local n
  n=$(wc -c < "$TOKEN_FILE")
  if [ "$n" -lt 24 ]; then
    echo "token 太短（$n < 24）：$TOKEN_FILE" >&2
    exit 2
  fi
}

running() {
  [ -s "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null
}

case "${1:-}" in
  start)
    ensure_token
    if running; then
      echo "已运行 pid=$(cat "$PIDFILE")"
      exit 0
    fi
    echo "启动 relay（参数来自策略 ${POLICY_NAME:-colab}）"
    nohup "$BRIDGE_BIN" executor relay -name "${POLICY_NAME:-colab}" \
      >>"$LOG" 2>&1 </dev/null &
    echo $! > "$PIDFILE"
    sleep 1
    if running; then
      echo "ok pid=$(cat "$PIDFILE") log=$LOG"
    else
      echo "启动失败，最近日志：" >&2
      tail -20 "$LOG" >&2 || true
      exit 1
    fi
    ;;
  stop)
    if running; then
      pid=$(cat "$PIDFILE")
      kill "$pid" 2>/dev/null || true
      for _ in $(seq 1 30); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.2
      done
      kill -9 "$pid" 2>/dev/null || true
      echo "已停止 pid=$pid"
    else
      echo "未运行"
    fi
    rm -f "$PIDFILE"
    ;;
  status)
    if running; then
      echo "running pid=$(cat "$PIDFILE") listen=$LISTEN backend=$BACKEND"
      curl -fsS -m 3 "http://$LISTEN/v1/agents" 2>/dev/null || true
      echo
    else
      echo "stopped"
      exit 1
    fi
    ;;
  token)
    echo "$TOKEN_FILE"
    ;;
  *)
    echo "用法: $0 {start|stop|status|token}" >&2
    exit 2
    ;;
esac
