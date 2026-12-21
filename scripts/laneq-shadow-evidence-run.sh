#!/usr/bin/env bash
# Isolated shadow-evidence runner + cutover acceptance smoke.
#
# Creates a fresh directory under TMPDIR (or /tmp), runs the synthetic
# shadow-mode evidence generator, then executes the cutover acceptance script
# against the three explicit isolated paths. Never reads/writes production
# state and never starts a long-running serve process.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

MIN_BACKUP="${LANEQ_SHADOW_MIN_BACKUP:-6}"
REFILL_DELAY="${LANEQ_SHADOW_REFILL_DELAY:-25ms}"
TMP_BASE="${TMPDIR:-/tmp}"
D="$(mktemp -d "${TMP_BASE%/}/laneq-shadow-evidence.XXXXXX")"
cleanup() {
  if [ "${KEEP:-0}" != "1" ]; then
    rm -rf -- "$D"
  else
    echo "KEEP=1 evidence_dir=$D"
  fi
}
trap cleanup EXIT

echo "shadow_evidence_dir=$D"
go run ./cmd/laneq-shadow-evidence -dir "$D" -min-backup "$MIN_BACKUP" -refill-delay "$REFILL_DELAY"

QUEUE="$D/queue.db"
LEDGER="$D/dispatches.jsonl"
SINK="$D/sink.jsonl"

set +e
env -u BRIDGE_DB -u BRIDGE_DB_WRITE -u BRIDGE_LANE_ALLOW_REAL \
  BRIDGE_LANE_QUEUE="$QUEUE" \
  BRIDGE_DISPATCH_LEDGER="$LEDGER" \
  BRIDGE_LANE_SINK_LEDGER="$SINK" \
  BRIDGE_LANE_SINK_MODE=shadow \
  LANEQ_CUTOVER_MIN_BACKUP="$MIN_BACKUP" \
  bash scripts/laneq-shadow-cutover-acceptance.sh
AC_RC=$?
set -e
echo "shadow_evidence_acceptance_rc=$AC_RC"
exit "$AC_RC"
