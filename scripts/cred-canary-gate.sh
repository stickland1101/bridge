#!/usr/bin/env bash
# Credential-broker anti-recurrence canary gate (hermetic).
#
# Runs the regression tests that pin the 2026-12-15 cutover contracts:
#   1. capability ON + helper missing  -> repair shims, or fail closed
#   2. capability OFF                  -> staged/static path is released
#   3. empty grants                    -> derive from the lease, or refuse
#   4. every check and the final verdict are emitted as structured PASS/FAIL
#
# Usage (from the repo root or anywhere):
#   ./scripts/cred-canary-gate.sh
#
# Optional environment:
#   TMPDIR              temp/cache root (default: /tmp)
#   GOCACHE             Go build cache (default: the invoking environment)
#   GOMODCACHE          Go module cache (default: the invoking environment)
#   CRED_CANARY_GO      go binary (default: go)
#
# This script never reads or writes a real credential, never changes the
# production capability switches, and never touches a running broker. It starts
# only the in-process test brokers used by the unit tests.
#
# Exit status: 0 = every check PASS, 1 = at least one FAIL, 2 = setup error.
# Stdout is JSONL (one object per check plus a final verdict); test output only
# goes to stderr so a caller can parse the verdict directly.

set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd) || exit 2
cd "$ROOT" || exit 2

if [[ -n "${CRED_CANARY_GO:-}" ]]; then
	GO=$CRED_CANARY_GO
elif command -v go >/dev/null 2>&1; then
	GO=go
elif [[ -x /usr/local/go/bin/go ]]; then
	GO=/usr/local/go/bin/go
elif [[ -x /tmp/lane-cred-canary-gate-0946/go/bin/go ]]; then
	# Toolchain bootstrapped by the canary-gate lane on a bare executor.
	GO=/tmp/lane-cred-canary-gate-0946/go/bin/go
else
	echo "cred-canary-gate: go toolchain not found; install Go >=1.27 or set CRED_CANARY_GO" >&2
	exit 2
fi
if [[ ! -f go.mod ]]; then
	echo "cred-canary-gate: go.mod not found under $ROOT" >&2
	exit 2
fi

TMP=$(mktemp -d "${TMPDIR:-/tmp}/cg.XXXXXX") || exit 2
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/t"
export GOTMPDIR="$TMP/t"
export GOTOOLCHAIN=${GOTOOLCHAIN:-auto}

BRANCH=$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)
COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)

checks=0
failed=0

# run_check <check-name> <package> <test-regex>
run_check() {
	local name=$1 pkg=$2 regex=$3
	local log="$TMP/$name.log"
	local start end ms result rc=0
	start=$(date +%s%3N)
	if ! "$GO" test "$pkg" -run "$regex" -count=1 >"$log" 2>&1; then
		rc=1
	fi
	end=$(date +%s%3N)
	ms=$((end - start))
	checks=$((checks + 1))
	if [[ $rc -eq 0 ]]; then
		result=PASS
	else
		result=FAIL
		failed=$((failed + 1))
		{
			echo "cred-canary-gate: $name FAILED ($pkg -run $regex)"
			tail -40 "$log"
		} >&2
	fi
	printf '{"event":"canary_check","gate":"cred-canary-gate","check":"%s","package":"%s","test_regex":"%s","result":"%s","duration_ms":%d}\n' \
		"$name" "$pkg" "$regex" "$result" "$ms"
}

run_check capability_on_helper_missing ./internal/credgate '^TestCredCanaryGateCapabilityOnHelperMissing$'
run_check capability_off_staged_release ./internal/credgate '^TestCredCanaryGateCapabilityOffAllowsStaged$'
run_check empty_grants_no_silent_fallback ./cmd/acp-remote '^TestCredCanaryGateEmptyGrants$'

if [[ $failed -eq 0 ]]; then
	verdict=PASS
else
	verdict=FAIL
fi
printf '{"event":"canary_verdict","gate":"cred-canary-gate","result":"%s","checks":%d,"failed":%d,"branch":"%s","commit":"%s"}\n' \
	"$verdict" "$checks" "$failed" "$BRANCH" "$COMMIT"

[[ $failed -eq 0 ]]
