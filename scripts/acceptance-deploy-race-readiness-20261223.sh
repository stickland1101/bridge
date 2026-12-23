#!/usr/bin/env bash
# Fail-first startup-order acceptance for the cred-lease vs cred-broker race.
#
# Sequence (the order compose used to produce):
#   1. cred-lease starts first while admin.sock does not exist. Before the
#      readiness wait it exited 1 at once; now it must stay alive.
#   2. cred-broker starts, binds admin.sock. cred-lease must finish bootstrap
#      and write 0600 env/token files.
#   3. Escape hatch: READY_TIMEOUT=off + missing socket fails immediately.
#   4. Bound: READY_TIMEOUT=300ms + missing socket fails with a not-ready error.
#
# No credentials are printed. Everything runs in a throw-away directory.
set -euo pipefail

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d "${TMPDIR:-/tmp}/deploy-race-readiness.XXXXXX")
LEASE_PID=""
BROKER_PID=""
cleanup() {
  for pid in "$LEASE_PID" "$BROKER_PID"; do
    [ -n "$pid" ] || continue
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ "${KEEP_TMP:-0}" = 1 ]; then
    echo "kept $TMP" >&2
  else
    rm -rf "$TMP"
  fi
}
trap cleanup EXIT INT TERM

say() { printf '%s\n' "$*"; }
fail() { say "FAIL $*"; exit 1; }

mkdir -p "$TMP/bin" "$TMP/home" "$TMP/state"
say "== build cmd/cred-broker cmd/cred-lease"
(cd "$ROOT" && go build -o "$TMP/bin/" ./cmd/cred-broker ./cmd/cred-lease)

PORT=$(python3 - <<'PY'
import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()
PY
)
SOCK="$TMP/admin.sock"
CONFIG="$TMP/broker.json"
SPEC="$TMP/lease.json"
ENV_OUT="$TMP/lane.env"
TOK_OUT="$TMP/lease.token"

python3 - "$CONFIG" "$SOCK" "$TMP/state" "$PORT" <<'PY'
import json, os, sys
cfg_path, sock, state, port = sys.argv[1:]
cfg = {
    "data_addr": "127.0.0.1:%s" % port,
    "admin_socket": sock,
    "state_dir": state,
    "lease_bootstrap": True,
    "keystore": False,
    "entries": [
        {"name": "git/test", "upstream": "http://127.0.0.1:1",
         "username": "x-access-token", "token_env": "SMOKE_DUMMY_ENTRY_TOKEN"}
    ],
}
with open(cfg_path, "w") as f:
    json.dump(cfg, f)
os.chmod(cfg_path, 0o600)
PY

cat >"$SPEC" <<'JSON'
{
  "trace": "tr-deploy-race", "lane": "lane-deploy-race",
  "backend": "colab-smoke", "lease": "lease-deploy-race",
  "repo": "owner/demo.git", "ttl_s": 300, "max_ttl_s": 900,
  "renew_interval_s": 60, "max_renews": 4,
  "grants": [{"entry": "git/test", "ops": ["fetch", "push"],
              "ref_allow": ["refs/heads/fix/*"]}]
}
JSON
chmod 600 "$SPEC"
# Separate spec paths for the negative cases: watch takes a per-spec lock, so
# reusing $SPEC while the real watcher is alive would test the lock, not readiness.
cp "$SPEC" "$TMP/lease-off.json"
cp "$SPEC" "$TMP/lease-bound.json"
chmod 600 "$TMP/lease-off.json" "$TMP/lease-bound.json"

say "== 1. cred-lease starts BEFORE admin.sock exists (ready timeout 5s)"
HOME="$TMP/home" BRIDGE_CRED_LEASE_BOOTSTRAP=on \
  BRIDGE_CRED_ADMIN_SOCKET="$SOCK" BRIDGE_CRED_LEASE_READY_TIMEOUT=5s \
  "$TMP/bin/cred-lease" watch -spec "$SPEC" -broker-url "http://127.0.0.1:$PORT" \
  -env-out "$ENV_OUT" -token-out "$TOK_OUT" \
  >"$TMP/lease.out" 2>"$TMP/lease.err" &
LEASE_PID=$!
sleep 0.4
if ! kill -0 "$LEASE_PID" 2>/dev/null; then
  sed -n '1,5p' "$TMP/lease.err" >&2
  fail "cred-lease exited before admin.sock appeared (startup race not fixed)"
fi
say "lease_alive_before_broker=YES pid=$LEASE_PID"

