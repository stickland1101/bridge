#!/usr/bin/env bash
# Preflight for the Colab backend: health, lease, slots, local headroom.
set -euo pipefail

BRIDGE="${BRIDGE_BIN:-/home/collin/.local/bin/bridge}"
command -v "$BRIDGE" >/dev/null 2>&1 || { echo "bridge not found: $BRIDGE" >&2; exit 2; }

status="$("$BRIDGE" status 2>/dev/null || true)"
line="$(printf '%s\n' "$status" | awk '$1=="colab" {print; exit}')"
[ -n "$line" ] || { echo "colab backend not configured" >&2; exit 2; }

# columns: colab <url> <ok> <latency> <jobs> <sessions> <session> <note...>
ok="$(printf '%s\n' "$line" | awk '{print $3}')"
sess="$(printf '%s\n' "$line" | awk '{print $6}')"
if [ "$ok" != "yes" ]; then
  echo "colab unavailable: $line" >&2
  exit 2
fi
case "$sess" in
  */*)
    cur="${sess%/*}"; max="${sess#*/}"
    if [ "$max" -gt 0 ] 2>/dev/null && [ "$cur" -ge "$max" ] 2>/dev/null; then
      echo "colab session slots full: $sess" >&2
      exit 2
    fi
    ;;
esac

colab="$("$BRIDGE" sched colab 2>/dev/null || true)"
printf '%s\n' "$colab" | grep -q 'admit: *true' || {
  echo "colab lease is not admitting (stopped/expired?)" >&2
  exit 2
}
printf '%s\n' "$colab" | grep -q 'status=active' || {
  echo "colab lease is not active" >&2
  exit 2
}

sched="$("$BRIDGE" sched status 2>/dev/null || true)"
headroom="$(printf '%s\n' "$sched" | sed -n 's/.*headroom=\([0-9-]*\)MB.*/\1/p' | head -1)"
echo "colab ok; local headroom=${headroom:-unknown}MB"
