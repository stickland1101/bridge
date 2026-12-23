#!/usr/bin/env bash
# Smoke: start the real cred-broker process with direct_fetch enabled, mint a
# capability on its unix admin socket, exchange it at POST /v1/capability/direct-fetch
# against a loopback fake GitHub API, prove narrowing/cache/denial/revoke and
# that audit carries coordinates/fingerprint but never token or key material.
# Uses only an ephemeral fake RSA key; never reads the production key entry.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
T=$(mktemp -d /tmp/cred-direct-smoke.XXXXXX)
trap 'kill ${BROKER_PID:-} ${FAKE_PID:-} 2>/dev/null || true; rm -rf "$T"' EXIT
go build -o "$T/cred-broker" ./cmd/cred-broker
go build -o "$T/cred-key" ./cmd/cred-key
P=$(python3 - <<'PY'
import socket
s=socket.socket(); s.bind(('127.0.0.1',0)); print(s.getsockname()[1]); s.close()
PY
)
DP=$(python3 - <<'PY'
import socket
s=socket.socket(); s.bind(('127.0.0.1',0)); print(s.getsockname()[1]); s.close()
PY
)
mkdir -p "$T/state"
"$T/cred-key" init-key -key-file "$T/master.key" >/dev/null
# Fake key for smoke only (never the production App key); never print it.
openssl genrsa -traditional 2048 2>/dev/null | base64 -w0 | "$T/cred-key" import -store "$T/state" -key-file "$T/master.key" -name git/bridge-cred-direct -kind git -username 'app:6345853/installation:196115378' -upstream https://github.com -ops fetch -repos stickland1101/bridge -in - >/dev/null
cat > "$T/fake_github.py" <<'PY'
import json, os, sys, time
from http.server import HTTPServer, BaseHTTPRequestHandler
port = int(sys.argv[1]); log = sys.argv[2]
state = {'mints': 0, 'deletes': 0, 'mint_requests': []}
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _log(self):
        with open(log, 'w') as f: json.dump(state, f)
    def do_GET(self):
        if self.path == '/healthz':
            self.send_response(200); self.end_headers(); self.wfile.write(b'ok')
        else:
            self.send_response(404); self.end_headers()
    def do_POST(self):
        n = int(self.headers.get('Content-Length', '0'))
        body = self.rfile.read(n).decode()
        if self.path == '/app/installations/196115378/access_tokens':
            if os.path.exists(log + '.throttle'):
                state['throttled'] = state.get('throttled', 0) + 1
                self._log()
                self.send_response(429); self.send_header('Retry-After','1'); self.send_header('Content-Length','0'); self.end_headers()
                return
            state['mints'] += 1
            auth = self.headers.get('Authorization', '')
            state['mint_requests'].append({'body': json.loads(body), 'auth_is_bearer_jwt': auth.startswith('Bearer ey')})
            self._log()
            out = json.dumps({'token': 'ghs_smoke_fake_%d' % state['mints'], 'expires_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time()+600))}).encode()
            self.send_response(201); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(out))); self.end_headers(); self.wfile.write(out)
        else:
            self.send_response(404); self.end_headers()
    def do_DELETE(self):
        if self.path == '/installation/token':
            state['deletes'] += 1
            auth = self.headers.get('Authorization', '')
            state.setdefault('delete_auths', []).append(auth.startswith('Bearer ghs_'))
            self._log()
            self.send_response(204); self.end_headers()
        else:
            self.send_response(404); self.end_headers()
HTTPServer(('127.0.0.1', port), H).serve_forever()
PY
python3 "$T/fake_github.py" "$P" "$T/fake_log.json" &
FAKE_PID=$!
for i in $(seq 1 100); do
  curl -fsS "http://127.0.0.1:$P/healthz" >/dev/null 2>&1 && break
  sleep 0.05
done
cat > "$T/config.json" <<JSON
{
  "data_addr": "127.0.0.1:$DP",
  "admin_socket": "$T/admin.sock",
  "state_dir": "$T/state",
  "entries": [],
  "keystore": true,
  "key_file": "$T/master.key",
  "direct_fetch": true,
  "direct_fetch_api_base": "http://127.0.0.1:$P"
}
JSON
chmod 600 "$T/config.json"
"$T/cred-broker" -config "$T/config.json" -keystore-source keys_json -keystore-dualwrite off >"$T/broker.log" 2>&1 &
BROKER_PID=$!
for i in $(seq 1 100); do
  [ -S "$T/admin.sock" ] && break
  if ! kill -0 "$BROKER_PID" 2>/dev/null; then echo "broker exited early"; cat "$T/broker.log"; exit 9; fi
  sleep 0.05
