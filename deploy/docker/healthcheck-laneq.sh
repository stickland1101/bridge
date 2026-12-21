#!/bin/sh
# Compose healthcheck for the laneq owner container: both loopback listeners
# must answer /healthz and satisfy the shadow-mode contract. Parsing JSON here
# (not just curl -f) makes a misconfigured real sink or paused listener fail
# closed instead of remaining "healthy".
set -eu

health_addr="${BRIDGE_LANE_HEALTH_LISTEN:-127.0.0.1:8790}"
sink_addr="${BRIDGE_LANE_SINK_LISTEN:-127.0.0.1:8791}"

serve_json="$(curl -fsS --max-time 2 "http://${health_addr}/healthz")"
sink_json="$(curl -fsS --max-time 2 "http://${sink_addr}/healthz")"

python3 - "$serve_json" "$sink_json" <<'PY'
import json
import sys

try:
    serve = json.loads(sys.argv[1])
    sink = json.loads(sys.argv[2])
except Exception as exc:
    sys.stderr.write("healthcheck-laneq: invalid JSON: %s\n" % exc)
    sys.exit(1)

errors = []
if not isinstance(serve, dict) or not isinstance(sink, dict):
    errors.append("health responses must be JSON objects")
else:
    if serve.get("ok") is not True:
        errors.append("serve ok!=true")
    if serve.get("role") != "laneq-serve":
        errors.append("serve role!=laneq-serve")
    if serve.get("paused") is not False:
        errors.append("serve paused!=false")
    if serve.get("loop_started") is not True:
        errors.append("serve loop_started!=true")
    if serve.get("degraded") is not False or serve.get("consecutive_errors") != 0:
        errors.append("serve degraded/errors")
    if sink.get("detail") != "ok mode=shadow":
        errors.append("sink detail=%r (want ok mode=shadow)" % sink.get("detail"))
    if sink.get("mode") != "shadow":
        errors.append("sink mode=%r (want shadow)" % sink.get("mode"))
    if sink.get("paused") is not False:
        errors.append("sink paused!=false")
if errors:
    sys.stderr.write("healthcheck-laneq: " + "; ".join(errors) + "\n")
    sys.exit(1)
PY
