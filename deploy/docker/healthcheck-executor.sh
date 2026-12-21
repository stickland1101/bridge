#!/bin/sh
# 执行端健康检查：serve 没有入站端口，检查进程表里还有 bridge serve。
# 注意不能用 /proc/1：compose 的 init: true 会让 tini 当 PID 1。
set -eu
pgrep -f 'bridge serve' >/dev/null 2>&1
