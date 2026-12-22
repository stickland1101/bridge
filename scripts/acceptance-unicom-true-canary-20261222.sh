#!/usr/bin/env bash
# Local acceptance for the true-unicom-canary package.
#
# This is a FIXTURE: a fake codeg-cli, real loopback HTTP health + codeg API
# servers, a real transcript/serve log, and the real true-canary.mjs. It proves
# the package's PASS path and blocked paths with real subprocesses and raw rc.
# It is NOT a unicom PASS: the real machine evidence is still required.
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/deploy/canary/unicom-canary/true-canary.mjs"
REPO="$ROOT"
TMP="$(mktemp -d /tmp/unicom-true-canary-accept.XXXXXX)"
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

mkdir -p "$TMP/home/.local/share/codeg/acp-binaries/pi-unicom-probe/0.1.0/linux-x86_64" \
         "$TMP/home/.local/state/bridge" "$TMP/bin" "$TMP/run"
printf '#!/bin/sh\n' > "$TMP/home/.local/share/codeg/acp-binaries/pi-unicom-probe/0.1.0/linux-x86_64/acp-remote"
chmod +x "$TMP/home/.local/share/codeg/acp-binaries/pi-unicom-probe/0.1.0/linux-x86_64/acp-remote"
# The fixture HOME keeps the broker insteadOf rewrite so Gate0 sees no direct github.
git config --file "$TMP/home/.gitconfig" url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf https://github.com/
git config --file "$TMP/home/.gitconfig" --add url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf git@github.com:

cat > "$TMP/spec-good.json" <<'JSON'
{"registryId":"pi-unicom-probe","spec":{"binary":{"linux-x86_64":{"cmd":"./acp-remote","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","args":["-backend","unicom-win","-cwd","C:\\work","-adapter","C:\\work\\pi-acp-pkg.cjs","-set","HOME=C:\\work\\.home","-log"]}}}}
JSON
cat > "$TMP/spec-fallback.json" <<'JSON'
{"registryId":"pi-unicom-probe","spec":{"binary":{"linux-x86_64":{"cmd":"./acp-remote","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","args":["-backend","unicom-win","-cwd","C:\\work","-adapter","C:\\work\\pi-acp-pkg.cjs","-fallback"]}}}}
JSON
cp "$TMP/spec-good.json" "$TMP/home/.local/state/bridge/custom-agent-pi-unicom-probe.json"

cat > "$TMP/backends-good.json" <<'JSON'
{"backends":[{"name":"unicom-win","url":"http://127.0.0.1:19024","kind":"resident","token_file":"~/.config/bridge/unicom.token","priority":200,"session":true,"exec":true,"max_concurrent":4}],"allowed_roots":{"unicom-win":["C:\\work","C:\\Windows\\Temp"]}}
JSON
cat > "$TMP/backends-nested.json" <<'JSON'
{"backends":[{"name":"unicom-win","url":"http://127.0.0.1:19024","kind":"resident","token_file":"~/.config/bridge/unicom.token","priority":200,"session":true,"exec":true,"max_concurrent":4,"allowed_roots":["C:\\work","C:\\Windows\\Temp"]}]}
JSON
: > "$TMP/transcript.jsonl"
: > "$TMP/serve.log"
printf '%s\n' '{"ok":true,"os":"windows","host":"unicom-win"}' > "$TMP/health.json"
printf '%s\n' '[{"agent_type":"custom:pi-unicom-probe","registry_id":"pi-unicom-probe","enabled":true,"installed_version":"0.1.0"}]' > "$TMP/agents.json"
cat > "$TMP/nginx-patched.conf" <<'CONF'
# codeg-ui-sdk-preflight-patch: fixture patch marker
sub_filter 'e.enabled?e.available?e.installed_version?{kind:"none",reason:""}' 'e.enabled?e.available?(e.installed_version||0===(e.agent_type||"").indexOf("custom:"))?{kind:"none",reason:""}';
CONF
printf '%s\n' '# no codeg patch here' > "$TMP/nginx-unpatched.conf"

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
    def do_GET(self):
        if self.path == '/v1/health':
            self.send_json(200, open(os.environ['HEALTH_FILE'], 'rb').read())
        else:
            self.send_json(404, b'{}')
    def do_POST(self):
        if self.path == '/api/acp_list_agents':
            if self.headers.get('Authorization', '') != 'Bearer ' + TOKEN:
                self.send_json(401, b'{"error":"unauthorized"}')
                return
            self.send_json(200, open(os.environ['AGENTS_FILE'], 'rb').read())
        else:
            self.send_json(404, b'{}')
    def log_message(self, *a):
        pass
srv = socketserver.TCPServer(('127.0.0.1', 0), H)
with open(os.environ['PORT_FILE'], 'w') as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
FAKE_CODEG_TOKEN="fixture-codeg-token-value" HEALTH_FILE="$TMP/health.json" \
  AGENTS_FILE="$TMP/agents.json" PORT_FILE="$TMP/port" python3 "$TMP/server.py" &
SERVER_PID=$!
for _ in $(seq 1 50); do [ -s "$TMP/port" ] && break; sleep 0.1; done
PORT="$(cat "$TMP/port")"
URL="http://127.0.0.1:$PORT/v1/health"
API="http://127.0.0.1:$PORT"

