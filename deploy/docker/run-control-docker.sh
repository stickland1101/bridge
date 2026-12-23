#!/usr/bin/env bash
# 控制端两个 bridge 组件容器化（host 网络，沿用原端口，外部零改动）
# 组件：合并后的 relay（18880+18881 / 19001+19002，单进程多 group）/ dash(8765)
# 面板可停用某个 relay group；控制文件在 ~/.local/state/bridge/relay-control.json。
set -euo pipefail
IMG=${IMG:-bridge-control:2.1.0-relay-groups}
# 首次或升级时先构建镜像（relay target 同时包含 dash 要用的同一个二进制）：
#   sudo docker build -f deploy/docker/Dockerfile --target relay \
#     --build-arg VERSION="$(./bridge version)" -t "$IMG" .
SUDO="sudo"
log(){ echo "[$(date '+%F %T')] $*"; }

# 必须在停止任何旧服务前确认 relay 运行环境文件存在且可读；不要 source 它。
RELAY_ENV_FILE=/home/collin/.config/bridge/relay.env
if [ ! -f "$RELAY_ENV_FILE" ] || [ ! -r "$RELAY_ENV_FILE" ]; then
  log "ERROR: relay env-file 缺失或不可读: $RELAY_ENV_FILE；未停止旧服务" >&2
  exit 2
fi
# 预先认证（交互式；运行时按需提供 sudo 凭据）
sudo -v

# ---------- 停止旧拉起源 ----------
log "=== 1. 停止旧的 systemd / user-systemd / cron 拉起源 ==="
# 主 relay: systemd
$SUDO systemctl stop bridge-relay 2>/dev/null || true
$SUDO systemctl disable bridge-relay 2>/dev/null || true
log "  bridge-relay (systemd) stopped+disabled"
# dash: user systemd
systemctl --user stop bridge-dash 2>/dev/null || true
systemctl --user disable bridge-dash 2>/dev/null || true
pkill -f '[b]ridge dash -listen 127.0.0.1:8765' 2>/dev/null || true
log "  bridge-dash (user systemd) stopped+disabled"
# colab relay: 由 colab-lab keepalive.sh 每分拉起 -> 加守护开关跳过
mkdir -p /home/collin/.local/state/bridge
echo "containerized" > /home/collin/.local/state/bridge/colab-relay.containerized
pkill -f '[b]ridge executor relay -name colab' 2>/dev/null || true
log "  colab executor relay stopped + containerized flag set"

log "=== 1b. 停旧 retention 双写手（统一 disk-retention 为唯一破坏性 writer）==="
bash deploy/retention-converge.sh || {
  log "ERROR: 旧 retention 调度收敛失败； refusing to leave dual writers" >&2
  exit 1
}

# 等端口释放
sleep 3
log "=== 2. 端口检查（应全部空闲）==="
for p in 18880 19001 8765 18881 19002; do
  if ss -tln 2>/dev/null | grep -q ":$p "; then log "  WARN port $p still in use"; else log "  port $p free"; fi
done

# ---------- 清理旧容器 ----------
for c in bridge-relay bridge-dash bridge-colab-relay; do
  $SUDO docker rm -f "$c" 2>/dev/null || true
done

# ---------- 1. 主 relay（单进程、多 group） ----------
# 18880(agent) 和 18881(colab) 由同一个进程托管：各自的 register 端口、
# token 文件与后端端口不变，但不再需要两个容器/两套 supervisor。
# 面板通过 ~/.local/state/bridge/relay-control.json 启停 group。
log "=== 3. 启动合并后的 relay 容器 (18880+18881 / 19001+19002) ==="
[ -f /home/collin/.config/bridge/executors/agent.json ] || {
  log "  ERROR: 缺少 /home/collin/.config/bridge/executors/agent.json"
  log "  合并模式要求主 relay 也走策略目录；先按 docs/relay-groups.md 建好 agent 策略"
  exit 2
}
# 注意：本脚本前置要求 agent.json 存在（缺失即 exit 2），此时 18880 组存在，
# 故此处保留 RELAY_HEALTH_PORTS=18880,18881（2026-11-28 C6 有意保留，不改）。
# agent.json 已删时本脚本不可用，线上实际只剩 18881（见 compose.control.yml）。
# 这些注释必须在命令外：行尾 `\` 续行里的 `#` 会提前结束 docker run。
$SUDO docker run -d --name bridge-relay \
  --restart unless-stopped --init --network host \
  --user 1000:1000 --env-file "$RELAY_ENV_FILE" -e HOME=/home/bridge \
  -e RELAY_POLICY_DIR=/home/bridge/.config/bridge/executors \
  -e RELAY_HEALTH_PORTS=18880,18881 \
  -v /home/collin/.config/bridge:/home/bridge/.config/bridge:ro \
  -v /home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw \
  --read-only --tmpfs /tmp \
  --cap-drop ALL --security-opt no-new-privileges:true \
  --memory "${BRIDGE_RELAY_MEM_LIMIT:-0}" --stop-timeout 15 \
  --health-cmd '/usr/local/bin/healthcheck' --health-interval 15s \
  --health-timeout 3s --health-retries 3 --health-start-period 5s \
  --entrypoint /usr/local/bin/bridge "$IMG" \
  executor relay -all \
    -dir /home/bridge/.config/bridge/executors \
    -control /home/bridge/.local/state/bridge/relay-control.json \
    -status /home/bridge/.local/state/bridge/relay-status.json
