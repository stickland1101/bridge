#!/usr/bin/env bash
# Run the upstream A2A TCK against the REAL cmd/a2a-server (no stub).
#
# The server requires a bearer token on every A2A route; the upstream TCK does
# not expose a header flag, so this script starts a loopback-only proxy that
# injects the test bearer token. All JSON-RPC traffic still terminates in the
# real a2a-server process and drives a real ACP adapter turn.
#
# Usage (from repo root): test/a2a/scripts/run-tck-authed.sh
# Env: same as smoke-a2a-server.sh, plus TCK_DIR / TCK_PYTHON.
set -euo pipefail

log() { printf '[tck-live] %s\n' "$*"; }
fail() { printf '[tck-live] FAIL: %s\n' "$*" >&2; exit 1; }

GO="${GO:-go}"
REAL_PORT="${A2A_SMOKE_PORT:-18998}"
PROXY_PORT="${A2A_TCK_PROXY_PORT:-18999}"
ADAPTER="${A2A_SMOKE_ADAPTER:-/work/acp-bun/claude-agent-acp}"
CLAUDE="${A2A_SMOKE_CLAUDE:-/work/acp-bun/claude}"
MODEL_OPTION="${A2A_SMOKE_MODEL_OPTION:-sonnet}"

command -v "$GO" >/dev/null 2>&1 || fail "go not found: $GO"
[ -x "$ADAPTER" ] || fail "ACP adapter not executable: $ADAPTER"
[ -x "$CLAUDE" ] || fail "claude CLI not executable: $CLAUDE"

T=$(mktemp -d /tmp/a2a-tck-live-XXXXXX)
SERVER_PID=''
PROXY_PID=''
cleanup() {
  for pid in "$PROXY_PID" "$SERVER_PID"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  if [ "${A2A_SMOKE_KEEP:-}" = "1" ]; then
    log "keeping temp dir: $T"
  else
    rm -rf "$T"
  fi
}
trap cleanup EXIT INT TERM

mkdir -p "$T/tasks" "$T/files" "$T/sessions" "$T/work"
python3 - "$T/signing.key" "$T/bearer" <<'PY'
import secrets, sys
for p in sys.argv[1:]:
    with open(p, 'w') as f:
        f.write(secrets.token_hex(32) + '\n')
PY
chmod 0600 "$T/signing.key" "$T/bearer"
TOKEN=$(tr -d '\r\n' < "$T/bearer")

python3 - "$T/acp.env" "$CLAUDE" <<'PY'
import os, subprocess, sys
path, claude = sys.argv[1], sys.argv[2]
token = os.environ.get('A2A_ACP_AUTH_TOKEN', '').strip()
if not token:
    try:
        token = subprocess.check_output(['pi', 'auth', 'print-api-key', '--provider', 'gptload'], text=True, timeout=30).strip()
    except Exception as e:
        raise SystemExit('no adapter credential: set A2A_ACP_AUTH_TOKEN or configure `pi auth`: ' + type(e).__name__)
values = [
    ('ANTHROPIC_AUTH_TOKEN', token),
    ('ANTHROPIC_BASE_URL', 'https://gptload.stickland.top'),
    ('ANTHROPIC_CUSTOM_HEADERS', 'x-opencode-session: a2a-tck-live\nUser-Agent: pi/1.0'),
    ('ANTHROPIC_DEFAULT_SONNET_MODEL', 'deepseek-v4.1-flash'),
    ('CLAUDE_CODE_EXECUTABLE', claude),
    ('DISABLE_TELEMETRY', '1'),
]
with open(path, 'w') as f:
    os.chmod(path, 0o600)
    for k, v in values:
        f.write('%s=%s\n' % (k, v.replace('\\', '\\\\').replace('\n', '\\n')))
PY

BIN="$T/a2a-server"
log "building real a2a-server"
GOMAXPROCS=2 "$GO" build -o "$BIN" ./cmd/a2a-server || fail "go build failed"

