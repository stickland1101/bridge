#!/usr/bin/env bash
# path-selfcheck-timer.sh - one-click install / rollback for the bridge G-path
# self-check systemd timer (deploy/systemd/bridge-path-selfcheck.{service,timer}).
#
# This script only wires the unit files and the optional environment file. It
# never issues credentials and never prints secret values. Production use:
#   sudo bash deploy/path-selfcheck-timer.sh install
#   sudo bash deploy/path-selfcheck-timer.sh status
#   sudo bash deploy/path-selfcheck-timer.sh rollback
#
# Non-systemd / user installs:
#   bash deploy/path-selfcheck-timer.sh install --scope user
#
# Dry run (no writes, no systemctl):
#   bash deploy/path-selfcheck-timer.sh install --dry-run
#
# Test/sandbox installs:
#   bash deploy/path-selfcheck-timer.sh install --destdir /tmp/root \
#       --repo-root /work/bridge
#   SYSTEMCTL=/path/to/fake-systemctl ...   # optional test hook
#
# Notes:
#   - The service template uses %h/bridge/deploy/path-selfcheck.py. At install
#     time this script renders that to the actual --repo-root (default: the
#     checkout containing this script) so a root system unit does not look in
#     /root/bridge by accident.
#   - An existing /etc/bridge/path-selfcheck.env is never overwritten. If it is
#     missing, a 0600 comment-only template is created. Rollback removes that
#     template only when it is still byte-identical to what install created.
#   - Existing unit files are backed up before replacement and restored by
#     rollback.
set -euo pipefail
umask 022

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
DEFAULT_REPO_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)

SERVICE_NAME=bridge-path-selfcheck.service
TIMER_NAME=bridge-path-selfcheck.timer

COMMAND=""
SCOPE=system
DESTDIR=${PATH_SELFCHECK_TIMER_DESTDIR:-}
REPO_ROOT=${PATH_SELFCHECK_REPO_ROOT:-$DEFAULT_REPO_ROOT}
UNIT_DIR=""
ENV_FILE=""
STATE_DIR=""
DRY_RUN=0

SYSTEMCTL=${SYSTEMCTL:-systemctl}
SYSTEMD_ANALYZE=${SYSTEMD_ANALYZE:-systemd-analyze}

usage() {
	cat <<'EOF'
Usage: deploy/path-selfcheck-timer.sh {install|rollback|status} [options]

Options:
  --scope system|user   systemd scope (default: system)
  --repo-root DIR       bridge checkout containing deploy/path-selfcheck.py
                        (default: parent directory of this script)
  --unit-dir DIR        logical unit directory
                        (default: /etc/systemd/system or ~/.config/systemd/user)
  --env-file FILE       logical environment file
                        (default: /etc/bridge/path-selfcheck.env)
  --state-dir DIR       logical install manifest/backup directory
                        (default: /var/lib/bridge/path-selfcheck-timer or
                         ~/.local/state/bridge/path-selfcheck-timer)
  --destdir DIR         prefix for test/sandbox filesystem operations
  --dry-run             print planned actions; do not write or call systemctl
  -h, --help            show this help

Environment overrides:
  SYSTEMCTL             systemctl command (default: systemctl)
  SYSTEMD_ANALYZE       systemd-analyze command (default: systemd-analyze)
EOF
}

die() { echo "path-selfcheck-timer: $*" >&2; exit 2; }
log() { echo "[path-selfcheck-timer] $*"; }

dest_path() {
	local p=$1
	if [ -n "$DESTDIR" ]; then
		printf '%s%s\n' "${DESTDIR%/}" "$p"
	else
		printf '%s\n' "$p"
	fi
}

