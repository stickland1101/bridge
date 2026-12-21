#!/usr/bin/env bash
# Acceptance smoke for OKX-SPAWN-PROBE (2026-12-21).
#
# Exercises the real critical path of the duplicate-watcher fix:
#   build cmd/cred-broker + cmd/cred-lease from this worktree, start a private
#   loopback broker with lease_bootstrap enabled, run a real `cred-lease watch`
#   owner, then start a second `cred-lease watch` with a copied spec path (so
#   it shares neither the process slot nor the host flock, simulating a
#   cross-container/cross-host duplicate). The rival's env/token paths are
#   pre-seeded with the owner's bytes to model a shared output volume: before
#   the fix the rival removed/overwrote those files and then left its revoked
#   token behind. The rival must lose the broker watcher slot, exit 1, revoke
#   only its own capability with reason=duplicate-watcher, and leave both the
#   live owner's files and the pre-seeded destination bytes untouched.
#
# No real credential is used or printed. All state lives in a private TMPDIR.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TMP=$(mktemp -d "${BRIDGE_SESSION_TMP:-/tmp}/okx-smoke.XXXXXX")
OWNER_PID=
BROKER_PID=

cleanup() {
  if [ -n "${OWNER_PID:-}" ]; then
    kill -TERM "$OWNER_PID" 2>/dev/null || true
    wait "$OWNER_PID" 2>/dev/null || true
  fi
  if [ -n "${BROKER_PID:-}" ]; then
    kill -TERM "$BROKER_PID" 2>/dev/null || true
    wait "$BROKER_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

sanitize() {
  sed -E \
    -e 's/(cbt_)[A-Za-z0-9._~+\/=-]+/\1<redacted>/g' \
    -e 's/(BRIDGE_CRED_TOKEN=).*/\1<redacted>/g' \
    -e 's#(https?://)[^/@ ]+@#\1<redacted>@#g'
}

say() { printf '%s\n' "$*"; }
fail() { say "FAIL $*"; exit 1; }

export GOCACHE=${GOCACHE:-/tmp/.cache/go-build}
export GOMODCACHE=${GOMODCACHE:-/tmp/go/pkg/mod}

say "== build modified binaries (cmd/cred-broker, cmd/cred-lease) =="
(cd "$ROOT" && go build -o "$TMP/cred-broker" ./cmd/cred-broker)
(cd "$ROOT" && go build -o "$TMP/cred-lease" ./cmd/cred-lease)
say "build rc=0"

PORT=$(python3 - <<'PY'
import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()
PY
)
mkdir -p "$TMP/home" "$TMP/state"
SOCK="$TMP/a.sock"
CONFIG="$TMP/broker.json"
python3 - "$CONFIG" "$SOCK" "$TMP/state" "$PORT" <<'PY'
import json, os, sys
cfg_path, sock, state, port = sys.argv[1:]
cfg = {
    "data_addr": f"127.0.0.1:{port}",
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
chmod 600 "$CONFIG"

say "== start private cred-broker (loopback data plane + 0600 admin unix socket) =="
HOME="$TMP/home" BRIDGE_CRED_AUDIT_JSONL=on "$TMP/cred-broker" -config "$CONFIG" \
  >"$TMP/broker.out" 2>"$TMP/broker.err" &
BROKER_PID=$!
for _ in $(seq 1 100); do
  [ -S "$SOCK" ] && break
  if ! kill -0 "$BROKER_PID" 2>/dev/null; then
    sanitize <"$TMP/broker.err" >&2
    fail "cred-broker exited before creating admin socket"
  fi
  sleep 0.05
done
[ -S "$SOCK" ] || fail "cred-broker did not create admin socket"
say "broker socket ready mode=$(stat -c '%a' "$SOCK")"

SPEC="$TMP/lease.json"
cat >"$SPEC" <<'JSON'
{
  "trace": "tr-okx-smoke",
  "lane": "lane-okx-smoke",
  "backend": "colab-smoke",
  "lease": "lease-okx-smoke",
  "repo": "owner/demo.git",
  "ttl_s": 300,
  "max_ttl_s": 900,
  "renew_interval_s": 60,
  "max_renews": 4,
  "grants": [
    {
      "entry": "git/test",
      "ops": ["fetch", "push"],
      "ref_allow": ["refs/heads/fix/*"]
    }
  ]
}
JSON
chmod 600 "$SPEC"
BROKER_URL="http://127.0.0.1:$PORT"

ENV_OUT="$TMP/lane-okx.env"
TOK_OUT="$TMP/lease-okx.token"
OWNER_ERR="$TMP/owner.err"
say "== start real owner: cred-lease watch =="
BRIDGE_CRED_LEASE_BOOTSTRAP=on BRIDGE_CRED_ADMIN_SOCKET="$SOCK" \
  "$TMP/cred-lease" watch -spec "$SPEC" -broker-url "$BROKER_URL" \
  -env-out "$ENV_OUT" -token-out "$TOK_OUT" \
  >"$TMP/owner.out" 2>"$OWNER_ERR" &
OWNER_PID=$!
for _ in $(seq 1 100); do
  if [ -s "$ENV_OUT" ] && [ -s "$TOK_OUT" ]; then break; fi
  if ! kill -0 "$OWNER_PID" 2>/dev/null; then
    sanitize <"$OWNER_ERR" >&2
    fail "owner watcher exited before writing env/token"
  fi
  sleep 0.05
done
[ -s "$ENV_OUT" ] && [ -s "$TOK_OUT" ] || fail "owner watcher did not write env/token"
grep -q '^BRIDGE_CRED_LANE=lane-okx-smoke$' "$ENV_OUT" || fail "owner env lane mismatch"
grep -q '^BRIDGE_CRED_LEASE=lease-okx-smoke$' "$ENV_OUT" || fail "owner env lease mismatch"
BEFORE_ENV=$(sha256sum "$ENV_OUT" | awk '{print $1}')
BEFORE_TOK=$(sha256sum "$TOK_OUT" | awk '{print $1}')
say "owner ready pid=$OWNER_PID env_mode=$(stat -c '%a' "$ENV_OUT") token_mode=$(stat -c '%a' "$TOK_OUT")"

RIVAL_SPEC="$TMP/lease-rival.json"
cp "$SPEC" "$RIVAL_SPEC"
chmod 600 "$RIVAL_SPEC"
RIVAL_ENV="$TMP/rival-lane-okx.env"
RIVAL_TOK="$TMP/rival-lease-okx.token"
RIVAL_ERR="$TMP/rival.err"
# Same-host owner+rival with identical output paths would be stopped by the
# host flock before the broker watcher race. Pre-seed the rival's destination
# paths with the owner's bytes instead: this is the shared-volume cross-host
# duplicate case the fix protects (rival must not remove/write before claim).
printf 'BRIDGE_CRED_LANE=lane-okx-smoke\nBRIDGE_CRED_TOKEN=owner-env-sentinel\n' >"$RIVAL_ENV"
printf 'owner-token-sentinel\n' >"$RIVAL_TOK"
chmod 600 "$RIVAL_ENV" "$RIVAL_TOK"
BEFORE_RIVAL_ENV=$(sha256sum "$RIVAL_ENV" | awk '{print $1}')
BEFORE_RIVAL_TOK=$(sha256sum "$RIVAL_TOK" | awk '{print $1}')
say "== start cross-host duplicate: cred-lease watch with copied spec and pre-seeded shared output paths =="
set +e
BRIDGE_CRED_LEASE_BOOTSTRAP=on BRIDGE_CRED_ADMIN_SOCKET="$SOCK" \
  "$TMP/cred-lease" watch -spec "$RIVAL_SPEC" -broker-url "$BROKER_URL" \
  -env-out "$RIVAL_ENV" -token-out "$RIVAL_TOK" \
  >"$TMP/rival.out" 2>"$RIVAL_ERR"
RIVAL_RC=$?
set -e
sanitize <"$RIVAL_ERR" | sed 's/^/  rival: /'
[ "$RIVAL_RC" = 1 ] || fail "rival exit=$RIVAL_RC, want 1"
grep -qi 'duplicate watcher' "$RIVAL_ERR" || fail "rival stderr does not name duplicate watcher"
grep -q 'lease-okx-smoke' "$RIVAL_ERR" || fail "rival stderr does not name lease"
[ -e "$RIVAL_ENV" ] || fail "rival removed the pre-seeded env file"
[ -e "$RIVAL_TOK" ] || fail "rival removed the pre-seeded token file"
[ "$(sha256sum "$RIVAL_ENV" | awk '{print $1}')" = "$BEFORE_RIVAL_ENV" ] || fail "rival overwrote the pre-seeded env file"
[ "$(sha256sum "$RIVAL_TOK" | awk '{print $1}')" = "$BEFORE_RIVAL_TOK" ] || fail "rival overwrote the pre-seeded token file"
say "pre-seeded owner destination files preserved byte-for-byte (env=$BEFORE_RIVAL_ENV token=$BEFORE_RIVAL_TOK)"
kill -0 "$OWNER_PID" 2>/dev/null || fail "owner watcher died after duplicate attempt"
AFTER_ENV=$(sha256sum "$ENV_OUT" | awk '{print $1}')
AFTER_TOK=$(sha256sum "$TOK_OUT" | awk '{print $1}')
[ "$BEFORE_ENV" = "$AFTER_ENV" ] || fail "owner env file changed after duplicate attempt"
[ "$BEFORE_TOK" = "$AFTER_TOK" ] || fail "owner token file changed after duplicate attempt"
say "owner files preserved byte-for-byte (env sha256=$AFTER_ENV token sha256=$AFTER_TOK)"

AUDIT="$TMP/state/audit.jsonl"
[ -s "$AUDIT" ] || fail "broker audit log missing"
python3 - "$AUDIT" <<'PY'
import json, sys
rows = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
boots = [r for r in rows if r.get("event") == "cap.bootstrap" and r.get("lease") == "lease-okx-smoke"]
revokes = [r for r in rows if r.get("event") == "cap.revoke" and r.get("lease") == "lease-okx-smoke"]
dup = [r for r in revokes if "reason=duplicate-watcher" in (r.get("detail") or "")]
ends = [r for r in rows if r.get("event") == "cap.end" and r.get("lease") == "lease-okx-smoke"]
if len(boots) != 2:
    raise SystemExit(f"FAIL cap.bootstrap count={len(boots)}, want 2 (owner+rival): "
                     + json.dumps([{k: r.get(k) for k in ("event","lease","decision","result","code")} for r in boots]))
if len(dup) != 1 or dup[0].get("decision") != "allow" or dup[0].get("result") != "ok":
    raise SystemExit("FAIL duplicate-watcher revoke row missing/denied: "
                     + json.dumps([{k: r.get(k) for k in ("event","lease","token_id","decision","result","detail")} for r in revokes]))
if ends:
    raise SystemExit(f"FAIL duplicate watcher ended lease (cap.end rows={len(ends)})")
revoked_id = dup[0].get("token_id")
if not revoked_id:
    raise SystemExit("FAIL duplicate revoke row has no token_id")
print(f"PASS audit: cap.bootstrap=2 cap.revoke(duplicate-watcher)=1 token_id={revoked_id} cap.end=0")
PY

say "== stop owner cleanly (SIGTERM) and verify lease-end cleanup =="
kill -TERM "$OWNER_PID"
set +e
wait "$OWNER_PID"
OWNER_RC=$?
set -e
OWNER_PID=
say "owner exit rc=$OWNER_RC"
[ "$OWNER_RC" = 0 ] || { sanitize <"$OWNER_ERR" >&2; fail "owner clean shutdown rc=$OWNER_RC"; }
[ ! -e "$ENV_OUT" ] || fail "owner env file remained after clean shutdown"
[ ! -e "$TOK_OUT" ] || fail "owner token file remained after clean shutdown"

say "PASS acceptance-okx-spawn-probe-20261221: duplicate watcher preserved live owner files, revoked only rival token, owner clean shutdown"
