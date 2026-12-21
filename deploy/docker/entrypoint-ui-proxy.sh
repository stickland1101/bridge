#!/bin/sh
# ui-proxy 入口：等宿主 codeg (127.0.0.1:3080) 就绪再拉代理，auth 从 0600 文件读。
# codeg 不在时不等死：最多等 60s，到了就直接起，代理本身会对上游失败做转发。
set -eu

for _ in $(seq 1 30); do
  if wget -q -T 2 -O /dev/null "http://127.0.0.1:3080/" 2>/dev/null; then
    break
  fi
  sleep 2
done

auth_file="/home/bridge/.local/state/bridge/ui-proxy.auth"
if [ -s "$auth_file" ]; then
  export BRIDGE_UI_AUTH="$(cat "$auth_file")"
fi

exec /usr/local/bin/bridge ui-proxy -listen 127.0.0.1:18771 -target http://127.0.0.1:3080
