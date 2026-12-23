#!/bin/sh
# Compose healthcheck for the default reconciler-owner service: the resident
# loop must have produced a fresh shadow tick with real rows in the unified DB.
# Parsing status JSON here fails closed on missing DB, stale tick, zero rows or
# any non-shadow mode instead of treating a live-but-idle process as healthy.
set -eu

# A deliberately disabled owner is healthy-idle: the entrypoint stays alive
# without ticking, so the healthcheck must not report zero rows as unhealthy.
case "$(printf '%s' "${BRIDGE_RECONCILER_ENABLED:-1}" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) ;;
  0|false|no|off)
    printf 'healthcheck-reconciler-owner: disabled via BRIDGE_RECONCILER_ENABLED\n'
    exit 0
    ;;
  *)
    printf 'healthcheck-reconciler-owner: invalid BRIDGE_RECONCILER_ENABLED\n' >&2
    exit 1
    ;;
esac

# Materialization escape hatches mirror the entrypoint. With them ON (default),
# health must not report green while the corresponding tables are empty; with a
# switch explicitly OFF, healthy-idle is allowed for only that table group.
MATERIALIZE_RAW="${BRIDGE_OWNER_MATERIALIZE:-1}"
case "$(printf '%s' "$MATERIALIZE_RAW" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) REQUIRE_MATERIALIZE=1 ;;
  0|false|no|off) REQUIRE_MATERIALIZE=0 ;;
  *)
    printf 'healthcheck-reconciler-owner: invalid BRIDGE_OWNER_MATERIALIZE\n' >&2
    exit 1
    ;;
esac
PIPELINE_RAW="${BRIDGE_OWNER_PIPELINE:-1}"
case "$(printf '%s' "$PIPELINE_RAW" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) REQUIRE_PIPELINE=1 ;;
  0|false|no|off) REQUIRE_PIPELINE=0 ;;
  *)
    printf 'healthcheck-reconciler-owner: invalid BRIDGE_OWNER_PIPELINE\n' >&2
    exit 1
    ;;
esac
TASKS_RAW="${BRIDGE_OWNER_TASKS:-1}"
case "$(printf '%s' "$TASKS_RAW" | tr '[:upper:]' '[:lower:]')" in
  1|true|yes|on) REQUIRE_TASKS=1 ;;
  0|false|no|off) REQUIRE_TASKS=0 ;;
  *)
    printf 'healthcheck-reconciler-owner: invalid BRIDGE_OWNER_TASKS\n' >&2
    exit 1
    ;;
esac

bin="${BRIDGE_BIN:-/usr/local/bin/bridge}"
db="${BRIDGE_DB:-/home/bridge/.local/state/bridge/bridge.db}"
max_age="${BRIDGE_RECONCILER_HEALTH_MAX_AGE:-3m}"

status_json="$("$bin" reconciler-owner status -db "$db" -max-age "$max_age" -json)"

python3 - "$status_json" "$db" "$REQUIRE_MATERIALIZE" "$REQUIRE_PIPELINE" "$REQUIRE_TASKS" <<'PY'
import json
import sqlite3
import sys

try:
    status = json.loads(sys.argv[1])
except Exception as exc:
    sys.stderr.write("healthcheck-reconciler-owner: invalid JSON: %s\n" % exc)
    sys.exit(1)

errors = []
if not isinstance(status, dict):
    errors.append("status response must be a JSON object")
else:
    if status.get("status") != "ok":
        errors.append("status=%r (want ok)" % status.get("status"))
    if status.get("mode") != "shadow":
        errors.append("mode=%r (want shadow)" % status.get("mode"))
    if status.get("fresh") is not True:
        errors.append("fresh=%r (want true)" % status.get("fresh"))
    if not status.get("latest_tick"):
        errors.append("latest_tick is empty")
    counts = status.get("counts") or {}
    tables = ["lanes", "lane_events", "dynconc_ticks", "dynconc_state"]
    if sys.argv[3] == "1":
        tables += ["lane_queue", "lane_bindings"]
    if sys.argv[4] == "1":
        tables += ["changes", "trains", "pipeline_events"]
    if len(sys.argv) > 5 and sys.argv[5] == "1":
        tables += ["tasks", "task_events"]
    for table in tables:
        try:
            n = int(counts.get(table, 0))
        except Exception:
            n = 0
        if n < 1:
            errors.append("%s rows=%r (want >=1)" % (table, counts.get(table)))
    try:
        con = sqlite3.connect("file:%s?mode=ro" % sys.argv[2], uri=True)
        n = con.execute("SELECT COUNT(*) FROM dynconc_metrics").fetchone()[0]
        if n < 1:
            errors.append("dynconc_metrics rows=%r (want >=1)" % n)
    except Exception as exc:
        errors.append("dynconc_metrics unreadable: %s" % exc)
if errors:
    sys.stderr.write("healthcheck-reconciler-owner: " + "; ".join(errors) + "\n")
    sys.exit(1)
PY
