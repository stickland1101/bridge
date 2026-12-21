#!/usr/bin/env bash
# 把 ACP idle 阈值（300s）下发到系统 drop-in 并让 codeg 重新加载。
# 需要 root（/etc/systemd/system 归 root）。会重启 codeg.service，断开在途
# ACP 会话，请择时执行。
set -euo pipefail
SRC="$(cd "$(dirname "$0")" && pwd)/systemd/codeg.service.d/20-acp-idle.conf"
DST=/etc/systemd/system/codeg.service.d/20-acp-idle.conf
[ "$(id -u)" = 0 ] || { echo "需要 root：sudo bash $0" >&2; exit 1; }
install -d -m 755 /etc/systemd/system/codeg.service.d
install -m 644 "$SRC" "$DST"
systemctl daemon-reload
systemctl restart codeg.service
echo "已应用：$(grep -h CODEG_ACP_IDLE_TIMEOUT_SECS "$DST")"
