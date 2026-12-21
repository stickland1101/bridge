#!/bin/bash
# Resident laneq owner container entrypoint: runs the loopback shadow sink
# (127.0.0.1:8791) and the pause-aware laneq serve loop (health on
# 127.0.0.1:8790) together. Fail-closed: env file is parsed (never sourced),
# must be 0600/0400, real sink mode requires BRIDGE_LANE_ALLOW_REAL=1 plus
# CODEG_TOKEN, and all listeners/URLs are loopback-only.
set -euo pipefail
umask 077

die() {
  printf 'laneq-owner: %s\n' "$*" >&2
  exit 2
}

ENV_FILE="${LANEQ_ENV_FILE:-/home/bridge/.config/bridge/laneq.env}"

# Parse KEY=VALUE lines without shell evaluation. Process environment wins
# over the file (matching Compose environment > env_file precedence).
load_env_file() {
  local file="$1" mode line key val lineno=0
  if [ ! -e "$file" ]; then
    return 0
  fi
  if [ ! -f "$file" ] || [ ! -r "$file" ]; then
    die "laneq env file is not a readable regular file: $file"
  fi
  mode="$(stat -c '%a' "$file" 2>/dev/null || true)"
  case "$mode" in
    600 | 400) ;;
    *) die "laneq env file must be 0600 or 0400 (got ${mode:-unknown}): $file" ;;
  esac
  while IFS= read -r line || [ -n "$line" ]; do
    lineno=$((lineno + 1))
    line="${line%$'\r'}"
    line="${line#"${line%%[![:space:]]*}"}"
    [ -z "$line" ] && continue
    case "$line" in
      \#*) continue ;;
      export[[:space:]]*)
        line="${line#export}"
        line="${line#"${line%%[![:space:]]*}"}"
        ;;
    esac
    case "$line" in
      *=*) ;;
      *) die "invalid laneq env line $lineno in $file" ;;
    esac
    key="${line%%=*}"
    val="${line#*=}"
    key="${key%"${key##*[![:space:]]}"}"
    case "$key" in
      '' | [0-9]* | *[!A-Za-z0-9_]*) die "invalid laneq env key at line $lineno in $file" ;;
    esac
    val="${val#"${val%%[![:space:]]*}"}"
    val="${val%"${val##*[![:space:]]}"}"
    case "$val" in
      \"*\") val="${val#\"}"; val="${val%\"}" ;;
      \'*\') val="${val#\'}"; val="${val%\'}" ;;
    esac
    if [ -z "${!key+x}" ]; then
      export "$key=$val"
    fi
  done <"$file"
}

load_env_file "$ENV_FILE"

BIN="${BRIDGE_BIN:-/usr/local/bin/bridge}"
CONFIG="${BRIDGE_CONFIG:-/home/bridge/.config/bridge/backends.json}"
SINK_LISTEN="${BRIDGE_LANE_SINK_LISTEN:-127.0.0.1:8791}"
HEALTH_LISTEN="${BRIDGE_LANE_HEALTH_LISTEN:-127.0.0.1:8790}"
INTERVAL="${BRIDGE_LANE_INTERVAL:-3s}"
MODE="$(printf '%s' "${BRIDGE_LANE_SINK_MODE:-shadow}" | tr '[:upper:]' '[:lower:]')"

validate_loopback_addr() {
  local name="$1" addr="$2" port
  if [[ ! "$addr" =~ ^(127\.0\.0\.1|localhost|\[::1\]):([0-9]{1,5})$ ]]; then
    die "$name must be loopback host:port (127.0.0.1/localhost/[::1]), got non-loopback or malformed value"
  fi
  port="${BASH_REMATCH[2]}"
  if ((10#$port < 1 || 10#$port > 65535)); then
    die "$name port must be 1-65535"
  fi
}

validate_loopback_addr "BRIDGE_LANE_SINK_LISTEN" "$SINK_LISTEN"
validate_loopback_addr "BRIDGE_LANE_HEALTH_LISTEN" "$HEALTH_LISTEN"

DISPATCH_URL="${BRIDGE_LANE_DISPATCH_URL:-http://${SINK_LISTEN}/dispatch}"
if [[ ! "$DISPATCH_URL" =~ ^http://(127\.0\.0\.1|localhost|\[::1\]):([0-9]{1,5})(/[^[:space:]]*)?$ ]]; then
  die "BRIDGE_LANE_DISPATCH_URL must be loopback http://127.0.0.1:port/... or localhost/[::1] (got non-loopback or malformed value)"
fi
dispatch_port="${BASH_REMATCH[2]}"
if ((10#$dispatch_port < 1 || 10#$dispatch_port > 65535)); then
  die "BRIDGE_LANE_DISPATCH_URL port must be 1-65535"
fi

case "$MODE" in
  shadow) ;;
  real)
    if [ "${BRIDGE_LANE_ALLOW_REAL:-}" != "1" ]; then
      die "refusing -sink-mode real without BRIDGE_LANE_ALLOW_REAL=1 (shadow is the default)"
    fi
    if [ -z "${CODEG_TOKEN:-}" ]; then
      die "real sink mode requires CODEG_TOKEN in the environment"
    fi
    ;;
  *) die "BRIDGE_LANE_SINK_MODE must be shadow or real" ;;
esac

if [ -z "${BRIDGE_LANE_DISPATCH_TOKEN:-}" ]; then
  die "BRIDGE_LANE_DISPATCH_TOKEN is required (set it in the 0600 laneq.env or container env)"
fi
if [ ! -r "$CONFIG" ]; then
  die "backends.json is not readable: $CONFIG"
fi

is_prod_state_path() {
  case "$1" in
    /home/collin/.local/state/bridge|/home/collin/.local/state/bridge/*|\
    /home/bridge/.local/state/bridge|/home/bridge/.local/state/bridge/*|\
    /root/.local/state/bridge|/root/.local/state/bridge/*|\
    /tmp/bridge-state|/tmp/bridge-state/*)
      return 0 ;;
  esac
  return 1
}

is_truthy() {
  case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on|all|'*') return 0 ;;
  esac
  return 1
}

if [ "$MODE" = "shadow" ]; then
  for iso_var in BRIDGE_LANE_QUEUE BRIDGE_DISPATCH_LEDGER BRIDGE_LANE_SINK_LEDGER; do
    iso_val="${!iso_var:-}"
    if [ -z "$iso_val" ]; then
      die "shadow mode requires explicit isolated $iso_var (refuse shared production default)"
    fi
    if is_prod_state_path "$iso_val"; then
      die "shadow mode refuses production/shared path in $iso_var"
    fi
  done
  db_writes_on=0
  case "$(printf '%s' "${BRIDGE_DB_WRITE:-}" | tr '[:upper:]' '[:lower:]')" in
    0|false|off|none|no|disabled) ;;
    *)
      if [ -n "${BRIDGE_DB_ENABLE:-}" ]; then
        case "$(printf '%s' "${BRIDGE_DB_ENABLE:-}" | tr '[:upper:]' '[:lower:]')" in
          *lane_queue*|*laneq*|*lane-queue*|*queue*|all|'*') db_writes_on=1 ;;
        esac
      elif is_truthy "${BRIDGE_DB_DUAL_WRITE:-}" || [ -n "${BRIDGE_DB:-}" ]; then
        db_writes_on=1
      fi
      ;;
  esac
  if [ "$db_writes_on" -eq 1 ]; then
    if [ -z "${BRIDGE_DB:-}" ]; then
      die "shadow mode requires isolated BRIDGE_DB when unified DB writes are enabled"
    fi
    if is_prod_state_path "$BRIDGE_DB"; then
      die "shadow mode refuses production/shared path in BRIDGE_DB"
    fi
  fi
fi

sink_pid=""
owner_pid=""

cleanup() {
  local pid i any
  trap - TERM INT EXIT
  for pid in ${sink_pid:-} ${owner_pid:-}; do
    kill -TERM "$pid" 2>/dev/null || true
  done
  for ((i = 0; i < 50; i++)); do
    any=0
    for pid in ${sink_pid:-} ${owner_pid:-}; do
      if kill -0 "$pid" 2>/dev/null; then
        any=1
      fi
    done
    [ "$any" -eq 0 ] && break
    sleep 0.1
  done
  for pid in ${sink_pid:-} ${owner_pid:-}; do
    kill -KILL "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
}

on_signal() {
  cleanup
  printf '%s laneq-owner: shutdown reason=shutdown\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >&2
  exit 0
}
trap on_signal TERM INT
trap cleanup EXIT

printf 'laneq-owner: starting mode=%s sink=%s health=%s\n' "$MODE" "$SINK_LISTEN" "$HEALTH_LISTEN" >&2

"$BIN" laneq sink -sink-listen "$SINK_LISTEN" -sink-mode "$MODE" &
sink_pid=$!

sink_health_url="http://${SINK_LISTEN}/healthz"
sink_ready=0
for ((i = 0; i < 100; i++)); do
  if curl -fsS --max-time 1 "$sink_health_url" >/dev/null 2>&1; then
    sink_ready=1
    break
  fi
  if ! kill -0 "$sink_pid" 2>/dev/null; then
    die "laneq sink exited before becoming healthy"
  fi
  sleep 0.1
done
if [ "$sink_ready" -ne 1 ]; then
  die "laneq sink health did not become ready on loopback"
fi

"$BIN" laneq serve \
  -config "$CONFIG" \
  -dispatch-url "$DISPATCH_URL" \
  -dispatch-token-env BRIDGE_LANE_DISPATCH_TOKEN \
  -health-listen "$HEALTH_LISTEN" \
  -interval "$INTERVAL" &
owner_pid=$!

# If either resident process exits, tear down the other and exit non-zero so
# Docker/systemd restarts the supervisor/container as one unit.
set +e
wait -n "$sink_pid" "$owner_pid"
rc=$?
set -e
if [ "$rc" -eq 0 ]; then
  rc=1
fi
exit "$rc"
