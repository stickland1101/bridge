#!/usr/bin/env bash
# CRED-MAX-RECHECK-PREP fail-first acceptance (2026-12-23).
#
# Read-only preconditions for re-signing a lane capability at/near
# BRIDGE_CRED_MAX_EXPIRES. This script NEVER renews, revokes, issues or writes a
# credential, NEVER changes broker/git/production config, and NEVER prints a
# token, key or URL path. It only reads lane.env (key names, lengths, timestamps,
# scheme+host) and the already-installed git/credential configuration.
#
# Modes:
#   --mode preflight (default)  check the real (or --env-file) lane env.
#   --mode self-test            synthetic fixtures: every bad fixture MUST fail
#                               (fail-first), the good fixture MUST pass.
#
# Exit status: 0 = no FAIL (WARN allowed), 1 = at least one FAIL, 2 = usage/setup.
#
# Usage:
#   scripts/acceptance-cred-max-recheck-prep-20261223.sh \
#     [--env-file PATH] [--resign-lead SECONDS] [--no-broker] [--no-process-env] \
#     [--quiet]
#   scripts/acceptance-cred-max-recheck-prep-20261223.sh --mode self-test
#
# No new environment variable is introduced. The default env file is the
# documented lane path: $HOME/.local/state/bridge/cred-broker/lane.env.
set -uo pipefail

mode=preflight
env_file=${BRIDGE_CRED_LEASE_ENV_FILE:-${HOME:-/root}/.local/state/bridge/cred-broker/lane.env}
resign_lead=7200
check_broker=1
check_process_env=1
quiet=0

usage() { sed -n '2,30p' "$0"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --env-file) [ $# -ge 2 ] || { echo "missing value for --env-file" >&2; exit 2; }; env_file=$2; shift 2 ;;
    --mode) [ $# -ge 2 ] || { echo "missing value for --mode" >&2; exit 2; }; mode=$2; shift 2 ;;
    --resign-lead) [ $# -ge 2 ] || { echo "missing value for --resign-lead" >&2; exit 2; }; resign_lead=$2; shift 2 ;;
    --no-broker) check_broker=0; shift ;;
    --no-process-env) check_process_env=0; shift ;;
    --quiet) quiet=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

case "$mode" in preflight|self-test) ;; *) echo "unknown mode: $mode" >&2; exit 2 ;; esac
case "$resign_lead" in ''|*[!0-9]*) echo "--resign-lead must be a non-negative integer" >&2; exit 2 ;; esac

REQUIRED=(BRIDGE_CRED_URL BRIDGE_CRED_TOKEN BRIDGE_CRED_EXPIRES BRIDGE_CRED_MAX_EXPIRES \
          BRIDGE_CRED_ID BRIDGE_CRED_LANE BRIDGE_CRED_LEASE)

out=
passes=0
fails=0
warns=0

record() { # STATUS NAME DETAIL
  local st=$1 name=$2; shift 2
  case "$st" in
    PASS) passes=$((passes+1)) ;;
    FAIL) fails=$((fails+1)) ;;
    WARN) warns=$((warns+1)) ;;
  esac
  out+=$(printf '%-4s %-20s %s\n' "$st" "$name" "$*")$'\n'
}

parse_ts() { date -u -d "$1" +%s 2>/dev/null; }

# Declare associative arrays only where bash supports them (bash >= 4).
declare -A ENV=()
declare -A DUP=()

read_env_file() { # PATH
  local path=$1 line k v cr
  cr=$'\r'
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$cr}
    case "$line" in ''|'#'*) continue ;; esac
    case "$line" in
      *=*) ;;
      *) record WARN env-syntax "ignored non key=value line"; continue ;;
    esac
    k=${line%%=*}
    v=${line#*=}
    case "$k" in
      [A-Za-z_][A-Za-z0-9_]*) ;;
      *) record WARN env-syntax "ignored invalid key shape"; continue ;;
    esac
    if [ -n "${ENV[$k]+x}" ]; then DUP[$k]=1; fi
    ENV[$k]=$v
  done < "$path"
}

