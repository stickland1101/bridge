#!/bin/bash
# Default control-plane entrypoint for the reconciler-owner single writer.
# It runs `bridge reconciler-owner serve` in shadow/observation mode: lanes,
# lane_events, lane_queue, lane_bindings and dynconc_* are written to the
# unified DB, while dispatch stays owned by laneq. lane_queue/lane_bindings
# materialization is default-on; BRIDGE_OWNER_MATERIALIZE=0 is the escape
# switch. The loop is resident by default (compose `up -d` / systemd);
# BRIDGE_RECONCILER_ONCE=1 is only for cold-start/deploy-form smoke runs.
set -euo pipefail
umask 077

die() {
  printf 'reconciler-owner: %s\n' "$*" >&2
  exit 2
}

BIN="${BRIDGE_BIN:-/usr/local/bin/bridge}"

# Escape hatch: default ON (production must start the owner). Disabling keeps
# the container alive but idle (so restart:unless-stopped does not hot-loop) and
# never invokes the bridge binary. Invalid values fail closed.
ENABLED_RAW="${BRIDGE_RECONCILER_ENABLED:-1}"
case "$(printf '%s' "$ENABLED_RAW" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) ENABLED=1 ;;
  0|false|no|off) ENABLED=0 ;;
  *) die "BRIDGE_RECONCILER_ENABLED must be 1/true/yes/on or 0/false/no/off (got: $ENABLED_RAW)" ;;
esac
if [ "$ENABLED" = 0 ]; then
  printf 'reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED=%s; no ticks will run\n' "$ENABLED_RAW" >&2
  case "$(printf '%s' "${BRIDGE_RECONCILER_ONCE:-0}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on) exit 0 ;;
  esac
  trap 'exit 0' TERM INT
  while :; do
    sleep 3600 </dev/null >/dev/null 2>&1 &
    wait $! || true
  done
fi

# Materialization escape hatch: default ON so production writes real
# lane_queue/lane_bindings rows. BRIDGE_OWNER_MATERIALIZE=0 disables only those
# two tables while lanes/lane_events/dynconc_* keep ticking. Invalid values fail
# closed instead of silently falling back through Go's envBool default.
MATERIALIZE_RAW="${BRIDGE_OWNER_MATERIALIZE:-1}"
case "$(printf '%s' "$MATERIALIZE_RAW" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) MATERIALIZE_FLAG=true ;;
  0|false|no|off) MATERIALIZE_FLAG=false ;;
  *) die "BRIDGE_OWNER_MATERIALIZE must be 1/true/yes/on or 0/false/no/off (got: $MATERIALIZE_RAW)" ;;
esac

MODE="$(printf '%s' "${BRIDGE_RECONCILER_MODE:-shadow}" | tr '[:upper:]' '[:lower:]')"
case "$MODE" in
  shadow) ;;
  *) die "BRIDGE_RECONCILER_MODE must be shadow (reconciler-owner is observation-only)" ;;
esac

if [ ! -x "$BIN" ]; then
  die "bridge binary is not executable: $BIN"
fi

HOME_DIR="${HOME:-/home/bridge}"
DB="${BRIDGE_DB:-${HOME_DIR}/.local/state/bridge/bridge.db}"
TRANSCRIPT_ROOT="${CODEG_ACP_TRANSCRIPTS:-${HOME_DIR}/.local/share/codeg/acp-transcripts}"
INBOX_ROOT="${BRIDGE_LANE_INBOX:-${HOME_DIR}/.local/state/bridge/lane-inbox}"
DISPATCH_LEDGER="${BRIDGE_DISPATCH_LEDGER:-${HOME_DIR}/.local/state/bridge/dispatches.jsonl}"
TASKS="${BRIDGE_TASKS:-${HOME_DIR}/.local/state/bridge/tasks.jsonl}"
CODEG_DB="${CODEG_DB:-${HOME_DIR}/.local/share/codeg/codeg.db}"
LEGACY_DB="${BRIDGE_LANE_QUEUE:-${HOME_DIR}/.local/state/bridge/lane-queue.db}"
PLAN="${BRIDGE_PLAN_PATH:-}"
INTERVAL="${BRIDGE_RECONCILER_INTERVAL:-60s}"

[ -n "$DB" ] || die "BRIDGE_DB must not be empty"
[ -n "$INTERVAL" ] || die "BRIDGE_RECONCILER_INTERVAL must not be empty"

# The state volume is writable; make the DB parent explicit before the first
# tick so a cold-start mount fails here (fail-closed) rather than mid-tick.
mkdir -p "$(dirname "$DB")"

args=(
  reconciler-owner serve
  -db "$DB"
  -transcript-root "$TRANSCRIPT_ROOT"
  -inbox-root "$INBOX_ROOT"
  -dispatch-ledger "$DISPATCH_LEDGER"
  -tasks "$TASKS"
  -codeg-db "$CODEG_DB"
  -legacy-db "$LEGACY_DB"
  -plan "$PLAN"
  -interval "$INTERVAL"
  -materialize-queue-bindings="$MATERIALIZE_FLAG"
)
case "$(printf '%s' "${BRIDGE_RECONCILER_ONCE:-0}" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) args+=(-once) ;;
esac

printf 'reconciler-owner: starting mode=shadow db=%s interval=%s materialize=%s\n' "$DB" "$INTERVAL" "$MATERIALIZE_FLAG" >&2
exec "$BIN" "${args[@]}"
