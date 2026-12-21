#!/usr/bin/env bash
# 执行端（bridge-runner.service）的滚动升级：备份 → 原子替换 → 重启 → 验活 → 失败回滚。
#
#   sudo bash deploy/apply-runner.sh [/path/to/new/bridge]
#
# 与控制面的 deploy/apply-v2.sh 对应：那个换 relay（/usr/local/bin/bridge +
# bridge-relay），这个换执行端（/opt/bridge/bridge + bridge-runner）。
#
# ⚠️ 重启执行端会**丢掉正在跑的会话**：会话表在 serve 进程内存里（R2/R3 恢复要
# CRIU 或独立 sessiond，本期不做）。所以：
#   * 挑没人在跑长任务的时候升；
#   * 先 `bridge session ls` 看一眼，有 ACTIVE/PI 会话就等等；
#   * 升完客户端要重新发起会话（会话文件/transcript 还在，能续上上下文）。
set -euo pipefail

NEW=${1:-$(cd "$(dirname "$0")/.." && pwd)/bridge}
DST=/opt/bridge/bridge
SVC=${BRIDGE_SERVICE:-bridge-runner}
BACKUP="$DST.bak.$(date +%Y%m%d-%H%M%S)"
ENVFILE=${BRIDGE_ENV_FILE:-/opt/bridge/bridge.env}
ENV_BACKUP=""

[ "$(id -u)" = 0 ] || { echo "需要 root：sudo bash $0 $NEW"; exit 2; }
[ -x "$NEW" ] || { echo "找不到可执行文件：$NEW（先 make bundle 或 make build）"; exit 2; }
"$NEW" version >/dev/null || { echo "$NEW 无法运行（架构不符？）"; exit 2; }

ACTIVE=$("$NEW" version 2>/dev/null || true)
echo "新二进制：$NEW（$ACTIVE）"
echo "目标：$DST（service=$SVC）"

echo "[1/6] 备份 $DST -> $BACKUP"
cp -a "$DST" "$BACKUP"
if [ -f "$ENVFILE" ]; then
	ENV_BACKUP="$ENVFILE.bak.$(date +%Y%m%d-%H%M%S)"
	cp -a "$ENVFILE" "$ENV_BACKUP"
fi

rollback() {
	echo "!! 验活失败，回滚到 $BACKUP"
	install -m 755 "$BACKUP" "$DST"
	if [ -n "$ENV_BACKUP" ]; then
		cp -a "$ENV_BACKUP" "$ENVFILE"
	fi
	systemctl restart "$SVC" || true
	echo "已回滚。请检查 journalctl -u $SVC -n 100"
	exit 1
}
trap rollback ERR

echo "[2/6] 原子替换二进制"
TMP="$DST.new.$$"
install -m 755 "$NEW" "$TMP"
mv -f "$TMP" "$DST"

echo "[3/6] 补齐动态容量/断线保活配置（只补缺失项，不覆盖已有值）"
ensure_env() {
	key=$1 val=$2
	if ! grep -qE "^[[:space:]]*${key}=" "$ENVFILE" 2>/dev/null; then
		echo "${key}=${val}" >>"$ENVFILE"
		echo "    + ${key}=${val}"
	fi
}
ensure_env BRIDGE_SESSION_MEM_MB 0
ensure_env BRIDGE_SESSION_MEM_RESERVE_MB 0
ensure_env BRIDGE_SESSION_MEM_SAFETY 1.0
ensure_env BRIDGE_SESSION_MEM_WARMUP 30s
ensure_env BRIDGE_SESSION_MAX_CEILING 0
ensure_env BRIDGE_SESSION_MIN 0
ensure_env BRIDGE_SESSION_DETACH_GRACE 90s
ensure_env BRIDGE_SESSION_SUSPEND_TTL 2h

echo "[4/6] 重启执行端（正在跑的会话会被丢弃，见本脚本头部说明）"
systemctl restart "$SVC"

echo "[5/6] 等待执行端重新挂上 relay（最多 60s）"
ok=0
for _ in $(seq 1 60); do
	sleep 1
	systemctl is-active --quiet "$SVC" || continue
	# 反向隧道建立后会打这一行；比 curl 一个不存在的入站端口可靠。
	if journalctl -u "$SVC" --since "-80s" --no-pager 2>/dev/null | grep -q "reverse: connected"; then
		ok=1
		break
	fi
done
if [ "$ok" = 1 ]; then
	echo "    已注册：$(journalctl -u "$SVC" --since "-80s" --no-pager | grep 'reverse: connected' | tail -1)"
else
	echo "    !! 60s 内没看到 reverse: connected"
	rollback
fi

echo "[6/6] 版本与健康"
"$DST" version
# 执行端不监听端口，健康信息看 relay：控制面执行
#   curl -s http://127.0.0.1:18880/v1/agents
echo "完成。控制面用 curl -s http://<relay>/v1/agents 确认 count>=1；"
echo "回滚：sudo install -m 755 $BACKUP $DST && sudo systemctl restart $SVC"