parse_args() {
	while [ $# -gt 0 ]; do
		case "$1" in
			install|rollback|status)
				[ -z "$COMMAND" ] || die "multiple commands given"
				COMMAND=$1; shift ;;
			--scope)
				[ $# -ge 2 ] || die "--scope needs a value"
				SCOPE=$2; shift 2 ;;
			--scope=*) SCOPE=${1#--scope=}; shift ;;
			--repo-root)
				[ $# -ge 2 ] || die "--repo-root needs a value"
				REPO_ROOT=$2; shift 2 ;;
			--repo-root=*) REPO_ROOT=${1#--repo-root=}; shift ;;
			--unit-dir)
				[ $# -ge 2 ] || die "--unit-dir needs a value"
				UNIT_DIR=$2; shift 2 ;;
			--unit-dir=*) UNIT_DIR=${1#--unit-dir=}; shift ;;
			--env-file)
				[ $# -ge 2 ] || die "--env-file needs a value"
				ENV_FILE=$2; shift 2 ;;
			--env-file=*) ENV_FILE=${1#--env-file=}; shift ;;
			--state-dir)
				[ $# -ge 2 ] || die "--state-dir needs a value"
				STATE_DIR=$2; shift 2 ;;
			--state-dir=*) STATE_DIR=${1#--state-dir=}; shift ;;
			--destdir)
				[ $# -ge 2 ] || die "--destdir needs a value"
				DESTDIR=$2; shift 2 ;;
			--destdir=*) DESTDIR=${1#--destdir=}; shift ;;
			--dry-run) DRY_RUN=1; shift ;;
			-h|--help) usage; exit 0 ;;
			*) die "unknown argument: $1 (try --help)" ;;
		esac
	done
	[ -n "$COMMAND" ] || { usage >&2; exit 2; }
	case "$SCOPE" in
		system|user) ;;
		*) die "invalid --scope $SCOPE (want system or user)" ;;
	esac
	if [ -z "$UNIT_DIR" ]; then
		if [ "$SCOPE" = system ]; then
			UNIT_DIR=/etc/systemd/system
		else
			UNIT_DIR="$HOME/.config/systemd/user"
		fi
	fi
	[ -n "$ENV_FILE" ] || ENV_FILE=/etc/bridge/path-selfcheck.env
	if [ -z "$STATE_DIR" ]; then
		if [ "$SCOPE" = system ]; then
			STATE_DIR=/var/lib/bridge/path-selfcheck-timer
		else
			STATE_DIR="$HOME/.local/state/bridge/path-selfcheck-timer"
		fi
	fi

	UNIT_DIR=$(dest_path "$UNIT_DIR")
	ENV_FILE=$(dest_path "$ENV_FILE")
	STATE_DIR=$(dest_path "$STATE_DIR")

	if [ -n "$DESTDIR" ]; then
		mkdir -p "$DESTDIR"
		REPO_ROOT=$(cd "$REPO_ROOT" && pwd)
	else
		[ -d "$REPO_ROOT" ] || die "repo root not found: $REPO_ROOT"
		REPO_ROOT=$(cd "$REPO_ROOT" && pwd)
	fi
}

systemctl_cmd() {
	if [ "$SCOPE" = user ]; then
		"$SYSTEMCTL" --user "$@"
	else
		"$SYSTEMCTL" "$@"
	fi
}

require_runtime() {
	if [ "$COMMAND" = install ]; then
		[ -f "$REPO_ROOT/deploy/path-selfcheck.py" ] || \
			die "missing $REPO_ROOT/deploy/path-selfcheck.py"
		[ -f "$REPO_ROOT/deploy/systemd/$SERVICE_NAME" ] || \
			die "missing $REPO_ROOT/deploy/systemd/$SERVICE_NAME"
		[ -f "$REPO_ROOT/deploy/systemd/$TIMER_NAME" ] || \
			die "missing $REPO_ROOT/deploy/systemd/$TIMER_NAME"
		case "$REPO_ROOT" in
			*'
'*|*' '*|*%*) die "repo root must not contain whitespace, newline, or %" ;;
		esac
	fi
	if [ "$COMMAND" != status ] && [ "$SCOPE" = system ] && [ -z "$DESTDIR" ]; then
		[ "$(id -u)" = 0 ] || die "system scope install/rollback needs root (or use sudo / --scope user)"
	fi
}

render_service() {
	local src=$1 dst=$2
	python3 - "$src" "$dst" "$REPO_ROOT" <<'PY'
import sys
src, dst, root = sys.argv[1], sys.argv[2], sys.argv[3]
text = open(src, "r", encoding="utf-8").read()
if "%h/bridge/deploy/path-selfcheck.py" not in text:
    raise SystemExit("service template missing %h/bridge/deploy/path-selfcheck.py")
text = text.replace("%h/bridge/deploy/path-selfcheck.py",
                    root.rstrip("/") + "/deploy/path-selfcheck.py")
open(dst, "w", encoding="utf-8").write(text)
PY
}

verify_units() {
	local svc=$1 timer=$2
	if command -v "$SYSTEMD_ANALYZE" >/dev/null 2>&1; then
		"$SYSTEMD_ANALYZE" verify "$svc" "$timer"
		log "systemd-analyze verify OK"
	else
		log "WARN: $SYSTEMD_ANALYZE not found; skipped verify"
	fi
}

