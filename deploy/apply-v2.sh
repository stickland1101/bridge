#!/usr/bin/env bash
# 控制面 relay 的 v2 滚动升级（需要 root）。执行端请另用 install.sh 或手动替换。
#
#   sudo bash deploy/apply-v2.sh [/path/to/new/bridge]
#
# 步骤：备份 → 原子替换 → 重启 relay → 验活 → 失败自动回滚。
# 判断"活着"的标准：/v1/agents 可访问且执行端在 reсonnect 后重新出现（最多等 60s）。
set -euo pipefail

NEW=${1:-$(cd "$(dirname "$0")/.." && pwd)/bridge}
DST=/usr/local/bin/bridge
BACKUP="$DST.v1.$(date +%Y%m%d-%H%M%S)"

[ "$(id -u)" = 0 ] || { echo "需要 root：sudo bash $0 $NEW"; exit 2; }
[ -x "$NEW" ] || { echo "找不到可执行文件：$NEW（先 make build）"; exit 2; }
"$NEW" version >/dev/null || { echo "$NEW 无法运行"; exit 2; }

echo "[1/5] 备份 $DST -> $BACKUP"
cp -a "$DST" "$BACKUP"

echo "[2/5] 替换二进制"
TMP=$(mktemp "$DST.XXXXXX")
install -m 755 "$NEW" "$TMP"
mv -f "$TMP" "$DST"

rollback() {
  echo "!! 验活失败，回滚到 $BACKUP"
  install -m 755 "$BACKUP" "$DST"
  systemctl restart bridge-relay
  echo "已回滚。请检查 journalctl -u bridge-relay -n 100"
  exit 1
}
trap rollback ERR

echo "[3/5] 重启 relay（在线会话会断一次，可恢复会话会自动接回）"
systemctl restart bridge-relay

echo "[4/5] 等待注册端点与执行端回归（最多 60s）"
ok=0
for i in $(seq 1 60); do
  if curl -fsS --max-time 2 http://127.0.0.1:18880/v1/agents >/tmp/bridge-agents.json 2>/dev/null; then
    if python3 - <<'PY'
import json,sys
try: d=json.load(open('/tmp/bridge-agents.json'))
except Exception: sys.exit(1)
sys.exit(0 if d.get('count',0) >= 1 else 1)
PY
    then ok=1; break; fi
  fi
  sleep 1
done
[ "$ok" = 1 ] || { echo "60s 内执行端未重新挂载"; trap - ERR; rollback; }

echo "[5/5] 完成"
cat /tmp/bridge-agents.json; echo
echo "新版本：$("$DST" version)"
echo "回滚：sudo install -m755 $BACKUP $DST && sudo systemctl restart bridge-relay"
