#!/usr/bin/env bash
# Acceptance smoke for the GitHub App manifest single-window wizard.
# Starts real cred-broker and bridge dash binaries against a loopback mock
# conversion endpoint. No real GitHub credentials, no real private key, no
# production paths. The mock generates an ephemeral RSA key and only ever
# returns it in the conversion response; all files/logs are scanned for
# plaintext markers and the one-time code.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
SMOKE=$(mktemp -d "${TMPDIR:-/tmp}/cred-manifest-smoke.XXXXXX")
PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
}
trap cleanup EXIT

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}
MOCK_PORT=$(free_port)
BROKER_A_PORT=$(free_port)
BROKER_B_PORT=$(free_port)
DASH_PORT=$(free_port)

mkdir -p "$SMOKE/bin" "$SMOKE/brokerA" "$SMOKE/brokerB" "$SMOKE/dash" "$SMOKE/home"
cd "$ROOT"
go build -o "$SMOKE/bin/cred-broker" ./cmd/cred-broker
go build -o "$SMOKE/bin/cred-key" ./cmd/cred-key
go build -o "$SMOKE/bin/cred-manifest-mock" ./cmd/cred-manifest-mock
go build -o "$SMOKE/bin/bridge" ./cmd/bridge

"$SMOKE/bin/cred-manifest-mock" -addr "127.0.0.1:$MOCK_PORT" -code smoke-code -app-id 123456 -slug bridge-smoke-app >"$SMOKE/mock.log" 2>&1 &
PIDS+=($!)
for _ in $(seq 1 50); do
  curl -fsS "http://127.0.0.1:$MOCK_PORT/report" >/dev/null 2>&1 && break
  sleep 0.1
done
echo "mock_initial=$(curl -fsS "http://127.0.0.1:$MOCK_PORT/report")"

"$SMOKE/bin/cred-key" init-key -key-file "$SMOKE/master.key" >"$SMOKE/initkey.log" 2>&1
echo "init_key_rc=$?"
chmod 600 "$SMOKE/master.key"

make_config() {
  local dir="$1" sock="$2" port="$3"
  cat >"$dir/config.json" <<EOF
{
  "data_addr": "127.0.0.1:$port",
  "admin_socket": "$sock",
  "state_dir": "$dir/state",
  "entries": [],
  "keystore": true,
  "key_file": "$SMOKE/master.key",
  "manifest_window": true,
  "github_api_base": "http://127.0.0.1:$MOCK_PORT"
}
EOF
  chmod 600 "$dir/config.json"
}

wait_socket() {
  local sock="$1"
  for _ in $(seq 1 100); do
    [ -S "$sock" ] && return 0
    sleep 0.1
  done
  return 1
}

# --- A: real cred-broker, direct admin conversion ---
mkdir -p "$SMOKE/brokerA/state"
make_config "$SMOKE/brokerA" "$SMOKE/brokerA/admin.sock" "$BROKER_A_PORT"
BRIDGE_DB="$SMOKE/brokerA/bridge.db" BRIDGE_CRED_EVENTS_SPOOL="$SMOKE/brokerA/spool.jsonl" \
  "$SMOKE/bin/cred-broker" -config "$SMOKE/brokerA/config.json" >"$SMOKE/brokerA.log" 2>&1 &
PIDS+=($!)
wait_socket "$SMOKE/brokerA/admin.sock"