env_template() {
	cat <<'EOF'
# bridge G-path self-check timer environment (root-owned, chmod 0600).
# This template was created by deploy/path-selfcheck-timer.sh. It contains no
# secrets. Fill in the real values on the target host; never commit them.
#
# deploy/path-selfcheck.py requires the seven BRIDGE_CRED_* keys:
#   BRIDGE_CRED_URL, BRIDGE_CRED_TOKEN, BRIDGE_CRED_EXPIRES,
#   BRIDGE_CRED_MAX_EXPIRES, BRIDGE_CRED_ID, BRIDGE_CRED_LANE,
#   BRIDGE_CRED_LEASE
# and reads these optional paths/hooks if set:
#   GIT_CONFIG_GLOBAL=/path/to/trusted/.gitconfig
#   HOME=/path/to/home-with-.local-state-and-transcripts
#   BRIDGE_DISPATCH_LEDGER=/path/to/dispatches.jsonl
#   PATH_SELFCHECK_P0_NOTIFY_CMD=<lane_notify blocked bridge command>
#   PATH_SELFCHECK_LANE_NOTIFY_CMD=<lane_notify availability probe command>
#   PATH_SELFCHECK_TRANSCRIPT_ROOT=/path/to/acp-transcripts
#   PATH_SELFCHECK_TRANSCRIPT_STATE=/path/to/path-selfcheck-transcript.json
EOF
}

write_manifest() {
	local manifest=$1
	cat >"$manifest" <<EOF
VERSION=1
SCOPE=$SCOPE
UNIT_DIR=$UNIT_DIR
ENV_FILE=$ENV_FILE
STATE_DIR=$STATE_DIR
REPO_ROOT=$REPO_ROOT
PRE_SERVICE=$PRE_SERVICE
PRE_TIMER=$PRE_TIMER
CREATED_ENV=$CREATED_ENV
SERVICE_BACKUP=$SERVICE_BACKUP
TIMER_BACKUP=$TIMER_BACKUP
ENV_TEMPLATE_COPY=$ENV_TEMPLATE_COPY
BACKUP_DIR=$BACKUP_DIR
TIMESTAMP=$TIMESTAMP
EOF
}

read_manifest() {
	local manifest=$1
	VERSION=""; SCOPE="system"; UNIT_DIR=""; ENV_FILE=""; STATE_DIR=""
	REPO_ROOT=""; PRE_SERVICE=0; PRE_TIMER=0; CREATED_ENV=0
	SERVICE_BACKUP=""; TIMER_BACKUP=""; ENV_TEMPLATE_COPY=""
	BACKUP_DIR=""; TIMESTAMP=""
	local k v
	while IFS='=' read -r k v; do
		case "$k" in
			VERSION) VERSION=$v ;;
			SCOPE) SCOPE=$v ;;
			UNIT_DIR) UNIT_DIR=$v ;;
			ENV_FILE) ENV_FILE=$v ;;
			STATE_DIR) STATE_DIR=$v ;;
			REPO_ROOT) REPO_ROOT=$v ;;
			PRE_SERVICE) PRE_SERVICE=$v ;;
			PRE_TIMER) PRE_TIMER=$v ;;
			CREATED_ENV) CREATED_ENV=$v ;;
			SERVICE_BACKUP) SERVICE_BACKUP=$v ;;
			TIMER_BACKUP) TIMER_BACKUP=$v ;;
			ENV_TEMPLATE_COPY) ENV_TEMPLATE_COPY=$v ;;
			BACKUP_DIR) BACKUP_DIR=$v ;;
			TIMESTAMP) TIMESTAMP=$v ;;
		esac
	done <"$manifest"
}

