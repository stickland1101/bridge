#!/usr/bin/env bash
# Fixture self-test for scripts/check.sh (the single check entry point).
#
# Every fixture is a throwaway Go module under TMPDIR; no repository package is
# modified. Cases pin the contract that matters for dispatch:
#   clean    : build+vet+test green              -> shadow rc 0, strict rc 0
#   badpkg   : two package names in one directory -> FAIL names the package,
#              shadow rc 0 (does not gate), strict rc 1
#   redtest  : a failing Go test                 -> FAIL names the test,
#              shadow rc 0, strict rc 1
#   vetred   : go vet red, build green           -> FAIL names the package
#   no-go    : toolchain absent                  -> UNKNOWN (never PASS),
#              strict rc 2
#   ratchet  : pre-existing red is baselined     -> strict rc 0; a *new* red is
#              still gated -> strict rc 1
#   nightly  : explicit UNKNOWN placeholder     -> shadow rc 0, strict rc 2
#
# Usage: scripts/test-check.sh [-k]   (-k keeps the temp dir for inspection)
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CHECK="$ROOT/scripts/check.sh"
KEEP=0
[ "${1:-}" = "-k" ] && KEEP=1
tmp="$(mktemp -d "${TMPDIR:-/tmp}/check-sh-selftest.XXXXXX")"
cleanup() { [ "$KEEP" -eq 1 ] && { echo "KEEP: $tmp"; return; }; rm -rf "$tmp"; }
trap cleanup EXIT
mkdir -p "$tmp/tmpdir"

fail=0
pass() { printf 'PASS %s\n' "$*"; }
bad()  { printf 'FAIL %s\n' "$*"; fail=1; }

mk_fixture() { # <dir>
  local d="$1"
  mkdir -p "$d/internal/ok"
  cat >"$d/go.mod" <<'EOF'
module example.com/checkfixture

go 1.27
EOF
  cat >"$d/internal/ok/ok.go" <<'EOF'
package ok

func Add(a, b int) int { return a + b }
EOF
  cat >"$d/internal/ok/ok_test.go" <<'EOF'
package ok

import "testing"

func TestAdd(t *testing.T) {
	if got := Add(1, 2); got != 3 {
		t.Fatalf("Add(1,2)=%d, want 3", got)
	}
}
EOF
}

run_check() { # <dir> <outfile> [env assignments...] [args...]
  local dir="$1" out="$2"
  shift 2
  local rc=0 envs=() flags=() a
  for a in "$@"; do
    if [[ "$a" =~ ^[A-Z_][A-Z0-9_]*= ]]; then envs+=("$a"); else flags+=("$a"); fi
  done
  env TMPDIR="$tmp/tmpdir" "${envs[@]}" "$CHECK" -C "$dir" "${flags[@]}" >>"$out" 2>&1 || rc=$?
  printf '%s' "$rc"
}

json_ok() { # <jsonfile> <python assertion on `r`>
  python3 - "$1" "$2" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["schema"] == "bridge.check.report.v1", r.get("schema")
assert isinstance(r["cases"], list) and r["cases"], "cases[] empty"
for c in r["cases"]:
    assert c["status"] in ("PASS", "FAIL", "UNKNOWN"), c
    assert isinstance(c["duration_ms"], int) and c["duration_ms"] >= 0, c
    assert c.get("pointer"), c
assert isinstance(r["run"]["duration_ms"], int), r["run"]
exec(sys.argv[2])
PY
}

case_json() { # <jsonfile> <case name substring> -> prints one JSON case
  python3 - "$1" "$2" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
for c in r["cases"]:
    if sys.argv[2] in c["name"]:
        print(json.dumps(c, ensure_ascii=False))
        raise SystemExit(0)
raise SystemExit("no case matching %r in %r" % (sys.argv[2], [c["name"] for c in r["cases"]]))
PY
}

# ---------------------------------------------------------------------------
# clean
# ---------------------------------------------------------------------------
clean="$tmp/clean"
mk_fixture "$clean"
out="$tmp/clean.out"
rc=$(run_check "$clean" "$out" --profile lane --json "$tmp/clean.json")
echo "CASE clean: rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/clean.json" 'assert r["run"]["verdict"] == "PASS", r["run"]' >/dev/null 2>"$tmp/clean.json.err"; then
  pass "clean lane shadow rc=0 verdict=PASS"
else
  bad "clean lane shadow rc=$rc"; cat "$out" "$tmp/clean.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# mergegate: when the 7464 whole-tree gate exists, check.sh calls it instead
