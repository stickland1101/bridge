#!/usr/bin/env bash
# 安全加固回归（SEC-HARDEN-20261206）：对 2026-12-02 lane 的四项做结构断言，
# 防止后续改动把加固悄悄回退。只读仓库文件，不碰宿主/容器/网络。
#
#   1. 删 tunnel 服务（compose + 历史 cron keepalive）
#   2. .ssh 挂载只读（仅 known_hosts 单文件可写）
#   3. 本地后端 allowed_roots 白名单（router + exec 接线 + 部署脚本）
#   4. relay 注册绑定活跃租约（协议字段 + 校验 + group 接线）
#
# 用法: bash test/sec_hardening_regress.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PASS=0
FAIL=0
ok() { echo "  PASS $1"; PASS=$((PASS + 1)); }
no() { echo "  FAIL $1"; FAIL=$((FAIL + 1)); }

COMPOSE="$ROOT/deploy/docker/compose.control.yml"
OFFLOAD="$ROOT/deploy/offload-keepalive.sh"
ROUTER="$ROOT/internal/router/router.go"
EXEC="$ROOT/cmd/bridge/exec.go"
RELAY="$ROOT/internal/relay/relay.go"
RELAYGROUPS="$ROOT/cmd/bridge/relaygroups.go"
SERVE="$ROOT/cmd/bridge/serve.go"
CANON="$ROOT/deploy/watchdog/canonical/code.stickland.top"
GUARD="$ROOT/deploy/watchdog/config-guard.sh"
APPLY="$ROOT/deploy/security/apply-allowed-roots.py"

for f in "$COMPOSE" "$OFFLOAD" "$ROUTER" "$EXEC" "$RELAY" "$RELAYGROUPS" \
         "$SERVE" "$CANON" "$GUARD" "$APPLY"; do
  [ -f "$f" ] || { echo "missing required file: $f"; exit 2; }
done

echo "========== 1. tunnel service =========="
if grep -Eq '^[[:space:]]+tunnel:' "$COMPOSE"; then
  no "compose 仍有名为 tunnel 的 service"
else
  ok "compose 无 tunnel service"
fi
if grep -Eq '^[[:space:]]*-[[:space:]]*tunnel[[:space:]]*$' "$COMPOSE"; then
  no "compose 仍有指向 tunnel 的 depends_on 列表项"
else
  ok "compose 无 depends_on: tunnel"
fi
if grep -Eq -- '-R[[:space:]]+127\.0\.0\.1:1899[16]:' "$OFFLOAD"; then
  no "offload-keepalive.sh 仍建立 18991/18996 SSH -R 反向隧道"
else
  ok "offload-keepalive.sh 无 SSH -R 反向隧道"
fi
if grep -q 'mcp-tunnel.pid' "$OFFLOAD"; then
  no "offload-keepalive.sh 仍维护 mcp-tunnel.pid"
else
  ok "offload-keepalive.sh 不再维护 mcp-tunnel.pid"
fi

echo "========== 2. .ssh 挂载只读 =========="
if grep -Eq '^[[:space:]]*-[[:space:]]+[^#]*\.ssh:[^:]*:rw' "$COMPOSE"; then
  no "compose 仍有 .ssh 目录 :rw 挂载"
else
  ok "compose 无 .ssh 目录 :rw 挂载"
fi
# main 后续用配置驱动的 executor-link 退役了写死的 path-mirror service，
# 目前只有 transcript-sync 需要 .ssh（整体只读 + known_hosts 单文件可写）。
ro_n=$(grep -cE '^[[:space:]]*-[[:space:]]+[^#]*\.ssh:/[^:]*:ro' "$COMPOSE")
if [ "$ro_n" -ge 1 ]; then
  ok "compose .ssh 目录只读挂载数=$ro_n (transcript-sync；path-mirror 已退役)"
else
  no "compose .ssh 目录只读挂载数=$ro_n，期望 >=1"
fi
kh_n=$(grep -cE 'known_hosts:[^:]*:rw' "$COMPOSE")
if [ "$kh_n" -ge 1 ]; then
  ok "compose known_hosts 单文件可写挂载数=$kh_n"
else
  no "compose known_hosts 单文件可写挂载数=$kh_n，期望 >=1"
fi

