#!/usr/bin/env bash
# Probe: eth0 60s TX rate + 443 peer Send-Q + related service counts
# Usage: bash scripts/probe-eth-tx443-r3-20261224.sh [window_seconds]
# Output: JSON to stdout; exit 0=PASS, 1=FAIL (threshold exceed)
# Criteria (must not be modified by lanes; lane only consumes):
#   eth0 TX MiB/min <= 30  (PASS target; FAIL if >30)
#   443 peer Send-Q max <= 1000000 bytes (1 MiB) (FAIL if >)
#   service processes total <= 200 (FAIL if >)
set -euo pipefail

WINDOW="${1:-60}"
THRESH_TX_MIB_MIN=30
THRESH_SENDQ_BYTES=1000000
THRESH_PROCS=200

tx_file="/proc/net/dev"

rx1=$(awk '/eth0:/ {print $2}' "$tx_file" 2>/dev/null || echo 0)
tx1=$(awk '/eth0:/ {print $10}' "$tx_file" 2>/dev/null || echo 0)

if [[ "$WINDOW" -ge 1 ]]; then
  sleep "$WINDOW"
fi

rx2=$(awk '/eth0:/ {print $2}' "$tx_file" 2>/dev/null || echo 0)
tx2=$(awk '/eth0:/ {print $10}' "$tx_file" 2>/dev/null || echo 0)

tx_delta=$(( tx2 - tx1 ))
tx_rate_mib_min=$(awk -v d="$tx_delta" -v w="$WINDOW" 'BEGIN { printf "%.2f", (d / w) / 1048576 * 60 }')

# 443 peers send-q: use ss -tin; extract send-q field
sendq_max=0
if command -v ss >/dev/null 2>&1; then
  sendq_max=$(ss -tin state established 2>/dev/null | awk '/:443/ {for(i=1;i<=NF;i++) if($i ~ /send/) {gsub(/[^0-9]/,"",$(i+1)); if($(i+1)+0 > max) max=$(i+1)+0}} END {print max+0}' | head -1)
fi

# service counts
count_proc() {
  ps -eo comm= 2>/dev/null | grep -c -E "^$1$" || true
}
dash_count=$(count_proc dash || true)
relay_count=$(count_proc bridge || true)
acp_count=$(count_proc acp-remote || true)
nginx_count=$(count_proc nginx || true)
total=$(( dash_count + relay_count + acp_count + nginx_count ))

status="PASS"
if awk -v v="$tx_rate_mib_min" -v t="$THRESH_TX_MIB_MIN" 'BEGIN {exit !(v > t)}'; then
  status="FAIL"
fi
if [[ "$sendq_max" -gt "$THRESH_SENDQ_BYTES" ]]; then
  status="FAIL"
fi
if [[ "$total" -gt "$THRESH_PROCS" ]]; then
  status="FAIL"
fi

cat <<EOF
{
  "window_seconds": $WINDOW,
  "eth0_rx_bytes": [$rx1, $rx2],
  "eth0_tx_bytes": [$tx1, $tx2],
  "eth0_tx_rate_mib_min": $tx_rate_mib_min,
  "eth0_peer_443_send_q_bytes": $sendq_max,
  "service_counts": {
    "dash": $dash_count,
    "relay_bridge": $relay_count,
    "acp_remote": $acp_count,
    "nginx": $nginx_count,
    "total": $total
  },
  "thresholds": {
    "tx_mib_min": $THRESH_TX_MIB_MIN,
    "sendq_bytes": $THRESH_SENDQ_BYTES,
    "procs": $THRESH_PROCS
  },
  "status": "$status"
}
EOF
[[ "$status" == "PASS" ]]