#!/usr/bin/env bash
# 把 codeg 的 pi 启动命令切到 bridge（会话级分流）。
#
# 通过 codeg 自身的 API 热更新，不重启 codeg，因此不会打断已有会话。
# 回退见 unmount.sh。
set -euo pipefail

CODEG=${CODEG:-http://127.0.0.1:3080}
: "${CODEG_TOKEN:?需要设置 CODEG_TOKEN（codeg 的 API token）}"
BRIDGE_BIN=${BRIDGE_BIN:-/home/collin/.local/bin/bridge}

api() {
  curl -sS --max-time 15 -H "Authorization: Bearer $CODEG_TOKEN" \
       -H "Content-Type: application/json" -X POST "$CODEG/api/$1" -d "$2"
}

echo "[1/4] 校验 bridge 可被 codeg 识别"
api acp_validate_pi_command "{\"command\":\"$BRIDGE_BIN\"}"
echo

echo "[2/4] 读取当前 env（保留原有键）"
CUR=$(python3 - <<'PY'
import sqlite3, json, os
db = os.path.expanduser("~/.local/share/codeg/codeg.db")
c = sqlite3.connect(db)
row = c.execute("select env_json from agent_setting where registry_id='pi-acp'").fetchone()
env = {}
if row and row[0]:
    try: env = json.loads(row[0])
    except Exception: env = {}
print(json.dumps(env))
PY
)
echo "  当前: $CUR"

echo "[3/4] 写入 PI_ACP_PI_COMMAND"
NEW_ENV=$(python3 - "$CUR" "$BRIDGE_BIN" <<'PY'
import json, sys
env = json.loads(sys.argv[1])
env.setdefault("CODEG_ACP_HOST_TOOLS", "agent")
env["PI_ACP_PI_COMMAND"] = sys.argv[2]
print(json.dumps(env))
PY
)
api acp_update_agent_env "{\"agentType\":\"pi\",\"enabled\":true,\"env\":$NEW_ENV,\"modelProviderId\":null}"
echo

echo "[4/4] 确认落库"
python3 - <<'PY'
import sqlite3, os
db = os.path.expanduser("~/.local/share/codeg/codeg.db")
print(sqlite3.connect(db).execute(
    "select env_json from agent_setting where registry_id='pi-acp'").fetchone()[0])
PY
echo "完成。新建的 pi 会话将经 bridge 分流；已有会话不受影响。"
