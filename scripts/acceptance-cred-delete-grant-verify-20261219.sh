#!/usr/bin/env bash
# Acceptance for 6205 / CRED-DELETE-GRANT-VERIFY (2026-12-19).
#
# Default mode is NON-DESTRUCTIVE: it asks the live broker to delete a ref that
# does not exist, so the static deletion gate is exercised but no branch can be
# removed. Before 6205 the broker answered with
#   {"code":"delete-denied","hint":"ref deletion requires an explicit delete grant for this push"}
# because the ordinary lane capability has delete=false. After 6205 the static
# gate no longer asks for Grant.Delete and the request reaches the live-beta
# ancestry proof, which refuses the missing source tip.
#
# The destructive mode runs `bridge branch cleanup` for a source branch that is
# already merged into live beta. It is opt-in twice (--mode delete --yes) and is
# the real "lane deletes its merged source branch" green criterion:
#   pre-deploy  : rc=4, denial_code=delete-denied, delete_output contains HTTP 403
#   post-deploy : rc=0, status=deleted, verified_absent=true
#
# No token is printed. Broker credentials come from BRIDGE_CRED_TOKEN or the
# installed git credential helper.
#
# Usage:
#   scripts/acceptance-cred-delete-grant-verify-20261219.sh [--mode static]
#   scripts/acceptance-cred-delete-grant-verify-20261219.sh --mode delete \
#       --source fix/my-merged-branch --yes [--dir DIR] [--remote origin]
set -uo pipefail

mode=static
source_branch=
dir=.
remote=origin
yes=0

while [ $# -gt 0 ]; do
  case "$1" in
    --mode) mode=${2:-}; shift 2 ;;
    --source) source_branch=${2:-}; shift 2 ;;
    --dir) dir=${2:-}; shift 2 ;;
    --remote) remote=${2:-}; shift 2 ;;
    --yes) yes=1; shift ;;
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

say() { printf '%s\n' "$*"; }
sanitize() {
  sed -E \
    -e 's#(https?://)[^/@ ]+@#\1<redacted>@#g' \
    -e 's/(Bearer|cbt_)[A-Za-z0-9._~+\/=-]+/\1<redacted>/g'
}

[ -d "$dir" ] || { echo "no such dir: $dir" >&2; exit 2; }
git -C "$dir" rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
  echo "not a git checkout: $dir" >&2; exit 2
}

remote_url=$(git -C "$dir" remote get-url "$remote" 2>/dev/null) || {
  echo "remote '$remote' has no URL in $dir" >&2; exit 2
}
case "$remote_url" in
  *code.stickland.top*|*127.0.0.1*|*localhost*) : ;;
  *) echo "remote '$remote' is not the capability broker: $remote_url" >&2; exit 2 ;;
esac

# Broker base URL: explicit BRIDGE_CRED_URL wins; otherwise strip the
# /v1/git/... suffix from the broker remote.
base=${BRIDGE_CRED_URL:-}
if [ -z "$base" ]; then
  base=$(printf '%s\n' "$remote_url" | sed -nE 's#^(https?://[^/]+/v1/cred).*#\1#p')
fi
[ -n "$base" ] || { echo "cannot derive broker base URL (set BRIDGE_CRED_URL)" >&2; exit 2; }

