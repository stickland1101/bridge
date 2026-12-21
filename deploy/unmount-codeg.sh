#!/usr/bin/env bash
# 一键回退：把 pi 启动命令还原为本地原生 pi。
#
# 安全性：只删 PI_ACP_PI_COMMAND 键，其余环境变量（如 CODEG_ACP_HOST_TOOLS）原样保留。
set -euo pipefail

CODEG=${CODEG:-http://127.0.0.1:3080}
: "${CODEG_TOKEN:?需要设置 CODEG_TOKEN}"

api() {
  curl -sS --max-time 15 -H "Authorization: Bearer $CODEG_TOKEN" \
       -H "Content-Type: application/json" -X POST "$CODEG/api/$1" -d "$2"
}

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

NEW_ENV=$(python3 - "$CUR" <<'PY'
import json, sys
env = json.loads(sys.argv[1])
env.pop("PI_ACP_PI_COMMAND", None)
env.setdefault("CODEG_ACP_HOST_TOOLS", "agent")
print(json.dumps(env))
PY
)

echo "回退到: $NEW_ENV"
api acp_update_agent_env "{\"agentType\":\"pi\",\"enabled\":true,\"env\":$NEW_ENV,\"modelProviderId\":null}"
echo
python3 - <<'PY'
import sqlite3, os
db = os.path.expanduser("~/.local/share/codeg/codeg.db")
print("当前 env_json =",
      sqlite3.connect(db).execute(
          "select env_json from agent_setting where registry_id='pi-acp'").fetchone()[0])
PY
echo "已回退为本地 pi。"
