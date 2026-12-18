#!/usr/bin/env bash
# path-selfcheck-g.sh - read-only G-path self-check probe skeleton (PLAN §4).
#
# Every 4h a light probe should answer one question: is the credential/dispatch
# path still intact, and if not, which hop failed? This script is the read-only
# skeleton; it does NOT install a timer and does NOT change production config.
#
# Checks (all read-only):
#   spawn-evidence       seven BRIDGE_CRED_* keys injected into this lane env
#                        (names and lengths only), token shape/expiry metadata,
#                        optional dispatch-ledger freshness
#   cred-issuance        capability shape/expiry + broker /healthz (no token
#                        is sent; no issue/renew/revoke endpoint is called)
#   insteadof-injection  git url.<broker>.insteadOf -> github rewrite present
#                        and pointing at the configured broker
#   repo-read            git ls-remote of ONE repo through the plain GitHub URL
#                        (proves insteadOf + helper + broker + upstream)
#   lease-supply         leases.json count; an empty/stale pool is a SUPPLY
#                        signal, never a credential error
#   model-path           optional model health URL; HTTP 503 is classified
#                        model_unavailable, not "path broken"
#
# Hard safety contract:
#   * never writes git config (read-only `git config --get-regexp` only)
#   * never clones/fetches/pushes; only `git ls-remote`
#   * never calls /v1/capability (issue), renew, revoke, lease bootstrap/end
#   * never reads or prints a credential value: env values are only measured
#   * output is JSONL with fixed-vocabulary details; no raw stderr
#
# Usage:
#   scripts/path-selfcheck-g.sh [--repo OWNER/NAME] [--ref REF]
#       [--timeout SECONDS] [--no-network] [--self-test]
#       [--sink jsonl|bridgedb] [--out FILE]
#
# --sink jsonl     emit JSONL to stdout (default; spool format for a DB writer)
# --sink bridgedb  reserved: unified-DB sink interface (not implemented in the
#                  skeleton; the interface design lives in the lane report)
#
# Exit: 0 ok/degraded, 1 path failure, 2 setup/usage error.

set -uo pipefail
export LC_ALL=C

PROBE_ID="path-selfcheck-g"
SCHEMA="path-selfcheck/v1"
REPO="${PATHCHECK_REPO:-stickland1101/bridge}"
REF="${PATHCHECK_REF:-refs/heads/main}"
TIMEOUT="${PATHCHECK_TIMEOUT:-45}"
NO_NETWORK=0
SELF_TEST=0
SINK="jsonl"
OUT=""

usage() {
	cat <<'EOF'
path-selfcheck-g.sh - read-only G-path self-check probe skeleton (PLAN §4)

Usage:
  scripts/path-selfcheck-g.sh [--repo OWNER/NAME] [--ref REF]
      [--timeout SECONDS] [--no-network] [--self-test]
      [--sink jsonl|bridgedb] [--out FILE]

Checks: spawn-evidence, cred-issuance, insteadof-injection, repo-read,
        lease-supply, model-path.

Defaults: repo=stickland1101/bridge ref=refs/heads/main timeout=45,
          sink=jsonl, read-only mode (no timer, no config changes).

--sink bridgedb is a reserved interface design only in this skeleton.
Exit: 0 ok/degraded, 1 path failure, 2 setup/usage error.
EOF
}

while (($#)); do
	case "$1" in
	--repo) REPO="${2:-}"; shift 2 ;;
	--repo=*) REPO="${1#*=}"; shift ;;
	--ref) REF="${2:-}"; shift 2 ;;
	--ref=*) REF="${1#*=}"; shift ;;
	--timeout) TIMEOUT="${2:-}"; shift 2 ;;
	--timeout=*) TIMEOUT="${1#*=}"; shift ;;
	--no-network) NO_NETWORK=1; shift ;;
	--self-test) SELF_TEST=1; shift ;;
	--sink) SINK="${2:-}"; shift 2 ;;
	--sink=*) SINK="${1#*=}"; shift ;;
	--out) OUT="${2:-}"; shift 2 ;;
	--out=*) OUT="${1#*=}"; shift ;;
	-h | --help) usage; exit 0 ;;
	*)
		echo "path-selfcheck-g: unknown argument: $1" >&2
		exit 2
		;;
	esac
