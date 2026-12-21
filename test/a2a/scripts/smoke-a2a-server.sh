#!/usr/bin/env bash
# Live smoke for cmd/a2a-server: real ACP adapter turn + bearer enforcement +
# durable SessionStore + signed FileStore access (unsigned access is denied).
#
# Usage (from repo root):
#   test/a2a/scripts/smoke-a2a-server.sh
#
# Env (optional):
#   GO                    go binary (default: go on PATH)
#   A2A_SMOKE_PORT        local port (default 18997)
#   A2A_SMOKE_ADAPTER     ACP adapter binary (default /work/acp-bun/claude-agent-acp)
#   A2A_SMOKE_CLAUDE      claude CLI used by the adapter (default /work/acp-bun/claude)
#   A2A_SMOKE_MODEL_OPTION session/set_config_option value (default sonnet)
#   A2A_SIGNING_KEY_FILE  0600 production key file; when absent a THROWAWAY
#                         test key is generated in a temp dir (never printed)
#   A2A_ACP_AUTH_TOKEN    adapter credential; when absent resolved via
#                         `pi auth print-api-key --provider gptload`
#
# Nothing is deployed: the server listens on 127.0.0.1 only and is killed on exit.
set -euo pipefail

log() { printf '[smoke] %s\n' "$*"; }
fail() { printf '[smoke] FAIL: %s\n' "$*" >&2; exit 1; }

GO="${GO:-go}"
PORT="${A2A_SMOKE_PORT:-18997}"
ADAPTER="${A2A_SMOKE_ADAPTER:-/work/acp-bun/claude-agent-acp}"
CLAUDE="${A2A_SMOKE_CLAUDE:-/work/acp-bun/claude}"
MODEL_OPTION="${A2A_SMOKE_MODEL_OPTION:-sonnet}"
BASE="http://127.0.0.1:$PORT"
TOKEN_TEXT='A2A_SMOKE_OK'

command -v "$GO" >/dev/null 2>&1 || fail "go not found: $GO"
[ -x "$ADAPTER" ] || fail "ACP adapter not executable: $ADAPTER"
[ -x "$CLAUDE" ] || fail "claude CLI not executable: $CLAUDE"
command -v python3 >/dev/null 2>&1 || fail "python3 not found"
command -v curl >/dev/null 2>&1 || fail "curl not found"

T=$(mktemp -d /tmp/a2a-wire-smoke-XXXXXX)
PID=''
cleanup() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  if [ "${A2A_SMOKE_KEEP:-}" = "1" ]; then
    log "keeping temp dir: $T"
  else
    rm -rf "$T"
  fi
}
trap cleanup EXIT INT TERM

mkdir -p "$T/tasks" "$T/files" "$T/sessions" "$T/work"
KEY="$T/signing.key"
if [ -n "${A2A_SIGNING_KEY_FILE:-}" ]; then
  [ -r "$A2A_SIGNING_KEY_FILE" ] || fail "signing key file is not readable"
  cp "$A2A_SIGNING_KEY_FILE" "$KEY"
  log "signing key: supplied by A2A_SIGNING_KEY_FILE"
else
  python3 - "$KEY" <<'PY'
import secrets, sys
with open(sys.argv[1], "w") as f:
    f.write(secrets.token_hex(32) + "\n")
PY
  log "signing key: throwaway test key generated in temp dir (production key not touched)"
fi
chmod 0600 "$KEY"

BEARER="$T/bearer"
python3 - "$BEARER" <<'PY'
import secrets, sys
open(sys.argv[1], "w").write(secrets.token_urlsafe(32) + "\n")
PY
chmod 0600 "$BEARER"
TOKEN=$(tr -d '\r\n' < "$BEARER")

ACP_ENV="$T/acp.env"
python3 - "$ACP_ENV" "$CLAUDE" <<'PY'
import os, subprocess, sys
path, claude = sys.argv[1], sys.argv[2]
token = os.environ.get('A2A_ACP_AUTH_TOKEN', '').strip()
if not token:
    try:
        token = subprocess.check_output(
            ['pi', 'auth', 'print-api-key', '--provider', 'gptload'],
            text=True, timeout=30).strip()
    except Exception as e:
        raise SystemExit('no adapter credential: set A2A_ACP_AUTH_TOKEN or configure `pi auth` (gptload): ' + type(e).__name__)
if not token:
    raise SystemExit('adapter credential is empty')
values = [
    ('ANTHROPIC_AUTH_TOKEN', token),
    ('ANTHROPIC_BASE_URL', 'https://gptload.stickland.top'),
    ('ANTHROPIC_CUSTOM_HEADERS', 'x-opencode-session: a2a-wire-smoke\nUser-Agent: pi/1.0'),
    ('ANTHROPIC_DEFAULT_SONNET_MODEL', 'deepseek-v4.1-flash'),
    ('CLAUDE_CODE_EXECUTABLE', claude),
    ('DISABLE_TELEMETRY', '1'),
]
with open(path, 'w') as f:
    os.chmod(path, 0o600)
    for k, v in values:
        v = v.replace('\\', '\\\\').replace('\n', '\\n')
        f.write(f'{k}={v}\n')
