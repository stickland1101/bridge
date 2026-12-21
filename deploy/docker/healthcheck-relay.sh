#!/bin/sh
# 分发端健康检查：每个注册端口的 /v1/health 都能响应才算健康（空载也是 200）。
#
# 单 group 部署沿用 RELAY_LISTEN；合并后的多 group 部署用逗号分隔的
# RELAY_HEALTH_PORTS（例如 18881；三组全开时为 18880,18881,18882，必须与 canonical 规格一致）。任何一个端口不通即判不健康，
# 避免“主 group 活着、colab group 悄悄没起来”被误报为正常。
set -eu
# 策略目录存在但当前 uid 不可读时直接判不健康（2026-12-16 静默降级事故）。
# 独立单后端部署默认没有这个目录，不存在仍视为正常。
POLICY_DIR="${RELAY_POLICY_DIR:-${HOME:-/home/bridge}/.config/bridge/executors}"
if [ -d "$POLICY_DIR" ]; then
	if [ ! -r "$POLICY_DIR" ] || [ ! -x "$POLICY_DIR" ] || ! ls -A "$POLICY_DIR" >/dev/null 2>&1; then
		echo "relay healthcheck: ERROR: policy dir unreadable: $POLICY_DIR (uid=$(id -u 2>/dev/null || echo '?'))" >&2
		exit 1
	fi
elif [ -n "${RELAY_POLICY_DIR:-}" ] || [ -e "$POLICY_DIR" ] || [ -L "$POLICY_DIR" ]; then
	echo "relay healthcheck: ERROR: RELAY_POLICY_DIR not a readable directory: $POLICY_DIR" >&2
	exit 1
else
	access_err=$(LC_ALL=C ls -ld "$POLICY_DIR" 2>&1 >/dev/null || true)
	case "$access_err" in
		*': No such file or directory') ;;
		*)
			echo "relay healthcheck: ERROR: cannot access policy dir: $POLICY_DIR ($access_err)" >&2
			exit 1 ;;
	esac
fi
ports="${RELAY_HEALTH_PORTS:-}"
if [ -z "$ports" ]; then
	listen="${RELAY_LISTEN:-:8780}"
	ports="${listen##*:}"
	[ -n "$ports" ] || ports=8780
fi
old_ifs=$IFS
IFS=', '
for port in $ports; do
	[ -n "$port" ] || continue
	wget -q -T 2 -O /dev/null "http://127.0.0.1:${port}/v1/health" 2>/dev/null || {
		IFS=$old_ifs
		exit 1
	}
done
IFS=$old_ifs
