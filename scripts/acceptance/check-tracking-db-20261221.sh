#!/usr/bin/env bash
# Acceptance for check-tracking DB (lane fix/check-tracking-db-20261221).
# Always uses a throwaway DB under TMPDIR; never the production bridge.db.
set -u

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
FIX="$ROOT/internal/bridgedb/testdata/checktrack"
TMP="${TMPDIR:-/tmp}/checktrack-accept-$$"
DB="$TMP/bridge.db"
BIN="$TMP/bridge"
mkdir -p "$TMP"

OUT=""
RC=0
PASS_N=0
FAIL_N=0

say() { printf '%s\n' "$*"; }

# run_capture CMD... : run, keep combined output in OUT and rc in RC.
run_capture() {
  OUT=$("$@" 2>&1)
  RC=$?
  say "### \$ $*"
  say "$OUT"
  say "rc=$RC"
}

must_rc() {
  want=$1
  shift
  run_capture "$@"
  if [ "$RC" -ne "$want" ]; then
    say "ACCEPT FAIL: rc=$RC want=$want"
    exit 1
  fi
  PASS_N=$((PASS_N + 1))
}

must_contain() {
  needle=$1
  # JSON is pretty-printed; tolerate whitespace around ':' only.
  if ! printf '%s' "$OUT" | python3 -c '
import re, sys
hay, needle = sys.stdin.read(), sys.argv[1]
pat = re.escape(needle).replace(":", r"\s*:\s*")
sys.exit(0 if re.search(pat, hay) else 1)' "$needle"; then
    say "ACCEPT FAIL: output missing: $needle"
    exit 1
  fi
  PASS_N=$((PASS_N + 1))
}

must_not_contain() {
  needle=$1
  if printf '%s' "$OUT" | grep -Fq -- "$needle"; then
    say "ACCEPT FAIL: output unexpectedly contains: $needle"
    exit 1
  fi
  PASS_N=$((PASS_N + 1))
}

json_field() {
  # json_field FIELD: read OUT on stdin, print one scalar/JSON field.
  printf '%s' "$OUT" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(json.dumps(d[sys.argv[1]]))' "$1"
}

must_field() {
  name=$1
  want=$2
  got=$(json_field "$name")
  if [ "$got" != "$want" ]; then
    say "ACCEPT FAIL: field $name=$got want=$want"
    exit 1
  fi
  PASS_N=$((PASS_N + 1))
}

say "TMP=$TMP"
say "DB=$DB"
run_capture go build -o "$BIN" ./cmd/bridge
[ "$RC" -eq 0 ] || exit 1
say "binary=$BIN"

# 0. pre-state: a fresh temp DB has no check tables until first ingest.
must_rc 0 "$BIN" db check-stats -db "$DB" -json
must_field runs 0

# 1. Go test -json ingest (pass/fail/skip + package fail).
must_rc 0 "$BIN" db check-ingest -db "$DB" -format go-test-json -file "$FIX/go-test.json" \
  -repo bridge -head gohead123 -suite go-demo -trigger lane -lane lane-checkdb-1325 -json
must_field ingested true
GO_RUN=$(json_field run_id)
say "go run=$GO_RUN"

# 2. Same run again: idempotent, no double count.
must_rc 0 "$BIN" db check-ingest -db "$DB" -format go-test-json -file "$FIX/go-test.json" \
  -repo bridge -head gohead123 -suite go-demo -trigger lane -lane lane-checkdb-1325 -json
must_field ingested false
must_rc 0 "$BIN" db check-stats -db "$DB" -json
must_field runs 1

# 3. JUnit XML ingest (duplicate testcase name -> attempts, error/skip).
must_rc 0 "$BIN" db check-ingest -db "$DB" -format junit -file "$FIX/junit.xml" \
  -repo bridge -head junithead -suite py-demo -trigger merge -json
must_field ingested true
must_rc 0 "$BIN" db check-stats -db "$DB" -json
must_field runs 2

# 4. Unified JSON ingest: FAIL with UNKNOWN case, and a pure UNKNOWN run.
must_rc 0 "$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/unified-old.json" -json
must_field ingested true
must_rc 0 "$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/unified-unknown.json" -json
must_field ingested true

