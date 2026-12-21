#!/usr/bin/env bash
# codeg 自定义 agent 二进制缓存回收。
#
# ~/.local/share/codeg/acp-binaries/<agent>/<version>/<platform>/... 由 codeg
# 下载器管理，升级后旧版本不会自动删除。默认 **dry-run**，只报告；--apply
# 才删除。每个 agent 至少保留最新 N 个版本（默认 2），避免把正在用的版本删掉。
#
# 用法:
#   deploy/codeg-acp-binaries-gc.sh                 # dry-run
#   deploy/codeg-acp-binaries-gc.sh --apply
#   deploy/codeg-acp-binaries-gc.sh --keep 3 --apply
#   deploy/codeg-acp-binaries-gc.sh --root /tmp/bin --apply
set -u

ROOT="${CODEG_ACP_BINARIES:-$HOME/.local/share/codeg/acp-binaries}"
KEEP=2
APPLY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --root) ROOT="${2:-}"; shift 2 ;;
    --keep) KEEP="${2:-2}"; shift 2 ;;
    --apply) APPLY=1; shift ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
done
case "$KEEP" in ''|*[!0-9]*) echo "--keep 必须是正整数" >&2; exit 2;; esac
[ "$KEEP" -ge 1 ] || { echo "--keep 至少为 1" >&2; exit 2; }
[ -n "$ROOT" ] && [ "$ROOT" != "/" ] && [ -d "$ROOT" ] || {
  echo "目录不存在或拒绝操作: $ROOT" >&2; exit 2;
}

removed=0; bytes=0; kept=0
for agent_dir in "$ROOT"/*; do
  [ -d "$agent_dir" ] || continue
  agent=$(basename "$agent_dir")
  # 只处理 <agent>/<version> 两层；不递归删未知结构。
  mapfile -t versions < <(find "$agent_dir" -mindepth 1 -maxdepth 1 -type d -printf '%T@ %p\n' \
    | sort -rn | awk '{$1=""; sub(/^ /,""); print}')
  n=${#versions[@]}
  if [ "$n" -le "$KEEP" ]; then
    echo "keep $agent: $n 个版本（<= $KEEP）"
    kept=$((kept+n))
    continue
  fi
  idx=0
  for v in "${versions[@]}"; do
    idx=$((idx+1))
    if [ "$idx" -le "$KEEP" ]; then
      echo "keep $agent/$(basename "$v")"
      kept=$((kept+1))
      continue
    fi
    sz=$(du -sb "$v" 2>/dev/null | awk '{print $1}')
    sz=${sz:-0}
    if [ "$APPLY" -eq 1 ]; then
      rm -rf -- "$v" && echo "removed $agent/$(basename "$v") (${sz}B)"
    else
      echo "would-remove $agent/$(basename "$v") (${sz}B)"
    fi
    removed=$((removed+1)); bytes=$((bytes+sz))
  done
done
echo "---"
if [ "$APPLY" -eq 1 ]; then
  echo "removed=$removed bytes=$bytes kept=$kept root=$ROOT"
else
  echo "dry-run: would_remove=$removed bytes=$bytes kept=$kept root=$ROOT"
  echo "加 --apply 才会真正删除。"
fi
