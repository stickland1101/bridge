#!/usr/bin/env bash
# path-selfcheck-g-accept.sh - fail-first acceptance draft for PLAN §4.
#
# This is the RED-first contract for the full path self-check, written before
# the scheduled probe and the unified-DB sink exist. It is expected to fail
# today on exactly two future deliverables:
#   A6  unified-DB sink (--sink bridgedb)
#   A7  4h scheduling unit (deploy/systemd/path-selfcheck-g.timer)
#
# Everything it runs is read-only: it executes the probe in read-only modes,
# inspects its JSONL, and greps the probe source for forbidden mutations. It
# never edits git config, never issues a credential, and never installs a timer.
#
# Usage: scripts/path-selfcheck-g-accept.sh
# Exit: 0 all green, 1 at least one case failed (RED is expected pre-impl).

set -uo pipefail
export LC_ALL=C

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd) || exit 2
PROBE="$ROOT/scripts/path-selfcheck-g.sh"
TMP=$(mktemp -d "${TMPDIR:-/tmp}/pathcheck-accept.XXXXXX") || exit 2
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0

ok() {
	PASS=$((PASS + 1))
	printf '{"accept":"%s","result":"PASS","detail":"%s"}\n' "$1" "${2:-}"
}

bad() {
	FAIL=$((FAIL + 1))
	printf '{"accept":"%s","result":"FAIL","detail":"%s"}\n' "$1" "${2:-}"
}

[[ -x "$PROBE" ]] && ok executable "probe is executable" || bad executable "probe missing or not executable"

# A1: static safety contract - no mutating git, no issue/POST endpoint.
if grep -Eq '^[^#]*(git[[:space:]]+(clone|fetch|pull|push)|git[[:space:]]+config[^|]*(--global|--system|--unset|--add)|curl[^|]*-X[[:space:]]*POST|/v1/capability([^/]|$))' "$PROBE"; then
	bad static-safety "probe source contains a mutating git/credential call"
else
	ok static-safety "no clone/fetch/push, no git-config write, no issue POST"
fi

# A2: help documents the read-only default and the sink switch.
if "$PROBE" --help >"$TMP/help" 2>&1 &&
	grep -qi 'read-only' "$TMP/help" &&
	grep -q -- '--sink' "$TMP/help"; then
	ok help "help documents read-only mode and --sink"
else
	bad help "help missing read-only/--sink documentation"
fi

# A3: hermetic run (no network) emits every required check + a verdict.
"$PROBE" --no-network >"$TMP/nonet.jsonl" 2>"$TMP/nonet.err"
rc=$?
if ((rc != 0)); then
	bad no-network-run "probe --no-network exited $rc"
else
	missing=""
	for c in spawn-evidence cred-issuance insteadof-injection repo-read lease-supply model-path verdict; do
		grep -q "\"check\":\"$c\"" "$TMP/nonet.jsonl" || missing="$missing $c"
	done
	if [[ -n "$missing" ]]; then
		bad no-network-run "missing checks:$missing"
	elif grep -q '"status":"fail"' "$TMP/nonet.jsonl"; then
		bad no-network-run "unexpected path failure without network"
	else
		ok no-network-run "all checks emitted; no path failure"
	fi
fi

# A4: output never contains a capability token or a token assignment.
if grep -Eq 'cbt_[A-Za-z0-9]{8,}|BRIDGE_CRED_TOKEN=' "$TMP/nonet.jsonl"; then
	bad secret-hygiene "token-shaped material in probe output"
else
	ok secret-hygiene "no token value or token assignment in output"
fi

# A5: classification fixtures - model 503 and empty lease must not become
# credential/path failures.
if "$PROBE" --self-test >"$TMP/selftest.jsonl" 2>&1 &&
	grep -q '"selftest_verdict":"PASS"' "$TMP/selftest.jsonl"; then
	ok classification "model-503 -> model_unavailable; lease-0 -> lease_supply_empty; all fixtures pass"
else
	bad classification "self-test fixtures failed"
fi

# A6 (future deliverable): unified-DB sink. RED until the sink lands.
"$PROBE" --sink bridgedb --no-network >"$TMP/sink.jsonl" 2>"$TMP/sink.err"
rc=$?
if ((rc == 0)) && grep -q '"sink":"bridgedb"' "$TMP/sink.jsonl"; then
	ok db-sink "unified-DB sink emitted an event envelope"
else
	bad db-sink "EXPECTED RED: --sink bridgedb not implemented (rc=$rc)"
fi

# A7 (future deliverable): 4h scheduling unit. RED until the timer lands.
UNIT="$ROOT/deploy/systemd/path-selfcheck-g.timer"
if [[ -f "$UNIT" ]] && grep -Eq 'OnUnitActiveSec=4h|OnCalendar=' "$UNIT"; then
	ok schedule-4h "4h timer unit present"
else
	bad schedule-4h "EXPECTED RED: deploy/systemd/path-selfcheck-g.timer (4h) not delivered by the skeleton lane"
fi

printf '{"accept_verdict":"%s","pass":%d,"fail":%d,"expected_red":["db-sink","schedule-4h"]}\n' \
	"$([[ $FAIL -eq 0 ]] && echo PASS || echo FAIL)" "$PASS" "$FAIL"

((FAIL == 0))
