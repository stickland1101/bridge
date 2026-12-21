#!/usr/bin/env bash
# Acceptance for P0 quarantine/cooldown integration (2026-12-18).
#
# PASS_TO_PASS: spawn shape, quarantine TTL read-only reprobe, matching
# quarantine isolation, and instance-scoped cooldown semantics.
# FAIL_TO_PASS: expired cooldown reprobe must not self-renew; pool-wide
# cooldown past migration budget must terminal-backoff and resume instead of
# terminating the session.
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

FIXDIR="scripts/acceptance/quarantine-integrate-20261218"
installed=()
cleanup() {
	if [ "${#installed[@]}" -gt 0 ]; then
		for p in "${installed[@]}"; do
			rm -f "$p"
		done
	fi
}
trap cleanup EXIT

install_if_missing() {
	local src="$1" dst="$2"
	if [ ! -f "$dst" ]; then
		cp "$src" "$dst"
		installed+=("$dst")
	fi
}

install_if_missing "$FIXDIR/internal_sched_cooldown_reprobe_test.go.fixture" \
	"internal/sched/cooldown_reprobe_test.go"
install_if_missing "$FIXDIR/cmd_acp_remote_cooldown_terminal_resume_test.go.fixture" \
	"cmd/acp-remote/cooldown_terminal_resume_test.go"

echo "== PASS_TO_PASS internal/sched =="
go test ./internal/sched -count=1 -v -run '^(TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance|TestCheckoutQuarantineBlocksMatchingInstanceAndRepo|TestCheckoutQuarantineUnexpiredStaysIsolated|TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe|TestRenewCheckoutQuarantinePreservesReasonSinceAndCooldown|TestClearCheckoutQuarantineKeepsCooldownSemantics|TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance|TestBak1600OldInstanceCooldownBlocksSelfNotNewInstance|TestCooldownOldInstanceDoesNotBlockNewInstance|TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller|TestCooldownSameInstanceStillBlocks|TestCooldownFailureForNewInstanceResetsOldLedger)$'
pass_rc=$?

echo "== PASS_TO_PASS cmd/acp-remote =="
go test ./cmd/acp-remote -count=1 -v -run '^(TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows|TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered|TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable|TestCheckoutGateQuarantinesUnreachableOrigin|TestCheckoutGateAllowsReadyLease)$'
spawn_rc=$?

echo "== FAIL_TO_PASS internal/sched cooldown reprobe no self-renew =="
go test ./internal/sched -count=1 -v -run '^(TestCooldownExpiredReprobeDoesNotSelfRenew)$'
f2p_sched_rc=$?

echo "== FAIL_TO_PASS cmd/acp-remote migration terminal cooldown backoff resume =="
go test ./cmd/acp-remote -count=1 -v -run '^(TestMigrationTerminalCooldownBacksOffAndResumes)$'
f2p_migrate_rc=$?

if [ "$pass_rc" -ne 0 ] || [ "$spawn_rc" -ne 0 ] || [ "$f2p_sched_rc" -ne 0 ] || [ "$f2p_migrate_rc" -ne 0 ]; then
	echo "acceptance_rc=1 pass=$pass_rc spawn=$spawn_rc f2p_sched=$f2p_sched_rc f2p_migrate=$f2p_migrate_rc"
	exit 1
fi
echo "acceptance_rc=0"