done

REPO="${REPO%.git}"
if [[ ! "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
	echo "path-selfcheck-g: invalid --repo (want OWNER/NAME)" >&2
	exit 2
fi
if [[ ! "$REF" =~ ^[A-Za-z0-9._/-]+$ ]]; then
	echo "path-selfcheck-g: invalid --ref" >&2
	exit 2
fi
if [[ ! "$TIMEOUT" =~ ^[0-9]+$ ]] || ((TIMEOUT < 1 || TIMEOUT > 600)); then
	echo "path-selfcheck-g: invalid --timeout (1..600)" >&2
	exit 2
fi
case "$SINK" in
jsonl) ;;
bridgedb)
	echo "path-selfcheck-g: sink bridgedb is an interface design only in this skeleton; use --sink jsonl" >&2
	exit 2
	;;
*)
	echo "path-selfcheck-g: unknown --sink $SINK" >&2
	exit 2
	;;
esac
if [[ -n "$OUT" ]]; then
	exec >"$OUT" || exit 2
fi

HOST=$(hostname 2>/dev/null | tr -d '\n' | tr -c 'A-Za-z0-9._-' '_' | cut -c1-64)
[[ -n "$HOST" ]] || HOST=unknown
RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-${HOST}-$$"
START_MS=$(date +%s%3N)
TMP=$(mktemp -d "${TMPDIR:-/tmp}/pathcheck-g.XXXXXX") || exit 2
trap 'rm -rf "$TMP"' EXIT

N_OK=0
N_WARN=0
N_FAIL=0
N_SKIP=0
REWRITE_STATE=unknown

# safe strips quotes/control characters and bounds the field. Callers only pass
# fixed vocabulary, validated hosts/refs, or numbers - never credential values.
safe() {
	printf '%s' "$1" | tr -d '[:cntrl:]' | tr -d '"\\' | cut -c1-240
}

# emit <check> <status> <class> <detail> [rc] [extra-json]
emit() {
	local check=$1 status=$2 class=$3 detail=$4 rc=${5:-} extra=${6:-}
	local rcfield=""
	case "$status" in
	ok) N_OK=$((N_OK + 1)) ;;
	warn) N_WARN=$((N_WARN + 1)) ;;
	fail) N_FAIL=$((N_FAIL + 1)) ;;
	skip) N_SKIP=$((N_SKIP + 1)) ;;
	esac
	[[ -n "$rc" ]] && rcfield=",\"rc\":$rc"
	printf '{"schema":"%s","run_id":"%s","probe":"%s","host":"%s","ts_ms":%s,"check":"%s","status":"%s","class":"%s","detail":"%s"%s%s}\n' \
		"$SCHEMA" "$RUN_ID" "$PROBE_ID" "$HOST" "$(date +%s%3N)" \
		"$check" "$status" "$class" "$(safe "$detail")" "$rcfield" "$extra"
}

cred_host() {
	if [[ -n "${BRIDGE_CRED_URL:-}" ]]; then
		printf '%s' "$BRIDGE_CRED_URL" | sed -E 's#^[A-Za-z]+://([^/]+).*#\1#' | tr -c 'A-Za-z0-9._:-' '_'
	fi
}

# ---- pure classifiers (also exercised by --self-test) ----------------------

class_model_http() {
	case "$1" in
	2??) echo "ok:" ;;
	503) echo "warn:model_unavailable" ;;
	*) echo "warn:model_unhealthy" ;;
	esac
}

