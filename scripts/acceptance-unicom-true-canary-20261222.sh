#!/usr/bin/env bash
# Local acceptance for the true-unicom-canary package.
#
# This is a FIXTURE: a fake codeg-cli, a real loopback HTTP health server, a real
# transcript/serve log and the real true-canary.mjs. It proves the package's
# PASS path and blocked paths with real subprocesses and raw rc. It is NOT a
# unicom PASS: the real machine evidence is still required.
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

mkdir -p "$TMP/home/.local/share/codeg/acp-binaries" \
         "$TMP/home/.local/state/bridge" "$TMP/bin" "$TMP/run"
# The fixture HOME keeps the broker insteadOf rewrite so Gate0 sees no direct github.
git config --file "$TMP/home/.gitconfig" url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf https://github.com/
git config --file "$TMP/home/.gitconfig" --add url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf git@github.com:
: > "$TMP/home/.local/state/bridge/custom-agent-pi-unicom-probe.json"
: > "$TMP/transcript.jsonl"
: > "$TMP/serve.log"
printf '%s\n' '{"backends":[{"name":"unicom-win","url":"http://127.0.0.1:19024","kind":"resident","session":true,"exec":true}]}' > "$TMP/backends.json"
printf '%s\n' '{"ok":true,"os":"windows","host":"unicom-win"}' > "$TMP/health.json"

cat > "$TMP/health_server.py" <<'PY'
import http.server, os, socketserver
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = open(os.environ['HEALTH_FILE'], 'rb').read()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a):
        pass
srv = socketserver.TCPServer(('127.0.0.1', 0), H)
with open(os.environ['PORT_FILE'], 'w') as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
HEALTH_FILE="$TMP/health.json" PORT_FILE="$TMP/port" python3 "$TMP/health_server.py" &
SERVER_PID=$!
for _ in $(seq 1 50); do [ -s "$TMP/port" ] && break; sleep 0.1; done
URL="http://127.0.0.1:$(cat "$TMP/port")/v1/health"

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
    node "$SCRIPT" --dispatch --fixture \
      --run-dir "$TMP/run" --lane-id lane-fixture --marker UNICOM-TRUE-CANARY-DONE \
      --relay-health-url "$URL" --config "$TMP/backends.json" \
      --serve-log "$TMP/serve.log" --transcript "$TMP/transcript.jsonl" \
      --codeg-cli "$TMP/bin/codeg-cli" --workdir "$TMP" --target-repo "$REPO" \
      --wait-seconds 2 --sample-seconds 0.2 "$@" > "$TMP/out.txt" 2>&1
  local rc=$?
  if [ "$rc" -eq "$want" ]; then ok "$name rc=$rc"; else bad "$name rc=$rc want=$want"; fi
  sed -n '1,80p' "$TMP/out.txt" | sed 's/^/     /'
}

run_case 'fixture PASS path' 0
FAKE_MODE=no-turn-end run_case 'blocked: no turn_end' 2
FAKE_MODE=forbidden run_case 'blocked: forbidden serve log' 2
printf '%s\n' '{"ok":true,"os":"linux"}' > "$TMP/health.json"
run_case 'blocked: relay os=linux' 2
printf '%s\n' '{"ok":true,"os":"windows","host":"unicom-win"}' > "$TMP/health.json"
run_case 'blocked: codeg missing' 2 --codeg-cli "$TMP/bin/does-not-exist"

printf '\n===== true-unicom-canary fixture: 通过 %d / 失败 %d =====\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
