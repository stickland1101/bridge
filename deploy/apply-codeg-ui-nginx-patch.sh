#!/usr/bin/env bash
# 给 codeg 界面打 nginx sub_filter 补丁：custom: remote agent 绕过 installed_version 预检。
#
# ensure 语义（幂等、任何起点收敛）：目标状态 = 每个 `location /` 前恰好一个当前版本的
# 标记块。无论起点是 0 个、半打、旧内容、重复块还是孤儿块，都会收敛到目标状态；
# 已经收敛时不写盘、不 reload。--revert 删除所有标记块（没有则 no-op）。
# 只有在内容真的变化时才备份、nginx -t、reload；nginx -t 失败会原子恢复原文件。
#
# 站点文件可能是 sites-enabled -> sites-available 的软链：脚本按 realpath 改写目标，
# 保留软链本身，并保留目标文件的 owner/mode。
#
# 用法（需 root 或 sudo；sudo 须事先认证）：
#   sudo deploy/apply-codeg-ui-nginx-patch.sh              # ensure（收敛）
#   sudo deploy/apply-codeg-ui-nginx-patch.sh --check      # 只读：0=已收敛，2=有漂移
#   sudo deploy/apply-codeg-ui-nginx-patch.sh --dry-run    # 只读：打印会做什么
#   sudo deploy/apply-codeg-ui-nginx-patch.sh --revert     # 撤掉所有标记块
#
# 夹具/测试可覆盖：CODEG_NGINX_SITE、CODEG_NGINX_SNIPPET、NGINX_BIN、
# SYSTEMCTL_BIN、CODEG_NGINX_SERVICE、CODEG_NGINX_ALLOW_NONROOT=1。
set -euo pipefail

SITE=${CODEG_NGINX_SITE:-/etc/nginx/sites-enabled/code.stickland.top}
SNIPPET=${CODEG_NGINX_SNIPPET:-$(dirname "$0")/nginx/codeg-ui-preflight-patch.conf}
NGINX_BIN=${NGINX_BIN:-nginx}
SYSTEMCTL_BIN=${SYSTEMCTL_BIN:-systemctl}
NGINX_SERVICE=${CODEG_NGINX_SERVICE:-nginx}
MARK='# codeg-ui-sdk-preflight-patch'

MODE=ensure
DRY_RUN=0

usage() {
    sed -n '3,28p' "$0"
}

while [ $# -gt 0 ]; do
    case "$1" in
        --revert) MODE=revert ;;
        --check) MODE=check ;;
        --dry-run) DRY_RUN=1 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "未知参数: $1" >&2; exit 2 ;;
    esac
    shift
done

if [ "${CODEG_NGINX_ALLOW_NONROOT:-0}" != "1" ] && [ "$(id -u)" != "0" ]; then
    echo "请用 sudo 运行本脚本" >&2
    exit 2
fi
if [ ! -e "$SITE" ]; then
    echo "找不到 nginx 站点文件：$SITE" >&2
    exit 2
fi
if [ ! -f "$SNIPPET" ]; then
    echo "找不到片段文件：$SNIPPET" >&2
    exit 2
fi

REAL=$(readlink -f "$SITE")
TMP=$(mktemp "$(dirname "$REAL")/.codeg-ui-patch.XXXXXX")
trap 'rm -f "$TMP"' EXIT

