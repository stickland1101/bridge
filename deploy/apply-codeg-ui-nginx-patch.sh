#!/usr/bin/env bash
# 给 codeg 界面打 nginx sub_filter 补丁：custom: remote agent 绕过 installed_version 预检。
# 幂等；先备份、nginx -t 通过才 reload；--revert 撤掉。
# 用法（需 root 或 sudo；sudo 须事先认证，见 docs/codeg-ui-sdk-preflight-nginx-patch.md）：
#   sudo deploy/apply-codeg-ui-nginx-patch.sh [--revert]
set -euo pipefail

SITE=/etc/nginx/sites-enabled/code.stickland.top
MARK="# codeg-ui-sdk-preflight-patch"
SNIPPET="$(dirname "$0")/nginx/codeg-ui-preflight-patch.conf"

if [ "$(id -u)" != 0 ]; then
    echo "请用 sudo 运行本脚本" >&2
    exit 1
fi
if [ ! -f "$SNIPPET" ]; then
    echo "找不到片段文件：$SNIPPET" >&2
    exit 1
fi

# 先备份，再改
BACKUP="/tmp/code.stickland.top.bak-$(date +%Y%m%d-%H%M%S)"
cp "$SITE" "$BACKUP"
echo "已备份到 $BACKUP"

python3 - "$SITE" "$MARK" "$SNIPPET" "${1:-}" <<'PYEOF'
import sys
site, mark, snippet, mode = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
with open(site) as f:
    lines = f.readlines()
block = open(snippet).read()
if not block.endswith("\n"):
    block += "\n"

if mode == "--revert":
    if not any(mark in l for l in lines):
        print("补丁不存在，无需撤掉")
        sys.exit(0)
    out, skipping = [], False
    for l in lines:
        if mark in l:
            skipping = True
            continue
        if skipping:
            if l == "    }\n":
                skipping = False
            continue
        out.append(l)
    if skipping:
        print("撤掉失败：没找到块结尾", file=sys.stderr)
        sys.exit(1)
    with open(site, "w") as f:
        f.writelines(out)
    print("已撤掉补丁")
else:
    if any(mark in l for l in lines):
        print("补丁已存在，跳过")
        sys.exit(0)
    out = []
    for l in lines:
        if l.rstrip("\n") == "    location / {":
            out.append(block)
        out.append(l)
    with open(site, "w") as f:
        f.writelines(out)
    print("已插入补丁")
PYEOF

nginx -t
systemctl reload nginx
if [ "${1:-}" = "--revert" ]; then
    echo "nginx 已 reload（撤掉）"
else
    echo "nginx 已 reload（应用）"
fi
