#!/usr/bin/env bash
# Reproduce the broker git-proxy HTTP 400 on shallow deepen and batch
# promisor lazy fetch, in the production request order:
#
#   depth-1 clone -> one-refspec incremental depth fetch -> deepen the
#   already-shallow branch -> tree:0 partial clone -> single lazy blob ->
#   checkout's large lazy blob batch.
#
# Against the pre-fix broker (image 37f345c) the last two steps fail with
# "HTTP 400" / "expected 'acknowledgments'" and "expected 'packfile'".
# Against a broker carrying the beta upload-pack gzip decode fix both pass.
#
# Usage:
#   BRIDGE_REPO_URL=https://.../bridge.git ./scripts/repro-broker-promisor-400.sh
#
# Authentication uses the credential helper (default: the lane helper), never
# an inline token. The script only uses explicit-refspec/depth/filter fetches;
# it does not run --unshallow, --no-filter, --find-object or a blob diff.
set -euo pipefail

repo_url=${BRIDGE_REPO_URL:-https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git}
ref=${BRIDGE_REF:-beta}
second_ref=${BRIDGE_SECOND_REF:-fix/bridge-long-tmpdir-20261216}
depth=${BRIDGE_DEEPEN_DEPTH:-20}
helper=${BRIDGE_CREDENTIAL_HELPER:-'!/usr/local/bin/cred-git-helper'}
keep=${KEEP_REPRO_DIR:-0}

if [[ -n ${BRIDGE_REPRO_DIR:-} ]]; then
    work=$BRIDGE_REPRO_DIR
    mkdir -p "$work"
else
    work=$(mktemp -d "${TMPDIR:-/tmp}/broker-promisor-400.XXXXXX")
fi
cleanup() {
    if [[ $keep != 1 ]]; then
        rm -rf "$work"
    else
        printf 'kept work directory: %s\n' "$work"
    fi
}
trap cleanup EXIT

export GIT_TERMINAL_PROMPT=0
if [[ ${BRIDGE_TRACE:-0} == 1 ]]; then
    export GIT_TRACE_CURL=1 GIT_TRACE_CURL_NO_DATA=1
fi
gitc() { git -c credential.helper="$helper" "$@"; }

failures=0
note() { printf '\n== %s ==\n' "$*"; }
fail() {
    failures=$((failures + 1))
    printf 'FAIL: %s\n' "$*"
}

note "target: $repo_url (ref $ref, second ref $second_ref, deepen $depth)"
note "work: $work"

if ! gitc clone --depth=1 --single-branch --branch "$ref" --no-checkout "$repo_url" "$work/deepen"; then
    printf 'FATAL: depth-1 clone failed; this is the prerequisite path, not the bug under test\n' >&2
    exit 1
fi

if [[ -n $second_ref ]]; then
    note "incremental single-refspec depth fetch: $second_ref"
    if out=$(gitc -C "$work/deepen" fetch --depth="$depth" origin \
        "+refs/heads/$second_ref:refs/remotes/origin/$second_ref" 2>&1); then
        printf 'PASS: incremental depth fetch\n'
    else
        printf '%s\n' "$out"
        fail "incremental depth fetch"
    fi
fi

note "deepen already-shallow $ref to depth $depth"
if out=$(gitc -C "$work/deepen" fetch --depth="$depth" origin "$ref" 2>&1); then
    printf 'PASS: deepen fetch (commits=%s)\n' \
        "$(gitc -C "$work/deepen" rev-list --count HEAD 2>/dev/null || printf '?')"
else
    printf '%s\n' "$out"
    fail "deepen fetch"
fi

note "tree:0 partial clone"
if ! gitc clone --filter=tree:0 --no-checkout --single-branch --branch "$ref" \
    "$repo_url" "$work/partial"; then
    fail "tree:0 partial clone"
else
    note "single lazy promisor blob"
    if out=$(gitc -C "$work/partial" cat-file -p "HEAD:README.md" 2>&1); then
        printf 'PASS: single lazy blob\n'
    else
        printf '%s\n' "$out"
        fail "single lazy blob"
    fi

    note "batch promisor checkout"
    if out=$(gitc -C "$work/partial" checkout -q -f "$ref" 2>&1); then
        count=$(find "$work/partial" -type f -not -path '*/.git/*' | wc -l | tr -d ' ')
        printf 'PASS: batch promisor checkout (files=%s)\n' "$count"
        [[ $count -gt 0 ]] || fail "batch promisor checkout produced no files"
    else
        printf '%s\n' "$out"
        fail "batch promisor checkout"
    fi
fi

note "result"
if [[ $failures -ne 0 ]]; then
    printf 'BROKER-PROMISOR-400: FAIL (%d failing phase(s))\n' "$failures"
    exit 1
fi
printf 'BROKER-PROMISOR-400: PASS\n'
