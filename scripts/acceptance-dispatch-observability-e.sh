#!/usr/bin/env bash
# DISPATCH-OBSERVABILITY-E acceptance draft.
#
# Failing-first: every check below is expected to FAIL on the pre-fix baseline
# (beta before the observability/dispatch-log work) and PASS on the fixed
# branch. A missing test is a failure, not a vacuous "ok [no tests to run]":
# run_test requires at least one "--- PASS" line.
#
# Usage: scripts/acceptance-dispatch-observability-e.sh [repo-root]
# Exit: 0 all checks pass; 1 at least one check failed; 2 setup error.
set -u

root=${1:-$(cd "$(dirname "$0")/.." && pwd)}
cd "$root" || exit 2

pass=0
fail=0
declare -a failed=()

run_test() {
	local name=$1 pkg=$2 re=$3
	local out rc
	out=$(go test "$pkg" -run "$re" -count=1 -v 2>&1)
	rc=$?
	if [ "$rc" -eq 0 ] && grep -q -- '--- PASS' <<<"$out"; then
		echo "PASS  $name"
		pass=$((pass + 1))
	else
		echo "FAIL  $name (rc=$rc)"
		grep -E -- '--- (FAIL|PASS)|^FAIL|no tests to run|build failed' <<<"$out" | head -5
		fail=$((fail + 1))
		failed+=("$name")
	fi
}

# Static invariant: must be present in the fixed tree, absent in baseline.
require_code() {
	local name=$1 pattern=$2 file=$3
	if grep -Eq -- "$pattern" "$file"; then
		echo "PASS  $name"
		pass=$((pass + 1))
	else
		echo "FAIL  $name (missing /$pattern/ in $file)"
		fail=$((fail + 1))
		failed+=("$name")
	fi
}

# Static invariant: must be absent in the fixed tree (present in baseline).
forbid_code() {
	local name=$1 pattern=$2 file=$3
	if grep -Eq -- "$pattern" "$file"; then
		echo "FAIL  $name (forbidden /$pattern/ still in $file)"
		fail=$((fail + 1))
		failed+=("$name")
	else
		echo "PASS  $name"
		pass=$((pass + 1))
	fi
}

echo "== 1. ACP stderr is captured (not discarded) and lands in records =="
forbid_code "adapter stderr not discarded" 'cmd\.Stderr[[:space:]]*=[[:space:]]*io\.Discard' internal/a2aacp/acp.go
run_test "stderr capture: a2aacp" ./internal/a2aacp 'TestAdapterStderrCapturedAndRedactedOnFailure'
run_test "stderr capture: task record" ./cmd/acp-remote 'TestNonZeroExitTaskRecordHasErrorCodeAndSanitizedStderr'
run_test "stderr capture: local fallback" ./cmd/acp-remote 'TestLocalFallbackCapturesStderrAndClassifiesPathEnv|TestLocalFallbackLaunchFailureRecordsPathEnvCode'

echo "== 2. Every failed dispatch carries a non-empty error_code =="
run_test "error_code: endAttempt" ./cmd/acp-remote 'TestEndAttemptAndSessionFailureAlwaysCarryErrorCode'
run_test "error_code: subprocess exit" ./internal/sessionclient 'TestPumpExitErrorCodeClassifiedFromSubprocessStderr'
require_code "error_code: unconditional SESSION-END" 'SESSION-END error_code=' cmd/acp-remote/main.go

echo "== 3. Dispatch decisions are structured and persisted =="
run_test "decision log: early gates" ./cmd/acp-remote 'TestEarlySpawnFailureWritesDispatchDecisionLog'
run_test "decision log: stages" ./cmd/acp-remote 'TestRunnerDecisionLogsStagesAndFailureCodes'
run_test "decision log: checkout/sync" ./cmd/acp-remote 'TestCheckoutAndSyncDecisionsArePersisted'
require_code "decision log: failure fallback code" 'unclassified_failure' cmd/acp-remote/dispatch_decision_log.go

echo "== 4. Isolation evidence is preserved and self-heals =="
run_test "isolation: scoping" ./cmd/acp-remote 'TestSelectIsolationDirsScoping|TestIsolationDiscoveryCoversBridgeWorktreeDirs'
run_test "isolation: harvest/restore" ./cmd/acp-remote 'TestHarvestAndRestoreTarSamePath|TestHarvestOversizeFallsBackToPatchExport|TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint'
run_test "isolation: unreachable is loud" ./cmd/acp-remote 'TestHarvestSourceUnreachableNote'
run_test "isolation: instance-scoped quarantine" ./internal/sched 'TestQuarantineCheckoutForScopesRepoInstanceAndTTL|TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance'
run_test "isolation: ready probe clears quarantine" ./cmd/acp-remote 'TestCheckoutGateAllowsReadyLease'

echo
echo "acceptance: pass=$pass fail=$fail"
if [ "$fail" -ne 0 ]; then
	printf 'failed checks: %s\n' "${failed[*]}"
	exit 1
fi
echo "DISPATCH-OBSERVABILITY-E-ACCEPTANCE-DONE"