# of defining a second build/vet gate.
# ---------------------------------------------------------------------------
mg="$tmp/mergegate"
mk_fixture "$mg"
mkdir -p "$mg/scripts"
cat >"$mg/scripts/merge-gate.sh" <<'EOF'
#!/usr/bin/env bash
out="$(dirname "$0")/merge-gate.called"
printf 'args=%s\n' "$*" >"$out"
echo "MERGE_GATE=PASS"
exit 0
EOF
chmod +x "$mg/scripts/merge-gate.sh"
out="$tmp/mergegate.out"
rc=$(run_check "$mg" "$out" --profile merge --json "$tmp/mergegate.json")
echo "CASE mergegate: rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/mergegate.json" '
names = [x["name"] for x in r["cases"]]
assert "go-whole-tree" in names, names
assert "go-build" not in names and "go-vet" not in names, names
c = [x for x in r["cases"] if x["name"] == "go-whole-tree"][0]
assert c["status"] == "PASS", c
' >/dev/null 2>"$tmp/mergegate.json.err" && [ -s "$mg/scripts/merge-gate.called" ]; then
  pass "mergegate: delegated to scripts/merge-gate.sh (go-whole-tree PASS, no parallel build/vet case)"
else
  bad "mergegate rc=$rc"; cat "$out" "$tmp/mergegate.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# badpkg: whole-tree build catches two package names in one dir
# ---------------------------------------------------------------------------
badpkg="$tmp/badpkg"
mk_fixture "$badpkg"
mkdir -p "$badpkg/internal/broken"
printf 'package broken\n\nfunc A() int { return 1 }\n' >"$badpkg/internal/broken/a.go"
printf 'package othername\n\nfunc B() int { return 2 }\n' >"$badpkg/internal/broken/b.go"
out="$tmp/badpkg.out"
rc=$(run_check "$badpkg" "$out" --profile lane --json "$tmp/badpkg.json")
echo "CASE badpkg: shadow rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/badpkg.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-build")][0]
assert c["status"] == "FAIL", c
assert not c["gating"], c
' >/dev/null 2>"$tmp/badpkg.json.err" && grep -q 'internal/broken' "$tmp/badpkg.json"; then
  pass "badpkg: shadow rc=0, go-build FAIL (gating=false), names internal/broken"
else
  bad "badpkg shadow rc=$rc"; cat "$out" "$tmp/badpkg.json.err" 2>/dev/null | tail -20
fi
out="$tmp/badpkg-strict.out"
rc=$(run_check "$badpkg" "$out" --profile lane --strict --json "$tmp/badpkg-strict.json")
echo "CASE badpkg-strict: rc=$rc"
if [ "$rc" -eq 1 ] && json_ok "$tmp/badpkg-strict.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-build")][0]
assert c["status"] == "FAIL" and c["gating"], c
' >/dev/null 2>"$tmp/badpkg-strict.json.err"; then
  pass "badpkg: strict rc=1 and go-build gating"
else
  bad "badpkg strict rc=$rc (want 1)"; cat "$out" "$tmp/badpkg-strict.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# redtest
# ---------------------------------------------------------------------------
red="$tmp/red"
mk_fixture "$red"
mkdir -p "$red/internal/red"
cat >"$red/internal/red/red_test.go" <<'EOF'
package red

import "testing"

func TestRed(t *testing.T) { t.Fatal("deliberate red fixture") }
EOF
out="$tmp/red.out"
rc=$(run_check "$red" "$out" --profile lane --json "$tmp/red.json")
echo "CASE redtest: shadow rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/red.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-test")][0]
assert c["status"] == "FAIL", c
assert "test:TestRed" in c["signature"], c
assert not c["gating"], c
' >/dev/null 2>"$tmp/red.json.err"; then
  pass "redtest: shadow rc=0, FAIL names TestRed, not gating"
else
  bad "redtest shadow rc=$rc"; cat "$out" "$tmp/red.json.err" 2>/dev/null | tail -20
fi
out="$tmp/red-strict.out"
rc=$(run_check "$red" "$out" --profile lane --strict --json "$tmp/red-strict.json")
echo "CASE redtest-strict: rc=$rc"
if [ "$rc" -eq 1 ] && json_ok "$tmp/red-strict.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-test")][0]
assert c["status"] == "FAIL" and c["gating"], c
' >/dev/null 2>"$tmp/red-strict.json.err"; then
  pass "redtest: strict rc=1 and go-test gating"
else
  bad "redtest strict rc=$rc (want 1)"; cat "$out" "$tmp/red-strict.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# vetred
# ---------------------------------------------------------------------------
vet="$tmp/vet"
mk_fixture "$vet"
mkdir -p "$vet/internal/vetred"
cat >"$vet/internal/vetred/vet.go" <<'EOF'
package vetred

import "fmt"

func Bad() { fmt.Printf("%d", "not-an-int") }
EOF
out="$tmp/vet.out"
rc=$(run_check "$vet" "$out" --profile lane --strict --json "$tmp/vet.json")
echo "CASE vetred: strict rc=$rc"
if [ "$rc" -eq 1 ] && json_ok "$tmp/vet.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-vet")][0]
assert c["status"] == "FAIL", c
assert c["gating"], c
' >/dev/null 2>"$tmp/vet.json.err" && grep -q 'internal/vetred' "$tmp/vet.json"; then
  pass "vetred: strict rc=1, go-vet FAIL gating, names internal/vetred"
