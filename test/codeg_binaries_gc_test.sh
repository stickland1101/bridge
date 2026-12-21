#!/usr/bin/env bash
# 回归：codeg 自定义 agent 二进制缓存 GC（dry-run / apply / keep）。
set -u
ROOT=$(mktemp -d /tmp/codeg-gc.XXXXXX)
trap 'rm -rf "$ROOT"' EXIT
GC="$(cd "$(dirname "$0")/.." && pwd)/deploy/codeg-acp-binaries-gc.sh"
PASS=0; FAIL=0
ok(){ echo "  ok   $1"; PASS=$((PASS+1)); }
bad(){ echo "  FAIL $1"; FAIL=$((FAIL+1)); }
ck(){ if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi; }

mkdir -p "$ROOT/alpha/1" "$ROOT/alpha/2" "$ROOT/alpha/3" "$ROOT/alpha/4"
for v in 1 2 3 4; do echo x > "$ROOT/alpha/$v/file"; touch -d "2026-01-0${v}" "$ROOT/alpha/$v"; done
mkdir -p "$ROOT/beta/only"; echo x > "$ROOT/beta/only/file"

OUT=$(bash "$GC" --root "$ROOT")
ck "dry-run 保留最新 2 个" "$(echo "$OUT" | grep -c 'would-remove')" "2"
ck "dry-run 不删除" "$(find "$ROOT" -mindepth 2 -maxdepth 2 -type d | wc -l)" "5"

OUT=$(bash "$GC" --root "$ROOT" --apply)
ck "apply 删除 2 个" "$(echo "$OUT" | grep -c '^removed ')" "2"
ck "alpha 剩 2 个" "$(find "$ROOT/alpha" -mindepth 1 -maxdepth 1 -type d | wc -l)" "2"
ck "保留了较新的 3/4" "$([ -d "$ROOT/alpha/3" ] && [ -d "$ROOT/alpha/4" ] && echo yes || echo no)" "yes"
ck "beta 单版本不动" "$([ -d "$ROOT/beta/only" ] && echo yes || echo no)" "yes"

bash "$GC" --root / --apply >/dev/null 2>&1
ck "拒绝根目录" "$?" "2"
bash "$GC" --root "$ROOT" --keep 0 >/dev/null 2>&1
ck "拒绝 keep=0" "$?" "2"

echo "===== codeg binaries GC: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" -eq 0 ]
