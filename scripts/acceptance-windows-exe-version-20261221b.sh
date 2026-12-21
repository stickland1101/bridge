#!/usr/bin/env bash
# Acceptance for fix/windows-exe-artifact-20261221b.
#
# Contract:
#  1. Legacy outputs (--version / -v / version) keep the exact shape
#     "bridge <Version>": internal/credgate/gate.go:probeBridgeVersion takes the
#     LAST whitespace field and compares it to BRIDGE_CRED_LANE_VERSION.
#  2. `version -full` reports Version + commit, from ldflags when injected and
#     from runtime/debug vcs.revision otherwise.
#  3. With no commit available it degrades to the legacy line (no bogus value).
#  4. The Windows amd64 artifact is a PE32+ exe whose checksum and embedded
#     Version/commit can be verified without running it on Linux.
set -euo pipefail
cd "$(dirname "$0")/.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() { echo "FAIL: $*"; exit 1; }
pass() { echo "PASS: $*"; }

head=$(git rev-parse HEAD)
short=${head:0:12}
fake_commit=abc1234def5678

# 1) ldflags injection path (Version + Commit).
go build -trimpath \
  -ldflags "-X main.Version=deadbee -X main.Commit=$fake_commit" \
  -o "$tmp/bridge-ldflags" ./cmd/bridge
legacy=$("$tmp/bridge-ldflags" --version)
[ "$legacy" = "bridge deadbee" ] || fail "--version legacy shape: got [$legacy] want [bridge deadbee]"
sub=$("$tmp/bridge-ldflags" version)
[ "$sub" = "bridge deadbee" ] || fail "version legacy shape: got [$sub] want [bridge deadbee]"
full=$("$tmp/bridge-ldflags" version -full)
case "$full" in *deadbee*) : ;; *) fail "version -full missing Version: [$full]" ;; esac
case "$full" in *"$fake_commit"*) : ;; *) fail "version -full missing injected commit: [$full]" ;; esac
help=$("$tmp/bridge-ldflags" --help 2>&1 || true)
case "$help" in *"$fake_commit"*) : ;; *) fail "--help missing commit: [$help]" ;; esac
pass "ldflags Version+Commit: legacy=[$legacy] full=[$full]"

# 2) vcs.revision fallback when Commit is not injected.
go build -trimpath -ldflags "-X main.Version=deadbee" -o "$tmp/bridge-vcs" ./cmd/bridge
[ "$("$tmp/bridge-vcs" --version)" = "bridge deadbee" ] || fail "vcs build legacy shape changed"
full=$("$tmp/bridge-vcs" version -full)
case "$full" in *"$short"*) : ;; *) fail "vcs fallback missing commit $short: [$full]" ;; esac
pass "vcs fallback: [$full]"

# 3) No commit source at all: degrade to legacy, never invent one.
go build -trimpath -buildvcs=false -ldflags "-X main.Version=deadbee" -o "$tmp/bridge-novcs" ./cmd/bridge
[ "$("$tmp/bridge-novcs" --version)" = "bridge deadbee" ] || fail "no-vcs --version shape changed"
full=$("$tmp/bridge-novcs" version -full)
[ "$full" = "bridge deadbee" ] || fail "no-vcs version -full should degrade to legacy: [$full]"
pass "no-vcs degrades: [$full]"

# 4) Windows amd64 artifact: PE32+, checksum, embedded Version + commit.
# Use a commit distinct from HEAD so the check proves ldflags injection wins
# (go version -m does not record -ldflags, but the string stays in the exe).
VERSION=deadbee COMMIT="$fake_commit" ARCHES=amd64 OUT="$tmp/windows" bash scripts/build-windows.sh >/dev/null
exe="$tmp/windows/bridge-windows-amd64.exe"
file "$exe" | grep -q 'PE32+' || fail "not PE32+: $(file "$exe")"
( cd "$tmp/windows" && sha256sum -c --quiet SHA256SUMS ) || fail "SHA256SUMS mismatch"
meta=$(go version -m "$exe")
case "$meta" in *"vcs.revision=$head"*) : ;; *) fail "exe missing vcs.revision=$head" ;; esac
grep -aq "$fake_commit" "$exe" || fail "exe missing injected commit $fake_commit"
grep -aq deadbee "$exe" || fail "exe missing Version string"
pass "windows exe: $(file "$exe" | cut -d: -f2-)"

echo "ACCEPTANCE PASS windows-exe-version-20261221b"
