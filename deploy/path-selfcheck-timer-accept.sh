#!/usr/bin/env bash
# path-selfcheck-timer-accept.sh - acceptance checks for the path-selfcheck
# timer wiring (no production timer is installed by the sandbox mode).
#
# Modes:
#   --sandbox (default)  verify repo units with systemd-analyze, exercise
#                        install/rollback against a temporary --destdir using a
#                        fake systemctl, and verify backup/restore semantics.
#                        Never touches /etc/systemd/system or /etc/bridge.
#   --installed          read-only checks of a real install on this host:
#                        installed unit files, systemd-analyze verify, timer
#                        enabled/active, env file present and not world-readable.
#   --live-probe         additionally run deploy/path-selfcheck.py once against
#                        the default four repos and print its sanitized JSON.
#                        Fails only on probe exit 1 (path FAIL); UNKNOWN (2)
#                        is reported as a non-PASS observation unless
#                        --expect-probe-pass is also given.
#   --expect-probe-pass  with --live-probe, require probe exit 0 (all PASS).
#
# Options:
#   --repo-root DIR      bridge checkout (default: parent of this script dir)
#   --unit-dir DIR       installed unit dir for --installed (default /etc/systemd/system)
#   --env-file FILE      installed env file for --installed (default /etc/bridge/path-selfcheck.env)
set -euo pipefail
export LC_ALL=C

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
MODE=sandbox
LIVE_PROBE=0
EXPECT_PROBE_PASS=0
INSTALLED_UNIT_DIR=/etc/systemd/system
INSTALLED_ENV_FILE=/etc/bridge/path-selfcheck.env
SYSTEMCTL=${SYSTEMCTL:-systemctl}
SYSTEMD_ANALYZE=${SYSTEMD_ANALYZE:-systemd-analyze}

usage() {
	cat <<'EOF'
Usage: deploy/path-selfcheck-timer-accept.sh [--sandbox|--installed] [--live-probe]
       [--expect-probe-pass] [--repo-root DIR] [--unit-dir DIR] [--env-file FILE]
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
		--sandbox) MODE=sandbox; shift ;;
		--installed) MODE=installed; shift ;;
		--live-probe) LIVE_PROBE=1; shift ;;
		--expect-probe-pass) EXPECT_PROBE_PASS=1; shift ;;
		--repo-root) [ $# -ge 2 ] || exit 2; REPO_ROOT=$2; shift 2 ;;
		--repo-root=*) REPO_ROOT=${1#--repo-root=}; shift ;;
		--unit-dir) [ $# -ge 2 ] || exit 2; INSTALLED_UNIT_DIR=$2; shift 2 ;;
		--unit-dir=*) INSTALLED_UNIT_DIR=${1#--unit-dir=}; shift ;;
		--env-file) [ $# -ge 2 ] || exit 2; INSTALLED_ENV_FILE=$2; shift 2 ;;
		--env-file=*) INSTALLED_ENV_FILE=${1#--env-file=}; shift ;;
		-h|--help) usage; exit 0 ;;
		*) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
	esac
done
REPO_ROOT=$(cd "$REPO_ROOT" && pwd)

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

verify_repo_units() {
	local svc="$REPO_ROOT/deploy/systemd/bridge-path-selfcheck.service"
	local timer="$REPO_ROOT/deploy/systemd/bridge-path-selfcheck.timer"
	[ -f "$svc" ] && [ -f "$timer" ] || { bad unit-files "unit files missing in repo"; return; }
	if ! command -v "$SYSTEMD_ANALYZE" >/dev/null 2>&1; then
		bad unit-verify "$SYSTEMD_ANALYZE not found"
		return
	fi
	local out rc=0
	out=$("$SYSTEMD_ANALYZE" verify "$svc" "$timer" 2>&1) || rc=$?
	if [ "$rc" -eq 0 ] && [ -z "$out" ]; then
		ok unit-verify "systemd-analyze verify rc=0, no warnings (service+timer)"
	else
		bad unit-verify "systemd-analyze verify rc=$rc: ${out//$'\n'/ }"
	fi
}