say "== 2. cred-broker starts and binds admin.sock"
HOME="$TMP/home" "$TMP/bin/cred-broker" -config "$CONFIG" \
  >"$TMP/broker.out" 2>"$TMP/broker.err" &
BROKER_PID=$!
for _ in $(seq 1 200); do
  [ -s "$ENV_OUT" ] && [ -s "$TOK_OUT" ] && break
  if ! kill -0 "$LEASE_PID" 2>/dev/null; then
    sed -n '1,5p' "$TMP/lease.err" >&2
    fail "cred-lease exited while waiting for admin.sock"
  fi
  if ! kill -0 "$BROKER_PID" 2>/dev/null; then
    sed -n '1,5p' "$TMP/broker.err" >&2
    fail "cred-broker exited before cred-lease bootstrapped"
  fi
  sleep 0.05
done
[ -s "$ENV_OUT" ] && [ -s "$TOK_OUT" ] || fail "cred-lease did not write env/token after admin.sock appeared"
[ "$(stat -c '%a' "$ENV_OUT")" = 600 ] || fail "env output mode is not 600"
[ "$(stat -c '%a' "$TOK_OUT")" = 600 ] || fail "token output mode is not 600"
grep -q '^BRIDGE_CRED_LANE=lane-deploy-race$' "$ENV_OUT" || fail "env lane mismatch"
grep -q '^BRIDGE_CRED_LEASE=lease-deploy-race$' "$ENV_OUT" || fail "env lease mismatch"
say "bootstrap_after_delayed_socket=OK env_mode=600 token_mode=600"

say "== 3. escape hatch: READY_TIMEOUT=off fails immediately when socket is absent"
MISSING="$TMP/never.sock"
START=$(date +%s%N)
set +e
HOME="$TMP/home" BRIDGE_CRED_LEASE_BOOTSTRAP=on \
  BRIDGE_CRED_ADMIN_SOCKET="$MISSING" BRIDGE_CRED_LEASE_READY_TIMEOUT=off \
  "$TMP/bin/cred-lease" watch -spec "$TMP/lease-off.json" -broker-url "http://127.0.0.1:$PORT" \
  -env-out "$TMP/off.env" -token-out "$TMP/off.token" \
  >"$TMP/off.out" 2>"$TMP/off.err"
OFF_RC=$?
set -e
OFF_MS=$(( ($(date +%s%N) - START) / 1000000 ))
[ "$OFF_RC" -ne 0 ] || fail "READY_TIMEOUT=off unexpectedly succeeded"
[ "$OFF_MS" -lt 2000 ] || fail "READY_TIMEOUT=off took ${OFF_MS}ms instead of failing fast"
say "ready_timeout_off_rc=$OFF_RC elapsed_ms=$OFF_MS"

say "== 4. bound: READY_TIMEOUT=300ms reports not-ready instead of hanging"
START=$(date +%s%N)
set +e
HOME="$TMP/home" BRIDGE_CRED_LEASE_BOOTSTRAP=on \
  BRIDGE_CRED_ADMIN_SOCKET="$MISSING" BRIDGE_CRED_LEASE_READY_TIMEOUT=300ms \
  "$TMP/bin/cred-lease" watch -spec "$TMP/lease-bound.json" -broker-url "http://127.0.0.1:$PORT" \
  -env-out "$TMP/bound.env" -token-out "$TMP/bound.token" \
  >"$TMP/bound.out" 2>"$TMP/bound.err"
BOUND_RC=$?
set -e
BOUND_MS=$(( ($(date +%s%N) - START) / 1000000 ))
[ "$BOUND_RC" -eq 1 ] || fail "bounded missing-socket rc=$BOUND_RC, want 1"
grep -q 'not ready after' "$TMP/bound.err" || fail "bounded error does not say not ready"
[ "$BOUND_MS" -ge 250 ] || fail "bounded wait returned after ${BOUND_MS}ms, before 300ms"
say "ready_timeout_bound_rc=$BOUND_RC elapsed_ms=$BOUND_MS"

# The watcher handles SIGTERM and exits 0 after ending its lease.
kill -TERM "$LEASE_PID"
set +e
wait "$LEASE_PID"
LEASE_RC=$?
set -e
LEASE_PID=""
[ "$LEASE_RC" -eq 0 ] || fail "cred-lease SIGTERM rc=$LEASE_RC, want 0"
say "lease_sigterm_rc=$LEASE_RC"
say "PASS deploy-race-readiness"
