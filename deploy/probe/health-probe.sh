#!/usr/bin/env bash
# 健康探针（控制面）：一次性采集关键健康指标，供面板展示或 webhook 告警。
#
# 采集项（对应报告第四层）：
#   1) relay agent 在线数量与名单      (via /v1/agents)
#   2) 3080 codeg /hello 健康          (HTTP 200?)
#   3) ACP 连接状态（近 N 分钟是否有 session end code=137 / idle sweep）
#   4) nginx 配置哈希（检测漂移）
#   5) 上次断连原因（从 journal 抽取最近一条可疑事件）
#
# 输出：默认 human-readable 文本；--json 输出 JSON；设置 WEBHOOK_URL 则推送。
#
# 可测试性：所有端点/命令/文件路径可用环境变量覆盖；探针只读、无副作用。
#   AGENTS_URL / HEALTH_URL - 端点
#   NGINX_CONF - nginx 配置路径
#   JOURNAL_CMD - 取 journal 的命令（默认调用 systemctl/journalctl）
set -uo pipefail

AGENTS_URL="${AGENTS_URL:-https://code.stickland.top/v1/agents}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:3080/hello}"
NGINX_CONF="${NGINX_CONF:-/etc/nginx/sites-available/code.stickland.top}"
CURL_BIN="${CURL_BIN:-curl}"
TIMEOUT="${TIMEOUT:-8}"
JSON=0
[ "${1:-}" = "--json" ] && JSON=1

# --- 1) relay agents ---
agents_raw="$("$CURL_BIN" -fsS -m "$TIMEOUT" "$AGENTS_URL" 2>/dev/null)"
agents_count="unavailable"
agents_names=""
if [ $? -eq 0 ] && [ -n "$agents_raw" ]; then
  if command -v python3 >/dev/null 2>&1; then
    agents_count=$(printf '%s' "$agents_raw" | python3 -c "import sys,json; print(json.load(sys.stdin).get('count','?'))" 2>/dev/null || echo '?')
    agents_names=$(printf '%s' "$agents_raw" | python3 -c "import sys,json; print(','.join(a.get('name','') for a in json.load(sys.stdin).get('agents',[])))" 2>/dev/null || echo '')
  else
    agents_count=$(printf '%s' "$agents_raw" | grep -o '"name"' | wc -l)
    agents_names="(grep-mode)"
  fi
fi

# --- 2) 3080 health ---
if "$CURL_BIN" -fsS -m "$TIMEOUT" "$HEALTH_URL" >/dev/null 2>&1; then codeg_health=OK; else codeg_health=DOWN; fi

# --- 3) nginx 配置哈希 ---
if [ -f "$NGINX_CONF" ]; then
  nginx_hash=$(sha256sum "$NGINX_CONF" 2>/dev/null | awk '{print substr($1,1,12)}')
else
  nginx_hash="unavailable"
fi

# --- 4) ACP 断连线索（最近 session end code=137） ---
last_disconnect="none"
if command -v journalctl >/dev/null 2>&1; then
  last_disconnect=$(journalctl -u bridge-runner --since '-24h' --no-pager 2>/dev/null \
    | grep -E 'session end .*code=137|idle sweep|tunnel closed|断联' | tail -1 | cut -c1-160)
  [ -z "$last_disconnect" ] && last_disconnect="none"
fi

# 总体状态
overall=OK
[ "$agents_count" = "0" ] || [ "$agents_count" = "unavailable" ] && overall=DEGRADED
[ "$codeg_health" = "DOWN" ] && overall=DOWN

if [ "$JSON" -eq 1 ]; then
  printf '{"overall":"%s","agents_count":"%s","agents":"%s","codeg":"%s","nginx_sha256_12":"%s","last_disconnect":"%s"}\n' \
    "$overall" "$agents_count" "$agents_names" "$codeg_health" "$nginx_hash" "$last_disconnect"
else
  echo "=== bridge health probe ==="
  echo "overall        : $overall"
  echo "relay agents   : $agents_count ($agents_names)"
  echo "codeg 3080     : $codeg_health"
  echo "nginx sha256   : $nginx_hash"
  echo "last disconnect: $last_disconnect"
fi

# --- webhook 告警（可选）：仅在非 OK 时推送 ---
if [ -n "${WEBHOOK_URL:-}" ] && [ "$overall" != "OK" ]; then
  msg="[bridge-alert] overall=$overall agents=$agents_count codeg=$codeg_health"
  if [ -n "${FEISHU_WEBHOOK:-}" ]; then
    "$CURL_BIN" -fsS -m "$TIMEOUT" -H 'Content-Type: application/json' \
      -d "{\"msg_type\":\"text\",\"content\":{\"text\":\"$msg\"}}" "$FEISHU_WEBHOOK" >/dev/null 2>&1 || true
  elif [ -n "${TELEGRAM_TOKEN:-}" ] && [ -n "${TELEGRAM_CHAT:-}" ]; then
    "$CURL_BIN" -fsS -m "$TIMEOUT" -X POST \
      -d "chat_id=$TELEGRAM_CHAT&text=$msg" \
      "https://api.telegram.org/bot$TELEGRAM_TOKEN/sendMessage" >/dev/null 2>&1 || true
  fi
fi