cat > "$TMP/bin/codeg-cli" <<'SH'
#!/bin/sh
[ "$1" = "--help" ] && { echo fake-codeg-help; exit 0; }
mode="${FAKE_MODE:-pass}"
case "$mode" in
  no-turn-end)
    printf '%s\n' '{"type":"tool_call","input":{"command":"hostname && node --version && git --version && pi --version"}}' >> "$FAKE_TRANSCRIPT"
    printf '%s\n' '{"type":"tool_result","output":"unicom-win node v22.24.0 git version 2.47.1 pi 1.8.0"}' >> "$FAKE_TRANSCRIPT"
    ;;
  forbidden)
    printf '%s\n' '{"type":"turn_end","text":"UNICOM_TRUE_CANARY_OK hostname node v22.24.0 git version 2.47.1 pi 1.8.0"}' >> "$FAKE_TRANSCRIPT"
    printf '%s\n' '403 Forbidden path outside allowed roots' >> "$FAKE_SERVE"
    ;;
  *)
    printf '%s\n' '{"type":"tool_call","input":{"command":"hostname && node --version && git --version && pi --version"}}' >> "$FAKE_TRANSCRIPT"
    printf '%s\n' '{"type":"tool_result","output":"unicom-win node v22.24.0 git version 2.47.1 pi 1.8.0"}' >> "$FAKE_TRANSCRIPT"
    printf '%s\n' '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"UNICOM_TRUE_CANARY_OK"}]}}' >> "$FAKE_TRANSCRIPT"
    printf '%s\n' 'canary lane ok backend=unicom-win turn_end' >> "$FAKE_SERVE"
    ;;
esac
exit 0
SH
chmod +x "$TMP/bin/codeg-cli"

run_case() {
  local name="$1" want="$2"; shift 2
  : > "$TMP/transcript.jsonl"
  : > "$TMP/serve.log"
  HOME="$TMP/home" FAKE_TRANSCRIPT="$TMP/transcript.jsonl" FAKE_SERVE="$TMP/serve.log" \
    CODEG_TOKEN="${TEST_CODEG_TOKEN:-fixture-codeg-token-value}" \
    node "$SCRIPT" --dispatch --fixture \
      --run-dir "$TMP/run" --lane-id lane-fixture --marker UNICOM-TRUE-CANARY-DONE \
      --relay-health-url "$URL" --config "$TMP/backends-good.json" \
      --serve-log "$TMP/serve.log" --transcript "$TMP/transcript.jsonl" \
      --codeg-cli "$TMP/bin/codeg-cli" --workdir "$TMP" --target-repo "$REPO" \
      --codeg-api-url "$API" --nginx-site "$TMP/nginx-patched.conf" \
      --wait-seconds 2 --sample-seconds 0.2 "$@" > "$TMP/out.txt" 2>&1
  local rc=$?
  if [ "$rc" -eq "$want" ]; then ok "$name rc=$rc"; else bad "$name rc=$rc want=$want"; fi
  if grep -q 'fixture-codeg-token-value' "$TMP/out.txt"; then
    bad "$name leaked codeg token"
  fi
  sed -n '1,90p' "$TMP/out.txt" | sed 's/^/     /'
}

run_case 'fixture PASS path (installed_version api)' 0
grep -q 'installed_version=0.1.0 installed_version_source=api' "$TMP/out.txt" \
  && ok 'PASS records installed_version from API' || bad 'PASS missing installed_version=0.1.0'

printf '%s\n' '[{"agent_type":"custom:pi-unicom-probe","registry_id":"pi-unicom-probe","enabled":true,"installed_version":null}]' > "$TMP/agents.json"
run_case 'fixture PASS path (installed_version null + nginx patch)' 0
grep -q 'installed_version=null installed_version_source=nginx-patch' "$TMP/out.txt" \
  && ok 'null installed_version accepted only with nginx patch' || bad 'nginx-patch PASS missing source'
run_case 'blocked: installed_version null without nginx patch' 2 --nginx-site "$TMP/nginx-unpatched.conf"
grep -q 'installed-version' "$TMP/out.txt" && ok 'blocked reason mentions installed-version' || bad 'blocked missing installed-version reason'
printf '%s\n' '[{"agent_type":"custom:pi-unicom-probe","registry_id":"pi-unicom-probe","enabled":true,"installed_version":"0.1.0"}]' > "$TMP/agents.json"

run_case 'blocked: entry-level allowed_roots only' 2 --config "$TMP/backends-nested.json"
grep -q 'allowed-roots-misplaced-entry' "$TMP/out.txt" && ok 'blocked mentions misplaced allowed_roots' || bad 'blocked missing misplaced allowed_roots'

cp "$TMP/spec-fallback.json" "$TMP/home/.local/state/bridge/custom-agent-pi-unicom-probe.json"
run_case 'blocked: canary spec has -fallback' 2
grep -q 'agent-spec-no-fallback=FAIL' "$TMP/out.txt" && ok 'blocked mentions -fallback' || bad 'blocked missing -fallback check'
cp "$TMP/spec-good.json" "$TMP/home/.local/state/bridge/custom-agent-pi-unicom-probe.json"

TEST_CODEG_TOKEN=wrong-token run_case 'blocked: codeg API unauthorized' 2
grep -q 'codeg-api=FAIL' "$TMP/out.txt" && ok 'blocked mentions codeg-api' || bad 'blocked missing codeg-api'

FAKE_MODE=no-turn-end run_case 'blocked: no turn_end' 2
FAKE_MODE=forbidden run_case 'blocked: forbidden serve log' 2
printf '%s\n' '{"ok":true,"os":"linux"}' > "$TMP/health.json"
run_case 'blocked: relay os=linux' 2
printf '%s\n' '{"ok":true,"os":"windows","host":"unicom-win"}' > "$TMP/health.json"
run_case 'blocked: codeg missing' 2 --codeg-cli "$TMP/bin/does-not-exist"

printf '\n===== true-unicom-canary fixture: 通过 %d / 失败 %d =====\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