token=${BRIDGE_CRED_TOKEN:-}
if [ -z "$token" ]; then
  proto=https; hostport=${remote_url#*://}; hostport=${hostport%%/*}
  case "$remote_url" in http://*) proto=http ;; esac
  path=/${remote_url#*://*/}
  cred=$(printf 'protocol=%s\nhost=%s\npath=%s\n\n' "$proto" "$hostport" "$path" \
    | GIT_TERMINAL_PROMPT=0 git credential fill 2>/dev/null)
  token=$(printf '%s\n' "$cred" | sed -n 's/^password=//p')
fi
[ -n "$token" ] || { echo "no broker credential (set BRIDGE_CRED_TOKEN or install the git helper)" >&2; exit 2; }

if [ "$mode" = static ]; then
  say "== capability self (no secrets) =="
  self=$(curl -sS -m 20 -H "Authorization: Bearer $token" "$base/v1/capability/self" -w '\nHTTP=%{http_code}' 2>&1)
  self_http=$(printf '%s\n' "$self" | sed -n 's/^HTTP=//p')
  self_body=$(printf '%s\n' "$self" | sed '/^HTTP=/d')
  if [ "$self_http" != 200 ]; then
    say "FAIL capability/self HTTP=$self_http"; printf '%s\n' "$self_body" | sanitize; exit 1
  fi
  printf '%s' "$self_body" | python3 -c '
import json,sys
d=json.load(sys.stdin)
for g in d.get("grants",[]):
    print("grant entry=%s ops=%s delete=%s ref_allow=%s ref_deny=%s grant_type=%s merge_ref=%s" % (
        g.get("entry"), g.get("ops"), g.get("delete"), g.get("ref_allow"),
        g.get("ref_deny"), g.get("grant_type"), g.get("merge_ref")))
' || exit 1

  probe=refs/heads/fix/cred-delete-accept-probe-$$
  if git -C "$dir" ls-remote --heads "$remote" "$probe" | grep -q .; then
    say "FAIL probe ref unexpectedly exists: $probe"; exit 1
  fi
  say "== non-destructive receive-pack delete probe: $probe (does not exist) =="
  python3 - "$probe" <<'PY'
import sys
ref=sys.argv[1]; z='0'*40
payload=f'{z} {z} {ref}\0 report-status\n'
line=f'{len(payload)+4:04x}'+payload
open('/tmp/.cred-delete-accept-probe.bin','wb').write((line+'0000').encode())
PY
  out=$(curl -sS -m 30 -H "Authorization: Bearer $token" \
    -H 'Content-Type: application/x-git-receive-pack-request' \
    --data-binary @/tmp/.cred-delete-accept-probe.bin \
    "$remote_url/git-receive-pack" -w '\nHTTP=%{http_code}' 2>&1)
  rm -f /tmp/.cred-delete-accept-probe.bin
  http=$(printf '%s\n' "$out" | sed -n 's/^HTTP=//p')
  body=$(printf '%s\n' "$out" | sed '/^HTTP=/d' | sanitize)
  say "HTTP=$http"
  say "body=$body"
  if [ "$http" != 403 ]; then
    say "FAIL expected HTTP 403 from the deletion gate"; exit 1
  fi
  if printf '%s' "$body" | grep -qi 'explicit delete grant'; then
    say "FAIL-BEFORE (pre-6205): the static gate still requires Grant.Delete"
    exit 1
  fi
  if printf '%s' "$body" | grep -qi 'not present upstream\|cannot prove it is merged\|cannot be verified'; then
    say "PASS (post-6205): delete-less lane capability passed the static gate; ancestry refused the missing tip"
    exit 0
  fi
  say "FAIL unexpected denial (not the pre-6205 grant gate, not the ancestry proof)"
  exit 1
fi

if [ "$mode" != delete ]; then
  echo "unknown mode: $mode (want static|delete)" >&2; exit 2
fi
[ -n "$source_branch" ] || { echo "--mode delete needs --source BRANCH" >&2; exit 2; }
[ "$yes" = 1 ] || { echo "--mode delete is destructive; rerun with --yes" >&2; exit 2; }
bridge_bin=${BRIDGE_BIN:-bridge}
command -v "$bridge_bin" >/dev/null 2>&1 || { echo "bridge binary not found: $bridge_bin" >&2; exit 2; }

say "== destructive cleanup of merged source branch: $source_branch =="
json=$("$bridge_bin" branch cleanup -dir "$dir" -remote "$remote" \
  -source "$source_branch" -merged-into beta -json 2>&1)
rc=$?
say "rc=$rc"
printf '%s\n' "$json" | sanitize
[ "$rc" = 0 ] || {
  if printf '%s' "$json" | grep -qi 'delete-denied\|403'; then
    say "FAIL-BEFORE (pre-deploy): deletion denied, branch kept"
  else
    say "FAIL cleanup did not delete"
  fi
  exit 1
}
if printf '%s' "$json" | grep -q '"status":"deleted"\|"status": "deleted"' \
   && printf '%s' "$json" | grep -q '"verified_absent":true\|"verified_absent": true'; then
  say "PASS (post-deploy): merged source branch deleted and verified absent"
  exit 0
fi
say "FAIL rc=0 but status/verified_absent is not the green contract"
exit 1
