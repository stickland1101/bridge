#!/bin/bash
# 保持 Claude offload 的本地常驻件：
#   控制面 codeg-mcp-relay (:18990) + 控制面 bridge mcp-bridge (:18995, WS)
#   控制面 claude-transcript-sync + 执行端路径镜像
#
# 安全加固（2026-12-06）：本脚本曾经维护一条控制面 -> 执行端的 SSH -R
# 反向隧道（8.219.203.228 的 18991/18996）。执行端已下线，隧道唯一用途随之消失，
# 故整段删除：本脚本不再建立任何对外 SSH 反向端口。compose.control.yml 的
# tunnel service 已于 2026-12-02 删除；写死的 path-mirror / 旧主机同样退役，
# 改由配置驱动的 executor-link（bridge executor-link run）承担。若未来恢复执行端，
# 必须重新评估是否需要 -R，不要直接恢复旧转发。
# 由 cron（cron.service，独立于 codeg.service）每分钟拉起，codeg 重启不会带走。
set -u
STATE=/home/collin/.local/state/bridge
mkdir -p "$STATE"
LOCK="$STATE/offload-keepalive.lock"
exec 9>"$LOCK"
flock -n 9 || exit 0
LOG="$STATE/offload-keepalive.log"
log() { printf '%s %s\n' "$(date -Is)" "$*" >> "$LOG"; }

pid_alive() { # pidfile pattern
  local pf=$1 pat=$2 p
  [ -s "$pf" ] || return 1
  p=$(cat "$pf" 2>/dev/null) || return 1
  [ -n "$p" ] && kill -0 "$p" 2>/dev/null || return 1
  tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null | grep -q -- "$pat" || return 1
  return 0
}

# 只查进程存活不够：SSH/relay 半死（假死）时进程还在、端口已不转发，
# 隧道会一直"活着但不可用"。这里补一层 TCP 连通性检查。
tcp_open() { # host port
  timeout 3 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null
}

kill_pidfile() { # pidfile  description
  local pf=$1 what=$2 p
  [ -s "$pf" ] || return 0
  p=$(cat "$pf" 2>/dev/null) || return 0
  [ -n "$p" ] || return 0
  kill "$p" 2>/dev/null && log "killed stale $what pid=$p"
  rm -f "$pf"
}

if ! pid_alive "$STATE/mcp-relay.pid" 'codeg-mcp-relay' || ! tcp_open 127.0.0.1 18990; then
  # 进程不在，或还在但 18990 已不接连接（假死）：清掉再拉起。
  kill_pidfile "$STATE/mcp-relay.pid" relay
  # 历史宿主裸跑路径：relay 默认 MCP_BIN 已改为镜像内路径，这里显式指向
  # 宿主 wrapper（MCP-RELAY-NOTIFY-OVERRIDE-V2）；容器部署走 compose，不走本脚本。
  CODEG_MCP_BIN="${CODEG_MCP_BIN:-/home/collin/.local/bin/codeg-mcp-workspace}" \
  nohup /home/collin/.local/bin/codeg-mcp-relay \
    >> "$STATE/mcp-relay.stdout" 2>&1 < /dev/null 9>&- &
  echo $! > "$STATE/mcp-relay.pid"
  log "started relay pid=$!"
fi

if ! pid_alive "$STATE/claude-transcript-sync.pid" 'claude-transcript-sync'; then
  nohup /home/collin/.local/bin/claude-transcript-sync \
    >> "$STATE/claude-transcript-sync.stdout" 2>&1 < /dev/null 9>&- &
  echo $! > "$STATE/claude-transcript-sync.pid"
  log "started transcript sync pid=$!"
fi

exec 9>&-
