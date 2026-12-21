#!/bin/bash
# 资源调度回归：策略解析、无执行端溢出、wrapper 本地路径、租约读写。
# 用法: bash test/sched_regress.sh ./bridge
set -uo pipefail
BIN=${1:-./bridge}
BIN=$(cd "$(dirname "$BIN")" && pwd)/$(basename "$BIN")
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
fail=0
ok() { printf '  ok   %s\n' "$1"; }
bad() { printf '  FAIL %s\n' "$1"; fail=$((fail+1)); }

mkdir -p "$TMP"
cat > "$TMP/backends.json" <<'JSON'
{"backends":[]}
JSON
cat > "$TMP/sched.json" <<'JSON'
{"mode":"enforce"}
JSON
export BRIDGE_CONFIG="$TMP/backends.json"
export BRIDGE_SCHED="$TMP/sched.json"
export BRIDGE_LEASES="$TMP/leases.json"
export BRIDGE_AFFINITY="$TMP/affinity.json"
export BRIDGE_PLACEMENT="$TMP/placement.json"
export BRIDGE_SESSIONS_FILE=0
export BRIDGE_LOG="$TMP/wrap.log"

echo "[1] 无执行端：claude 溢出本地"
out=$("$BIN" sched why sid:test -agent claude -cwd /tmp 2>&1)
if grep -q "would be:   local / local" <<<"$out"; then ok "would be local"; else bad "why 输出: $out"; fi

echo "[2] 无执行端：wrapper 本地执行"
out=$(BRIDGE_LOCAL_BIN=/bin/echo "$BIN" agentwrap -- hello 2>/dev/null)
if [ "$out" = "hello" ]; then ok "wrapper local"; else bad "wrapper 输出: $out"; fi

echo "[3] 策略缺省值"
rm -f "$TMP/sched.json"
out=$("$BIN" sched status 2>&1)
if grep -q "mode:        observe" <<<"$out" && grep -q "max_local_cli=1" <<<"$out"; then
  ok "默认 observe / 本地 1"
else
  bad "status: $out"
fi

echo "[4] 坏策略文件 fail-open"
echo '{bad json' > "$TMP/sched.json"
BRIDGE_SCHED="$TMP/sched.json" "$BIN" sched status >/dev/null 2>&1
if [ $? -eq 0 ]; then ok "坏文件不崩"; else bad "坏文件导致失败"; fi

echo "[5] 租约文件 0600"
rm -f "$TMP/sched.json" "$TMP/leases.json"
echo '{"mode":"enforce"}' > "$TMP/sched.json"
BRIDGE_LOCAL_BIN=/bin/echo "$BIN" agentwrap -- lease-test >/dev/null 2>&1
if [ -f "$TMP/leases.json" ]; then
  perm=$(stat -c '%a' "$TMP/leases.json")
  if [ "$perm" = "600" ]; then ok "leases 0600"; else bad "leases 权限 $perm"; fi
else
  bad "没有写租约"
fi

echo "[6] 持久 affinity（与 leases 同目录，跨重启可读）"
AFF="$TMP/affinity.json"
NOW=$(date +%s)
printf '{"version":1,"entries":{"sid:aff":{"key":"sid:aff","agent":"pi","backend":"agent","created_at":%s,"updated_at":%s}}}' "$NOW" "$NOW" > "$AFF"
chmod 600 "$AFF"
# 配置一个连不上的执行端：候选存在但不健康 -> affinity 让会话等它，而不是拉回本地。
cat > "$TMP/backends.json" <<'JSON'
{"backends":[{"name":"agent","url":"http://127.0.0.1:1","token":"x","session":true,"agents":["pi","claude"]}]}
JSON
out=$("$BIN" sched why sid:aff -agent pi -resume -config "$TMP/backends.json" 2>&1)
if grep -q 'affinity:   agent' <<<"$out" && grep -q 'would be:   queue / agent' <<<"$out"; then
  ok "why 读取 affinity（执行端离线 -> queue 而非本地）"
else
  bad "why affinity 输出: $out"
fi
# 没有任何远端后端时，affinity 视为退役，回默认选路（不能把会话卡死）。
printf '{"backends":[]}' > "$TMP/backends.json"
out=$("$BIN" sched why sid:aff -agent pi -resume -config "$TMP/backends.json" 2>&1)
if grep -q 'would be:   local / local' <<<"$out"; then
  ok "后端退役 -> 回默认选路"
else
  bad "退役 backends 输出: $out"
fi
# 恢复上面那个候选配置，供 status/affinity 展示无关。
out=$("$BIN" sched status 2>&1)
if grep -q "affinity:    $AFF" <<<"$out"; then ok "affinity 路径与 leases 同目录"; else bad "status: $out"; fi
out=$("$BIN" sched affinity 2>&1)
if grep -q 'sid:a…' <<<"$out" && grep -q 'agent' <<<"$out"; then ok "affinity 列表（默认脱敏）"; else bad "affinity 列表: $out"; fi
out=$("$BIN" sched affinity -full 2>&1)
if grep -q 'sid:aff' <<<"$out"; then ok "affinity -full 显示完整 id"; else bad "affinity -full: $out"; fi
"$BIN" sched forget sid:aff >/dev/null 2>&1
if ! grep -q 'sid:aff' "$AFF"; then ok "forget 只清亲和"; else bad "forget 未清除"; fi

if [ "$fail" -ne 0 ]; then
  echo "sched_regress: $fail 项失败"
  exit 1
fi
echo "sched_regress: 全部通过"