# 5. Bad input is rejected and writes nothing (transactional).
must_rc 0 "$BIN" db check-stats -db "$DB" -json
BEFORE_RUNS=$(json_field runs)
BEFORE_CASES=$(json_field cases)
must_rc 2 "$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/bad.json" -json
must_contain '"ok":false'
must_rc 0 "$BIN" db check-stats -db "$DB" -json
must_field runs "$BEFORE_RUNS"
must_field cases "$BEFORE_CASES"

# 6. Query: last real test per module plus conclusion (UNKNOWN stays UNKNOWN).
must_rc 0 "$BIN" db check-last -db "$DB" -module github.com/stickland1101/bridge/internal/demo -json
must_contain '"found":true'
must_contain '"conclusion":"FAIL"'
must_rc 0 "$BIN" db check-last -db "$DB" -module internal/nightly -json
must_contain '"conclusion":"UNKNOWN"'
must_not_contain '"conclusion":"PASS"'
must_rc 0 "$BIN" db check-last -db "$DB" -module no/such/module -json
must_contain '"found":false'

# 7. Query: reds in the last N runs for a module.
must_rc 0 "$BIN" db check-reds -db "$DB" -module github.com/stickland1101/bridge/internal/demo -last 10 -json
must_field reds 1
must_field runs_in_window 1

# 8. Dead-man: configured expectation with no row is overdue, never green.
must_rc 0 "$BIN" db check-expected-set -db "$DB" -name nightly-x -every 1h -grace 5m -json
# Evaluated at the recorded run time: fresh, so rc=0.
must_rc 0 "$BIN" db check-deadman -db "$DB" -now-ms 1700000000000 -json
must_contain '"reason":"fresh"'
must_not_contain '"reason":"stale"'
must_rc 0 "$BIN" db check-expected-set -db "$DB" -name never-seen -every 1h -grace 0 -json
# Two hours later nightly-x is stale and never-seen has no row at all: both overdue.
must_rc 1 "$BIN" db check-deadman -db "$DB" -now-ms 1700007200000 -json
must_contain '"name":"nightly-x"'
must_contain '"reason":"stale"'
must_contain '"name":"never-seen"'
must_contain '"reason":"never_seen"'

# 9. Flaky view: same repo/head/suite with PASS and FAIL.
must_rc 0 "$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/flaky-pass.json" -json
must_rc 0 "$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/flaky-fail.json" -json
must_rc 0 "$BIN" db check-flaky -db "$DB" -json
must_contain '"suite":"flaky-suite"'
must_contain '"FAIL"'
must_contain '"PASS"'

# 10. Concurrent ingest: two writers, bounded lock wait, both rows land.
must_rc 0 "$BIN" db check-stats -db "$DB" -json
CONC_BEFORE=$(json_field runs)
"$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/unified-concurrent-a.json" -lock-timeout 20s -json >"$TMP/ca.out" 2>&1 &
P1=$!
"$BIN" db check-ingest -db "$DB" -format unified -file "$FIX/unified-concurrent-b.json" -lock-timeout 20s -json >"$TMP/cb.out" 2>&1 &
P2=$!
wait "$P1"; RC1=$?
wait "$P2"; RC2=$?
say "### concurrent rc: a=$RC1 b=$RC2"
say "a: $(cat "$TMP/ca.out")"
say "b: $(cat "$TMP/cb.out")"
[ "$RC1" -eq 0 ] && [ "$RC2" -eq 0 ] || { say "ACCEPT FAIL: concurrent ingest rc"; exit 1; }
PASS_N=$((PASS_N + 1))
must_rc 0 "$BIN" db check-stats -db "$DB" -json
CONC_AFTER=$(json_field runs)
[ "$CONC_AFTER" -eq $((CONC_BEFORE + 2)) ] || { say "ACCEPT FAIL: concurrent runs $CONC_BEFORE -> $CONC_AFTER"; exit 1; }
PASS_N=$((PASS_N + 1))

# 11. Old DB upgrade / empty DB are covered by Go fixtures; here just reopen.
must_rc 0 "$BIN" db migrate -db "$DB" -json
must_rc 0 "$BIN" db health -db "$DB" -json
must_contain '"status":"ok"'

say "ACCEPT PASS: $PASS_N assertions, 0 failures"
