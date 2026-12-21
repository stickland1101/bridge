#!/usr/bin/env bash
# 冷启夹具冒烟：deploy/apply-codeg-ui-nginx-patch.sh 的 ensure 必须在任意起点收敛，
# 收敛后 no-op（不写盘、不 reload），--check 只读，nginx -t 失败回滚，软链/owner/mode 保留。
# 真实子进程：脚本 + python 解析 + stub nginx/systemctl；不是 build/unit-only。
set -u

REPO=$(cd "$(dirname "$0")/.." && pwd)
APPLY="$REPO/deploy/apply-codeg-ui-nginx-patch.sh"
SNIPPET_SRC="$REPO/deploy/nginx/codeg-ui-preflight-patch.conf"
ROOT=$(mktemp -d /tmp/codeg-nginx-fixture.XXXXXX)
trap 'rm -rf "$ROOT"' EXIT

PASS=0
FAIL=0
ok() { echo "  ok   $1"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL $1"; FAIL=$((FAIL + 1)); }
ck() {
    if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi
}

blocks() { grep -c 'codeg-ui-sdk-preflight-patch' "$1" 2>/dev/null || true; }
reloads() { [ -f "$1/systemctl.calls" ] && wc -l < "$1/systemctl.calls" || echo 0; }
sha() { sha256sum "$1" | awk '{print $1}'; }

setup() {
    CASE=$(mktemp -d "$ROOT/case.XXXXXX")
    mkdir -p "$CASE/nginx" "$CASE/bin"
    cp "$SNIPPET_SRC" "$CASE/nginx/snippet.conf"
    cat > "$CASE/site" <<'EOF'
server {
    listen 443 ssl;
    server_name code.stickland.top;

    location / {
        proxy_pass http://127.0.0.1:3080;
    }
}

server {
    listen 80;
    server_name code.stickland.top;

    location / {
        proxy_pass http://127.0.0.1:3080;
    }
}
EOF
    cat > "$CASE/bin/nginx" <<'EOF'
#!/usr/bin/env bash
echo "nginx $*" >> "$FIXTURE_DIR/nginx.calls"
[ "${NGINX_T_FAIL:-0}" = "1" ] && exit 1
exit 0
EOF
    cat > "$CASE/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >> "$FIXTURE_DIR/systemctl.calls"
exit 0
EOF
    chmod +x "$CASE/bin/nginx" "$CASE/bin/systemctl"
}

run_apply() {
    local c=$1
    shift
    FIXTURE_DIR=$c NGINX_BIN=$c/bin/nginx SYSTEMCTL_BIN=$c/bin/systemctl \
        CODEG_NGINX_SITE=${SITE_FILE:-$c/site} \
        CODEG_NGINX_SNIPPET=$c/nginx/snippet.conf \
        CODEG_NGINX_ALLOW_NONROOT=1 \
        bash "$APPLY" "$@" > "$c/out" 2>&1
}

rc_of() { "$@" >/dev/null 2>&1; echo $?; }

echo "== A. 冷启：0 块 -> 2 块，一次 reload =="
setup
ck "fresh rc" "$(rc_of run_apply "$CASE")" 0
ck "fresh blocks" "$(blocks "$CASE/site")" 2
ck "fresh reloads" "$(reloads "$CASE")" 1
ck "fresh nginx -t called" "$(grep -c '^nginx -t' "$CASE/nginx.calls")" 1

echo "== B. 已收敛再跑：no-op，字节不变，不再 reload =="
BEFORE=$(sha "$CASE/site")
ck "converged rc" "$(rc_of run_apply "$CASE")" 0
ck "converged blocks" "$(blocks "$CASE/site")" 2
ck "converged reloads unchanged" "$(reloads "$CASE")" 1
ck "converged bytes unchanged" "$(sha "$CASE/site")" "$BEFORE"

echo "== C. 半打（只剩 1 块）-> 收敛回 2 块 =="
python3 - "$CASE/site" "$CASE/nginx/snippet.conf" <<'PY'
import sys
site, snippet = sys.argv[1], sys.argv[2]
s = open(site).read()
block = open(snippet).read()
assert s.count(block) == 2, s.count(block)
open(site, "w").write(s.replace(block, "", 1))
PY
ck "partial before" "$(blocks "$CASE/site")" 1
ck "partial rc" "$(rc_of run_apply "$CASE")" 0
ck "partial after" "$(blocks "$CASE/site")" 2
ck "partial reloads" "$(reloads "$CASE")" 2

echo "== D. 旧内容块 -> 收敛为当前片段 =="
python3 - "$CASE/site" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read().replace("sub_filter_once on;", "sub_filter_once off;", 1)
open(p, "w").write(s)
PY
ck "stale rc" "$(rc_of run_apply "$CASE")" 0
ck "stale normalized" "$(grep -c 'sub_filter_once on;' "$CASE/site")" 2
ck "stale reloads" "$(reloads "$CASE")" 3

echo "== E. 重复块 -> 收敛为每目标恰好 1 块 =="
python3 - "$CASE/site" "$CASE/nginx/snippet.conf" <<'PY'
import sys
site, snippet = sys.argv[1], sys.argv[2]
s = open(site).read()
block = open(snippet).read()
open(site, "w").write(s.replace(block, block + block, 1))
PY
ck "dup before" "$(blocks "$CASE/site")" 3
ck "dup rc" "$(rc_of run_apply "$CASE")" 0
ck "dup after" "$(blocks "$CASE/site")" 2
ck "dup reloads" "$(reloads "$CASE")" 4

echo "== F. --check：收敛 rc0；漂移 rc2；都只读 =="
BEFORE=$(sha "$CASE/site")
ck "check converged rc" "$(rc_of run_apply "$CASE" --check)" 0
ck "check converged bytes" "$(sha "$CASE/site")" "$BEFORE"
ck "check converged reloads" "$(reloads "$CASE")" 4
python3 - "$CASE/site" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read().replace("sub_filter_once on;", "sub_filter_once off;", 1)
open(p, "w").write(s)
PY
DRIFT=$(sha "$CASE/site")
ck "check drift rc" "$(rc_of run_apply "$CASE" --check)" 2
ck "check drift bytes" "$(sha "$CASE/site")" "$DRIFT"
ck "check drift reloads" "$(reloads "$CASE")" 4
ck "dry-run drift rc" "$(rc_of run_apply "$CASE" --dry-run)" 0
ck "dry-run drift bytes" "$(sha "$CASE/site")" "$DRIFT"
ck "dry-run drift reloads" "$(reloads "$CASE")" 4

echo "== G. nginx -t 失败：rc2，原文件恢复，不 reload =="
BEFORE=$(sha "$CASE/site")
ck "nginx-t-fail rc" "$(export NGINX_T_FAIL=1; rc_of run_apply "$CASE")" 2
ck "nginx-t-fail restored" "$(sha "$CASE/site")" "$BEFORE"
ck "nginx-t-fail reloads" "$(reloads "$CASE")" 4

echo "== H. --revert：清空；再 revert no-op =="
ck "revert rc" "$(rc_of run_apply "$CASE" --revert)" 0
ck "revert blocks" "$(blocks "$CASE/site")" 0
ck "revert reloads" "$(reloads "$CASE")" 5
ck "revert again rc" "$(rc_of run_apply "$CASE" --revert)" 0
ck "revert again reloads" "$(reloads "$CASE")" 5
ck "revert again blocks" "$(blocks "$CASE/site")" 0

echo "== I. 软链起点：软链保留，改的是目标，owner/mode 保留 =="
CASE2=$(mktemp -d "$ROOT/case.XXXXXX")
mkdir -p "$CASE2/nginx" "$CASE2/bin" "$CASE2/available"
cp "$SNIPPET_SRC" "$CASE2/nginx/snippet.conf"
cp "$CASE/site" "$CASE2/available/site"
chmod 640 "$CASE2/available/site"
ln -s available/site "$CASE2/site"
cp "$CASE/bin/nginx" "$CASE/bin/systemctl" "$CASE2/bin/"
SITE_FILE=$CASE2/site
ck "symlink rc" "$(rc_of run_apply "$CASE2")" 0
ck "symlink preserved" "$([ -L "$CASE2/site" ] && echo yes || echo no)" yes
ck "symlink target patched" "$(blocks "$CASE2/available/site")" 2
ck "symlink mode preserved" "$(stat -c %a "$CASE2/available/site")" 640
ck "symlink owner preserved" "$(stat -c %u:%g "$CASE2/available/site")" "$(id -u):$(id -g)"
SITE_FILE=

echo "== J. 未知参数：rc2，零改动 =="
BEFORE=$(sha "$CASE/site")
ck "bad-arg rc" "$(rc_of run_apply "$CASE" --bogus)" 2
ck "bad-arg bytes" "$(sha "$CASE/site")" "$BEFORE"

echo "== K. 无 location /：0 目标 no-op =="
CASE3=$(mktemp -d "$ROOT/case.XXXXXX")
mkdir -p "$CASE3/nginx" "$CASE3/bin"
cp "$SNIPPET_SRC" "$CASE3/nginx/snippet.conf"
printf 'server {\n    listen 80;\n}\n' > "$CASE3/site"
cp "$CASE/bin/nginx" "$CASE/bin/systemctl" "$CASE3/bin/"
ck "no-target rc" "$(rc_of run_apply "$CASE3")" 0
ck "no-target blocks" "$(blocks "$CASE3/site")" 0
ck "no-target reloads" "$(reloads "$CASE3")" 0

echo "===== codeg nginx patch cold-start: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" -eq 0 ]
