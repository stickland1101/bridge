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
# 回滚：
#   sudo docker compose -f deploy/docker/compose.control.yml down
#   crontab 恢复备份：crontab ~/.local/state/bridge/crontab.bak-<日期>
#   1 分钟内 cron 会把宿主进程全部拉回；relay/dash 用回 run-control-docker.sh。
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
# laneq owner 仅在 0600 laneq.env 已就绪时随全栈启动（默认 prod 无该文件则
# 保持既有行为；文件存在但权限不安全时在停旧服务前 fail-closed）。
LANEQ_ENV_FILE=/home/collin/.config/bridge/laneq.env
LANEQ_COMPOSE_ARGS=()
if [ -e "$LANEQ_ENV_FILE" ]; then
  if [ ! -f "$LANEQ_ENV_FILE" ] || [ ! -r "$LANEQ_ENV_FILE" ]; then
    log "ERROR: laneq env-file 不是可读普通文件: $LANEQ_ENV_FILE；未停止旧服务" >&2
    exit 2
  fi
  LANEQ_MODE=$(stat -c '%a' "$LANEQ_ENV_FILE" 2>/dev/null || true)
  case "$LANEQ_MODE" in
    600|400) LANEQ_COMPOSE_ARGS=(--profile laneq) ;;
    *) log "ERROR: laneq env-file 权限必须是 0600/0400（当前 ${LANEQ_MODE:-unknown}）: $LANEQ_ENV_FILE；未停止旧服务" >&2; exit 2 ;;
  esac
fi

# 先确认仓内 override 源文件、Compose bind 与 BLOCKED_TOOLS，再动现有服务。
log "=== 0a. mcp-relay override 静态校验（破坏性步骤之前）==="
python3 deploy/check_mcp_relay_override.py

SUDO="sudo"
$SUDO -v
STATE="$HOME/.local/state/bridge"
mkdir -p "$STATE"

log "=== 0. 当前会话（切之前先看一眼）==="
~/.local/bin/bridge sched leases 2>&1 | head -15 || true

log "=== 1. 停旧的 systemd / 容器 / 宿主进程 ==="
$SUDO systemctl stop bridge-relay 2>/dev/null || true
$SUDO systemctl disable bridge-relay 2>/dev/null || true
# reconciler-owner 随 compose 默认常驻；停掉宿主同名 unit，避免两个单写者
# 抢 SQLite writer lock / 重复 tick。
$SUDO systemctl stop bridge-reconciler-owner.service 2>/dev/null || true
$SUDO systemctl disable bridge-reconciler-owner.service 2>/dev/null || true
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
log "=== 1b. 停旧 retention 双写手（统一 disk-retention 为唯一破坏性 writer）==="
bash deploy/retention-converge.sh || {
  log "ERROR: 旧 retention 调度收敛失败； refusing to leave dual writers" >&2
  exit 1
}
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

# collect-dash：systemd user timer 优先，不可用才回退仓内 cron 文件；
# 安装/激活失败是部署失败，不静默。切换顺序是先证新 timer active，再移除旧 cron。
log "=== 2b. collect-dash 调度（幂等 ensure，systemd timer 优先）==="
bash deploy/collect-dash-cron/deploy-ensure.sh --log "$STATE/collect-dash.cron.log"

# 统一磁盘保留：默认按 policy apply_gate.ack 启用 --apply 接线（显式 ack 门 +
# per-run heartbeat + escape switch）；仅当显式设置 BRIDGE_DISK_RETENTION_APPLY_ACK=""
# 时才只安装 dry-run 预览。shell env 优先于 control.env 同名键，未设则用 policy ack。
# ack 必须与 policy 一致，否则安装器 rc=2 零写入；重复执行原子覆盖同一目标。
RETENTION_POLICY_ACK=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8")).get("apply_gate",{}).get("ack",""))' deploy/disk-retention-policy.json)
RETENTION_ACK=""
if [ -n "${BRIDGE_DISK_RETENTION_APPLY_ACK+x}" ]; then
  RETENTION_ACK="$BRIDGE_DISK_RETENTION_APPLY_ACK"
  RETENTION_ACK_SOURCE=env
elif grep -qE '^[[:space:]]*BRIDGE_DISK_RETENTION_APPLY_ACK=' "$ENV_FILE"; then
  RETENTION_ACK=$(sed -n 's/^[[:space:]]*BRIDGE_DISK_RETENTION_APPLY_ACK=//p' "$ENV_FILE" | tail -1)
  RETENTION_ACK_SOURCE=control.env
else
  RETENTION_ACK="$RETENTION_POLICY_ACK"
  RETENTION_ACK_SOURCE=policy
fi
RETENTION_MODE_ARGS=()
RETENTION_MODE=dry-run
if [ -n "$RETENTION_ACK" ]; then
  RETENTION_MODE_ARGS=(--apply --apply-ack "$RETENTION_ACK")
  RETENTION_MODE=apply
fi
if [ "$RETENTION_MODE" = dry-run ]; then
  log "  NOTE: BRIDGE_DISK_RETENTION_APPLY_ACK 显式置空（$RETENTION_ACK_SOURCE）：只安装 dry-run 调度（写 quiet shadow records，不删除任何文件）"
fi
log "=== 2c. disk-retention cron（幂等安装，模式 $RETENTION_MODE，ack 来源 $RETENTION_ACK_SOURCE）==="
$SUDO bash deploy/disk-retention-cron/install.sh --enable \
  ${RETENTION_MODE_ARGS[@]+"${RETENTION_MODE_ARGS[@]}"} \
  --log "$STATE/disk-retention.log"

