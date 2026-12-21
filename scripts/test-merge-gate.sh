#!/usr/bin/env bash
# Self-test for scripts/merge-gate.sh (whole-tree build+vet merge gate).
#
# Fixtures are generated in a throwaway directory; no production package is
# modified. Each case prints the exact command, rc and the gate output tail so a
# failure is reproducible from the log.
#
# Case matrix:
#   clean   : go build+vet green                      -> gate rc 0 PASS
#   style   : gofmt-only issue (compiles, vet clean)   -> gate rc 0 (style not blocked)
#   mixed   : one dir has two package names; the related-package test is green
#             (old smoke criterion would pass) but whole-tree build is red
#                                                      -> gate rc 1 RED, names the package
#   vet     : go build green, go vet red               -> gate rc 1 RED, names the package
#   no-go   : go binary absent from PATH               -> gate rc 2 UNKNOWN (never PASS)
#   timeout : go phase exceeds MERGE_GATE_TIMEOUT       -> gate rc 2 UNKNOWN (never PASS)
#   escape  : MERGE_GATE_ESCAPE without reason          -> gate rc 3 UNKNOWN (no silent bypass)
#             MERGE_GATE_ESCAPE with reason             -> rc 0 but ESCAPED (never PASS), reason logged
#
# Usage: scripts/test-merge-gate.sh [-k]   (-k keeps the temp dir for inspection)
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="$ROOT/scripts/merge-gate.sh"
KEEP=0
[ "${1:-}" = "-k" ] && KEEP=1

tmp="$(mktemp -d "${TMPDIR:-/tmp}/merge-gate-selftest.XXXXXX")"
cleanup() { [ "$KEEP" -eq 1 ] && { echo "KEEP: $tmp"; return; }; rm -rf "$tmp"; }
trap cleanup EXIT
mkdir -p "$tmp/tmpdir"

fail=0
pass() { printf 'PASS %s\n' "$*"; }
bad()  { printf 'FAIL %s\n' "$*"; fail=1; }

make_clean_fixture() {
  local d="$1"
  mkdir -p "$d/internal/okpkg"
  cat >"$d/go.mod" <<'EOF'
module example.com/mergegatefixture

go 1.27
EOF
  cat >"$d/internal/okpkg/ok.go" <<'EOF'
package okpkg

func Add(a, b int) int { return a + b }
EOF
  cat >"$d/internal/okpkg/ok_test.go" <<'EOF'
package okpkg

import "testing"

func TestAdd(t *testing.T) {
	if got := Add(1, 2); got != 3 {
		t.Fatalf("Add(1,2)=%d, want 3", got)
	}
}
EOF
}

# run_gate <dir> <outfile> [env assignments...]
run_gate() {
  local dir="$1" out="$2"
  shift 2
  local rc=0
  env TMPDIR="$tmp/tmpdir" MERGE_GATE_TIMEOUT="${MERGE_GATE_TIMEOUT:-10m}" "$@" \
    "$GATE" -C "$dir" >"$out" 2>&1 || rc=$?
  printf '%s' "$rc"
}

show() { # <label> <file>
  echo "--- $1 (tail 20) ---"
  tail -20 "$2" 2>/dev/null || true
}

# ---------------------------------------------------------------------------
# clean: whole-tree build+vet green -> PASS
# ---------------------------------------------------------------------------
clean="$tmp/clean"
make_clean_fixture "$clean"
rc=$(run_gate "$clean" "$tmp/clean.out")
echo "CASE clean: cmd=merge-gate.sh -C $clean rc=$rc"
[ "$rc" -eq 0 ] && grep -q '^MERGE_GATE=PASS$' "$tmp/clean.out" \
  && pass "clean tree gate rc=0 PASS" \
  || { bad "clean tree gate rc=$rc (want 0 PASS)"; show clean "$tmp/clean.out"; }

