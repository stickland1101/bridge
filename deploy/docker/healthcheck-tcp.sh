#!/bin/sh
# 通用 TCP 健康检查：healthcheck-tcp.sh 127.0.0.1 18990
# 只建连，不发数据（18990 是裸 TCP + JSON 头，没有 HTTP 端点，不能用 curl）。
set -eu
host="${1:?usage: healthcheck-tcp.sh <host> <port>}"
port="${2:?usage: healthcheck-tcp.sh <host> <port>}"
python3 -c "import socket, sys; socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=3).close()" "$host" "$port"