preflight() {
  local token_value= url_value= max_value= exp_value=
  local k missing=0 empty=0 n=0 extra=0
  local now max_epoch exp_epoch remaining max_remaining
  local scheme= host= helper= rewrite_ok=0

  if [ ! -e "$env_file" ]; then
    record FAIL env-file "missing: $env_file"
    return
  fi
  if [ ! -f "$env_file" ] || [ ! -r "$env_file" ]; then
    record FAIL env-file "not a readable regular file: $env_file"
    return
  fi

  local perms
  perms=$(stat -c '%a' "$env_file" 2>/dev/null || echo '?')
  case "$perms" in
    [0-7]00) record PASS env-perm "mode=$perms (no group/other bits)" ;;
    '?') record WARN env-perm "cannot stat mode" ;;
    *) record FAIL env-perm "mode=$perms exposes group/other bits (want 600)" ;;
  esac
  record PASS env-file "readable regular file: $env_file"

  read_env_file "$env_file"

  for k in "${!ENV[@]}"; do
    case "$k" in BRIDGE_CRED_*) n=$((n+1)) ;; *) extra=$((extra+1)) ;; esac
  done
  if [ "$n" -eq 7 ]; then
    record PASS env-key-count "7 BRIDGE_CRED_* keys"
  else
    record FAIL env-key-count "got $n BRIDGE_CRED_* keys (want 7)"
  fi
  [ "$extra" -eq 0 ] || record WARN env-extra-keys "$extra non-BRIDGE_CRED key(s) present"

  if [ "${#DUP[@]}" -eq 0 ]; then
    record PASS env-duplicates "no duplicate keys"
  else
    record FAIL env-duplicates "duplicate key(s): ${!DUP[*]}"
  fi

  for k in "${REQUIRED[@]}"; do
    if [ -z "${ENV[$k]+x}" ]; then
      missing=$((missing+1))
    elif [ -z "${ENV[$k]}" ]; then
      empty=$((empty+1)); record FAIL env-value "$k is empty"
    fi
  done
  [ "$missing" -eq 0 ] || record FAIL env-required "missing key(s) count=$missing"
  [ "$missing" -ne 0 ] || [ "$empty" -ne 0 ] || record PASS env-required "all 7 required keys non-empty"

  token_value=${ENV[BRIDGE_CRED_TOKEN]:-}
  if [ -n "$token_value" ]; then
    if [[ "$token_value" == cbt_* ]] && [ "${#token_value}" -ge 16 ] && [[ "$token_value" != *[[:space:]]* ]]; then
      record PASS token-shape "cbt_ prefix, len=${#token_value}, no whitespace"
    else
      record FAIL token-shape "bad shape (len=${#token_value}); value not printed"
    fi
  fi

  url_value=${ENV[BRIDGE_CRED_URL]:-}
  if [[ "$url_value" =~ ^(https?)://([^/]+) ]]; then
    scheme=${BASH_REMATCH[1]}
    host=${BASH_REMATCH[2]}
    case "$host" in
      code.stickland.top|127.0.0.1|localhost|127.0.0.1:*|localhost:*)
        record PASS broker-url "scheme=$scheme host=$host (path not printed)" ;;
      *) record FAIL broker-url "unexpected host=$host (path not printed)" ;;
    esac
  elif [ -n "$url_value" ]; then
    record FAIL broker-url "not an http(s) URL (value not printed)"
  fi

  exp_value=${ENV[BRIDGE_CRED_EXPIRES]:-}
  max_value=${ENV[BRIDGE_CRED_MAX_EXPIRES]:-}
  now=$(date -u +%s)
  exp_epoch=$(parse_ts "$exp_value")
  max_epoch=$(parse_ts "$max_value")
  if [ -z "$exp_epoch" ]; then
    record FAIL expires-parse "BRIDGE_CRED_EXPIRES is not RFC3339/UTC"
  elif [ -z "$max_epoch" ]; then
    record FAIL max-expires-parse "BRIDGE_CRED_MAX_EXPIRES is not RFC3339/UTC"
  else
    record PASS expiry-parse "expires=$exp_value max=$max_value"
    if [ "$exp_epoch" -gt "$max_epoch" ]; then
      record FAIL expiry-order "EXPIRES is after MAX_EXPIRES"
    else
      record PASS expiry-order "EXPIRES <= MAX_EXPIRES"
    fi
    max_remaining=$((max_epoch-now))
    remaining=$((exp_epoch-now))
    if [ "$max_epoch" -le "$now" ]; then
      record FAIL max-expiry-future "MAX elapsed ${max_remaining#-}s ago; renew cannot pass MAX, bootstrap required"
    elif [ "$max_remaining" -le "$resign_lead" ]; then
      record WARN resign-window "MAX remaining ${max_remaining}s <= lead ${resign_lead}s: re-sign due"
    else
      record PASS resign-window "MAX remaining ${max_remaining}s > lead ${resign_lead}s"
    fi
    if [ "$exp_epoch" -le "$now" ]; then
      record WARN capability-expiry "EXPIRES elapsed ${remaining#-}s ago: re-sign (renew/bootstrap) required"
    else
      record PASS capability-expiry "EXPIRES remaining ${remaining}s"
    fi
  fi

  if [ "$check_process_env" -eq 1 ]; then
    local seen=0 mism=0 later=0
    for k in "${REQUIRED[@]}"; do
      if [ -n "${!k+x}" ]; then
        seen=$((seen+1))
        if [ "$k" = BRIDGE_CRED_EXPIRES ]; then
          local pe pf
          pe=$(parse_ts "${!k}"); pf=$(parse_ts "${ENV[$k]:-}")
          if [ -n "$pe" ] && [ -n "$pf" ] && [ "$pe" -ge "$pf" ]; then later=$((later+1)); else mism=$((mism+1)); fi
        elif [ "${!k}" != "${ENV[$k]:-}" ]; then
          mism=$((mism+1))
        fi
      fi
    done
    if [ "$seen" -eq 0 ]; then
      record WARN process-env "no BRIDGE_CRED_* in process env; file is the only source"
    elif [ "$mism" -eq 0 ]; then
      record PASS process-env "process env agrees with file (EXPIRES newer-or-equal=$later)"
    else
      record FAIL process-env "$mism key(s) differ from lane.env (values not printed)"
    fi
  fi

  helper=$(git config --global --get-all credential.helper 2>/dev/null | tail -1)
  case "$helper" in
    *cred-git-helper*) record PASS git-credential-helper "credential.helper points at capability helper" ;;
    ''|store|'!f()'*) record FAIL git-credential-helper "credential.helper is not the capability helper" ;;
    *) record WARN git-credential-helper "credential.helper does not name cred-git-helper" ;;
  esac
  if git config --get-regexp '^url\..*\.insteadof$' 2>/dev/null | grep -q 'https://github.com/'; then
    rewrite_ok=1
  fi
  if [ "$rewrite_ok" -eq 1 ]; then
    record PASS git-insteadof "GitHub https rewrite present (broker host only)"
  else
    record FAIL git-insteadof "no https://github.com/ insteadOf rewrite"
  fi

  if [ -e "$(dirname "$env_file")/lease.token" ]; then
    record PASS lease-token-file "companion lease.token exists (mode $(stat -c '%a' "$(dirname "$env_file")/lease.token" 2>/dev/null || echo '?'))"
  else
    record WARN lease-token-file "no lease.token beside lane.env; seven-key path can still work, cred-lease renew path may need it"
  fi

  if [ "$check_broker" -eq 1 ] && [ -n "$host" ]; then
    local code
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 8 "$scheme://$host/v1/cred/healthz" 2>/dev/null || true)
    case "$code" in
      200) record PASS broker-health "GET $scheme://$host/v1/cred/healthz HTTP 200" ;;
      404) record WARN broker-health "healthz HTTP 404 at /v1/cred/healthz (path shape?)" ;;
      ''|000) record WARN broker-health "healthz unreachable (network/timeout)" ;;
      *) record WARN broker-health "healthz HTTP $code" ;;
    esac
  fi

  # Last check: the token MUST NOT appear anywhere in what we are about to print.
  if [ -n "$token_value" ] && [[ "$out" == *"$token_value"* ]]; then
    record FAIL redaction "token value would appear in output; refusing to print details"
    out=${out//$token_value/<redacted>}
  else
    record PASS redaction "no token value in output"
  fi
}

