#!/usr/bin/env bash
# 纯二进制安装器 —— 不依赖 Docker / 容器运行时。
# 随 make bundle 的产物一起分发，在目标机上以 root 运行。
#
# 唯一挂载方式：反向隧道。执行端主动外连 relay，不监听入站端口、不需要证书。
#
# 用法：
#   sudo bash install.sh --token <HMAC密钥> --relay wss://relay:8780/v1/tunnel/register [选项]
#
# 选项：
#   --token STR        HMAC 共享密钥（至少 24 字符）。也可设 BRIDGE_TOKEN 环境变量。
#   --relay URL        relay 注册端点：wss://relay:port/v1/tunnel/register（必填）
#   --name NAME        后端名（默认 agent；需与 relay -backend 的名字一致）
#   --roots PATHS      可访问根目录白名单（默认 /work,/tmp）
#   --reconnect DUR    断线重连基础间隔（默认 1s，指数退避封顶 30s）
#   --yes              跳过交互确认
set -euo pipefail

MODE=connect; TOKEN=${BRIDGE_TOKEN:-}; NAME=agent; ROOTS=/work,/tmp
RELAY=""; RECONNECT=1s; YES=0
HERE=$(cd "$(dirname "$0")" && pwd)

die(){ echo "错误: $*" >&2; exit 1; }
while [ $# -gt 0 ]; do
  case "$1" in
    --token) TOKEN=$2; shift 2 ;;
    --relay) RELAY=$2; shift 2 ;;
    --name) NAME=$2; shift 2 ;;
    --roots) ROOTS=$2; shift 2 ;;
    --reconnect) RECONNECT=$2; shift 2 ;;
    --yes) YES=1; shift ;;
    -h|--help) sed -n '2,17p' "$0"; exit 0 ;;
    *) die "未知参数: $1（本版本仅支持反向挂载，--listen/--cert 已移除）" ;;
  esac
done

[ "$(id -u)" = 0 ] || die "需要 root 权限（systemd unit / /opt 安装）"
[ -x "$HERE/bridge" ] || die "分发包里缺少 bridge 二进制: $HERE/bridge"
[ ${#TOKEN} -ge 24 ] || die "BRIDGE_TOKEN 至少 24 字符（当前 ${#TOKEN}）"
[ -n "$RELAY" ] || die "反向挂载需要 --relay URL"
case "$RELAY" in
  ws://*|wss://*) ;;
  *) die "--relay 必须是 ws:// 或 wss:// 地址" ;;
esac

UNIT_SRC="$HERE/bridge-runner-connect.service"
[ -f "$UNIT_SRC" ] || die "缺少 unit 文件: $UNIT_SRC"

echo "== 安装配置 =="
echo "  模式:   connect（反向挂载，唯一模式）"
echo "  后端名: $NAME"
echo "  relay:  $RELAY"
echo "  根目录: $ROOTS"
echo "  密钥:   ${TOKEN:0:4}****（长度 ${#TOKEN}）"
[ "$YES" = 1 ] || { read -rp "确认安装? [y/N] " a; [ "$a" = y ] || [ "$a" = Y ] || exit 0; }

# 1. 用户与目录
id runner >/dev/null 2>&1 || useradd -r -m -d /home/runner -s /usr/sbin/nologin -u 10001 runner
install -d -m 755 /opt/bridge/data /work
chown -R runner:runner /opt/bridge/data /work /home/runner

# 2. 二进制（原子替换）
install -m 755 "$HERE/bridge" /opt/bridge/bridge.new
mv -f /opt/bridge/bridge.new /opt/bridge/bridge

# 3. 环境变量文件（600）
umask 077
cat > /opt/bridge/bridge.env <<EOF
BRIDGE_TOKEN=$TOKEN
BRIDGE_NAME=$NAME
BRIDGE_ROOTS=$ROOTS
BRIDGE_RELAY_URL=$RELAY
BRIDGE_RECONNECT_DELAY=$RECONNECT
BRIDGE_MAX_JOBS=0
# 0=不设固定回退帽；动态容量直接按实测内存/cgroup 与失败信号准入。
BRIDGE_MAX_SESSIONS=0
BRIDGE_SESSION_MEM_MB=0
BRIDGE_SESSION_MEM_RESERVE_MB=0
BRIDGE_SESSION_MEM_SAFETY=1.0
BRIDGE_SESSION_MEM_WARMUP=30s
BRIDGE_SESSION_MAX_CEILING=0
BRIDGE_SESSION_MIN=0
BRIDGE_SESSION_CAPACITY_REFRESH=5s
BRIDGE_SESSION_DETACH_GRACE=90s
BRIDGE_SESSION_SUSPEND_TTL=2h
BRIDGE_SESSION_IDLE=45m
BRIDGE_TIMEOUT=20m
BRIDGE_MAX_OUTPUT=8388608
# 直接销毁（A 级）：会话 destroy() 内同步补杀逃出 leader 进程组的进程。
# 默认 dry-run（只记日志不杀），先跑 7 天、人工确认预测与 ps 一致后再翻为 false。
BRIDGE_DESTROY_DRY_RUN=true
BRIDGE_DESTROY_MAX_PGIDS=0
EOF
chmod 600 /opt/bridge/bridge.env

# 4. systemd unit
install -m 644 "$UNIT_SRC" /etc/systemd/system/bridge-runner.service
systemctl daemon-reload
systemctl enable bridge-runner >/dev/null 2>&1 || true
# 旧版本用 systemctl set-property 留下的 MemoryMax/MemoryHigh drop-in 不会因为
# 替换 unit 自动消失；显式改成 infinity，动态容量才不会被旧的静态限额卡住。
systemctl set-property bridge-runner.service MemoryMax=infinity MemoryHigh=infinity >/dev/null 2>&1 || true
systemctl restart bridge-runner
sleep 3

# 5. 自检
echo "== 自检 =="
systemctl is-active bridge-runner || { echo "  服务未启动，查看: journalctl -u bridge-runner -n 50"; exit 1; }
echo "  已发起外连注册，检查 relay 侧 /v1/agents 是否见到 name=$NAME"
echo "完成。管理服务: systemctl {status|restart|stop} bridge-runner"
