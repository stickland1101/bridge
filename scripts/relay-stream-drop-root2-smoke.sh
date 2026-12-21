#!/usr/bin/env bash
# 真实进程冒烟：真正编译/启动 `bridge relay`（backends.json 动态后端）和
# `bridge serve`（真实注册隧道），通过真实 TCP/HTTP 调 /v1/health；再用真实
# 隧道协议挂一个带延迟响应的执行端，在请求在途时从 backends.json 删除该
# 后端，核对请求完整收尾、端口立即关闭、relay 日志无 RELAY-STREAM-DROP。
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"
TMP=$(mktemp -d /tmp/lane-keeper0048-root2-smoke.XXXXXX)
SMOKE_PKG=$(mktemp -d "$ROOT/cmd/root2-smoke.XXXXXX")
RELAY_PID=""; SERVE_PID=""; HELPER_PID=""; CLIENT_PID=""
cleanup() {
  for pid in "$CLIENT_PID" "$HELPER_PID" "$SERVE_PID" "$RELAY_PID"; do
    [[ -n "$pid" ]] || continue
    kill "$pid" >/dev/null 2>&1 || true
  done
  for pid in "$CLIENT_PID" "$HELPER_PID" "$SERVE_PID" "$RELAY_PID"; do
    [[ -n "$pid" ]] || continue
    wait "$pid" >/dev/null 2>&1 || true
  done
  rm -rf "$SMOKE_PKG" "$TMP"
}
trap cleanup EXIT

TOKEN="root2-smoke-token-0123456789abcdef"
read -r RPORT BPORT1 BPORT2 < <(python3 - <<'PY'
import socket
ss = []
for _ in range(3):
    s = socket.socket()
    s.bind(('127.0.0.1', 0))
    ss.append(s)
print(' '.join(str(s.getsockname()[1]) for s in ss))
for s in ss:
    s.close()
PY
)
BF="$TMP/backends.json"
cat > "$BF" <<JSON
{"backends":[{"name":"health","url":"http://127.0.0.1:$BPORT1"},{"name":"agent","url":"http://127.0.0.1:$BPORT2"}]}
JSON

go build -o "$TMP/bridge" ./cmd/bridge
cat > "$SMOKE_PKG/main.go" <<'GO'
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/tunnel"
)

func main() {
	reg := flag.String("reg", "", "register ws url")
	name := flag.String("name", "agent", "backend name")
	token := flag.String("token", "", "shared token")
	release := flag.String("release", "", "release marker file")
	flag.Parse()
	m, err := relay.Dial(context.Background(), *reg, *name, *token, tunnel.Options{
		PingInterval: 100 * time.Millisecond, PongTimeout: 3 * time.Second,
	})
	if err != nil {
		log.Fatalf("dial relay: %v", err)
	}
	defer m.Close()
	fmt.Println("REGISTERED")
	mux := http.NewServeMux()
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", "16")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "part1-")
		w.(http.Flusher).Flush()
		for {
			if _, err := os.Stat(*release); err == nil {
				break
			}
			select {
			case <-m.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		_, _ = io.WriteString(w, "part2-tail")
	})
	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(tunnel.NewListener(m, "tunnel://"+*name))
	}()
	<-m.Done()
	_ = srv.Close()
}
GO
go build -o "$TMP/helper" "$SMOKE_PKG"

wait_log() {
  local file=$1 sub=$2 secs=${3:-8} i
  for ((i = 0; i < secs * 20; i++)); do
    if [[ -f "$file" ]] && grep -qF -- "$sub" "$file"; then return 0; fi
    sleep 0.05
  done
  echo "wait_log timeout: $sub in $file" >&2
  tail -80 "$file" >&2 || true
  return 1
}

RELAY_TOKEN="$TOKEN" "$TMP/bridge" relay -listen "127.0.0.1:$RPORT" \
  -token-env RELAY_TOKEN -backends-file "$BF" -policy-refresh 100ms \
  >"$TMP/relay.log" 2>&1 &
RELAY_PID=$!
wait_log "$TMP/relay.log" "relay register listening"
wait_log "$TMP/relay.log" "relay backend agent ->"
wait_log "$TMP/relay.log" "relay backend health ->"

# 1) 真实 bridge serve 反向注册 + 真实 HTTP /v1/health 调用。
BRIDGE_TOKEN="$TOKEN" "$TMP/bridge" serve -name health \
  -connect "ws://127.0.0.1:$RPORT/v1/tunnel/register" -token-env BRIDGE_TOKEN \
  -roots "$TMP" -session=false >"$TMP/serve.log" 2>&1 &
