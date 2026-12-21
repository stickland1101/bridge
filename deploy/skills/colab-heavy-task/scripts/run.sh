#!/usr/bin/env bash
# Run a command on Colab when it is expected to be heavy; fall back locally.
# Usage: run.sh -- <command...>
set -euo pipefail

SKILL_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BRIDGE="${BRIDGE_BIN:-/home/collin/.local/bin/bridge}"
MEM="${COLAB_TASK_MEM_MB:-100}"
LOCAL_HEADROOM="${COLAB_LOCAL_HEADROOM_MB:-200}"
TIMEOUT="${COLAB_TASK_TIMEOUT:-1800}"
LOG="${COLAB_TASK_LOG:-$HOME/.local/state/bridge/colab-task.log}"

if [ "$#" -eq 0 ]; then
  echo "usage: run.sh -- <command...>" >&2
  exit 2
fi

mkdir -p "$(dirname "$LOG")" 2>/dev/null || true
touch "$LOG" 2>/dev/null || true
chmod 600 "$LOG" 2>/dev/null || true
log() { printf '%s %s\n' "$(date -Is)" "$*" >>"$LOG" 2>/dev/null || true; }

# Already on the Colab runtime: run there, never submit recursively.
if [ "${COLAB_RUNTIME:-0}" = "1" ] || [ -d /work/acp-bun ]; then
  echo "[colab-task] already on Colab; running locally" >&2
  exec "$@"
fi

# Command-class estimate. Explicit COLAB_TASK_MEM_MB still wins.
case "$*" in
  *"go test"*|*"go build"*|*"npm install"*|*"npm ci"*|*"pnpm install"*|*"yarn install"*|*"pip install"*|*"cargo build"*|*"docker build"*)
    MEM="${COLAB_TASK_MEM_MB:-150}" ;;
esac

headroom="$("$BRIDGE" sched status 2>/dev/null | sed -n 's/.*headroom=\([0-9-]*\)MB.*/\1/p' | head -1)"
headroom="${headroom:--1}"

if [ "${COLAB_NEVER:-0}" = "1" ]; then
  echo "[colab-task] COLAB_NEVER=1; running locally" >&2
  exec "$@"
fi
if [ "${COLAB_FORCE:-0}" != "1" ] && [ "$MEM" -lt 100 ] && [ "$headroom" -ge "$LOCAL_HEADROOM" ]; then
  echo "[colab-task] local (mem=${MEM}MB headroom=${headroom}MB)" >&2
  log "backend=local reason=below-threshold mem=${MEM}MB headroom=${headroom}MB cmd=$*"
  exec "$@"
fi

if ! bash "$SKILL_DIR/scripts/preflight.sh"; then
  echo "[colab-task] Colab unavailable; local fallback" >&2
  log "backend=local reason=preflight mem=${MEM}MB headroom=${headroom}MB cmd=$*"
  exec "$@"
fi

echo "[colab-task] Colab (mem=${MEM}MB headroom=${headroom}MB): $*" >&2
log "backend=colab start mem=${MEM}MB headroom=${headroom}MB cmd=$*"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
set +e
"$BRIDGE" exec -backend colab -cwd "$PWD" -timeout "$TIMEOUT" -- "$@" 2>&1 | tee "$tmp"
code="${PIPESTATUS[0]}"
set -e

# The bridge transport can fail with 503/bad handshake while the task itself
# did not run. Retry locally; do not hide the error in the log.
if [ "$code" -ne 0 ] && grep -qE '503|dial |connection refused|websocket: bad handshake|Service Unavailable' "$tmp"; then
  echo "[colab-task] Colab transport failed; local fallback" >&2
  log "backend=local reason=transport code=${code} cmd=$*"
  exec "$@"
fi
log "backend=colab exit=${code} cmd=$*"
exit "$code"
