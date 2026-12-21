#!/usr/bin/env bash
# Long-lived/interactive agent on Colab, via the codeg custom agents.
# Usage: agent.sh claude|pi "<prompt>"
set -euo pipefail

CODEG="${CODEG_CLI:-codeg-cli}"
agent="${1:-}"
[ -n "$agent" ] || { echo "usage: agent.sh claude|pi \"<prompt>\"" >&2; exit 2; }
shift || true
command -v "$CODEG" >/dev/null 2>&1 || { echo "codeg-cli not found: $CODEG" >&2; exit 2; }

case "$agent" in
  claude) exec "$CODEG" run -a custom:claude-remote -w "$PWD" -q "$@" ;;
  pi)     exec "$CODEG" run -a custom:pi-remote     -w "$PWD" -q "$@" ;;
  *)      echo "unknown agent: $agent (use claude|pi)" >&2; exit 2 ;;
esac