log "=== 3. 构建镜像并启动（--env-file $ENV_FILE）==="
$SUDO docker build -f deploy/docker/Dockerfile --target control \
  --build-arg VERSION="$CONTROL_VERSION" \
  -t "$CONTROL_IMAGE" .
$SUDO docker compose -f deploy/docker/compose.control.yml --env-file "$ENV_FILE" "${LANEQ_COMPOSE_ARGS[@]}" up -d

log "=== 4. 自检 ==="
sleep 10
$SUDO docker compose -f deploy/docker/compose.control.yml --env-file "$ENV_FILE" ps
# 端口自检只看 C6 后仍应存在的组：18881/19002（agent 组 18880/19001 已随
# agent.json 删除停用，2026-11-28 C6；显式恢复 agent 组时把它们加回本列表）。
for p in 18990 18995 18771 8765 8767 18881 19002; do
  if ss -tln 2>/dev/null | grep -q ":$p "; then log "  port $p OK"; else log "  port $p MISSING"; fi
done
curl -fsS http://127.0.0.1:18995/healthz >/dev/null 2>&1 && log "  mcp-bridge /healthz OK" || log "  mcp-bridge /healthz FAIL"

log "=== 4b. collect-dash 调度结构检查（失败即部署失败）==="
if ! bash deploy/collect-dash-cron/deploy-ensure.sh --check --no-db-check; then
  log "ERROR: collect-dash 调度检查失败；部署不算完成" >&2
  exit 1
fi
log "  collect-dash scheduler OK"
log "=== 4b2. collect-dash DB freshness（首次部署可无 DB：只告警）==="
if bash deploy/collect-dash-cron/deploy-ensure.sh --check; then
  log "  collect-dash DB freshness OK"
else
  log "  WARN: collect-dash DB freshness 未通过（首次部署 DB 可能尚未建立；调度安装已在 2b 验证）"
fi

log "=== 4c. disk-retention cron + smoke 检查（失败即部署失败）==="
RETENTION_CHECK_ARGS=()
# apply 模式必须证明首轮真跑（mode=apply heartbeat）；只在文件已存在时
# 才 --require-fresh 会让“装好但从未运行”的 apply 接线通过部署。
if [ "$RETENTION_MODE" = apply ] || [ -f "$STATE/disk-retention-heartbeat.json" ]; then
  RETENTION_CHECK_ARGS=(--require-fresh)
fi
if $SUDO bash deploy/disk-retention-cron/install.sh --check \
    ${RETENTION_MODE_ARGS[@]+"${RETENTION_MODE_ARGS[@]}"} \
    ${RETENTION_CHECK_ARGS[@]+"${RETENTION_CHECK_ARGS[@]}"}; then
  log "  disk-retention cron + smoke OK（模式 $RETENTION_MODE）"
else
  log "  ERROR: disk-retention check 失败；部署不算完成（未删除任何文件）" >&2
  exit 1
fi
curl -fsS http://127.0.0.1:18881/v1/health >/dev/null 2>&1 && log "  relay 18881 /v1/health OK" || log "  relay 18881 /v1/health FAIL"
if [ "${#LANEQ_COMPOSE_ARGS[@]}" -gt 0 ]; then
  curl -fsS http://127.0.0.1:8790/healthz >/dev/null 2>&1 && log "  laneq serve 8790 /healthz OK" || log "  laneq serve 8790 /healthz FAIL"
  curl -fsS http://127.0.0.1:8791/healthz >/dev/null 2>&1 && log "  laneq sink 8791 /healthz OK" || log "  laneq sink 8791 /healthz FAIL"
fi
# reconciler-owner 必须已经跑出新鲜 shadow tick 并写入 five-table rows；
# 否则不能宣称默认部署完成。
if $SUDO docker compose -f deploy/docker/compose.control.yml --env-file "$ENV_FILE" \
    exec -T reconciler-owner /usr/local/bin/healthcheck-reconciler-owner; then
  log "  reconciler-owner fresh shadow tick + rows OK"
else
  log "ERROR: reconciler-owner health/tick check failed; refusing to claim deploy complete"
  exit 1
fi
log "=== 5. mcp-relay override 固化校验（失败即整脚本失败）==="
$SUDO python3 deploy/check_mcp_relay_override.py --live || {
  log "ERROR: mcp-relay override --live 校验失败；检查只读 bind、工具表与 BLOCKED_TOOLS，请按 README 重建后重试"
  exit 1
}
log "=== 6. 镜像保留（线上+2 回滚，删更旧；显式 --apply，失败非致命）==="
# 逃生开关 BRIDGE_IMAGE_RETENTION_DISABLED=1|true|yes|on 时传 --disabled（零动作）。
# 仅按当前 docker ps 判线上，判不了/无 docker 的仓库整组跳过。
IMAGE_RETENTION_ARGS=(--apply)
case "$(printf '%s' "${BRIDGE_IMAGE_RETENTION_DISABLED:-}" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) IMAGE_RETENTION_ARGS+=(--disabled) ;;
esac
$SUDO python3 deploy/image-retention.py "${IMAGE_RETENTION_ARGS[@]}" || \
  log "WARN: image-retention 失败（非致命；镜像保留现状，下次部署重试）"
log "done. 日志：sudo docker compose -f deploy/docker/compose.control.yml logs -f <service>"