cmd_install() {
	require_runtime
	local svc_src="$REPO_ROOT/deploy/systemd/$SERVICE_NAME"
	local timer_src="$REPO_ROOT/deploy/systemd/$TIMER_NAME"

	if [ "$DRY_RUN" = 1 ]; then
		log "DRY-RUN install (scope=$SCOPE repo_root=$REPO_ROOT)"
		log "would render ExecStart -> $REPO_ROOT/deploy/path-selfcheck.py"
		log "would install $UNIT_DIR/$SERVICE_NAME"
		log "would install $UNIT_DIR/$TIMER_NAME"
		log "would create/keep env $ENV_FILE (existing files preserved)"
		log "would run: systemctl${SCOPE:+$([ "$SCOPE" = user ] && echo ' --user')} daemon-reload"
		log "would run: systemctl${SCOPE:+$([ "$SCOPE" = user ] && echo ' --user')} enable --now $TIMER_NAME"
		return 0
	fi

	local tmp
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/path-selfcheck-timer.XXXXXX")
	trap 'rm -rf "$tmp"' RETURN
	local staged_svc="$tmp/$SERVICE_NAME" staged_timer="$tmp/$TIMER_NAME"
	render_service "$svc_src" "$staged_svc"
	install -m 0644 "$timer_src" "$staged_timer"
	verify_units "$staged_svc" "$staged_timer"

	local manifest="$STATE_DIR/install.manifest"
	if [ -f "$manifest" ]; then
		die "existing install manifest found at $manifest; run rollback first or remove it explicitly"
	fi

	TIMESTAMP=$(date -u +%Y%m%dT%H%M%SZ)-$$
	BACKUP_DIR="$STATE_DIR/backups/$TIMESTAMP"
	mkdir -p "$BACKUP_DIR" "$UNIT_DIR"
	local env_dir
	env_dir=$(dirname "$ENV_FILE")
	mkdir -p "$env_dir"

	PRE_SERVICE=0; PRE_TIMER=0; CREATED_ENV=0
	SERVICE_BACKUP=""; TIMER_BACKUP=""; ENV_TEMPLATE_COPY=""
	if [ -e "$UNIT_DIR/$SERVICE_NAME" ]; then
		PRE_SERVICE=1
		SERVICE_BACKUP="$BACKUP_DIR/$SERVICE_NAME"
		cp -a "$UNIT_DIR/$SERVICE_NAME" "$SERVICE_BACKUP"
	fi
	if [ -e "$UNIT_DIR/$TIMER_NAME" ]; then
		PRE_TIMER=1
		TIMER_BACKUP="$BACKUP_DIR/$TIMER_NAME"
		cp -a "$UNIT_DIR/$TIMER_NAME" "$TIMER_BACKUP"
	fi
	if [ ! -e "$ENV_FILE" ]; then
		CREATED_ENV=1
		ENV_TEMPLATE_COPY="$BACKUP_DIR/path-selfcheck.env.template"
		env_template >"$ENV_TEMPLATE_COPY"
	fi
	write_manifest "$manifest"

	install -m 0644 "$staged_svc" "$UNIT_DIR/$SERVICE_NAME"
	install -m 0644 "$staged_timer" "$UNIT_DIR/$TIMER_NAME"
	if [ "$CREATED_ENV" = 1 ]; then
		install -m 0600 "$ENV_TEMPLATE_COPY" "$ENV_FILE"
	fi

	if ! systemctl_cmd daemon-reload; then
		log "daemon-reload failed; restoring files"
		cmd_rollback_internal "$manifest" || true
		exit 1
	fi
	if ! systemctl_cmd enable --now "$TIMER_NAME"; then
		log "enable --now $TIMER_NAME failed; rolling back"
		cmd_rollback_internal "$manifest" || true
		exit 1
	fi
	if ! systemctl_cmd is-enabled --quiet "$TIMER_NAME" || \
	   ! systemctl_cmd is-active --quiet "$TIMER_NAME"; then
		log "timer did not verify enabled+active; rolling back"
		cmd_rollback_internal "$manifest" || true
		exit 1
	fi

	log "installed $SERVICE_NAME and $TIMER_NAME (scope=$SCOPE)"
	log "service ExecStart uses $REPO_ROOT/deploy/path-selfcheck.py"
	if [ "$CREATED_ENV" = 1 ]; then
		log "created env template $ENV_FILE (mode 0600); fill BRIDGE_CRED_* / notify hooks before relying on scheduled runs"
	else
		log "kept existing env file $ENV_FILE"
	fi
	log "manifest/backups: $STATE_DIR"
	log "check: systemctl${SCOPE:+$([ "$SCOPE" = user ] && echo ' --user')} list-timers --all $TIMER_NAME"
}