selftest_tmp=
self_test() {
  local tmp rc bad=0 total=0
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/credmax-selftest.XXXXXX") || exit 2
  selftest_tmp=$tmp
  trap 'rm -rf "$selftest_tmp"' EXIT

  write_fixture() { # PATH TOKEN EXPIRES MAX
    local p=$1 tok=$2 exp=$3 mx=$4
    umask 077
    cat > "$p" <<EOF
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
BRIDGE_CRED_TOKEN=$tok
BRIDGE_CRED_EXPIRES=$exp
BRIDGE_CRED_MAX_EXPIRES=$mx
BRIDGE_CRED_ID=fixture-id
BRIDGE_CRED_LANE=fixture-lane
BRIDGE_CRED_LEASE=fixture-lease
EOF
    chmod 600 "$p"
  }

  local now exp mx
  now=$(date -u +%s)
  exp=$(date -u -d "@$((now+3600))" +%Y-%m-%dT%H:%M:%SZ)
  mx=$(date -u -d "@$((now+7200))" +%Y-%m-%dT%H:%M:%SZ)

  run_case() { # NAME EXPECT_RC PATH
    local name=$1 want=$2 p=$3 got
    total=$((total+1))
    "$0" --env-file "$p" --mode preflight --no-broker --no-process-env --quiet >/dev/null 2>&1
    got=$?
    if { [ "$want" = 0 ] && [ "$got" = 0 ]; } || { [ "$want" != 0 ] && [ "$got" != 0 ]; }; then
      printf 'PASS %-22s want_rc=%s got_rc=%s\n' "$name" "$want" "$got"
    else
      printf 'FAIL %-22s want_rc=%s got_rc=%s\n' "$name" "$want" "$got"
      bad=$((bad+1))
    fi
  }

  write_fixture "$tmp/good.env" "cbt_fixture0000000000000000" "$exp" "$mx"
  run_case good-fixture 0 "$tmp/good.env"

  write_fixture "$tmp/max-elapsed.env" "cbt_fixture0000000000000000" "$exp" "$(date -u -d "@$((now-60))" +%Y-%m-%dT%H:%M:%SZ)"
  run_case max-elapsed 1 "$tmp/max-elapsed.env"

  write_fixture "$tmp/max-before-exp.env" "cbt_fixture0000000000000000" "$mx" "$exp"
  run_case max-before-expires 1 "$tmp/max-before-exp.env"

  write_fixture "$tmp/missing-key.env" "cbt_fixture0000000000000000" "$exp" "$mx"
  sed -i '/^BRIDGE_CRED_LEASE=/d' "$tmp/missing-key.env"
  run_case missing-key 1 "$tmp/missing-key.env"

  write_fixture "$tmp/bad-token.env" "not-a-capability" "$exp" "$mx"
  run_case bad-token-shape 1 "$tmp/bad-token.env"

  write_fixture "$tmp/bad-url.env" "cbt_fixture0000000000000000" "$exp" "$mx"
  sed -i 's#^BRIDGE_CRED_URL=.*#BRIDGE_CRED_URL=https://example.invalid/v1/cred#' "$tmp/bad-url.env"
  run_case bad-broker-host 1 "$tmp/bad-url.env"

  write_fixture "$tmp/dup.env" "cbt_fixture0000000000000000" "$exp" "$mx"
  printf 'BRIDGE_CRED_LEASE=duplicate\n' >> "$tmp/dup.env"
  run_case duplicate-key 1 "$tmp/dup.env"

  write_fixture "$tmp/perm.env" "cbt_fixture0000000000000000" "$exp" "$mx"
  chmod 644 "$tmp/perm.env"
  run_case insecure-mode 1 "$tmp/perm.env"

  run_case missing-file 1 "$tmp/does-not-exist.env"

  if [ "$bad" -eq 0 ]; then
    printf 'SELFTEST PASS %d/%d fixtures behaved fail-first\n' "$total" "$total"
    rc=0
  else
    printf 'SELFTEST FAIL %d/%d fixtures misbehaved\n' "$bad" "$total"
    rc=1
  fi
  return "$rc"
}

if [ "$mode" = self-test ]; then
  self_test
  exit $?
fi

preflight
if [ "$quiet" -eq 0 ]; then
  printf '%s' "$out"
  printf 'SUMMARY pass=%d warn=%d fail=%d\n' "$passes" "$warns" "$fails"
fi
[ "$fails" -eq 0 ] && exit 0
exit 1