echo "========== 3. allowed_roots 白名单 =========="
grep -q 'func (r \*Router) CwdFits' "$ROUTER" \
  && ok "router.CwdFits 存在" || no "router.CwdFits 缺失"
grep -q 's.rt.CwdFits(b, s.localCwd)' "$EXEC" \
  && ok "exec 本地分支调用 CwdFits" || no "exec 本地分支未调用 CwdFits"
[ -x "$APPLY" ] && ok "apply-allowed-roots.py 可执行" \
  || no "apply-allowed-roots.py 不可执行"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/backends.json" <<'JSON'
{
  "allowed_roots": null,
  "backends": [{"name": "local", "local": true}],
  "keep_me": 42
}
JSON
if python3 "$APPLY" --config "$tmp/backends.json" --dry-run >/dev/null 2>&1; then
  ok "apply-allowed-roots.py --dry-run 通过"
else
  no "apply-allowed-roots.py --dry-run 失败"
fi
if python3 "$APPLY" --config "$tmp/backends.json" >/dev/null 2>&1; then
  ok "apply-allowed-roots.py 写入通过"
else
  no "apply-allowed-roots.py 写入失败"
fi
if python3 "$APPLY" --config "$tmp/backends.json" 2>/dev/null | grep -q 'already up to date'; then
  ok "apply-allowed-roots.py 幂等（第二次无写入）"
else
  no "apply-allowed-roots.py 第二次仍写入（非幂等）"
fi
if python3 - "$tmp/backends.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
assert d.get("keep_me") == 42, "其它顶层键被改动"
roots = (d.get("allowed_roots") or {}).get("local")
assert roots and roots[0] == "/home/collin/bridge" and "/tmp" in roots, roots
PY
then
  ok "allowed_roots.local 写入目标值且保留其它键"
else
  no "allowed_roots 写入内容/保留语义不符"
fi
rm -rf "$tmp"
trap - EXIT

echo "========== 4. relay 注册绑定租约 =========="
grep -q 'func (s \*Server) verifyLease' "$RELAY" \
  && ok "relay.verifyLease 存在" || no "relay.verifyLease 缺失"
grep -Eq 'RequireLease:[[:space:]]+pols\[0\]\.IsLeasedRuntime\(\)' "$RELAYGROUPS" \
  && ok "relaygroups 按 IsLeasedRuntime 开启 RequireLease" \
  || no "relaygroups 未开启 RequireLease"
# 阶段 3 起执行端注册走 DialWithIdentity（DialWithLease 的租约参数保留，
# 另加 RunID/IDKey 做 fencing/幂等）；断言现行符号 + 租约仍被传下去。
grep -q 'DialWithIdentity' "$SERVE" \
  && ok "serve 使用 DialWithIdentity" || no "serve 未使用 DialWithIdentity"
grep -Eq 'relay\.DialWithIdentity\([^)]*lease' "$SERVE" \
  && ok "serve 注册携带 lease（租约绑定未回退）" \
  || no "serve 未把 lease 传给 DialWithIdentity"
grep -q 'Lease string `json:"lease,omitempty"`' "$RELAY" \
  && ok "registerMsg.Lease 协议字段存在" || no "registerMsg.Lease 缺失"

echo "========== 5. config-guard 1443 proxy_protocol =========="
grep -q 'listen 127.0.0.1:1443 ssl proxy_protocol' "$CANON" \
  && ok "canonical 监听 1443 proxy_protocol" || no "canonical 未监听 1443"
grep -Eq '^[[:space:]]*listen[[:space:]]+443[[:space:]]+ssl' "$CANON" \
  && no "canonical 仍有 listen 443 ssl（stream 端口冲突回归）" \
  || ok "canonical 无生效的 listen 443 ssl"
grep -q 'listen 127.0.0.1:1443 ssl proxy_protocol' "$GUARD" \
  && ok "config-guard 校验 1443 proxy_protocol" || no "config-guard 未校验 1443"
grep -Eq '^[^#]*listen 443 ssl' "$GUARD" \
  && no "config-guard 仍校验旧的 listen 443 ssl" \
  || ok "config-guard 不再要求 listen 443 ssl"

echo "========== 汇总 =========="
echo "PASS=$PASS FAIL=$FAIL"
[ "$FAIL" -eq 0 ]