PY
log "ACP adapter env written to 0600 temp file (credential not printed)"

BIN="$T/a2a-server"
log "building a2a-server"
GOMAXPROCS=2 "$GO" build -o "$BIN" ./cmd/a2a-server || fail "go build ./cmd/a2a-server failed"

start_server() {
  "$BIN" \
    -addr "127.0.0.1:$PORT" -public-url "$BASE" \
    -backend claude -runtime-kind control -runtime-id smoke-control \
    -cwd "$T/work" -task-store-dir "$T/tasks" -file-store-dir "$T/files" \
    -file-store-signing-key-file "$KEY" -session-store-dir "$T/sessions" \
    -bearer-token-file "$BEARER" \
    -acp-command "$ADAPTER" -acp-env-file "$ACP_ENV" \
    -acp-model-option "$MODEL_OPTION" -acp-timeout 5m \
    >>"$T/server.log" 2>&1 &
  PID=$!
  local i=0 code=000
  while [ "$i" -lt 100 ]; do
    code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/healthz" 2>/dev/null || echo 000)
    [ "$code" = "200" ] && return 0
    kill -0 "$PID" 2>/dev/null || { log "server exited early; log follows"; cat "$T/server.log"; return 1; }
    sleep 0.1
    i=$((i + 1))
  done
  log "healthz timeout; server log follows"
  cat "$T/server.log"
  return 1
}

log "starting a2a-server on 127.0.0.1:$PORT"
start_server || fail "server did not become healthy"

log "test 1: unauthenticated JSON-RPC request must be rejected"
BODY='{"jsonrpc":"2.0","id":"u1","method":"SendMessage","params":{"message":{"messageId":"u1","role":"user","parts":[{"text":"hello"}]}}}'
code=$(curl -s -o "$T/unauth.json" -w '%{http_code}' -X POST "$BASE/" \
  -H 'Content-Type: application/json' -H 'A2A-Version: 1.0' -d "$BODY")
[ "$code" = "401" ] || fail "unauthenticated status = $code, want 401"
grep -q unauthorized "$T/unauth.json" || fail "unauthenticated body lacks error: $(cat "$T/unauth.json")"
log "UNAUTHORIZED=PASS (HTTP 401)"