class_lease_count() {
	if [[ "$1" =~ ^[0-9]+$ ]] && (($1 > 0)); then
		echo "ok:"
	else
		echo "warn:lease_supply_empty"
	fi
}

class_broker_http() {
	local code=$1 rc=$2
	if [[ "$code" == "200" && "$rc" == "0" ]]; then
		echo "ok:"
	else
		echo "fail:broker_unreachable"
	fi
}

class_rewrite_count() {
	local github=$1 hostmatch=$2
	if ((github == 0)); then
		echo "fail:rewrite_missing"
	elif ((hostmatch == 0)); then
		echo "fail:rewrite_host_mismatch"
	else
		echo "ok:"
	fi
}

class_git_err() {
	case "$1" in
	*"could not read Username"* | *"Authentication failed"* | *"Invalid username or token"* | *"terminal prompts disabled"*)
		echo "auth_denied"
		;;
	*"not found"* | *"404"* | *"does not appear to be a git repository"*)
		echo "repo_not_found"
		;;
	*"Could not resolve host"* | *"Connection refused"* | *"Connection timed out"* | *"Failed to connect"*)
		echo "network_unreachable"
		;;
	*) echo "git_error" ;;
	esac
}

class_git_rc() {
	local rc=$1 err=$2
	if ((rc == 0)); then
		echo "ok:"
	elif ((rc == 124)); then
		echo "fail:repo_timeout"
	else
		echo "fail:repo_unreadable:$(class_git_err "$err")"
	fi
}

# ---- self-test: hermetic classification fixtures ---------------------------

run_self_test() {
	local failed=0 cases=0
	st() {
		local name=$1 want=$2 got=$3
		cases=$((cases + 1))
		if [[ "$got" == "$want" ]]; then
			printf '{"schema":"%s","selftest":"%s","result":"PASS","got":"%s"}\n' "$SCHEMA" "$name" "$got"
		else
			failed=$((failed + 1))
			printf '{"schema":"%s","selftest":"%s","result":"FAIL","want":"%s","got":"%s"}\n' "$SCHEMA" "$name" "$want" "$got"
		fi
	}
	st model-503 "warn:model_unavailable" "$(class_model_http 503)"
	st model-500 "warn:model_unhealthy" "$(class_model_http 500)"
	st model-200 "ok:" "$(class_model_http 200)"
	st lease-zero "warn:lease_supply_empty" "$(class_lease_count 0)"
	st lease-one "ok:" "$(class_lease_count 1)"
	st broker-down "fail:broker_unreachable" "$(class_broker_http 000 7)"
	st broker-503 "fail:broker_unreachable" "$(class_broker_http 503 0)"
	st broker-200 "ok:" "$(class_broker_http 200 0)"
	st rewrite-none "fail:rewrite_missing" "$(class_rewrite_count 0 0)"
	st rewrite-host "fail:rewrite_host_mismatch" "$(class_rewrite_count 1 0)"
	st rewrite-ok "ok:" "$(class_rewrite_count 1 1)"
	st git-ok "ok:" "$(class_git_rc 0 "")"
	st git-timeout "fail:repo_timeout" "$(class_git_rc 124 "")"
	st git-auth "fail:repo_unreadable:auth_denied" \
		"$(class_git_rc 128 "fatal: could not read Username for 'https://github.com': terminal prompts disabled")"
	st git-net "fail:repo_unreadable:network_unreachable" \
		"$(class_git_rc 128 "fatal: unable to access 'https://github.com/x/y': Could not resolve host: github.com")"
	if ((failed == 0)); then
		printf '{"schema":"%s","selftest_verdict":"PASS","cases":%d,"failed":0}\n' "$SCHEMA" "$cases"
		return 0
	fi
	printf '{"schema":"%s","selftest_verdict":"FAIL","cases":%d,"failed":%d}\n' "$SCHEMA" "$cases" "$failed"
	return 1
}

