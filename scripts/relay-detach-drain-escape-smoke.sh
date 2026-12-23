#!/usr/bin/env bash
# 真实进程冒烟（逃生开关）：BRIDGE_RELAY_DETACH_DRAIN=0 时删除动态后端必须
# 立即关闭旧隧道，在途流被切断并记 class=tunnel-closed STREAM-DROP。
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"
TMP_ROOT="${RELAY_SMOKE_TMPDIR:-/tmp}"
mkdir -p "$TMP_ROOT"
TMP=$(mktemp -d "$TMP_ROOT/escape-smoke.XXXXXX")
SMOKE_PKG=$(mktemp -d "$ROOT/cmd/root2-escape-smoke.XXXXXX")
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

TOKEN="escape-smoke-token-0123456789abcdef"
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
			select {
			case <-m.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(tunnel.NewListener(m, "tunnel://"+*name)) }()
	<-m.Done()
	_ = srv.Close()
	os.Exit(0)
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

BRIDGE_RELAY_DETACH_DRAIN=0 RELAY_TOKEN="$TOKEN" "$TMP/bridge" relay -listen "127.0.0.1:$RPORT" \
  -token-env RELAY_TOKEN -backends-file "$BF" -policy-refresh 100ms \
  >"$TMP/relay.log" 2>&1 &
RELAY_PID=$!
wait_log "$TMP/relay.log" "relay register listening"
wait_log "$TMP/relay.log" "relay backend agent ->"
wait_log "$TMP/relay.log" "relay backend health ->"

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
echo "REAL_HEALTH_OK"

"$TMP/helper" -reg "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -token "$TOKEN" >"$TMP/helper.log" 2>&1 &
HELPER_PID=$!
wait_log "$TMP/helper.log" "REGISTERED"
wait_log "$TMP/relay.log" "REGISTER OK name=agent"

python3 - "$BPORT2" "$TMP/part1" "$TMP/body" <<'PY' &
import socket, sys
port, marker, out = int(sys.argv[1]), sys.argv[2], sys.argv[3]
s = socket.create_connection(('127.0.0.1', port), timeout=3)
s.sendall(b'GET /stream HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n')
s.settimeout(5)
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

cat > "$TMP/backends.new" <<JSON
{"backends":[{"name":"health","url":"http://127.0.0.1:$BPORT1"}]}
JSON
mv "$TMP/backends.new" "$BF"
wait_log "$TMP/relay.log" "BACKEND-REMOVED name=agent"
line=$(grep -F 'BACKEND-REMOVED name=agent' "$TMP/relay.log" | head -1)
[[ "$line" == *"action=close"* && "$line" == *"escape=true"* ]] || { echo "missing escape classification: $line" >&2; exit 1; }

for i in $(seq 1 80); do
  if ! kill -0 "$HELPER_PID" 2>/dev/null; then break; fi
  sleep 0.05
done
if kill -0 "$HELPER_PID" 2>/dev/null; then
  echo "helper old tunnel not closed immediately in escape mode" >&2
  tail -80 "$TMP/relay.log" >&2
  exit 1
fi
HELPER_PID=""

wait "$CLIENT_PID"
CLIENT_PID=""
python3 - "$TMP/body" <<'PY'
import sys
b = open(sys.argv[1], 'rb').read()
assert b.count(b'part1-') == 1, b
assert b'part2-tail' not in b, b
print('INFLIGHT_STREAM_CUT bytes=%d no_part2=1' % len(b))
PY
wait_log "$TMP/relay.log" "class=tunnel-closed"
python3 -c "import socket,sys; s=socket.socket(); s.settimeout(.2); sys.exit(0 if s.connect_ex(('127.0.0.1',$BPORT2))!=0 else 1)" \
  || { echo "backend port still listening after removal" >&2; exit 1; }
curl -fsS -m 2 "http://127.0.0.1:$BPORT1/v1/health" >/dev/null
grep -F 'BACKEND-REMOVED name=agent' "$TMP/relay.log" | head -1 | sed -E 's/remote=[^ ]+/remote=<redacted>/'
grep -F 'RELAY-STREAM-DROP' "$TMP/relay.log" | head -1 | sed -E 's/remote=[^ ]+/remote=<redacted>/'
echo "REAL_RELAY_ESCAPE_CLOSE_OK action=close escape=true class=tunnel-closed backend_port_closed health_unaffected"
