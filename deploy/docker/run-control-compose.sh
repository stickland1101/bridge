#!/usr/bin/env bash
# 控制面胶水层上 Docker Compose：一次执行，完成迁移。
#
#   bash deploy/docker/run-control-compose.sh
#
# 做什么：
#   1. 先记一笔当前会话（bridge sched leases），确认没有正在跑的关键会话再切；
#      隧道和 relay 重启会有约 30 秒的 MCP / relay 闪断，transcript-sync 重启是安全的。
#   2. 停掉旧拉起源：systemd 的 bridge-relay、user systemd 的 bridge-dash、
#      旧的 bridge-relay / bridge-dash 容器、宿主的 mcp-bridge / ui-proxy /
#      dash-tasks / mcp-relay / transcript-sync / tunnel 进程。
#   3. 注释掉 crontab 里 4 条 bridge keepalive（offload、mcp-bridge、ui-proxy、
#      dash-tasks），colab-lab 的 harness keepalive 不动；先备份 crontab。
#   4. 构建 bridge-control:local 镜像，docker compose --env-file
#      deploy/docker/control.env up -d，自检端口；relay 容器运行环境文件由
#      compose 的 env_file 指定，两类 env 文件缺失都在停止旧服务前报错。
#
# 回滚（镜像标签 + codeg 缓存 acp-remote 二进制一起）：
#   python3 deploy/sync-acp-remote-from-image.py --rollback <本次 sync manifest> --docker "sudo docker"
#   再 sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env up -d --force-recreate
#   或整组停止：sudo docker compose ... down；crontab 恢复备份
#   crontab ~/.local/state/bridge/crontab.bak-<日期>，1 分钟内 cron 拉回宿主进程。
#   构建镜像后会在 compose up 前把镜像内 acp-remote 同步进 codeg 缓存
#   （~/.local/share/codeg/acp-binaries/<agent>/<version>/<platform>/acp-remote，
#   至少 pi-remote），并写出唯一 manifest 供上述回滚使用；
#   可用 ACP_SYNC_MANIFEST 覆盖 manifest 路径。
set -euo pipefail
cd "$(dirname "$0")/../.."

log() { echo "[$(date '+%F %T')] $*"; }

# compose 插值变量文件固定从 control.env 读取，避免漏掉镜像/版本后悄悄回到
# 旧镜像或默认值（reports/cred-enable-reaudit-20261214.md 要求 mandatory）。
ENV_FILE="${BRIDGE_CONTROL_ENV_FILE:-deploy/docker/control.env}"
if [ ! -f "$ENV_FILE" ] || [ ! -r "$ENV_FILE" ]; then
  log "ERROR: compose 变量文件缺失或不可读: $ENV_FILE；请参照 deploy/docker/control.env.example" >&2
  exit 2
fi
# 与 compose.control.yml 的 relay.env_file 一致，仅校验，不读取到 shell。
RELAY_ENV_FILE=/home/collin/.config/bridge/relay.env
if [ ! -f "$RELAY_ENV_FILE" ] || [ ! -r "$RELAY_ENV_FILE" ]; then
  log "ERROR: relay env-file 缺失或不可读: $RELAY_ENV_FILE；未停止旧服务" >&2
  exit 2
fi
CONTROL_IMAGE=$(sed -n 's/^[[:space:]]*BRIDGE_CONTROL_IMAGE=//p' "$ENV_FILE" | tail -1)
CONTROL_IMAGE="${CONTROL_IMAGE:-bridge-control:local}"
CONTROL_VERSION=$(sed -n 's/^[[:space:]]*BRIDGE_VERSION=//p' "$ENV_FILE" | tail -1)
CONTROL_VERSION="${CONTROL_VERSION:-dev}"

# 先确认仓内 override 源文件、Compose bind 与 BLOCKED_TOOLS，再动现有服务。
log "=== 0a. mcp-relay override 静态校验（破坏性步骤之前）==="
python3 deploy/check_mcp_relay_override.py

SUDO="sudo"
$SUDO -v
STATE="$HOME/.local/state/bridge"
mkdir -p "$STATE"
# 每次部署唯一 manifest：记录旧/新镜像 ID 与每个 acp-remote 缓存文件的备份。
SYNC_MANIFEST="${ACP_SYNC_MANIFEST:-$STATE/acp-remote-sync-$(date +%Y%m%d-%H%M%S)-$$.json}"
CODEG_ACP_BINARIES="${CODEG_ACP_BINARIES:-$HOME/.local/share/codeg/acp-binaries}"

log "=== 0. 当前会话（切之前先看一眼）==="
~/.local/bin/bridge sched leases 2>&1 | head -15 || true

log "=== 1. 停旧的 systemd / 容器 / 宿主进程 ==="
$SUDO systemctl stop bridge-relay 2>/dev/null || true
$SUDO systemctl disable bridge-relay 2>/dev/null || true
systemctl --user stop bridge-dash 2>/dev/null || true
systemctl --user disable bridge-dash 2>/dev/null || true
for c in bridge-relay bridge-dash bridge-colab-relay; do
  $SUDO docker rm -f "$c" 2>/dev/null || true
done
bash deploy/mcp-bridge-keepalive.sh --stop 2>/dev/null || true
bash deploy/ui-proxy-keepalive.sh --stop 2>/dev/null || true
bash deploy/dash-tasks-keepalive.sh --stop 2>/dev/null || true
for pf in mcp-relay.pid mcp-tunnel.pid claude-transcript-sync.pid; do
  if [ -s "$STATE/$pf" ]; then
    kill "$(cat "$STATE/$pf")" 2>/dev/null || true
    rm -f "$STATE/$pf"
  fi
