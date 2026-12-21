#!/usr/bin/env bash
# Acceptance smoke for fix/deploy-manifest-unknown5-resolve-20261219.
# Pure-report lane: builds existing CLIs, exercises the manifest tri-state,
# and starts dash for a real HTTP GET. It does not deploy or modify config.
set -euo pipefail

repo="${REPO_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
base_tmp="${TMPDIR:-/tmp}"
work="$(mktemp -d "$base_tmp/deploy-manifest-unknown5-resolve.XXXXXX")"
dash_pid=""
cleanup() {
  if [ -n "${dash_pid:-}" ] && kill -0 "$dash_pid" 2>/dev/null; then
    kill "$dash_pid" 2>/dev/null || true
    wait "$dash_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT
export TMPDIR="$work/tmp"
mkdir -p "$TMPDIR"

dm="$work/deploy-manifest"
bridge="$work/bridge"

echo "STEP build deploy-manifest"
(cd "$repo" && go build -o "$dm" ./cmd/deploy-manifest)
echo "BUILD_DEPLOY_MANIFEST_RC=0"

echo "STEP build bridge"
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o "$bridge" ./cmd/bridge)
echo "BUILD_BRIDGE_RC=0"

# --- Manifest CLI: valid PASS fixture and UNKNOWN manifest parking ---
obs="$work/obs"
mkdir -p "$obs/conf"
for name in bridge_image acp_remote lease_bin local_bin colab_harness; do
  printf 'fixture-bytes-%s\n' "$name" > "$obs/$name"
  printf 'fixture-%s\n' "$name" > "$obs/$name.version"
done
printf 'prod\n' > "$obs/conf/mode"
cat > "$obs/config-keys.json" <<'JSON'
[
  {"name":"BRIDGE_MODE","source":"file:conf/mode"},
  {"name":"BRIDGE_FIXTURE_TOKEN","source":"env:DEPLOY_MANIFEST_ACCEPT_FIXTURE"}
]
JSON
export DEPLOY_MANIFEST_ACCEPT_FIXTURE='fixture-only-not-a-secret'

echo "STEP manifest build PASS fixture"
"$dm" build --out "$work/pass-manifest.json" --observe-dir "$obs" \
  --release-id rel-fixture-20261219 \
  --created-at 2026-12-19T00:00:00Z \
  --known-good rel-fixture-prev \
  --rollback-json '{"previous_release_id":"rel-fixture-prev"}'
set +e
"$dm" validate --manifest "$work/pass-manifest.json"
vrc=$?
"$dm" precheck --manifest "$work/pass-manifest.json" --observe-dir "$obs"
prc=$?
set -e
echo "PASS_VALIDATE_RC=$vrc"
echo "PASS_PRECHECK_RC=$prc"
[ "$vrc" -eq 0 ]
[ "$prc" -eq 0 ]

# Prefer the actual integrate2 candidate manifest from this checkout or origin/main.
unknown_manifest=""
if [ -f "$repo/reports/bridge-beta-promote-integrate2-20261219-manifest.json" ]; then
  unknown_manifest="$repo/reports/bridge-beta-promote-integrate2-20261219-manifest.json"
elif git -C "$repo" rev-parse --verify -q origin/main >/dev/null 2>&1 && \
     git -C "$repo" cat-file -e origin/main:reports/bridge-beta-promote-integrate2-20261219-manifest.json 2>/dev/null; then
  git -C "$repo" show origin/main:reports/bridge-beta-promote-integrate2-20261219-manifest.json > "$work/integrate2-manifest.json"
  unknown_manifest="$work/integrate2-manifest.json"
else
  python3 - "$work/pass-manifest.json" "$work/unknown-manifest.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
for name in ("bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"):
    c = m["components"][name]
    for key in list(c):
        c[key] = "UNKNOWN"
m["config"] = {"keys": []}
m["known_good"] = None
m["rollback"] = {}
json.dump(m, open(sys.argv[2], "w"), indent=2)
PY
  unknown_manifest="$work/unknown-manifest.json"
fi