SERVE_PID=$!
wait_log "$TMP/relay.log" "REGISTER OK name=health"
health=""
for i in $(seq 1 80); do
  if health=$(curl -fsS -m 2 "http://127.0.0.1:$BPORT1/v1/health" 2>/dev/null); then break; fi
  sleep 0.05
done
[[ -n "$health" ]] || { echo "health curl failed" >&2; tail -80 "$TMP/serve.log" >&2; exit 1; }
HEALTH_JSON="$health" python3 - <<'PY'
import json, os, sys
d = json.loads(os.environ['HEALTH_JSON'])
assert d.get('ok') is True and d.get('name') == 'health', d
print('REAL_HEALTH_OK name=%s proto=%s' % (d.get('name'), d.get('proto')))
PY

# 2) 真实 relay + 真实隧道协议挂延迟执行端，在途时删除后端。
"$TMP/helper" -reg "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -token "$TOKEN" -release "$TMP/release" >"$TMP/helper.log" 2>&1 &
HELPER_PID=$!
wait_log "$TMP/helper.log" "REGISTERED"
wait_log "$TMP/relay.log" "REGISTER OK name=agent"

python3 - "$BPORT2" "$TMP/part1" "$TMP/body" <<'PY' &
import socket, sys, time
port, marker, out = int(sys.argv[1]), sys.argv[2], sys.argv[3]
s = socket.create_connection(('127.0.0.1', port), timeout=3)
s.sendall(b'GET /stream HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n')
s.settimeout(8)
data = b''
while b'part1-' not in data:
    chunk = s.recv(4096)
    if not chunk:
        break
    data += chunk
open(marker, 'wb').write(b'1')
while True:
    try:
        chunk = s.recv(4096)
    except socket.timeout:
        break
    if not chunk:
        break
    data += chunk
open(out, 'wb').write(data)
s.close()
PY
CLIENT_PID=$!
for i in $(seq 1 100); do [[ -f "$TMP/part1" ]] && break; sleep 0.05; done
[[ -f "$TMP/part1" ]] || { echo "stream did not reach part1" >&2; cat "$TMP/helper.log" "$TMP/relay.log" >&2; exit 1; }
kill -0 "$HELPER_PID"

cat > "$TMP/backends.new" <<JSON
{"backends":[{"name":"health","url":"http://127.0.0.1:$BPORT1"}]}
JSON
mv "$TMP/backends.new" "$BF"
wait_log "$TMP/relay.log" "BACKEND-REMOVED name=agent"
# 监听端口立即关闭，但旧隧道仍在（helper 未退出），在途流继续。
for i in $(seq 1 80); do
  if ! python3 -c "import socket,sys; s=socket.socket(); s.settimeout(.2); sys.exit(0 if s.connect_ex(('127.0.0.1',$BPORT2))==0 else 1)"; then break; fi
  sleep 0.05
done
python3 -c "import socket,sys; s=socket.socket(); s.settimeout(.2); sys.exit(0 if s.connect_ex(('127.0.0.1',$BPORT2))!=0 else 1)" \
  || { echo "backend port still listening after removal" >&2; exit 1; }
kill -0 "$HELPER_PID"

touch "$TMP/release"
wait "$CLIENT_PID"
CLIENT_PID=""
python3 - "$TMP/body" <<'PY'
import sys
b = open(sys.argv[1], 'rb').read()
assert b.count(b'part1-') == 1, b
assert b.count(b'part2-tail') == 1, b
print('INFLIGHT_STREAM_COMPLETED bytes=%d' % len(b))
PY
# 流归零后旧隧道自动回收，helper 随 mux 关闭退出。
for i in $(seq 1 100); do
  if ! kill -0 "$HELPER_PID" 2>/dev/null; then break; fi
  sleep 0.05
done
if kill -0 "$HELPER_PID" 2>/dev/null; then
  echo "helper old tunnel not retired after drain" >&2
  tail -80 "$TMP/relay.log" >&2
  exit 1
fi
HELPER_PID=""
wait_log "$TMP/relay.log" "REGISTER-RETIRE name=agent"
if grep -q 'RELAY-STREAM-DROP' "$TMP/relay.log"; then
  echo "unexpected RELAY-STREAM-DROP in real smoke" >&2
  grep 'RELAY-STREAM-DROP' "$TMP/relay.log" >&2
  exit 1
fi
# 另一个真实后端不受影响。
curl -fsS -m 2 "http://127.0.0.1:$BPORT1/v1/health" >/dev/null
echo "REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected"