done
pkill -f '[c]laude-transcript-sync' 2>/dev/null || true
pkill -f '[c]odeg-mcp-relay' 2>/dev/null || true
sleep 3
for p in 18990 18995 18771 8765 8767 18881 19002; do
  if ss -tln 2>/dev/null | grep -q ":$p "; then log "  WARN port $p still in use"; else log "  port $p free"; fi
done

log "=== 2. 注释掉 4 条 bridge keepalive cron（备份先行）==="
crontab -l > "$STATE/crontab.bak-$(date +%F)" 2>/dev/null || true
crontab -l 2>/dev/null | sed \
  -e 's|^\(\* \* \* \* \* /bin/bash /home/collin/bridge/deploy/offload-keepalive.sh\)|# containerized: \1|' \
  -e 's|^\(\* \* \* \* \* /bin/bash /home/collin/bridge/deploy/mcp-bridge-keepalive.sh\)|# containerized: \1|' \
  -e 's|^\(\* \* \* \* \* /bin/bash /home/collin/bridge/deploy/ui-proxy-keepalive.sh\)|# containerized: \1|' \
  -e 's|^\(\* \* \* \* \* /bin/bash /home/collin/bridge/deploy/dash-tasks-keepalive.sh\)|# containerized: \1|' \
  | crontab -
crontab -l | grep -E "keepalive" || log "  no keepalive cron left (colab harness untouched above)"

log "=== 3. 构建镜像并启动（--env-file $ENV_FILE）==="
OLD_CONTROL_IMAGE_ID="$($SUDO docker image inspect --format '{{.Id}}' "$CONTROL_IMAGE" 2>/dev/null || true)"
$SUDO docker build -f deploy/docker/Dockerfile --target control \
  --build-arg VERSION="$CONTROL_VERSION" \
  -t "$CONTROL_IMAGE" .
# 先把新镜像里的 acp-remote 备份并原子同步进 codeg 缓存（至少 pi-remote），
# 失败则恢复旧镜像标签并终止，不启动半新半旧的部署。
SYNC_ARGS=(--image "$CONTROL_IMAGE" --cache-root "$CODEG_ACP_BINARIES"
  --manifest-out "$SYNC_MANIFEST" --docker "$SUDO docker")
if [ -n "$OLD_CONTROL_IMAGE_ID" ]; then
  SYNC_ARGS+=(--previous-image-id "$OLD_CONTROL_IMAGE_ID")
fi
if ! python3 deploy/sync-acp-remote-from-image.py "${SYNC_ARGS[@]}"; then
  log "ERROR: acp-remote 缓存同步失败；恢复旧镜像标签（若存在）并终止"
  if [ -n "$OLD_CONTROL_IMAGE_ID" ]; then
    $SUDO docker tag "$OLD_CONTROL_IMAGE_ID" "$CONTROL_IMAGE" || true
  fi
  exit 1
fi
log "  acp-remote sync manifest: $SYNC_MANIFEST"
if ! $SUDO docker compose -f deploy/docker/compose.control.yml --env-file "$ENV_FILE" up -d; then
  log "ERROR: compose up 失败，按 manifest 回滚镜像标签+acp-remote 二进制: $SYNC_MANIFEST"
  python3 deploy/sync-acp-remote-from-image.py --rollback "$SYNC_MANIFEST" \
    --docker "$SUDO docker" || log "  WARN: 自动回滚失败，请人工按 manifest 处理: $SYNC_MANIFEST"
  exit 1
fi

log "=== 4. 自检 ==="
sleep 10
$SUDO docker compose -f deploy/docker/compose.control.yml --env-file "$ENV_FILE" ps
# 端口自检只看 C6 后仍应存在的组：18881/19002（agent 组 18880/19001 已随
# agent.json 删除停用，2026-11-28 C6；显式恢复 agent 组时把它们加回本列表）。
for p in 18990 18995 18771 8765 8767 18881 19002; do
  if ss -tln 2>/dev/null | grep -q ":$p "; then log "  port $p OK"; else log "  port $p MISSING"; fi
done
curl -fsS http://127.0.0.1:18995/healthz >/dev/null 2>&1 && log "  mcp-bridge /healthz OK" || log "  mcp-bridge /healthz FAIL"
curl -fsS http://127.0.0.1:18881/v1/health >/dev/null 2>&1 && log "  relay 18881 /v1/health OK" || log "  relay 18881 /v1/health FAIL"
log "=== 5. mcp-relay override 固化校验（失败即整脚本失败）==="
$SUDO python3 deploy/check_mcp_relay_override.py --live || {
  log "ERROR: mcp-relay override --live 校验失败；检查只读 bind、工具表与 BLOCKED_TOOLS，请按 README 重建后重试"
  exit 1
}
log "done. acp-remote sync manifest=$SYNC_MANIFEST"
log "回滚（镜像+二进制）：python3 deploy/sync-acp-remote-from-image.py --rollback '$SYNC_MANIFEST' --docker 'sudo docker' && sudo docker compose -f deploy/docker/compose.control.yml --env-file '$ENV_FILE' up -d --force-recreate"
log "日志：sudo docker compose -f deploy/docker/compose.control.yml logs -f <service>"