cmd_rollback_internal() {
	local manifest=$1
	read_manifest "$manifest"
	[ "$SCOPE" = user ] || SCOPE=${SCOPE:-system}
	systemctl_cmd disable --now "$TIMER_NAME" >/dev/null 2>&1 || true
	systemctl_cmd stop "$SERVICE_NAME" >/dev/null 2>&1 || true

	if [ "$PRE_SERVICE" = 1 ] && [ -n "$SERVICE_BACKUP" ] && [ -e "$SERVICE_BACKUP" ]; then
		install -d -m 0755 "$UNIT_DIR"
		cp -a "$SERVICE_BACKUP" "$UNIT_DIR/$SERVICE_NAME"
		log "restored previous $SERVICE_NAME"
	else
		rm -f "$UNIT_DIR/$SERVICE_NAME"
	fi
	if [ "$PRE_TIMER" = 1 ] && [ -n "$TIMER_BACKUP" ] && [ -e "$TIMER_BACKUP" ]; then
		install -d -m 0755 "$UNIT_DIR"
		cp -a "$TIMER_BACKUP" "$UNIT_DIR/$TIMER_NAME"
		log "restored previous $TIMER_NAME"
	else
		rm -f "$UNIT_DIR/$TIMER_NAME"
	fi
	rm -f "$UNIT_DIR/timers.target.wants/$TIMER_NAME"

	if [ "$CREATED_ENV" = 1 ] && [ -e "$ENV_FILE" ]; then
		if [ -n "$ENV_TEMPLATE_COPY" ] && [ -e "$ENV_TEMPLATE_COPY" ] && \
		   cmp -s "$ENV_FILE" "$ENV_TEMPLATE_COPY"; then
			rm -f "$ENV_FILE"
			log "removed unchanged env template $ENV_FILE"
		else
			log "kept modified env file $ENV_FILE (not removing user content)"
		fi
	fi
	systemctl_cmd daemon-reload || true
	rm -f "$manifest"
	log "rollback complete (backup preserved under ${BACKUP_DIR:-$STATE_DIR/backups})"
}

cmd_rollback() {
	require_runtime
	local manifest="$STATE_DIR/install.manifest"
	if [ "$DRY_RUN" = 1 ]; then
		log "DRY-RUN rollback (scope=$SCOPE state=$STATE_DIR)"
		log "would run: systemctl daemon-reload/disable --now $TIMER_NAME/stop $SERVICE_NAME"
		if [ -f "$manifest" ]; then
			log "would restore/remove units per $manifest"
		else
			log "no manifest found; would remove $UNIT_DIR/$SERVICE_NAME and $UNIT_DIR/$TIMER_NAME (env kept)"
		fi
		return 0
	fi
	if [ -f "$manifest" ]; then
		cmd_rollback_internal "$manifest"
		return 0
	fi
	log "WARN: no install manifest at $manifest; removing known timer unit files (env file left intact)"
	systemctl_cmd disable --now "$TIMER_NAME" >/dev/null 2>&1 || true
	systemctl_cmd stop "$SERVICE_NAME" >/dev/null 2>&1 || true
	rm -f "$UNIT_DIR/$SERVICE_NAME" "$UNIT_DIR/$TIMER_NAME" \
		"$UNIT_DIR/timers.target.wants/$TIMER_NAME"
	systemctl_cmd daemon-reload || true
	log "rollback complete"
}

cmd_status() {
	require_runtime
	local manifest="$STATE_DIR/install.manifest"
	if [ -f "$manifest" ]; then
		read_manifest "$manifest"
		log "manifest: $manifest (installed=$TIMESTAMP scope=$SCOPE repo_root=$REPO_ROOT)"
	else
		log "manifest: none at $manifest"
	fi
	local svc="$UNIT_DIR/$SERVICE_NAME" timer="$UNIT_DIR/$TIMER_NAME"
	for f in "$svc" "$timer"; do
		if [ -f "$f" ]; then
			log "unit present: $f"
		else
			log "unit missing: $f"
		fi
	done
	if [ -e "$ENV_FILE" ]; then
		log "env present: $ENV_FILE (mode $(stat -c '%a' "$ENV_FILE" 2>/dev/null || echo '?'))"
	else
		log "env absent: $ENV_FILE"
	fi
	log "systemctl is-enabled: $(systemctl_cmd is-enabled "$TIMER_NAME" 2>&1 || true)"
	log "systemctl is-active:  $(systemctl_cmd is-active "$TIMER_NAME" 2>&1 || true)"
}

parse_args "$@"
case "$COMMAND" in
	install) cmd_install ;;
	rollback) cmd_rollback ;;
	status) cmd_status ;;
esac