log "test 2: authenticated AgentCard advertises bridge-bearer"
ac_code=$(curl -s -o "$T/card.json" -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$BASE/.well-known/agent-card.json")
[ "$ac_code" = "200" ] || fail "card status = $ac_code, want 200"
python3 - "$T/card.json" <<'PY'
import json, sys
card = json.load(open(sys.argv[1]))
schemes = card.get('securitySchemes') or {}
assert 'bridge-bearer' in schemes, 'card missing bridge-bearer scheme'
assert card.get('supportedInterfaces'), 'card missing interfaces'
print('[smoke] card runtime=' + str((card.get('x-bridge') or {}).get('runtime', 'n/a')))
PY
log "CARD=PASS"

log "test 3: real ACP turn through a2a-server"
python3 - "$BASE" "$BEARER" "$TOKEN_TEXT" "$T/turn.json" <<'PY'
import json, sys, time, urllib.request
base, token_file, want, out = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
token = open(token_file).read().strip()

def post(method, params, rid):
    body = json.dumps({'jsonrpc': '2.0', 'id': rid, 'method': method, 'params': params}).encode()
    req = urllib.request.Request(base + '/', data=body, headers={
        'Content-Type': 'application/json', 'A2A-Version': '1.0',
        'Authorization': 'Bearer ' + token})
    with urllib.request.urlopen(req, timeout=120) as r:
        return json.load(r)

def text_of(obj):
    out = []
    if isinstance(obj, dict):
        for k, v in obj.items():
            if k == 'text' and isinstance(v, str):
                out.append(v)
            else:
                out.append(text_of(v))
    elif isinstance(obj, list):
        for v in obj:
            out.append(text_of(v))
    return ' '.join(x for x in out if x)

def unwrap(res):
    value = res.get('result') or {}
    return value.get('task') or value

def state_of(task):
    return str((task.get('status') or {}).get('state') or '').lower()

def terminal(state):
    return any(state.endswith(x) for x in ('completed', 'failed', 'canceled', 'cancelled', 'input-required', 'input_required'))

payload = {'message': {'messageId': 'smoke-turn-1', 'role': 'user',
                       'parts': [{'text': 'Reply with exactly ' + want + ' and nothing else.'}]},
           'configuration': {'acceptedOutputModes': ['text']}}
res = post('SendMessage', payload, 'send-1')
if 'error' in res:
    raise SystemExit('SendMessage error: ' + json.dumps(res['error'])[:400])
task = unwrap(res)
print('[smoke] SendMessage task keys=' + ','.join(sorted(task)))
tid = task.get('id')
cid = task.get('contextId')
state = state_of(task)
deadline = time.time() + 300
while tid and not terminal(state) and time.time() < deadline:
    time.sleep(1)
    res = post('GetTask', {'id': tid}, 'get-' + str(int(time.time())))
    if 'error' in res:
        raise SystemExit('GetTask error: ' + json.dumps(res['error'])[:400])
    task = unwrap(res)
    state = state_of(task)
blob = text_of(task)
if want not in blob:
    raise SystemExit('no ' + want + ' in turn result (state=' + state + '): ' + blob[:400])
if not state.endswith('completed'):
    raise SystemExit('task state = ' + state + ', want completed; task=' + json.dumps(task)[:1200])
json.dump({'taskId': tid, 'contextId': cid}, open(out, 'w'))
print('[smoke] task=' + str(tid) + ' context=' + str(cid) + ' state=' + state)
PY
log "REAL_TURN=PASS"

log "test 4: FileStore signed URL works, unsigned URL is denied"
printf 'a2a wire smoke payload %s\n' "$(date -u +%FT%TZ)" > "$T/payload.bin"
HASH=$(sha256sum "$T/payload.bin" | cut -d' ' -f1)
mkdir -p "$T/files/objects/${HASH:0:2}"
cp "$T/payload.bin" "$T/files/objects/${HASH:0:2}/$HASH"
unsigned=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/files/$HASH")
[ "$unsigned" = "401" ] || fail "unsigned file request status = $unsigned, want 401 (bearer guard)"
unsigned_auth=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$BASE/files/$HASH")
[ "$unsigned_auth" = "403" ] || fail "unsigned file request with bearer = $unsigned_auth, want 403 (signature guard)"
SIGURL=$(python3 - "$KEY" "$HASH" <<'PY'
import hashlib, hmac, sys, time
key = open(sys.argv[1], 'rb').read().strip()
h = sys.argv[2]
exp = int(time.time()) + 600
sig = hmac.new(key, (h + '\n' + str(exp)).encode(), hashlib.sha256).hexdigest()
print('/files/%s?expires=%d&sig=%s' % (h, exp, sig))
PY
)
signed=$(curl -s -o "$T/download.bin" -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$BASE$SIGURL")
[ "$signed" = "200" ] || fail "signed file status = $signed, want 200"
cmp -s "$T/payload.bin" "$T/download.bin" || fail "signed file bytes differ"
log "FILE_STORE=PASS (unsigned 401/403, signed 200, bytes match)"

log "test 5: SessionStore survives a process restart"
python3 - "$T/sessions/sessions.json" "$T/turn.json" <<'PY'
import json, sys
store = json.load(open(sys.argv[1]))
ctx = json.load(open(sys.argv[2]))['contextId']
assert ctx in store, 'contextId missing from persisted session index'
assert store[ctx].get('SessionID'), 'session id missing from binding'
print('[smoke] persisted context=' + ctx)
PY
kill "$PID" 2>/dev/null || true
wait "$PID" 2>/dev/null || true
PID=''
start_server || fail "server did not restart"
python3 - "$BASE" "$BEARER" "$TOKEN_TEXT" "$T/turn.json" <<'PY'
import json, sys, time, urllib.request
base, token_file, want, ctx_file = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
token = open(token_file).read().strip()
ctx = json.load(open(ctx_file))['contextId']

def call(method, params, rid):
    body = json.dumps({'jsonrpc': '2.0', 'id': rid, 'method': method, 'params': params}).encode()
    req = urllib.request.Request(base + '/', data=body, headers={
        'Content-Type': 'application/json', 'A2A-Version': '1.0',
        'Authorization': 'Bearer ' + token})
    with urllib.request.urlopen(req, timeout=120) as r:
        return json.load(r)

def text_of(obj):
    if isinstance(obj, dict):
        return ' '.join(text_of(v) if k != 'text' else str(v) for k, v in obj.items())
    if isinstance(obj, list):
        return ' '.join(text_of(v) for v in obj)
    return ''

def unwrap(res):
    value = res.get('result') or {}
    return value.get('task') or value

def state_of(task):
    return str((task.get('status') or {}).get('state') or '').lower()

def terminal(state):
    return any(state.endswith(x) for x in ('completed', 'failed', 'canceled', 'cancelled', 'input-required', 'input_required'))

payload = {'message': {'messageId': 'smoke-turn-2', 'role': 'user', 'contextId': ctx,
                       'parts': [{'text': 'Reply with exactly ' + want + ' again.'}]}}
res = call('SendMessage', payload, 'send-2')
if 'error' in res:
    raise SystemExit('SendMessage error: ' + json.dumps(res['error'])[:400])
task = unwrap(res)
tid = task.get('id')
state = state_of(task)
deadline = time.time() + 300
while tid and not terminal(state) and time.time() < deadline:
    time.sleep(1)
    r = call('GetTask', {'id': tid}, 'get2-' + str(int(time.time())))
    task = unwrap(r)
    state = state_of(task)
blob = text_of(task)
if want not in blob or not state.endswith('completed'):
    raise SystemExit('post-restart turn failed (state=' + state + '): ' + blob[:400])
print('[smoke] post-restart task=' + str(tid) + ' state=' + state)
PY
log "SESSION_RESTART=PASS"

log "SMOKE=PASS (server log tail follows)"
tail -n 5 "$T/server.log" || true