echo "STEP manifest validate/precheck UNKNOWN"
sha256sum "$unknown_manifest"
mkdir -p "$work/empty-obs"
set +e
"$dm" validate --manifest "$unknown_manifest"
uvrc=$?
"$dm" precheck --manifest "$unknown_manifest" --observe-dir "$work/empty-obs"
uprc=$?
python3 "$repo/deploy/deploy-atomic.py" preflight --manifest "$unknown_manifest" --json
ufrc=$?
set -e
echo "UNKNOWN_VALIDATE_RC=$uvrc"
echo "UNKNOWN_PRECHECK_RC=$uprc"
echo "UNKNOWN_PREFLIGHT_RC=$ufrc"
[ "$uvrc" -eq 0 ]
[ "$uprc" -eq 2 ]
[ "$ufrc" -eq 2 ]

# --- Dash real start + authenticated GET smoke ---
dash_home="$work/dash-home"
dash_tmp="$work/dash-tmp"
mkdir -p "$dash_home" "$dash_tmp"
printf '{"backends":[]}\n' > "$work/backends.json"
auth_pass="$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
printf 'smoke-user:%s\n' "$auth_pass" > "$work/auth"
chmod 600 "$work/auth"
unset auth_pass
port="$(python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
)"

echo "STEP dash start on loopback ephemeral port"
HOME="$dash_home" TMPDIR="$dash_tmp" "$bridge" dash \
  -listen "127.0.0.1:$port" -interval 1 -history 5 \
  -config "$work/backends.json" -auth-file "$work/auth" -agents=false \
  -state "$work/dash-history.json" > "$work/dash.log" 2>&1 &
dash_pid=$!

ready=0
for _ in $(seq 1 80); do
  set +e
  code="$(curl -sS --max-time 2 -o "$work/unauth.body" -w '%{http_code}' "http://127.0.0.1:$port/healthz" 2>/dev/null)"
  crc=$?
  set -e
  if [ "$crc" -eq 0 ] && { [ "$code" = "401" ] || [ "$code" = "200" ]; }; then
    ready=1
    break
  fi
  if ! kill -0 "$dash_pid" 2>/dev/null; then
    break
  fi
  sleep 0.25
done
if [ "$ready" -ne 1 ]; then
  echo "DASH_READY_RC=1"
  sed -n '1,20p' "$work/dash.log" >&2 || true
  exit 1
fi
echo "DASH_UNAUTH_RC=$crc DASH_UNAUTH_HTTP=$code"

auth_spec="$(cat "$work/auth")"
set +e
health_code="$(curl -sS --max-time 5 -u "$auth_spec" -o "$work/healthz.body" -w '%{http_code}' "http://127.0.0.1:$port/healthz")"
health_rc=$?
state_code="$(curl -sS --max-time 10 -u "$auth_spec" -o "$work/state.body" -w '%{http_code}' "http://127.0.0.1:$port/api/state")"
state_rc=$?
set -e
unset auth_spec
echo "HEALTHZ_GET_RC=$health_rc HEALTHZ_HTTP=$health_code HEALTHZ_BODY=$(cat "$work/healthz.body")"
echo "STATE_GET_RC=$state_rc STATE_HTTP=$state_code STATE_BYTES=$(wc -c < "$work/state.body")"
python3 - "$work/state.body" <<'PY'
import json, sys
try:
    d = json.load(open(sys.argv[1]))
    print("STATE_JSON_VALID=1 STATE_TOP_KEYS=" + ",".join(sorted(d)[:12]))
except Exception as e:
    print("STATE_JSON_VALID=0")
    raise SystemExit(1)
PY
[ "$health_rc" -eq 0 ]
[ "$health_code" = "200" ]
[ "$state_rc" -eq 0 ]
[ "$state_code" = "200" ]

kill "$dash_pid" 2>/dev/null || true
set +e
wait "$dash_pid" 2>/dev/null
dash_wait_rc=$?
set -e
dash_pid=""
echo "DASH_PROCESS_WAIT_RC=$dash_wait_rc"

# --- Related unit/CLI tests (existing code; no runtime module changed by report lane) ---
echo "STEP go test deploy manifest packages"
(cd "$repo" && go test -count=1 ./cmd/deploy-manifest ./internal/deploymanifest)
echo "GO_TEST_RC=0"

echo "STEP python deploy manifest tests"
(cd "$repo" && python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_promote_manifest_check.py)
echo "PY_TESTS_RC=0"

echo "ACCEPTANCE_DEPLOY_MANIFEST_UNKNOWN5_RESOLVE_RC=0"
