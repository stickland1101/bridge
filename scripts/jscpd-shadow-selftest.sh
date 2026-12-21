#!/usr/bin/env bash
# Acceptance fixture for scripts/jscpd-shadow.sh.
#
# The fixture is a throwaway repository under $TMPDIR:
#   - a/orig.go and b/verbatim.go are byte-identical (Type-1),
#   - c/renamed.go is a copy with renamed identifiers/literals (Type-2),
#   - d/other.go is another verbatim copy in a new file pair.
# The script must name the new clones, keep the baselined pair quiet, stay
# non-blocking in shadow mode, block in --strict, and not go red when only line
# numbers move.
#
# Requires: jscpd 5.4.4 on PATH or JSCPD_BIN=/path/to/jscpd.
set -euo pipefail

SELF_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SELF_DIR/.." && pwd)
SHADOW="$REPO_ROOT/scripts/jscpd-shadow.sh"
JSCPD_BIN=${JSCPD_BIN:-jscpd}

if ! command -v "$JSCPD_BIN" >/dev/null 2>&1; then
  echo "SELFTEST FAIL: jscpd not found (set JSCPD_BIN)" >&2
  exit 1
fi

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/jscpd-shadow-selftest.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT

REPO="$TMP_ROOT/repo"
OUT="$TMP_ROOT/out"
BASELINE="$TMP_ROOT/baseline.json"
mkdir -p "$REPO/a" "$REPO/b" "$OUT"

cat >"$REPO/.jscpd.json" <<'JSON'
{
  "minTokens": 50,
  "minLines": 5,
  "format": ["go"],
  "ignoreIdentifiers": "consistent",
  "reporters": ["json"]
}
JSON

cat >"$REPO/a/orig.go" <<'GO'
package demo

import "fmt"

func Alpha(items []string) map[string]int {
	out := map[string]int{}
	for _, item := range items {
		if item == "" {
			continue
		}
		out[item] = out[item] + 1
	}
	fmt.Println("alpha", len(out))
	return out
}
GO
cp "$REPO/a/orig.go" "$REPO/b/verbatim.go"

fail() {
  echo "SELFTEST FAIL: $*" >&2
  exit 1
}

run_shadow() {
  local out_dir=$1
  shift
  JSCPD_BIN="$JSCPD_BIN" \
  JSCPD_ROOT="$REPO" \
  JSCPD_CONFIG="$REPO/.jscpd.json" \
  JSCPD_BASELINE="$BASELINE" \
  JSCPD_OUT="$out_dir" \
    "$SHADOW" "$@"
}

# 1. Seed the baseline with the old clone.
run_shadow "$OUT/seed" --update-baseline >"$TMP_ROOT/update1.log" 2>&1 ||
  { cat "$TMP_ROOT/update1.log" >&2; fail "baseline update failed"; }
[ -s "$BASELINE" ] || fail "baseline was not written"

# 2. New verbatim pair and a renamed copy.
mkdir -p "$REPO/c" "$REPO/d"
sed -e 's/Alpha/Beta/g' -e 's/items/values/g' -e 's/out/result/g' \
    -e 's/item/value/g' -e 's/"alpha"/"beta"/' \
    "$REPO/a/orig.go" >"$REPO/c/renamed.go"
cp "$REPO/b/verbatim.go" "$REPO/d/other.go"

# 3. Shadow mode: records, does not block.
set +e
run_shadow "$OUT/shadow" >"$TMP_ROOT/shadow.log" 2>&1
shadow_rc=$?
set -e
[ "$shadow_rc" -eq 0 ] || { cat "$TMP_ROOT/shadow.log" >&2; fail "shadow rc=$shadow_rc, expected 0"; }
RESULT="$OUT/shadow/jscpd-shadow-run.json"
[ -s "$RESULT" ] || fail "shadow result JSON missing: $RESULT"
grep -q 'c/renamed.go' "$TMP_ROOT/shadow.log" || fail "shadow did not name c/renamed.go"
grep -q 'd/other.go' "$TMP_ROOT/shadow.log" || fail "shadow did not name d/other.go"
jq -e '.summary.FAIL >= 2' "$RESULT" >/dev/null || fail "shadow summary did not count the new clones"
# The baselined pair must not be reported as new.
if jq -e '.cases[] | select((.files | map(.path) | sort) == ["a/orig.go", "b/verbatim.go"])' "$RESULT" >/dev/null; then
  fail "baselined pair a/orig.go <-> b/verbatim.go was reported again"
fi

# 4. Strict mode: same scan, now blocking.
set +e
run_shadow "$OUT/strict" --strict >"$TMP_ROOT/strict.log" 2>&1
strict_rc=$?
set -e
[ "$strict_rc" -eq 1 ] || { cat "$TMP_ROOT/strict.log" >&2; fail "strict rc=$strict_rc, expected 1"; }

# 5. Line shift must not turn the old pair red.
{
  printf '\n\n// shifted down\n\n'
  cat "$REPO/a/orig.go"
} >"$TMP_ROOT/orig.shifted"
mv "$TMP_ROOT/orig.shifted" "$REPO/a/orig.go"
set +e
run_shadow "$OUT/shifted" >"$TMP_ROOT/shifted.log" 2>&1
shifted_rc=$?
set -e
[ "$shifted_rc" -eq 0 ] || { cat "$TMP_ROOT/shifted.log" >&2; fail "line-shift shadow rc=$shifted_rc"; }
if jq -e '.cases[] | select((.files | map(.path) | sort) == ["a/orig.go", "b/verbatim.go"])' "$OUT/shifted/jscpd-shadow-run.json" >/dev/null; then
  fail "line shift made the baselined pair new"
fi

# 6. Re-baseline and confirm a clean run.
run_shadow "$OUT/reseed" --update-baseline >"$TMP_ROOT/update2.log" 2>&1 ||
  { cat "$TMP_ROOT/update2.log" >&2; fail "second baseline update failed"; }
run_shadow "$OUT/clean" >"$TMP_ROOT/clean.log" 2>&1 ||
  { cat "$TMP_ROOT/clean.log" >&2; fail "clean shadow run failed"; }
jq -e '.summary.FAIL == 0 and .summary.UNKNOWN == 0' "$OUT/clean/jscpd-shadow-run.json" >/dev/null ||
  fail "clean run still reports new/unknown clones"

echo "SELFTEST PASS: new clones named, baseline quiet, shadow rc=0, strict rc=1, line shift stable"
