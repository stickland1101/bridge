#!/usr/bin/env bash
# Single runtime entrypoint for the scheduled channel-health probe.
#
# Both schedulers call this exact script:
#   - systemd user timer: deploy/systemd/bridge-channel-health-probe.{service,timer}
#   - cron fallback:      deploy/cron/bridge-channel-health-probe.cron
# Keeping one entrypoint means the probe flags/escape switch cannot drift
# between the two deployment shapes.
#
# Optional env file (sourced when present, never required):
#   ${BRIDGE_CHANNEL_HEALTH_ENV_FILE:-$HOME/.config/bridge/channel-health.env}
# Put BRIDGE_CHANNEL_* secret references and BRIDGE_CHANNEL_HEALTH_CONFIG here;
# never put literal secrets in the checked-in cron/unit files.
#
# Escape switch (default ON): BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED=1|true|yes|on
# exits 0 without probing. The installer applies the same switch at deploy time.
set -uo pipefail

HOME_DIR=${HOME:-/home/collin}
BRIDGE_BIN=${BRIDGE_BIN:-/usr/local/bin/bridge}
ENV_FILE=${BRIDGE_CHANNEL_HEALTH_ENV_FILE:-$HOME_DIR/.config/bridge/channel-health.env}
LOCK=${BRIDGE_CHANNEL_HEALTH_LOCK:-/tmp/bridge-channel-health-probe.lock}
TIMEOUT=${BRIDGE_CHANNEL_HEALTH_TIMEOUT:-240}

if [ -f "$ENV_FILE" ]; then
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
fi

case "$(printf '%s' "${BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED:-}" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on)
    echo "channel-health probe disabled (BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED)" >&2
    exit 0
    ;;
esac

if [ ! -x "$BRIDGE_BIN" ]; then
  echo "channel-health probe: bridge binary not executable: $BRIDGE_BIN" >&2
  exit 127
fi

args=(channel-health probe)
if [ -n "${BRIDGE_CHANNEL_HEALTH_CONFIG:-}" ]; then
  args+=(-config "$BRIDGE_CHANNEL_HEALTH_CONFIG")
fi

# flock -n: a slow pass must not stack writers. timeout bounds one pass so a
# hung upstream cannot keep the state lock forever.
exec /usr/bin/flock -n "$LOCK" /usr/bin/timeout "$TIMEOUT" "$BRIDGE_BIN" "${args[@]}"
