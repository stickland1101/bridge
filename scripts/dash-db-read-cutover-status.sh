#!/usr/bin/env bash
# Read-only status/precheck for the dash DB-read cutover switches.
# Default OFF. Enabling requires BRIDGE_DASH_DB_READ_ENABLE=1 and UTC date
# >= 2026-12-28 (end of the 2026-12-21..28 shadow window). Rollback wins with
# BRIDGE_DASH_DB_READ_DISABLED=1. DASH_DB_READ_NOW_DATE=YYYY-MM-DD overrides
# the date for the status CLI and the dash process (invalid -> fail closed).
set -euo pipefail
requested_date="${DASH_DB_READ_NOW_DATE:-$(date -u +%F)}"
now_date=""
# Strictly validate YYYY-MM-DD and reject rolled-over dates (e.g. 2026-02-30)
# so malformed overrides fail closed exactly like DashDBReadNow on the Go side.
if [[ "$requested_date" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then
  if canonical="$(date -u -d "$requested_date" +%F 2>/dev/null)" && [[ "$canonical" == "$requested_date" ]]; then
    now_date="$canonical"
  fi
fi
enabled="${BRIDGE_DASH_DB_READ_ENABLE:-0}"
disabled="${BRIDGE_DASH_DB_READ_DISABLED:-0}"
truthy() { case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in 1|true|yes|on) return 0;; *) return 1;; esac; }
state=default_off
if truthy "$disabled"; then
  state=rollback_disabled
elif truthy "$enabled"; then
  if [[ -z "$now_date" || "$now_date" < "2026-12-28" ]]; then state=shadow_window_until_2026-12-28; else state=enabled; fi
fi
printf 'state=%s date=%s enable=%s disabled=%s\n' "$state" "${now_date:-invalid}" "$enabled" "$disabled"
if [[ "${1:-}" == "--require-enabled" && "$state" != "enabled" ]]; then
  exit 1
fi