log "  bridge-relay started（agent + colab 两个 group）"

# ---------- 2. dash ----------
log "=== 4. 启动 dash 容器 (8765) ==="
# dash 的数据/日志来源：
#   - state 目录 rw：趋势、会话事件、租约、relay 控制/状态；
#   - config 目录 rw：sched/placement/logsources/audit 与宿主共享（placement
#     用 rename 原子写，必须挂目录而不是单文件，否则容器看不到新 inode）；
#   - 其余日志目录只读挂入，让日志页的自动发现能看见它们。
DASH_LOG_MOUNTS=()
for d in /home/collin/.unified-agent /home/collin/bridge-deploy /home/collin/.local/state/bridge-dash-live; do
  [ -d "$d" ] || continue
  case "$d" in
    /home/collin/.unified-agent) dst=/home/bridge/.unified-agent ;;
    /home/collin/bridge-deploy) dst=/home/bridge/bridge-deploy ;;
    *) dst=/home/bridge/.local/state/bridge-dash-live ;;
  esac
  DASH_LOG_MOUNTS+=(-v "$d:$dst:ro")
done

# 本机卡片的数据来源必须仍是“宿主”：默认 PID/cgroup 命名空间会把 local 卡片
# 变成“只能看到容器里的 dash 自己”，进程数、cgroup 水位、本机 kill 全部失真。
# --pid=host 让 /proc 与 kill 覆盖宿主；host cgroup 命名空间 + 只读挂载让
# sched 卡片的 codeg.service 水位可读；os-release 单独挂入，避免发行版显示成镜像。
$SUDO docker run -d --name bridge-dash \
  --restart unless-stopped --init --network host \
  --pid=host --cgroupns=host \
  --user 1000:1000 -e HOME=/home/bridge \
  -e BRIDGE_OS_RELEASE=/host-os-release \
  -e BRIDGE_DASH_SNAPSHOTS_WRITE="${BRIDGE_DASH_SNAPSHOTS_WRITE:-1}" \
  -e BRIDGE_DASH_DB_READ_ENABLE="${BRIDGE_DASH_DB_READ_ENABLE:-0}" \
  -e BRIDGE_DASH_DB_READ_DISABLED="${BRIDGE_DASH_DB_READ_DISABLED:-0}" \
  -v /etc/os-release:/host-os-release:ro \
  -v /sys/fs/cgroup:/sys/fs/cgroup:ro \
  -v /home/collin/.local/state/bridge:/home/bridge/.local/state/bridge \
  -v /home/collin/.config/bridge:/home/bridge/.config/bridge:rw \
  ${DASH_LOG_MOUNTS[@]+"${DASH_LOG_MOUNTS[@]}"} \
  --read-only --tmpfs /tmp \
  --cap-drop ALL --security-opt no-new-privileges:true \
  --memory "${BRIDGE_DASH_MEM_LIMIT:-0}" --stop-timeout 15 \
  --entrypoint /usr/local/bin/bridge "$IMG" \
  dash -listen 127.0.0.1:8765 -interval ${BRIDGE_DASH_INTERVAL:-10} -history 90 -procs 12 \
    -state /home/bridge/.local/state/bridge/dash-history.jsonl \
    -queue-state= \
    -events-file /home/bridge/.local/state/bridge/sessions.jsonl \
    -logs-file /home/bridge/.config/bridge/logsources.json \
    -placement /home/bridge/.config/bridge/placement.json \
    -sched /home/bridge/.config/bridge/sched.json \
    -relay-control /home/bridge/.local/state/bridge/relay-control.json \
    -relay-status /home/bridge/.local/state/bridge/relay-status.json \
    -trust-proxy-auth
