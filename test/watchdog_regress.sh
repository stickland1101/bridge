#!/usr/bin/env bash
# 看门狗逻辑回测：用 mock 外部命令验证两个看门狗（隧道 / 配置漂移）的分支行为，
# 不需要 systemd。codeg-watchdog 已于 2026-11-21 移除（会误杀在途会话）。
# 用法: bash test/watchdog_regress.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MOCK=$(mktemp -d)
export MOCK
PASS=0; FAIL=0
ok() { echo "  \033[32mPASS\033[0m $1"; PASS=$((PASS+1)); }
no() { echo "  \033[31mFAIL\033[0m $1"; FAIL=$((FAIL+1)); }

# ---- mock 命令工厂 ----
# mock curl：读 $MOCK/curl_mode 决定返回成功/失败，写调用记录
cat > "$MOCK/curl" <<'EOF'
#!/usr/bin/env bash
echo "curl $*" >> "$MOCK/calls"
MODE=$(cat "$MOCK/curl_mode" 2>/dev/null || echo ok)
case "$MODE" in
  ok)   echo "${MOCK_BODY:-ok}"; exit 0 ;;
  fail) exit 7 ;;
esac
EOF
# mock systemctl：记录调用
cat > "$MOCK/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >> "$MOCK/calls"
exit 0
EOF
# mock logger：吞掉
cat > "$MOCK/logger" <<'EOF'
#!/usr/bin/env bash
echo "logger $*" >> "$MOCK/calls"
exit 0
EOF
# mock nginx -t
cat > "$MOCK/nginx" <<'EOF'
#!/usr/bin/env bash
echo "nginx $*" >> "$MOCK/calls"
exit 0
EOF
chmod +x "$MOCK"/{curl,systemctl,logger,nginx}

export CURL_BIN="$MOCK/curl" SYSTEMCTL_BIN="$MOCK/systemctl" LOGGER_BIN="$MOCK/logger" NGINX_BIN="$MOCK/nginx"
export PATH="$MOCK:$PATH"
: > "$MOCK/calls"
reset_calls() { : > "$MOCK/calls"; }
grep_call() { grep -q "$1" "$MOCK/calls"; }

echo "========== tunnel-watchdog =========="
TW="$ROOT/deploy/watchdog/tunnel-watchdog.sh"
MAINT2="$MOCK/maint_tunnel"; FAILF="$MOCK/fails"; rm -f "$MAINT2" "$FAILF"
export MAINT_FLAG="$MAINT2" FAIL_FILE="$FAILF" FAIL_THRESHOLD=2

# 用例1：agent 在线时不重启、清零计数
echo ok > "$MOCK/curl_mode"; export MOCK_BODY='{"agents":[{"name":"agent"}],"count":1}'; reset_calls
bash "$TW" >/dev/null 2>&1
grep_call 'systemctl restart' && no "agent 在线不应重启" || ok "agent 在线不重启"
[ ! -f "$FAILF" ] && ok "agent 在线清零失败计数" || no "agent 在线应清零计数"

# 用例2：连续失败达阈值才重启（第1次不重启）
echo fail > "$MOCK/curl_mode"; reset_calls; rm -f "$FAILF"
bash "$TW" >/dev/null 2>&1
grep_call 'systemctl restart' && no "首次失败不应立即重启" || ok "首次失败不立即重启"
# 第2次失败应重启
bash "$TW" >/dev/null 2>&1
grep_call 'systemctl restart bridge-runner.service' && ok "连续失败达阈值重启 bridge-runner" || no "达阈值应重启"

# 用例3：维护 flag 阻断
echo fail > "$MOCK/curl_mode"; reset_calls; touch "$MAINT2"; rm -f "$FAILF"
bash "$TW" >/dev/null 2>&1
grep_call 'systemctl restart' && no "维护 flag 不应重启" || ok "维护 flag 阻断隧道看门狗"
rm -f "$MAINT2"

echo "========== config-guard =========="
CG="$ROOT/deploy/watchdog/config-guard.sh"
CANON="$MOCK/canon"; mkdir -p "$CANON"
# 构造正确的黄金副本
printf 'RELAY_TOKEN=realsecret1234567890\nRELAY_LISTEN=127.0.0.1:18880\nRELAY_BACKEND=agent=127.0.0.1:19001\n' > "$CANON/relay.env"
printf 'server {\n listen 127.0.0.1:1443 ssl proxy_protocol;\n location = /v1/tunnel/register { proxy_pass http://127.0.0.1:18880; }\n location = /v1/tunnel/register-prized { proxy_pass http://127.0.0.1:18883/v1/tunnel/register; }\n location ~ ^/v1/tunnel/register-[a-z0-9][a-z0-9_-]*$ { proxy_pass http://127.0.0.1:18880; }\n}\n' > "$CANON/code.stickland.top"
RELAY="$MOCK/relay.env"; NGINX="$MOCK/nginx.conf"
export CANON_DIR="$CANON" RELAY_ENV="$RELAY" NGINX_CONF="$NGINX"
MATTC="$MOCK/maint_cfg"; export MAINT_FLAG="$MATTC"; rm -f "$MATTC"

# 用例4：配置正确时不动作
cp "$CANON/relay.env" "$RELAY"; cp "$CANON/code.stickland.top" "$NGINX"; reset_calls
bash "$CG" >/dev/null 2>&1
grep_call 'cp ' && no "配置正确不应恢复" || ok "配置正确时不动作"

# 用例5：relay 漂移 → 恢复 + restart relay
printf 'RELAY_LISTEN=0.0.0.0:18880\n' > "$RELAY"; cp "$CANON/code.stickland.top" "$NGINX"; reset_calls
bash "$CG" >/dev/null 2>&1
grep -q '127.0.0.1:18880' "$RELAY" && ok "relay 漂移被纠正" || no "relay 漂移应被纠正"
grep_call 'systemctl restart bridge-relay' && ok "relay 恢复后重启 bridge-relay" || no "应重启 bridge-relay"

# 用例6：nginx 漂移 → 恢复 + reload（且 nginx -t 通过）
cp "$CANON/relay.env" "$RELAY"; printf 'server { listen 80; }\n' > "$NGINX"; reset_calls
bash "$CG" >/dev/null 2>&1
grep -q '127.0.0.1:1443 ssl proxy_protocol' "$NGINX" && ok "nginx 漂移被纠正" || no "nginx 漂移应被纠正"
grep_call 'nginx -t' && ok "reload 前执行 nginx -t" || no "应先 nginx -t"
grep_call 'systemctl reload nginx' && ok "nginx 恢复后 reload" || no "应 reload nginx"

echo "========== 汇总 =========="
echo "PASS=$PASS FAIL=$FAIL"
rm -rf "$MOCK"
[ "$FAIL" -eq 0 ]