else
  bad "vetred strict rc=$rc"; cat "$out" "$tmp/vet.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# no-go: missing toolchain is UNKNOWN, never PASS
# ---------------------------------------------------------------------------
out="$tmp/nogo.out"
rc=$(run_check "$clean" "$out" --profile lane --json "$tmp/nogo.json" PATH=/usr/bin:/bin)
echo "CASE no-go: shadow rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/nogo.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-build")][0]
assert c["status"] == "UNKNOWN", c
' >/dev/null 2>"$tmp/nogo.json.err"; then
  pass "no-go: shadow rc=0, go-build UNKNOWN (not PASS)"
else
  bad "no-go shadow rc=$rc"; cat "$out" "$tmp/nogo.json.err" 2>/dev/null | tail -20
fi
out="$tmp/nogo-strict.out"
rc=$(run_check "$clean" "$out" --profile lane --strict --json "$tmp/nogo-strict.json" PATH=/usr/bin:/bin)
echo "CASE no-go-strict: rc=$rc"
if [ "$rc" -eq 2 ]; then
  pass "no-go: strict rc=2 (UNKNOWN is not PASS)"
else
  bad "no-go strict rc=$rc (want 2)"; tail -20 "$out"
fi

# ---------------------------------------------------------------------------
# ratchet: baseline the existing red, gate only the new one
# ---------------------------------------------------------------------------
rat="$tmp/ratchet"
mk_fixture "$rat"
mkdir -p "$rat/internal/rat" "$rat/scripts"
cat >"$rat/internal/rat/rat_test.go" <<'EOF'
package rat

import "testing"

func TestKnownRed(t *testing.T) { t.Fatal("pre-existing red fixture") }
EOF
cat >"$rat/scripts/check-baseline.json" <<'EOF'
{
  "schema": "bridge.check.baseline.v1",
  "review_after": "2099-01-01",
  "entries": {
    "go-test:affected": {
      "allow": ["test:TestKnownRed", "pkg:example.com/checkfixture/internal/rat"],
      "note": "fixture: pre-existing red"
    }
  }
}
EOF
out="$tmp/rat.out"
rc=$(run_check "$rat" "$out" --profile lane --strict --json "$tmp/rat.json")
echo "CASE ratchet-baselined: strict rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/rat.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-test")][0]
assert c["status"] == "FAIL" and not c["gating"] and c["baseline"], c
' >/dev/null 2>"$tmp/rat.json.err"; then
  pass "ratchet: baselined red does not gate (strict rc=0)"
else
  bad "ratchet baselined strict rc=$rc (want 0)"; cat "$out" "$tmp/rat.json.err" 2>/dev/null | tail -20
fi
cat >"$rat/internal/rat/new_test.go" <<'EOF'
package rat

import "testing"

func TestNewRed(t *testing.T) { t.Fatal("new red fixture") }
EOF
out="$tmp/rat-new.out"
rc=$(run_check "$rat" "$out" --profile lane --strict --json "$tmp/rat-new.json")
echo "CASE ratchet-new: strict rc=$rc"
if [ "$rc" -eq 1 ] && json_ok "$tmp/rat-new.json" '
c = [x for x in r["cases"] if x["name"].startswith("go-test")][0]
assert c["status"] == "FAIL" and c["gating"], c
assert "test:TestNewRed" in c["signature"], c
' >/dev/null 2>"$tmp/rat-new.json.err"; then
  pass "ratchet: new red still gates (strict rc=1)"
else
  bad "ratchet new strict rc=$rc (want 1)"; cat "$out" "$tmp/rat-new.json.err" 2>/dev/null | tail -20
fi

# ---------------------------------------------------------------------------
# nightly: explicit UNKNOWN placeholder, never a fake PASS
# ---------------------------------------------------------------------------
out="$tmp/nightly.out"
rc=$(run_check "$clean" "$out" --profile nightly --json "$tmp/nightly.json")
echo "CASE nightly: shadow rc=$rc"
if [ "$rc" -eq 0 ] && json_ok "$tmp/nightly.json" '
c = [x for x in r["cases"] if x["name"] == "nightly-profile"][0]
assert c["status"] == "UNKNOWN", c
' >/dev/null 2>"$tmp/nightly.json.err"; then
  pass "nightly: explicit UNKNOWN, shadow rc=0"
else
  bad "nightly shadow rc=$rc"; cat "$out" "$tmp/nightly.json.err" 2>/dev/null | tail -20
fi

echo
if [ "$fail" -ne 0 ]; then
  echo "CHECK_SH_SELFTEST=FAIL"
  exit 1
fi
echo "CHECK_SH_SELFTEST=PASS"