# ---------------------------------------------------------------------------
# style: gofmt-only issue must NOT be blocked (gate is build/vet only)
# ---------------------------------------------------------------------------
style="$tmp/style"
cp -a "$clean" "$style"
mkdir -p "$style/internal/style"
cat >"$style/internal/style/style.go" <<'EOF'
package style

func Untidy( ) int {return 1}
EOF
gofmt_out="$(gofmt -l "$style/internal/style" 2>&1 || true)"
echo "CASE style: gofmt -l -> ${gofmt_out:-<none>} (expect a file listed)"
rc=$(run_gate "$style" "$tmp/style.out")
echo "CASE style: cmd=merge-gate.sh -C $style rc=$rc"
[ -n "$gofmt_out" ] || bad "style fixture is already gofmt-clean; fixture is not testing style"
[ "$rc" -eq 0 ] && grep -q '^MERGE_GATE=PASS$' "$tmp/style.out" \
  && pass "style-only issue not blocked (rc=0)" \
  || { bad "style-only issue was blocked rc=$rc (want 0)"; show style "$tmp/style.out"; }

# ---------------------------------------------------------------------------
# mixed: two package names in one dir. Related-package test is green (old
# smoke criterion passes) but whole-tree build is red; new gate must block and
# name the red package.
# ---------------------------------------------------------------------------
mixed="$tmp/mixed"
cp -a "$clean" "$mixed"
mkdir -p "$mixed/internal/zombie"
cat >"$mixed/internal/zombie/freeze.go" <<'EOF'
package zombie

func Frozen() bool { return true }
EOF
cat >"$mixed/internal/zombie/thaw.go" <<'EOF'
package freeze

func Thawed() bool { return true }
EOF
old_rc=0
( cd "$mixed" && go test ./internal/okpkg/... >"$tmp/mixed-old.out" 2>&1 ) || old_rc=$?
echo "CASE mixed: OLD criterion cmd='go test ./internal/okpkg/...' rc=$old_rc (related package only)"
[ "$old_rc" -eq 0 ] \
  && pass "mixed fixture reproduces old blind spot: related-package test green" \
  || { bad "mixed fixture related-package test rc=$old_rc (want 0 to prove the blind spot)"; show mixed-old "$tmp/mixed-old.out"; }
rc=$(run_gate "$mixed" "$tmp/mixed.out")
echo "CASE mixed: cmd=merge-gate.sh -C $mixed rc=$rc"
if [ "$rc" -eq 1 ] && grep -q '^MERGE_GATE=RED$' "$tmp/mixed.out" \
   && grep -q 'internal/zombie' "$tmp/mixed.out"; then
  pass "mixed-package tree blocked rc=1 RED and names internal/zombie"
else
  bad "mixed-package tree rc=$rc (want 1 RED naming internal/zombie)"
  show mixed "$tmp/mixed.out"
fi

# ---------------------------------------------------------------------------
# vet: build green but vet red -> gate must block and name the package
# ---------------------------------------------------------------------------
vet="$tmp/vet"
cp -a "$clean" "$vet"
mkdir -p "$vet/internal/vetred"
cat >"$vet/internal/vetred/vet.go" <<'EOF'
package vetred

import "fmt"

func Bad() {
	fmt.Printf("%d", "not-an-int")
}
EOF
build_rc=0
( cd "$vet" && go build ./... >"$tmp/vet-build.out" 2>&1 ) || build_rc=$?
echo "CASE vet: precheck cmd='go build ./...' rc=$build_rc (must be green; vet is the only red)"
[ "$build_rc" -eq 0 ] \
  && pass "vet fixture builds green (so a red gate can only come from vet)" \
  || { bad "vet fixture build rc=$build_rc (want 0)"; show vet-build "$tmp/vet-build.out"; }
rc=$(run_gate "$vet" "$tmp/vet.out")
echo "CASE vet: cmd=merge-gate.sh -C $vet rc=$rc"
if [ "$rc" -eq 1 ] && grep -q '^MERGE_GATE=RED$' "$tmp/vet.out" \
   && grep -q 'internal/vetred' "$tmp/vet.out"; then
  pass "vet-red tree blocked rc=1 RED and names internal/vetred"