if ((SELF_TEST)); then
	run_self_test
	exit $?
fi

# ---- check: spawn evidence -------------------------------------------------

check_spawn_evidence() {
	local keys=(BRIDGE_CRED_URL BRIDGE_CRED_TOKEN BRIDGE_CRED_EXPIRES
		BRIDGE_CRED_MAX_EXPIRES BRIDGE_CRED_ID BRIDGE_CRED_LANE BRIDGE_CRED_LEASE)
	local k v present=0 missing=0
	local -a missing_names=()
	for k in "${keys[@]}"; do
		v="${!k:-}"
		if [[ -n "$v" ]]; then
			present=$((present + 1))
		else
			missing=$((missing + 1))
			missing_names+=("$k")
		fi
	done
	if ((missing > 0)); then
		emit spawn-evidence fail cred_missing \
			"seven-key contract ${present}/7; missing names: ${missing_names[*]}" "" \
			",\"keys_present\":$present,\"keys_missing\":$missing"
		return
	fi

	local tok_len=${#BRIDGE_CRED_TOKEN}
	if [[ "$BRIDGE_CRED_TOKEN" != cbt_* ]] || ((tok_len < 16)); then
		emit spawn-evidence fail cred_shape "token is not a cbt_ capability (len=$tok_len)" "" \
			",\"token_len\":$tok_len"
		return
	fi

	local exp now rem
	exp=$(date -u -d "$BRIDGE_CRED_EXPIRES" +%s 2>/dev/null)
	now=$(date +%s)
	if [[ -z "$exp" ]]; then
		emit spawn-evidence fail cred_expiry_unparseable "BRIDGE_CRED_EXPIRES is not RFC3339"
		return
	fi
	rem=$((exp - now))
	if ((rem <= 0)); then
		emit spawn-evidence fail cred_expired "capability already expired (remaining_s=$rem)" "" \
			",\"remaining_s\":$rem"
		return
	fi

	# Optional dispatch-ledger freshness. On an executor HOME this file may not
	# exist; absence is a skip, not a failure of the credential path.
	local ledger="${HOME:-}/.local/state/bridge/dispatches.jsonl" age_s=-1
	if [[ -r "$ledger" ]]; then
		local latest
		latest=$(jq -r 'select(.ts_ms != null) | .ts_ms' "$ledger" 2>/dev/null | sort -n | tail -1)
		if [[ "$latest" =~ ^[0-9]+$ ]]; then
			age_s=$((now - latest / 1000))
			if ((age_s > 6 * 3600)); then
				emit spawn-evidence warn dispatch_ledger_stale \
					"seven-key env present; latest dispatch is older than 6h (age_s=$age_s)" "" \
					",\"keys_present\":7,\"token_len\":$tok_len,\"remaining_s\":$rem,\"dispatch_age_s\":$age_s"
				return
			fi
		fi
	fi
	emit spawn-evidence ok "" \
		"seven-key env present; token shape ok; remaining_s=$rem; dispatch_age_s=$age_s" "" \
		",\"keys_present\":7,\"token_len\":$tok_len,\"remaining_s\":$rem,\"dispatch_age_s\":$age_s"
}

# ---- check: cred issuance (read-only) --------------------------------------

check_cred_issuance() {
	local tok_len=${#BRIDGE_CRED_TOKEN}
	local host
	host=$(cred_host)
	if [[ -z "${BRIDGE_CRED_URL:-}" || -z "$host" ]]; then
		emit cred-issuance fail cred_url_missing "BRIDGE_CRED_URL is absent or unparsable"
		return
	fi
	local url="${BRIDGE_CRED_URL%/}/healthz" code rc
	code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 "$url" 2>"$TMP/curl.err")
	rc=$?
	local cls
	cls=$(class_broker_http "$code" "$rc")
	case "$cls" in
	ok:)
		emit cred-issuance ok "" "broker healthz HTTP 200 on $host; capability shape ok (len=$tok_len); no token sent" "$rc" \
			",\"http_status\":$code,\"token_len\":$tok_len,\"broker_host\":\"$host\""
		;;
	*)
		emit cred-issuance fail broker_unreachable \
			"broker healthz failed (http=$code curl_rc=$rc) on $host" "$rc" \
			",\"http_status\":$code,\"broker_host\":\"$host\""
		;;
	esac
}