run_sandbox() {
	local tmp
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/path-selfcheck-timer-accept.XXXXXX")
	trap 'rm -rf "$tmp"' RETURN

	local fakebin="$tmp/bin"
	mkdir -p "$fakebin"
	local fake_log="$tmp/systemctl.log"
	cat >"$fakebin/systemctl" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >> "$PATH_SELFCHECK_FAKE_SYSTEMCTL_LOG"
exit 0
EOF
	chmod 0755 "$fakebin/systemctl"
	: >"$fake_log"

	verify_repo_units

	# Scenario 1: clean install -> verify layout -> rollback removes everything.
	local root1="$tmp/root1"
	PATH_SELFCHECK_FAKE_SYSTEMCTL_LOG="$fake_log" \
	SYSTEMCTL="$fakebin/systemctl" \
	SYSTEMD_ANALYZE="$SYSTEMD_ANALYZE" \
	"$REPO_ROOT/deploy/path-selfcheck-timer.sh" install \
		--scope system --destdir "$root1" --repo-root "$REPO_ROOT" \
		>"$tmp/install1.log" 2>&1
	local svc1="$root1/etc/systemd/system/bridge-path-selfcheck.service"
	local timer1="$root1/etc/systemd/system/bridge-path-selfcheck.timer"
	local env1="$root1/etc/bridge/path-selfcheck.env"
	if [ -f "$svc1" ] && [ -f "$timer1" ] &&
	   grep -q "^ExecStart=.*$REPO_ROOT/deploy/path-selfcheck.py" "$svc1" &&
	   ! grep -q '^ExecStart=.*%h/bridge' "$svc1" &&
	   grep -q 'OnUnitActiveSec=4h' "$timer1" &&
	   grep -q 'Unit=bridge-path-selfcheck.service' "$timer1"; then
		ok sandbox-install-files "rendered service path + timer fields installed under temp destdir"
	else
		bad sandbox-install-files "unit layout/render mismatch (see $tmp/install1.log)"
	fi
	if [ -f "$env1" ] && [ "$(stat -c '%a' "$env1")" = 600 ]; then
		ok sandbox-env-template "0600 env template created"
	else
		bad sandbox-env-template "env template missing or wrong mode"
	fi
	if grep -q 'daemon-reload' "$fake_log" &&
	   grep -q 'enable --now bridge-path-selfcheck.timer' "$fake_log"; then
		ok sandbox-install-systemctl "daemon-reload and enable --now timer invoked"
	else
		bad sandbox-install-systemctl "expected systemctl calls missing"
	fi

	PATH_SELFCHECK_FAKE_SYSTEMCTL_LOG="$fake_log" \
	SYSTEMCTL="$fakebin/systemctl" \
	SYSTEMD_ANALYZE="$SYSTEMD_ANALYZE" \
	"$REPO_ROOT/deploy/path-selfcheck-timer.sh" rollback \
		--scope system --destdir "$root1" --repo-root "$REPO_ROOT" \
		>"$tmp/rollback1.log" 2>&1
	if [ ! -e "$svc1" ] && [ ! -e "$timer1" ] && [ ! -e "$env1" ]; then
		ok sandbox-rollback-clean "units and unchanged env template removed"
	else
		bad sandbox-rollback-clean "residual files after rollback"
	fi
	if grep -q 'disable --now bridge-path-selfcheck.timer' "$fake_log" &&
	   grep -q 'stop bridge-path-selfcheck.service' "$fake_log"; then
		ok sandbox-rollback-systemctl "disable --now and stop invoked"
	else
		bad sandbox-rollback-systemctl "expected rollback systemctl calls missing"
	fi

	# Scenario 2: pre-existing unit + env preserved/restored.
	local root2="$tmp/root2"
	mkdir -p "$root2/etc/systemd/system" "$root2/etc/bridge"
	printf '[Unit]\nDescription=old service sentinel\n' >"$root2/etc/systemd/system/bridge-path-selfcheck.service"
	printf 'EXISTING_ENV=1\n' >"$root2/etc/bridge/path-selfcheck.env"
	chmod 0600 "$root2/etc/bridge/path-selfcheck.env"
	PATH_SELFCHECK_FAKE_SYSTEMCTL_LOG="$fake_log" \
	SYSTEMCTL="$fakebin/systemctl" \
	SYSTEMD_ANALYZE="$SYSTEMD_ANALYZE" \
	"$REPO_ROOT/deploy/path-selfcheck-timer.sh" install \
		--scope system --destdir "$root2" --repo-root "$REPO_ROOT" \
		>"$tmp/install2.log" 2>&1
	if grep -q "$REPO_ROOT/deploy/path-selfcheck.py" "$root2/etc/systemd/system/bridge-path-selfcheck.service" &&
	   grep -q '^EXISTING_ENV=1$' "$root2/etc/bridge/path-selfcheck.env"; then
		ok sandbox-preserve-existing "existing unit backed up; existing env not overwritten"
	else
		bad sandbox-preserve-existing "existing env not preserved or unit not replaced"
	fi
	PATH_SELFCHECK_FAKE_SYSTEMCTL_LOG="$fake_log" \
	SYSTEMCTL="$fakebin/systemctl" \
	SYSTEMD_ANALYZE="$SYSTEMD_ANALYZE" \
	"$REPO_ROOT/deploy/path-selfcheck-timer.sh" rollback \
		--scope system --destdir "$root2" --repo-root "$REPO_ROOT" \
		>"$tmp/rollback2.log" 2>&1
	if grep -q 'old service sentinel' "$root2/etc/systemd/system/bridge-path-selfcheck.service" &&
	   grep -q '^EXISTING_ENV=1$' "$root2/etc/bridge/path-selfcheck.env"; then
		ok sandbox-restore-existing "previous unit restored and existing env kept"
	else
		bad sandbox-restore-existing "previous unit/env not restored"
	fi
}