set +e
OUT=$(python3 - "$REAL" "$SNIPPET" "$MARK" "$MODE" "$TMP" <<'PYEOF'
import os
import re
import stat
import sys

site, snippet, mark, mode, tmp = sys.argv[1:6]

with open(site, "rb") as f:
    raw = f.read()
text = raw.decode("utf-8", "surrogateescape")
lines = text.splitlines(keepends=True)
eol = "\r\n" if "\r\n" in text[:4096] else "\n"

with open(snippet, "rb") as f:
    snip_text = f.read().decode("utf-8", "surrogateescape")
snip_lines = snip_text.splitlines()
while snip_lines and not snip_lines[0].strip():
    snip_lines.pop(0)
while snip_lines and not snip_lines[-1].strip():
    snip_lines.pop()
if not snip_lines or not any(mark in l for l in snip_lines):
    print("ERROR 片段为空或不含标记 %s" % mark, file=sys.stderr)
    sys.exit(2)

loc_re = re.compile(r"^(\s*)location\s+/\s*\{")
any_loc_re = re.compile(r"^(\s*)location\b.*\{")
mark_re = re.compile(r"^\s*" + re.escape(mark))


def indent_of(line):
    return line[: len(line) - len(line.lstrip(" \t"))]


# 标记块 = 标记行 ... 与 location 行同缩进的闭合 `}`。
blocks = []
i = 0
while i < len(lines):
    if not mark_re.match(lines[i]):
        i += 1
        continue
    start = i
    j = i
    while j < len(lines) and not any_loc_re.match(lines[j]):
        j += 1
    if j >= len(lines):
        print("ERROR 标记块后找不到 location 行（第 %d 行）" % (start + 1), file=sys.stderr)
        sys.exit(2)
    loc_indent = indent_of(lines[j])
    end = None
    for k in range(j + 1, len(lines)):
        if lines[k].strip() == "}" and indent_of(lines[k]) == loc_indent:
            end = k
            break
    if end is None:
        print("ERROR 标记块没有闭合（第 %d 行起）" % (start + 1), file=sys.stderr)
        sys.exit(2)
    blocks.append((start, end))
    i = end + 1

block_lines = set()
for start, end in blocks:
    block_lines.update(range(start, end + 1))

snip_loc_indent = None
for l in snip_lines:
    if any_loc_re.match(l):
        snip_loc_indent = indent_of(l)
        break
if snip_loc_indent is None:
    print("ERROR 片段里没有 location 行", file=sys.stderr)
    sys.exit(2)


def render_block(target_indent):
    delta = len(target_indent) - len(snip_loc_indent)
    out = []
    for l in snip_lines:
        if not l.strip():
            out.append(eol)
            continue
        if delta >= 0:
            l = " " * delta + l
        else:
            remove = min(-delta, len(l) - len(l.lstrip(" ")))
            l = l[remove:]
        out.append(l + eol)
    return out


targets = [idx for idx, l in enumerate(lines) if idx not in block_lines and loc_re.match(l)]

if mode == "revert":
    canonical = [l for idx, l in enumerate(lines) if idx not in block_lines]
    blocks_after = 0
else:
    canonical = []
    for idx, l in enumerate(lines):
        if idx in block_lines:
            continue
        if loc_re.match(l):
            canonical.extend(render_block(indent_of(l)))
        canonical.append(l)
    blocks_after = len(targets)

changed = "".join(canonical) != text
print("SITE=%s" % site)
print("MODE=%s" % mode)
print("MARK=%s" % mark)
print("BLOCKS_BEFORE=%d" % len(blocks))
print("TARGETS=%d" % len(targets))
print("BLOCKS_AFTER=%d" % blocks_after)
print("CHANGED=%s" % ("yes" if changed else "no"))

if mode == "check":
    print("CHECK-%s" % ("DRIFT" if changed else "OK"))
    sys.exit(10 if changed else 0)

if not changed:
    sys.exit(0)

st = os.stat(site)
with open(tmp, "wb") as f:
    f.write("".join(canonical).encode("utf-8", "surrogateescape"))
    f.flush()
    os.fsync(f.fileno())
os.chmod(tmp, stat.S_IMODE(st.st_mode))
if (st.st_uid, st.st_gid) != (os.getuid(), os.getgid()):
    os.chown(tmp, st.st_uid, st.st_gid)
sys.exit(10)
PYEOF
)
RC=$?
set -e
printf '%s\n' "$OUT"

case "$RC" in
    0)
        echo "已收敛：无需写盘/reload"
        exit 0
        ;;
    10) ;;
    *)
        echo "收敛计算失败（rc=$RC），未改任何文件" >&2
        exit 2
        ;;
esac

if [ "$MODE" = "check" ]; then
    echo "存在漂移：未写盘、未 reload（运行不带 --check 收敛）" >&2
    exit 2
fi
if [ "$DRY_RUN" = "1" ]; then
    echo "dry-run：未写盘、未 reload（去掉 --dry-run 执行）"
    exit 0
fi

BACKUP="/tmp/$(basename "$REAL").bak-$(date +%Y%m%d-%H%M%S)"
cp -a "$REAL" "$BACKUP"
echo "已备份到 $BACKUP"

# TMP 已带原文件 owner/mode，rename 是原子的；软链本身不受影响。
mv -f "$TMP" "$REAL"
trap - EXIT

restore() {
    local restore
    restore=$(mktemp "$(dirname "$REAL")/.codeg-ui-restore.XXXXXX")
    cp -a "$BACKUP" "$restore"
    mv -f "$restore" "$REAL"
    echo "已恢复原文件（$BACKUP）" >&2
}

if ! "$NGINX_BIN" -t; then
    echo "nginx -t 失败，回滚本次修改" >&2
    restore
    exit 2
fi
if ! "$SYSTEMCTL_BIN" reload "$NGINX_SERVICE"; then
    echo "nginx reload 失败；配置已保留，可用 $BACKUP 回滚" >&2
    exit 2
fi
if [ "$MODE" = "revert" ]; then
    echo "nginx 已 reload（撤掉补丁）"
else
    echo "nginx 已 reload（应用补丁）"
fi
