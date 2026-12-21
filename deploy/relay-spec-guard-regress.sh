#!/usr/bin/env bash
# Detached regression runner: no timed wait in this script; tail --pid follows the child.
set -uo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
log_dir="$repo_root/reports/relay-spec-guard-20261211-evidence"
mkdir -p "$log_dir"
log="$log_dir/regression-$(date +%Y%m%dT%H%M%S%z).log"
pidfile="$log_dir/regression.pid"

nohup /usr/bin/python3 "$repo_root/deploy/relay-spec-guard-regress.py" >"$log" 2>&1 &
pid=$!
printf '%s\n' "$pid" > "$pidfile"
printf 'REGRESSION-DETACHED pid=%s log=%s\n' "$pid" "$log"

# tail --pid follows the log and exits when the process ends; no timed wait here.
if command -v tail >/dev/null 2>&1 && tail --pid="$pid" -f "$log" >/dev/null 2>&1; then
  :
fi
wait "$pid"
rc=$?
printf 'REGRESSION-RC=%s log=%s pidfile=%s\n' "$rc" "$log" "$pidfile"
exit "$rc"