done
[ -S "$T/admin.sock" ] || { echo "no admin socket"; cat "$T/broker.log"; exit 8; }
ISSUE=$(curl -sS --unix-socket "$T/admin.sock" -X POST http://localhost/v1/capability -H 'Content-Type: application/json' -d '{"lane":"lane-smoke-direct","repo":"stickland1101/bridge","ttl_s":120,"grants":[{"entry":"git/bridge-cred-direct","ops":["fetch"],"repos":["stickland1101/bridge"]}]}')
CAP=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' <<<"$ISSUE")
# Upstream throttle: GitHub 429 must cool the broker down instead of being
# retried as a generic 502, and must not mint more tokens.
touch "$T/fake_log.json.throttle"
BODY0=$(curl -sS -w '\n%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"stickland1101/bridge"}')
CODE0=$(tail -n1 <<<"$BODY0")
RESP0=$(sed '$d' <<<"$BODY0")
echo "smoke throttle http_code=$CODE0"
BODY0B=$(curl -sS -w '\n%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"stickland1101/bridge"}')
CODE0B=$(tail -n1 <<<"$BODY0B")
echo "smoke throttle_cooldown http_code=$CODE0B"
python3 - <<PY
import json
r=json.loads('''$RESP0''')
assert r.get('code')=='quota-exceeded', r
assert r.get('retry_after_s',0)>0, r
fl=json.load(open('$T/fake_log.json'))
assert fl.get('throttled')==1, fl
assert fl['mints']==0, fl
PY
rm -f "$T/fake_log.json.throttle"
sleep 1.2
BODY=$(curl -sS -w '\n%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"stickland1101/bridge"}')
CODE1=$(tail -n1 <<<"$BODY")
RESP1=$(sed '$d' <<<"$BODY")
echo "smoke mint1 http_code=$CODE1"
python3 - <<PY
import json
r=json.loads('''$RESP1''')
assert r['username']=='x-access-token', r
assert r['token']=='ghs_smoke_fake_1', r
assert set(r)=={'username','token','expires_at'}, r
PY
# Second call: cache hit (must stay one upstream mint).
BODY2=$(curl -sS -w '\n%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"stickland1101/bridge"}')
CODE2=$(tail -n1 <<<"$BODY2")
echo "smoke mint2 cache_hit http_code=$CODE2"
# Cross-repo denial, no upstream mint.
CODE3=$(curl -sS -o "$T/deny.json" -w '%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"other/repo"}')
echo "smoke cross_repo http_code=$CODE3"
python3 - <<PY
import json
d=json.load(open('$T/deny.json'))
assert d.get('code')=='repo-not-allowed', d
PY
# Revoke via admin socket: must settle upstream DELETE /installation/token.
REV=$(curl -sS --unix-socket "$T/admin.sock" -X POST http://localhost/v1/capability/revoke -H 'Content-Type: application/json' -d "{\"token\":\"$CAP\"}" -w '\n%{http_code}')
echo "smoke revoke http_code=$(tail -n1 <<<"$REV")"
CODE4=$(curl -sS -o "$T/revoked.json" -w '%{http_code}' -X POST "http://127.0.0.1:$DP/v1/capability/direct-fetch" -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"repo":"stickland1101/bridge"}')
echo "smoke revoked_token http_code=$CODE4"
python3 - <<PY
import json
d=json.load(open('$T/revoked.json'))
assert d.get('code')=='token-revoked', d
fl=json.load(open('$T/fake_log.json'))
assert fl['mints']==1, fl
assert fl.get('throttled')==1, fl
assert fl['deletes']==1, fl
req=fl['mint_requests'][0]
assert req['body']=={'repository_ids':[1463997650],'permissions':{'contents':'read','metadata':'read'}}, req
assert req['auth_is_bearer_jwt'] is True, req
assert fl['delete_auths']==[True], fl
print('smoke fake_upstream mints=%d deletes=%d narrowed_body=%s' % (fl['mints'], fl['deletes'], json.dumps(req['body'], sort_keys=True)))
PY
# Audit must record lane/repo/expiry/fingerprint and never token/key material.
python3 - <<PY
import json
rows=[json.loads(l) for l in open('$T/state/audit.jsonl')]
mints=[r for r in rows if r.get('event')=='direct-fetch.mint']
assert mints, rows
m=mints[0]
assert m.get('lane')=='lane-smoke-direct', m
assert m.get('repo')=='stickland1101/bridge', m
blob=open('$T/state/audit.jsonl').read()
for forbidden in ['ghs_smoke_fake', '$CAP', 'PRIVATE KEY']:
    assert forbidden not in blob, 'secret leaked to audit: '+forbidden[:12]
print('smoke audit_rows=%d direct_fetch_mint=%d no_secret_values=true' % (len(rows), len(mints)))
PY
kill "$BROKER_PID" "$FAKE_PID" 2>/dev/null || true
wait "$BROKER_PID" 2>/dev/null || true
wait "$FAKE_PID" 2>/dev/null || true
echo "SMOKE_RC=0"
