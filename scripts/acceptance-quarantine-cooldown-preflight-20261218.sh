#!/usr/bin/env bash
# FAIL_TO_PASS acceptance script: quarantine TTL-expired reprobe clear +
# cooldown expired reprobe does not self-renew.
#
# Usage: scripts/acceptance-quarantine-cooldown-preflight-20261218.sh [repo-root]
# Read-only against the target worktree: the production-shape fixture test is
# injected with `go test -overlay` rather than copied into the worktree.
set -u

ROOT="${1:-$(cd "$(dirname "$0")/.." && pwd -P)}"
ROOT="$(cd "$ROOT" && pwd -P)"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd -P)"
FIXTURE="$SCRIPT_DIR/acceptance/fixtures/quarantine_cooldown_acceptance_20261218_test.go.fixture"

if [ ! -f "$ROOT/go.mod" ] || [ ! -d "$ROOT/internal/sched" ]; then
  echo "target is not a bridge worktree: $ROOT" >&2
  exit 2
fi
if [ ! -f "$FIXTURE" ]; then
  echo "missing acceptance fixture: $FIXTURE" >&2
  exit 2
fi

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/lane-qpr-accept.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT
OVERLAY="$TMP_DIR/overlay.json"
VIRTUAL="$ROOT/internal/sched/zz_quarantine_cooldown_acceptance_20261218_test.go"
python3 - "$OVERLAY" "$VIRTUAL" "$FIXTURE" <<'PY'
import json
import sys
out, virtual_path, fixture = sys.argv[1:4]
with open(out, "w", encoding="utf-8") as fh:
    json.dump({"Replace": {virtual_path: fixture}}, fh)
PY

FAILED=0
run_section() {
  local label="$1"
  shift
  echo "=== $label ==="
  echo "\$ $*"
  "$@"
  local rc=$?
  echo "rc=$rc"
  if [ "$rc" -ne 0 ]; then
    FAILED=1
  fi
  return 0
}

cd "$ROOT" || exit 2

# 1) FAIL_TO_PASS production-shape fixtures (quarantine reprobe + cooldown).
run_section "FAIL_TO_PASS fixtures (overlay)" \
  go test -overlay="$OVERLAY" ./internal/sched \
  -run '^(TestAcceptanceQuarantineExpiredReprobeClearsAndKeepsCooldown|TestAcceptanceCooldownExpiredReprobeDoesNotSelfRenew)$' \
  -count=1 -v

# 2) Real placement-gate interface tests for expired checkout quarantine
#    (read-only reprobe clears on recovery, renews when origin stays down).
run_section "PASS_TO_PASS checkout gate reprobe interface" \
  go test ./cmd/acp-remote \
  -run '^(TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered|TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable)$' \
  -count=1 -v

# 3) PASS_TO_PASS sched guards: TTL hard gate, cooldown isolation, legacy health.
run_section "PASS_TO_PASS sched guards" \
  go test ./internal/sched \
  -run '^(TestCheckoutQuarantineBlocksMatchingInstanceAndRepo|TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe|TestCheckoutQuarantineUnexpiredStaysIsolated|TestRenewCheckoutQuarantinePreservesReasonSinceAndCooldown|TestClearCheckoutQuarantineKeepsCooldownSemantics|TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance|TestBak1600LegacyHealthAdmitsColabBDINewInstances)$' \
  -count=1 -v

if [ "$FAILED" -ne 0 ]; then
  echo "ACCEPTANCE_RESULT=FAIL root=$ROOT"
  exit 1
fi
echo "ACCEPTANCE_RESULT=PASS root=$ROOT"