log "  bridge-dash started"

log "=== 4b. collect-dash 调度（幂等 ensure，systemd timer 优先）==="
bash deploy/collect-dash-cron/deploy-ensure.sh --log /home/collin/.local/state/bridge/collect-dash.cron.log

# 统一磁盘保留：默认按 policy apply_gate.ack 启用 --apply 接线（显式 ack 门 +
# per-run heartbeat + escape switch）；仅显式设置 BRIDGE_DISK_RETENTION_APPLY_ACK=""
# 才只安装 dry-run 预览。shell env 优先于 control.env 同名键，未设则用 policy ack。
# ack 必须与 policy 一致，否则安装器 rc=2 零写入；重复执行原子覆盖同一目标。
RETENTION_POLICY_ACK=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8")).get("apply_gate",{}).get("ack",""))' deploy/disk-retention-policy.json)
RETENTION_ENV_FILE="${BRIDGE_CONTROL_ENV_FILE:-deploy/docker/control.env}"
RETENTION_ACK=""
if [ -n "${BRIDGE_DISK_RETENTION_APPLY_ACK+x}" ]; then
  RETENTION_ACK="$BRIDGE_DISK_RETENTION_APPLY_ACK"
  RETENTION_ACK_SOURCE=env
elif [ -r "$RETENTION_ENV_FILE" ] && grep -qE '^[[:space:]]*BRIDGE_DISK_RETENTION_APPLY_ACK=' "$RETENTION_ENV_FILE"; then
  RETENTION_ACK=$(sed -n 's/^[[:space:]]*BRIDGE_DISK_RETENTION_APPLY_ACK=//p' "$RETENTION_ENV_FILE" | tail -1)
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
log "=== 4c. disk-retention cron（幂等安装，模式 $RETENTION_MODE，ack 来源 $RETENTION_ACK_SOURCE）==="
$SUDO bash deploy/disk-retention-cron/install.sh --enable \
  ${RETENTION_MODE_ARGS[@]+"${RETENTION_MODE_ARGS[@]}"} \
  --log /home/collin/.local/state/bridge/disk-retention.log

RETENTION_CHECK_ARGS=()
# apply 模式必须证明首轮真跑（mode=apply heartbeat）；只在文件已存在时
# 才 --require-fresh 会让“装好但从未运行”的 apply 接线通过部署。
if [ "$RETENTION_MODE" = apply ] || [ -f /home/collin/.local/state/bridge/disk-retention-heartbeat.json ]; then
  RETENTION_CHECK_ARGS=(--require-fresh)
fi
log "=== 4d. disk-retention cron + smoke 检查（失败即部署失败）==="
if $SUDO bash deploy/disk-retention-cron/install.sh --check \
    ${RETENTION_MODE_ARGS[@]+"${RETENTION_MODE_ARGS[@]}"} \
    ${RETENTION_CHECK_ARGS[@]+"${RETENTION_CHECK_ARGS[@]}"}; then
  log "  disk-retention cron + smoke OK（模式 $RETENTION_MODE）"
else
  log "  ERROR: disk-retention check 失败；部署不算完成（未删除任何文件）" >&2
  exit 1
fi

# 旧的 bridge-colab-relay 容器已在上面 rm -f；回滚时按 docs/relay-groups.md
# 重新用 `executor relay -name colab` 拉起即可。这里不再保留第二个 relay。

sleep 8
log "=== 5. 状态汇总 ==="
$SUDO docker ps --filter name=bridge- --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'

log "=== 6. 镜像保留（线上+2 回滚，删更旧；显式 --apply，失败非致命）==="
IMAGE_RETENTION_ARGS=(--apply)
case "$(printf '%s' "${BRIDGE_IMAGE_RETENTION_DISABLED:-}" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) IMAGE_RETENTION_ARGS+=(--disabled) ;;
esac
$SUDO python3 deploy/image-retention.py "${IMAGE_RETENTION_ARGS[@]}" || \
  log "WARN: image-retention 失败（非致命；镜像保留现状，下次部署重试）"