code=$(curl -sS --unix-socket "$SMOKE/brokerA/admin.sock" -o "$SMOKE/brokerA/list_before.json" -w '%{http_code}' http://unix/v1/keystore/list)
[ "$code" = 200 ]
grep -q '"manifest_window":true' "$SMOKE/brokerA/list_before.json"
echo "broker_list_before_http=$code body=$(cat "$SMOKE/brokerA/list_before.json")"

code=$(curl -sS --unix-socket "$SMOKE/brokerA/admin.sock" -X POST -H 'Content-Type: application/json' \
  -d '{"actor":"smoke-admin"}' -o "$SMOKE/brokerA/convert.json" -w '%{http_code}' \
  http://unix/app-manifests/smoke-code/conversions)
[ "$code" = 200 ]
grep -q '"app_id":123456' "$SMOKE/brokerA/convert.json"
grep -q '"kind":"git_app"' "$SMOKE/brokerA/convert.json"
grep -q '"name":"git_app/bridge-smoke-app"' "$SMOKE/brokerA/convert.json"
if grep -q -E 'PRIVATE KEY|BEGIN RSA|BEGIN PRIVATE|"pem"' "$SMOKE/brokerA/convert.json"; then
  echo "broker_convert_has_pem_marker=1"; exit 1
else
  echo "broker_convert_http=$code body=$(cat "$SMOKE/brokerA/convert.json") pem_marker=0"
fi

code=$(curl -sS --unix-socket "$SMOKE/brokerA/admin.sock" -o "$SMOKE/brokerA/list_after.json" -w '%{http_code}' http://unix/v1/keystore/list)
[ "$code" = 200 ]
grep -q '"name":"git_app/bridge-smoke-app"' "$SMOKE/brokerA/list_after.json"
grep -q '"app_id":123456' "$SMOKE/brokerA/list_after.json"
echo "broker_list_after_http=$code body=$(cat "$SMOKE/brokerA/list_after.json")"
echo "mock_after_broker=$(curl -fsS "http://127.0.0.1:$MOCK_PORT/report")"

code=$(curl -sS -X POST -H 'Content-Type: application/json' -d '{"actor":"smoke-admin"}' \
  -o "$SMOKE/brokerA/data_plane.json" -w '%{http_code}' \
  "http://127.0.0.1:$BROKER_A_PORT/app-manifests/nope-code/conversions")
[ "$code" = 404 ]
echo "data_plane_http=$code body=$(cat "$SMOKE/brokerA/data_plane.json")"

# --- B: real dash + real broker, single-button two-click callback flow ---
mkdir -p "$SMOKE/brokerB/state"
make_config "$SMOKE/brokerB" "$SMOKE/brokerB/admin.sock" "$BROKER_B_PORT"
BRIDGE_DB="$SMOKE/brokerB/bridge.db" BRIDGE_CRED_EVENTS_SPOOL="$SMOKE/brokerB/spool.jsonl" \
  "$SMOKE/bin/cred-broker" -config "$SMOKE/brokerB/config.json" >"$SMOKE/brokerB.log" 2>&1 &
PIDS+=($!)
wait_socket "$SMOKE/brokerB/admin.sock"

echo '{"backends":[]}' >"$SMOKE/backends.json"
HOME="$SMOKE/home" BRIDGE_DB="$SMOKE/dash/bridge.db" \
  "$SMOKE/bin/bridge" dash \
  -listen "127.0.0.1:$DASH_PORT" -trust-proxy-auth \
  -creds-broker-socket "$SMOKE/brokerB/admin.sock" \
  -creds-db "$SMOKE/dash/bridge.db" \
  -config "$SMOKE/backends.json" \
  -state "" -admin-file "" -audit-file "$SMOKE/dash/audit.log" -logs-file "" \
  -events-file "" -placement "" -sched "" -leases "" -colab-lease "" -kaggle-lease "" \
  -modelscope-lease "" -tasks "" -exec-queue "" -lane-queue "" -bridge-db "" \
  -executor-telemetry-db "" -lane-ledger-db "" -relay-control "" -relay-status "" \
  -executors "" -executor-dead "" -proxy-status "" -enroll-store "" -device-state "" \
  >"$SMOKE/dash.log" 2>&1 &
PIDS+=($!)
for _ in $(seq 1 100); do
  curl -fsS -H 'X-Forwarded-User: admin' "http://127.0.0.1:$DASH_PORT/healthz" >/dev/null 2>&1 && break
  sleep 0.1
done

code=$(curl -sS -H 'X-Forwarded-User: admin' -o "$SMOKE/dash/creds_before.json" -w '%{http_code}' "http://127.0.0.1:$DASH_PORT/api/creds")
[ "$code" = 200 ]
grep -q '"manifest_window":true' "$SMOKE/dash/creds_before.json"
echo "dash_creds_before_http=$code body=$(cat "$SMOKE/dash/creds_before.json")"

code=$(curl -sS -H 'X-Forwarded-User: admin' -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  -d '{}' -o "$SMOKE/dash/start.json" -w '%{http_code}' "http://127.0.0.1:$DASH_PORT/api/creds/manifest/start")
[ "$code" = 200 ]
state=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["state"])' "$SMOKE/dash/start.json")
python3 - "$SMOKE/dash/start.json" <<'PY'
import json, sys
v = json.load(open(sys.argv[1]))
assert v["ok"] is True
assert v["action"].startswith("https://github.com/settings/apps/new?state=")
m = v["manifest"]
assert m["redirect_url"].endswith("/api/creds/manifest/callback")
assert m["public"] is False
assert "contents" in m["default_permissions"]
PY
echo "dash_manifest_start_http=$code action_ok=true manifest_ok=true state_len=${#state}"

code=$(curl -sS -H 'X-Forwarded-User: admin' -D "$SMOKE/dash/callback.headers" -o "$SMOKE/dash/callback.body" -w '%{http_code}' \
  "http://127.0.0.1:$DASH_PORT/api/creds/manifest/callback?code=smoke-code&state=$state")
[ "$code" = 303 ]
loc=$(grep -i '^Location:' "$SMOKE/dash/callback.headers" | tr -d '\r')
echo "$loc" | grep -q 'creds_manifest=ok'
echo "dash_manifest_callback_http=$code $loc body_bytes=$(wc -c <"$SMOKE/dash/callback.body")"

code=$(curl -sS -H 'X-Forwarded-User: admin' -o "$SMOKE/dash/creds_after.json" -w '%{http_code}' "http://127.0.0.1:$DASH_PORT/api/creds")
[ "$code" = 200 ]
grep -q '"name":"git_app/bridge-smoke-app"' "$SMOKE/dash/creds_after.json"
grep -q '"app_id":123456' "$SMOKE/dash/creds_after.json"
if grep -q -E 'PRIVATE KEY|BEGIN RSA|BEGIN PRIVATE|"pem"' "$SMOKE/dash/creds_after.json"; then
  echo "dash_creds_after_has_pem_marker=1"; exit 1
else
  echo "dash_creds_after_http=$code body=$(cat "$SMOKE/dash/creds_after.json") pem_marker=0"
fi

code=$(curl -sS -H 'X-Forwarded-User: admin' -o "$SMOKE/dash/replay.json" -w '%{http_code}' \
  "http://127.0.0.1:$DASH_PORT/api/creds/manifest/callback?format=json&code=smoke-code&state=$state")
[ "$code" = 400 ]
echo "dash_manifest_replay_json_http=$code body=$(cat "$SMOKE/dash/replay.json")"
echo "mock_final=$(curl -fsS "http://127.0.0.1:$MOCK_PORT/report")"

code=$(curl -sS -H 'X-Forwarded-User: admin' -o "$SMOKE/dash/page.html" -w '%{http_code}' "http://127.0.0.1:$DASH_PORT/")
[ "$code" = 200 ]
grep -q 'id="credManifestBtn"' "$SMOKE/dash/page.html"
grep -q 'api/creds/manifest/start' "$SMOKE/dash/page.html"
grep -q "inp.name='manifest'" "$SMOKE/dash/page.html"
grep -q 'f.submit()' "$SMOKE/dash/page.html"
echo "dash_page_http=$code has_button=1 has_start=1 has_manifest_input=1 has_submit=1"

if find "$SMOKE/brokerA" "$SMOKE/brokerB" "$SMOKE/dash" -type f -exec grep -E 'PRIVATE KEY|BEGIN RSA|BEGIN PRIVATE|"pem"' {} + >/dev/null 2>&1; then
  echo "grep_plaintext_state_rc=0"; exit 1
else
  echo "grep_plaintext_state_rc=$?"
fi
if grep -E 'PRIVATE KEY|BEGIN RSA|BEGIN PRIVATE|"pem"' "$SMOKE"/*.log >/dev/null 2>&1; then
  echo "grep_plaintext_logs_rc=0"; exit 1
else
  echo "grep_plaintext_logs_rc=$?"
fi
if find "$SMOKE/brokerA" "$SMOKE/brokerB" "$SMOKE/dash" -type f -exec grep 'smoke-code' {} + >/dev/null 2>&1; then
  echo "grep_code_state_rc=0"; exit 1
else
  echo "grep_code_state_rc=$?"
fi
if grep 'smoke-code' "$SMOKE"/*.log >/dev/null 2>&1; then
  echo "grep_code_logs_rc=0"; exit 1
else
  echo "grep_code_logs_rc=$?"
fi
echo "SMOKE_PASS"