else
  bad "vet-red tree rc=$rc (want 1 RED naming internal/vetred)"
  show vet "$tmp/vet.out"
fi

# ---------------------------------------------------------------------------
# no-go: missing toolchain is UNKNOWN, never PASS
# ---------------------------------------------------------------------------
rc=$(run_gate "$clean" "$tmp/nogo.out" PATH=/usr/bin:/bin)
echo "CASE no-go: cmd='PATH=/usr/bin:/bin merge-gate.sh -C $clean' rc=$rc"
if [ "$rc" -eq 2 ] && grep -q '^MERGE_GATE=UNKNOWN$' "$tmp/nogo.out"; then
  pass "missing go toolchain classified UNKNOWN rc=2 (not PASS)"
else
  bad "missing go toolchain rc=$rc (want 2 UNKNOWN)"; show no-go "$tmp/nogo.out"
fi

# ---------------------------------------------------------------------------
# timeout: a go that never finishes is UNKNOWN, never PASS
# ---------------------------------------------------------------------------
mkdir -p "$tmp/slowbin"
cat >"$tmp/slowbin/go" <<'EOF'
#!/bin/sh
sleep 30
EOF
chmod +x "$tmp/slowbin/go"
rc=$(run_gate "$clean" "$tmp/timeout.out" MERGE_GATE_TIMEOUT=1s "PATH=$tmp/slowbin:$PATH")
echo "CASE timeout: cmd='MERGE_GATE_TIMEOUT=1s PATH=$tmp/slowbin:\$PATH merge-gate.sh -C $clean' rc=$rc"
if [ "$rc" -eq 2 ] && grep -q '^MERGE_GATE=UNKNOWN$' "$tmp/timeout.out"; then
  pass "timeout classified UNKNOWN rc=2 (not PASS)"
else
  bad "timeout rc=$rc (want 2 UNKNOWN)"; show timeout "$tmp/timeout.out"
fi

# ---------------------------------------------------------------------------
# escape hatch: explicit + reason required + never printed as PASS
# ---------------------------------------------------------------------------
rc=$(run_gate "$clean" "$tmp/escape-noreason.out" MERGE_GATE_ESCAPE=1)
echo "CASE escape-no-reason: cmd='MERGE_GATE_ESCAPE=1 merge-gate.sh -C $clean' rc=$rc"
if [ "$rc" -eq 3 ] && ! grep -q '^MERGE_GATE=PASS$' "$tmp/escape-noreason.out"; then
  pass "escape without reason refused rc=3 (no silent bypass)"
else
  bad "escape without reason rc=$rc (want 3, not PASS)"; show escape-no-reason "$tmp/escape-noreason.out"
fi
rc=$(run_gate "$clean" "$tmp/escape.out" MERGE_GATE_ESCAPE=1 "MERGE_GATE_ESCAPE_REASON=selftest main-session finalization")
echo "CASE escape: cmd='MERGE_GATE_ESCAPE=1 MERGE_GATE_ESCAPE_REASON=... merge-gate.sh -C $clean' rc=$rc"
if [ "$rc" -eq 0 ] && grep -q '^MERGE_GATE=ESCAPED$' "$tmp/escape.out" \
   && ! grep -q '^MERGE_GATE=PASS$' "$tmp/escape.out" \
   && grep -q 'ESCAPE HATCH USED' "$tmp/escape.out"; then
  pass "escape hatch explicit, logged, and not reported as PASS"
else
  bad "escape hatch rc=$rc (want 0 ESCAPED with log)"; show escape "$tmp/escape.out"
fi

echo
if [ "$fail" -ne 0 ]; then
  echo "MERGE_GATE_SELFTEST=FAIL"
  exit 1
fi
echo "MERGE_GATE_SELFTEST=PASS"