run_installed() {
	local svc="$INSTALLED_UNIT_DIR/bridge-path-selfcheck.service"
	local timer="$INSTALLED_UNIT_DIR/bridge-path-selfcheck.timer"
	if [ -f "$svc" ] && [ -f "$timer" ]; then
		ok installed-unit-files "service+timer present in $INSTALLED_UNIT_DIR"
	else
		bad installed-unit-files "missing unit files in $INSTALLED_UNIT_DIR"
	fi
	if [ -f "$svc" ] && [ -f "$timer" ] && command -v "$SYSTEMD_ANALYZE" >/dev/null 2>&1; then
		local out rc=0
		out=$("$SYSTEMD_ANALYZE" verify "$svc" "$timer" 2>&1) || rc=$?
		if [ "$rc" -eq 0 ] && [ -z "$out" ]; then
			ok installed-unit-verify "systemd-analyze verify installed units rc=0, no warnings"
		else
			bad installed-unit-verify "systemd-analyze verify rc=$rc: ${out//$'\n'/ }"
		fi
	else
		bad installed-unit-verify "cannot verify installed units"
	fi
	if [ -e "$INSTALLED_ENV_FILE" ]; then
		local mode
		mode=$(stat -c '%a' "$INSTALLED_ENV_FILE" 2>/dev/null || echo '?')
		if [ "$mode" = 600 ] || [ "$mode" = 640 ] || [ "$mode" = 400 ]; then
			ok installed-env "env file present with non-world-readable mode $mode"
		else
			bad installed-env "env file mode $mode is world-readable"
		fi
	else
		bad installed-env "env file missing: $INSTALLED_ENV_FILE"
	fi
	if command -v "$SYSTEMCTL" >/dev/null 2>&1; then
		local en act
		en=$("$SYSTEMCTL" is-enabled bridge-path-selfcheck.timer 2>&1 || true)
		act=$("$SYSTEMCTL" is-active bridge-path-selfcheck.timer 2>&1 || true)
		if [ "$en" = enabled ] && [ "$act" = active ]; then
			ok installed-timer-state "timer enabled=yes active=yes"
		else
			bad installed-timer-state "timer state enabled=$en active=$act"
		fi
	else
		bad installed-timer-state "$SYSTEMCTL not found"
	fi
}

run_live_probe() {
	local json rc=0
	json=$(mktemp "${TMPDIR:-/tmp}/path-selfcheck-probe.XXXXXX")
	python3 "$REPO_ROOT/deploy/path-selfcheck.py" --timeout "${PROBE_TIMEOUT:-20}" \
		>"$json" 2>/dev/null || rc=$?
	printf '{"accept":"live-probe","result":"INFO","detail":"raw sanitized probe output follows","probe_rc":%d}\n' "$rc"
	cat "$json"
	if [ "$rc" -eq 1 ]; then
		bad live-probe-verdict "probe path FAIL (rc=1)"
	elif [ "$rc" -eq 2 ]; then
		if [ "$EXPECT_PROBE_PASS" = 1 ]; then
			bad live-probe-verdict "expected PASS (rc=0), got UNKNOWN (rc=2)"
		else
			ok live-probe-verdict "probe rc=2 UNKNOWN (non-PASS observation; not path FAIL)"
		fi
	elif [ "$rc" -eq 0 ]; then
		ok live-probe-verdict "probe rc=0 PASS"
	else
		bad live-probe-verdict "unexpected probe rc=$rc"
	fi
	rm -f "$json"
}

case "$MODE" in
	sandbox) run_sandbox ;;
	installed) run_installed ;;
esac

if [ "$LIVE_PROBE" = 1 ]; then
	run_live_probe
fi

printf '{"accept_verdict":"%s","pass":%d,"fail":%d,"mode":"%s"}\n' \
	"$([[ $FAIL -eq 0 ]] && echo PASS || echo FAIL)" "$PASS" "$FAIL" "$MODE"
((FAIL == 0))
