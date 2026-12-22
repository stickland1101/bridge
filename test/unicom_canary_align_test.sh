#!/usr/bin/env bash
# First-failing fixtures + local real smoke for unicom-canary alignment:
# top-level allowed_roots, installed_version/nginx-patch gate, and unpin preflight.
# Fixture-only: does not touch production configs, codeg, nginx, or tokens.
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
FIX="$ROOT/test/fixtures/unicom-canary-align"
PREFLIGHT="$ROOT/deploy/canary/unicom-canary/preflight-backends.mjs"
UNPIN="$ROOT/deploy/canary/unicom-canary/preflight-unpin.mjs"
TMP="$(mktemp -d /tmp/unicom-canary-align-test.XXXXXX)"
PASS=0
FAIL=0
SERVER_PID=""
cleanup() {
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null
  wait "$SERVER_PID" 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

ok() { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }
check() { # name rc expected_rc output expected_substrings...
  local name="$1" rc="$2" want="$3" out="$4"; shift 4
  if [ "$rc" -ne "$want" ]; then bad "$name rc=$rc want=$want"; return; fi
  local s
  for s in "$@"; do
    if ! grep -q -- "$s" "$out"; then bad "$name missing '$s'"; return; fi
  done
  ok "$name rc=$rc"
}

mkdir -p "$TMP/home/.config/bridge" "$TMP/home/.local/state/bridge"
printf 'fixture-dummy-token-value\n' > "$TMP/home/.config/bridge/unicom.token"
chmod 600 "$TMP/home/.config/bridge/unicom.token"
cp "$FIX/spec-pi-remote-colab.json" "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
chmod 600 "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
cp "$FIX/backends-valid.json" "$TMP/backends.json"
cp "$FIX/sched-clean.json" "$TMP/sched.json"
cp "$FIX/nginx-patched.conf" "$TMP/nginx.conf"
cp "$FIX/agents-null.json" "$TMP/agents.json"
cp "$FIX/spec-pi-remote-colab.json" "$TMP/custom-spec.json"
cat > "$TMP/evidence-pass.txt" <<'EV'
TRUE-CANARY-PASS lane=lane-fixture marker=UNICOM-TRUE-CANARY-DONE transcript_growth=300 serve_growth=43 turn_end=yes evidence=canary-marker installed_version=0.1.0 installed_version_source=api cache_version=0.1.0 fixture=0
EV
cat > "$TMP/evidence-fixture.txt" <<'EV'
TRUE-CANARY-PASS lane=lane-fixture marker=UNICOM-TRUE-CANARY-DONE transcript_growth=300 serve_growth=43 turn_end=yes evidence=canary-marker installed_version=0.1.0 installed_version_source=api cache_version=0.1.0 fixture=1
EV
cat > "$TMP/evidence-ready.txt" <<'EV'
TRUE-CANARY-READY lane=lane-fixture preflight=ok real_machine=PASS-not-proven
EV
cat > "$TMP/approval.txt" <<'TXT'
fixture-approval-only
TXT

cat > "$TMP/server.py" <<'PY'
import http.server, json, os, socketserver
TOKEN = os.environ['FAKE_CODEG_TOKEN']
class H(http.server.BaseHTTPRequestHandler):
    def send_json(self, code, body):
        raw = body if isinstance(body, bytes) else body.encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
    def do_POST(self):
        if self.headers.get('Authorization', '') != 'Bearer ' + TOKEN:
            self.send_json(401, b'{"error":"unauthorized"}')
            return
        if self.path == '/api/acp_list_agents':
            self.send_json(200, open(os.environ['AGENTS_FILE'], 'rb').read())
        elif self.path == '/api/acp_list_custom_agents':
            spec = json.load(open(os.environ['CUSTOM_SPEC_FILE']))
            if isinstance(spec, dict) and 'params' in spec:
                spec = spec['params']
            if isinstance(spec, dict) and 'agents' in spec:
                spec = spec['agents'][0]
            inner = spec.get('spec', spec) if isinstance(spec, dict) else spec
            row = {'registryId': 'pi-remote', 'agentType': 'custom:pi-remote', 'spec': inner}
            self.send_json(200, json.dumps([row]).encode())
        else:
            self.send_json(404, b'{}')
    def log_message(self, *a):
        pass
srv = socketserver.TCPServer(('127.0.0.1', 0), H)
with open(os.environ['PORT_FILE'], 'w') as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
FAKE_CODEG_TOKEN="fixture-codeg-token-value" AGENTS_FILE="$TMP/agents.json" \
  CUSTOM_SPEC_FILE="$TMP/custom-spec.json" PORT_FILE="$TMP/port" \
  python3 "$TMP/server.py" &
SERVER_PID=$!
for _ in $(seq 1 50); do [ -s "$TMP/port" ] && break; sleep 0.1; done
API="http://127.0.0.1:$(cat "$TMP/port")"

reset_fixture() {
  cp "$FIX/backends-valid.json" "$TMP/backends.json"
  cp "$FIX/sched-clean.json" "$TMP/sched.json"
  cp "$FIX/nginx-patched.conf" "$TMP/nginx.conf"
  cp "$FIX/agents-null.json" "$TMP/agents.json"
  cp "$FIX/spec-pi-remote-colab.json" "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
  chmod 600 "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
  cp "$FIX/spec-pi-remote-colab.json" "$TMP/custom-spec.json"
  cp "$TMP/evidence-pass.txt" "$TMP/evidence.txt"
}

run_preflight() {
  local name="$1" want="$2" backends="$3" sched="$4"; shift 4
  HOME="$TMP/home" node "$PREFLIGHT" --fixture --backends "$backends" --sched "$sched" \
    --token-file "$TMP/home/.config/bridge/unicom.token" --backend-name unicom "$@" \
    > "$TMP/out.txt" 2>&1
  local rc=$?
  check "$name" "$rc" "$want" "$TMP/out.txt" "$@"
  if grep -q 'fixture-dummy-token-value' "$TMP/out.txt"; then bad "$name leaked token"; fi
  sed -n '1,6p' "$TMP/out.txt" | sed 's/^/     /'
}

run_unpin() {
  local name="$1" want="$2"; shift 2
  local extra=()
  if [ "${NO_EVIDENCE:-0}" != 1 ]; then extra+=(--evidence "${EVIDENCE_FILE:-$TMP/evidence.txt}"); fi
  if [ "${NO_APPROVAL:-0}" != 1 ]; then extra+=(--approval fixture-approval); fi
  HOME="$TMP/home" CODEG_TOKEN="${TEST_CODEG_TOKEN:-fixture-codeg-token-value}" \
    node "$UNPIN" --backends "$TMP/backends.json" --sched "$TMP/sched.json" \
      --token-file "$TMP/home/.config/bridge/unicom.token" \
      --spec "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json" \
      --registry-id pi-remote --codeg-api-url "$API" --nginx-site "$TMP/nginx.conf" \
      --expected-token-ref '~/.config/bridge/unicom.token' \
      "${extra[@]}" "$@" > "$TMP/out.txt" 2>&1
  local rc=$?
  check "$name" "$rc" "$want" "$TMP/out.txt" "$@"
  if grep -q 'fixture-dummy-token-value\|fixture-codeg-token-value' "$TMP/out.txt"; then
    bad "$name leaked token"
  fi
  sed -n '1,6p' "$TMP/out.txt" | sed 's/^/     /'
}

# --- preflight-backends: valid real schema vs old entry-level shape ---
reset_fixture
run_preflight 'preflight-backends valid top-level allowed_roots' 0 "$TMP/backends.json" "$TMP/sched.json" 'PREFLIGHT-OK' 'allowed_roots_scope=top-level'
run_preflight 'preflight-backends rejects entry-level allowed_roots' 2 "$FIX/backends-nested.json" "$FIX/sched-clean.json" 'allowed-roots-misplaced-entry' 'allowed-roots-missing-top-level'
run_preflight 'preflight-backends rejects alias duplicate entries' 2 "$FIX/backends-conflict.json" "$FIX/sched-clean.json" 'backend-entry-count=2'
run_preflight 'preflight-backends rejects sched routing alias' 2 "$TMP/backends.json" "$FIX/sched-routing-unicom.json" 'sched-routing-order-contains-unicom'

# --- preflight-unpin: PASS path and installed_version gate ---
reset_fixture
run_unpin 'unpin preflight OK (installed_version null + nginx patch)' 0 'UNPIN-PREFLIGHT-OK' 'installed_version=null installed_version_source=nginx-patch' 'fallback_present=yes' 'allowed_roots_scope=top-level'

reset_fixture
cp "$FIX/agents-version.json" "$TMP/agents.json"
cp "$FIX/nginx-unpatched.conf" "$TMP/nginx.conf"
run_unpin 'unpin preflight OK (installed_version from API)' 0 'UNPIN-PREFLIGHT-OK' 'installed_version=0.1.0 installed_version_source=api' 'nginx_patch=not-needed'

reset_fixture
cp "$FIX/nginx-unpatched.conf" "$TMP/nginx.conf"
run_unpin 'unpin preflight blocks null installed_version without patch' 2 'installed-version-missing' 'nginx_patch=no'

# --- evidence / approval gates ---
reset_fixture
EVIDENCE_FILE="$TMP/evidence-fixture.txt" run_unpin 'unpin preflight blocks fixture evidence' 2 'evidence-is-fixture'
reset_fixture
EVIDENCE_FILE="$TMP/evidence-ready.txt" run_unpin 'unpin preflight blocks preflight-only evidence' 2 'evidence-not-true-canary-pass'
reset_fixture
NO_EVIDENCE=1 run_unpin 'unpin preflight blocks missing evidence' 2 'evidence-missing'
reset_fixture
NO_APPROVAL=1 run_unpin 'unpin preflight blocks missing approval' 2 'approval-missing'

# --- spec pin gates ---
reset_fixture
cp "$FIX/spec-pi-remote-auto.json" "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
cp "$FIX/spec-pi-remote-auto.json" "$TMP/custom-spec.json"
run_unpin 'unpin preflight blocks already auto' 2 'backend-pin=auto'

reset_fixture
cp "$FIX/spec-pi-remote-duplicate.json" "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
cp "$FIX/spec-pi-remote-duplicate.json" "$TMP/custom-spec.json"
run_unpin 'unpin preflight blocks duplicate -backend' 2 'backend-flag-count=2'

reset_fixture
chmod 644 "$TMP/home/.local/state/bridge/custom-agent-pi-remote.json"
run_unpin 'unpin preflight blocks unsafe spec mode' 2 'spec-mode=644'

reset_fixture
cp "$FIX/spec-pi-remote-mismatch.json" "$TMP/custom-spec.json"
run_unpin 'unpin preflight blocks API/local spec mismatch' 2 'spec-api-mismatch'

# --- backends / sched / API / agent gates ---
reset_fixture
cp "$FIX/backends-nested.json" "$TMP/backends.json"
run_unpin 'unpin preflight blocks entry-level allowed_roots' 2 'allowed-roots-misplaced-entry'

reset_fixture
cp "$FIX/sched-routing-unicom.json" "$TMP/sched.json"
run_unpin 'unpin preflight blocks sched routing unicom' 2 'sched-routing-order-contains-unicom'

reset_fixture
cp "$FIX/agents-disabled.json" "$TMP/agents.json"
run_unpin 'unpin preflight blocks disabled codeg agent' 2 'codeg-agent-not-enabled'

reset_fixture
TEST_CODEG_TOKEN=wrong-token run_unpin 'unpin preflight blocks codeg API unauthorized' 2 'codeg-custom-agents-api=http_status=401'

printf '\n===== unicom canary align fixture: 通过 %d / 失败 %d =====\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