# ---- check: insteadOf injection --------------------------------------------

check_insteadof() {
	local cred_base="${BRIDGE_CRED_URL%/}"
	local expected="$cred_base/v1/git/git/github/"
	local github=0 hostmatch=0 lines line origin rest key val prefix
	lines=$(git config --show-origin --get-regexp '^url\..*\.insteadof$' 2>/dev/null) || lines=""
	while IFS= read -r line; do
		[[ -n "$line" ]] || continue
		line=${line//$'\t'/ }
		origin=${line%% *}
		rest=${line#* }
		key=${rest%% *}
		val=${rest#* }
		[[ "$key" == url.*.insteadof ]] || continue
		prefix=${key#url.}
		prefix=${prefix%.insteadof}
		case "$val" in
		https://github.com/ | git@github.com:) github=$((github + 1)) ;;
		esac
		if [[ -n "$cred_base" && "${prefix%/}/" == "$expected" ]]; then
			hostmatch=$((hostmatch + 1))
		fi
	done <<<"$lines"

	local cls
	cls=$(class_rewrite_count "$github" "$hostmatch")
	case "$cls" in
	ok:)
		REWRITE_STATE=ok
		emit insteadof-injection ok "" \
			"github rewrites=$github; broker-host rewrites=$hostmatch" 0 \
			",\"github_rewrites\":$github,\"host_rewrites\":$hostmatch"
		;;
	fail:rewrite_missing)
		REWRITE_STATE=missing
		emit insteadof-injection fail rewrite_missing \
			"no url.<broker>.insteadOf for https://github.com/ (github=$github)" 0 \
			",\"github_rewrites\":$github,\"host_rewrites\":$hostmatch"
		;;
	*)
		REWRITE_STATE=mismatch
		emit insteadof-injection fail rewrite_host_mismatch \
			"github rewrite exists but does not target the configured broker host (github=$github host=$hostmatch)" 0 \
			",\"github_rewrites\":$github,\"host_rewrites\":$hostmatch"
		;;
	esac
}

# ---- check: one-repo read path ---------------------------------------------

check_repo_read() {
	if ((NO_NETWORK)); then
		emit repo-read skip network_disabled "network checks disabled by --no-network"
		return
	fi
	if [[ "$REWRITE_STATE" != ok ]]; then
		emit repo-read fail rewrite_missing "plain GitHub URL cannot authenticate without insteadOf" ""
		return
	fi
	local errfile="$TMP/lsremote.err" out rc sha ref
	out=$(GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=/bin/false \
		timeout "$TIMEOUT" git ls-remote "https://github.com/${REPO}.git" "$REF" 2>"$errfile")
	rc=$?
	local err
	err=$(tr '\n' ' ' <"$errfile" 2>/dev/null | cut -c1-1000)
	local cls
	cls=$(class_git_rc "$rc" "$err")
	if [[ "$cls" == "ok:" ]]; then
		read -r sha ref <<<"$out"
		if [[ ! "$sha" =~ ^[0-9a-f]{40}$ ]]; then
			emit repo-read fail repo_ref_missing "ls-remote rc=0 but $REF not found" "$rc" \
				",\"repo\":\"$REPO\",\"ref\":\"$REF\""
			return
		fi
		emit repo-read ok "" "ls-remote $REPO $REF -> ${sha:0:12}" "$rc" \
			",\"repo\":\"$REPO\",\"ref\":\"$ref\",\"sha12\":\"${sha:0:12}\""
		return
	fi
	local reason=${cls#fail:}
	emit repo-read fail "${reason%%:*}" \
		"ls-remote $REPO $REF failed (${reason}, rc=$rc)" "$rc" \
		",\"repo\":\"$REPO\",\"ref\":\"$REF\""
}

# ---- check: lease supply ---------------------------------------------------

check_lease_supply() {
	local leases="${BRIDGE_LEASES:-${HOME:-}/.local/state/bridge/leases.json}"
	if [[ ! -r "$leases" ]]; then
		emit lease-supply warn lease_supply_empty "leases file absent (supply signal, not a credential error)"
		return
	fi
	if ! command -v jq >/dev/null 2>&1; then
		emit lease-supply skip probe_dependency_missing "jq not available; cannot count leases"
		return
	fi
	local total pids pid alive=0
	total=$(jq -r '(.leases // {}) | length' "$leases" 2>/dev/null)
	if [[ ! "$total" =~ ^[0-9]+$ ]]; then
		emit lease-supply skip probe_dependency_missing "leases file unreadable or wrong shape"
		return
	fi
	pids=$(jq -r '(.leases // {})[] | .pid // empty' "$leases" 2>/dev/null)
	for pid in $pids; do
		if [[ "$pid" =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null; then
			alive=$((alive + 1))
		fi
	done
	local cls
	cls=$(class_lease_count "$total")
	if [[ "$cls" == "ok:" ]]; then
		emit lease-supply ok "" "leases=$total alive=$alive" 0 \
			",\"leases\":$total,\"alive\":$alive"
	elif ((alive == 0)); then
		emit lease-supply warn lease_supply_empty \
			"lease pool empty or all holders dead (supply, not cred) leases=$total alive=0" 0 \
			",\"leases\":$total,\"alive\":$alive"
	else
		emit lease-supply warn lease_supply_stale \
			"no live lease holder (supply, not cred) leases=$total alive=0" 0 \
			",\"leases\":$total,\"alive\":$alive"
	fi
}

# ---- check: optional model path -------------------------------------------

check_model_path() {
	local url="${PATHCHECK_MODEL_HEALTH_URL:-}"
	if [[ -z "$url" ]]; then
		emit model-path skip model_endpoint_not_configured "set PATHCHECK_MODEL_HEALTH_URL to probe a model endpoint"
		return
	fi
	local code rc cls
	code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 "$url" 2>"$TMP/model.err")
	rc=$?
	cls=$(class_model_http "$code")
	case "$cls" in
	ok:)
		emit model-path ok "" "model health HTTP $code (not part of the git/cred path)" "$rc" \
			",\"http_status\":$code"
		;;
	warn:model_unavailable)
		emit model-path warn model_unavailable \
			"model endpoint HTTP 503: model unavailable, NOT a broken credential/dispatch path" "$rc" \
			",\"http_status\":$code"
		;;
	*)
		emit model-path warn model_unhealthy "model health HTTP $code (path classification unaffected)" "$rc" \
			",\"http_status\":$code"
		;;
	esac
}

check_spawn_evidence
check_cred_issuance
check_insteadof
check_repo_read
check_lease_supply
check_model_path

END_MS=$(date +%s%3N)
DUR=$((END_MS - START_MS))
VERDICT=ok
((N_WARN > 0)) && VERDICT=degraded
((N_FAIL > 0)) && VERDICT=fail
printf '{"schema":"%s","run_id":"%s","probe":"%s","host":"%s","ts_ms":%s,"check":"verdict","status":"%s","counts":{"ok":%d,"warn":%d,"fail":%d,"skip":%d},"duration_ms":%d}\n' \
	"$SCHEMA" "$RUN_ID" "$PROBE_ID" "$HOST" "$END_MS" "$VERDICT" \
	"$N_OK" "$N_WARN" "$N_FAIL" "$N_SKIP" "$DUR"

((N_FAIL == 0))