"$BIN" \
  -addr "127.0.0.1:$REAL_PORT" -public-url "http://127.0.0.1:$PROXY_PORT" \
  -backend claude -runtime-kind control -runtime-id tck-control \
  -cwd "$T/work" -task-store-dir "$T/tasks" -file-store-dir "$T/files" \
  -file-store-signing-key-file "$T/signing.key" -session-store-dir "$T/sessions" \
  -bearer-token-file "$T/bearer" -acp-command "$ADAPTER" -acp-env-file "$T/acp.env" \
  -acp-model-option "$MODEL_OPTION" -acp-timeout 5m \
  >>"$T/server.log" 2>&1 &
SERVER_PID=$!

for i in $(seq 1 100); do
  code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$REAL_PORT/healthz" 2>/dev/null || echo 000)
  [ "$code" = "200" ] && break
  kill -0 "$SERVER_PID" 2>/dev/null || { cat "$T/server.log"; fail "server exited early"; }
  sleep 0.1
done
[ "$code" = "200" ] || { cat "$T/server.log"; fail "healthz timeout"; }
log "real a2a-server healthy on 127.0.0.1:$REAL_PORT"

cat > "$T/proxy.py" <<'PY'
import http.client, http.server, os, sys
REAL_PORT = int(sys.argv[1])
TOKEN = open(sys.argv[2]).read().strip()

class Proxy(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def do_GET(self): self.forward('GET')
    def do_POST(self): self.forward('POST')
    def do_PUT(self): self.forward('PUT')
    def do_DELETE(self): self.forward('DELETE')
    def forward(self, method):
        length = int(self.headers.get('Content-Length') or 0)
        body = self.rfile.read(length) if length else None
        headers = {}
        for k, v in self.headers.items():
            if k.lower() not in ('host', 'authorization', 'connection', 'content-length', 'accept-encoding'):
                headers[k] = v
        headers['Authorization'] = 'Bearer ' + TOKEN
        conn = http.client.HTTPConnection('127.0.0.1', REAL_PORT, timeout=600)
        try:
            conn.request(method, self.path, body=body, headers=headers)
            resp = conn.getresponse()
            data = resp.read()
            self.send_response(resp.status)
            for k, v in resp.getheaders():
                if k.lower() not in ('connection', 'content-length', 'transfer-encoding', 'content-encoding'):
                    self.send_header(k, v)
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except Exception as e:
            try:
                self.send_error(502, 'proxy: ' + type(e).__name__)
            except Exception:
                pass
        finally:
            conn.close()
    def log_message(self, *_): pass

srv = http.server.ThreadingHTTPServer(('127.0.0.1', int(os.environ['PROXY_PORT'])), Proxy)
srv.serve_forever()
PY
PROXY_PORT="$PROXY_PORT" python3 "$T/proxy.py" "$REAL_PORT" "$T/bearer" >>"$T/proxy.log" 2>&1 &
PROXY_PID=$!
for i in $(seq 1 100); do
  code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PROXY_PORT/healthz" 2>/dev/null || echo 000)
  [ "$code" = "200" ] && break
  kill -0 "$PROXY_PID" 2>/dev/null || { cat "$T/proxy.log"; fail "proxy exited early"; }
  sleep 0.1
done
[ "$code" = "200" ] || { cat "$T/proxy.log"; fail "proxy timeout"; }
log "auth-injecting loopback proxy healthy on 127.0.0.1:$PROXY_PORT"

log "running upstream TCK (MUST, JSON-RPC) against real a2a-server"
if bash test/a2a/scripts/run-tck.sh "http://127.0.0.1:$PROXY_PORT" 2>&1 | tee "$T/tck.log"; then
  log "TCK=PASS"
else
  log "TCK=FAIL (see $T/tck.log)"
  tail -n 120 "$T/tck.log"
  exit 1
fi
