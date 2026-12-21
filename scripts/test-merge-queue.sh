#!/usr/bin/env bash
# test-merge-queue.sh - acceptance smoke for the serial merge queue + combined
# tree gate. Runs a real temporary git repository end to end in shadow mode:
# enqueue -> lease (second owner blocked) -> expiry takeover -> shadow run ->
# JSON validation -> red-batch attribution.
#
# It never touches a real beta: the fixture's origin is the fixture itself and
# run is shadow (-shadow=true), so beta_push.executed must be false.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/mq-smoke.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
REPO="$TMP/repo"
DB="$TMP/bridge.db"
WORK="$TMP/work"
BIN="$TMP/bridge"
LOG="$TMP/commands.log"
: >"$LOG"

say() { printf '%s\n' "$*" | tee -a "$LOG"; }
run() {
  say "+ $*"
  "$@"
  local rc=$?
  say "rc=$rc"
  return $rc
}
gitq() { git -C "$REPO" "$@"; }
commit_branch() { # <branch> <relpath> <content>
  local b=$1 p=$2 c=$3
  gitq checkout -q main
  gitq checkout -q -B "$b"
  mkdir -p "$REPO/$(dirname "$p")"
  printf '%s' "$c" >"$REPO/$p"
  gitq add -A
  gitq commit -q -m "branch $b"
  gitq rev-parse "$b"
  gitq checkout -q main
}
smoke() { # <branch> <head> <out>
  python3 - "$1" "$2" "$3" <<'PY'
import json,sys
json.dump({"branch":sys.argv[1],"head":sys.argv[2],"command":"go test ./...","result":"pass"},open(sys.argv[3],"w"))
PY
}

say "== build CLI =="
run go build -o "$BIN" "$ROOT/cmd/bridge" || exit 1

say "== legacy lane-queue.db path refused before filesystem writes =="
LEGACY_DIR="$TMP/legacy"
LEGACY="$LEGACY_DIR/lane-queue.db"
"$BIN" mergeq status -db "$LEGACY" -repo smoke -json >"$TMP/legacy.out" 2>"$TMP/legacy.err"
RC=$?
say "legacy path rc=$RC (want nonzero)"
cat "$TMP/legacy.err" | tee -a "$LOG"
[ "$RC" -ne 0 ] || { say "FAIL: legacy lane-queue.db path was accepted"; exit 1; }
grep -q 'lane-queue.db' "$TMP/legacy.err" || { say "FAIL: legacy refusal did not name lane-queue.db"; exit 1; }
[ ! -e "$LEGACY" ] && [ ! -d "$LEGACY_DIR" ] || { say "FAIL: legacy path touched filesystem"; exit 1; }

say "== fixture repo =="
mkdir -p "$REPO"
git -C "$REPO" init -q -b main
git -C "$REPO" config user.name smoke
git -C "$REPO" config user.email smoke@example.invalid
printf 'module example.com/smoke\n\ngo 1.21\n' >"$REPO/go.mod"
mkdir -p "$REPO/shared"
printf 'package shared\n\nconst Old = "old"\n' >"$REPO/shared/shared.go"
gitq add -A && gitq commit -q -m base
gitq branch beta main
gitq remote add origin "$REPO"
BASE=$(gitq rev-parse main)
say "repo=$REPO base=$BASE"

C=$(commit_branch fix/c c/c.go 'package c

func C() int { return 1 }
')
D=$(commit_branch fix/d d/d.go 'package d

func D() int { return 2 }
')
BAD=$(commit_branch fix/bad bad/bad.go 'package bad

func B() { this is broken }
')
GOOD2=$(commit_branch fix/good2 good2/good2.go 'package good2

func G() int { return 3 }
')
smoke fix/c "$C" "$TMP/smoke-c.json"
smoke fix/d "$D" "$TMP/smoke-d.json"
smoke fix/bad "$BAD" "$TMP/smoke-bad.json"
smoke fix/good2 "$GOOD2" "$TMP/smoke-good2.json"

say "== enqueue =="
run "$BIN" mergeq enqueue -db "$DB" -repo smoke -entry "fix/c@$C" -lane lane-smoke -priority P0 -smoke "$TMP/smoke-c.json" || exit 1
run "$BIN" mergeq enqueue -db "$DB" -repo smoke -entry "fix/d@$D" -lane lane-smoke -priority P1 -smoke "$TMP/smoke-d.json" || exit 1

say "== enqueue refuses missing smoke (named branch) =="
"$BIN" mergeq enqueue -db "$DB" -repo smoke -entry "fix/c@$C" -lane lane-smoke >"$TMP/no-smoke.out" 2>&1
say "rc=$? (want 2)"
cat "$TMP/no-smoke.out" | tee -a "$LOG"
grep -q 'fix/c' "$TMP/no-smoke.out" || { say "FAIL: missing-smoke error did not name fix/c"; exit 1; }

say "== lease: second owner blocked, expired lease taken over =="
run "$BIN" mergeq lease acquire -db "$DB" -repo smoke -owner smoke-a -ttl 1s || exit 1
"$BIN" mergeq lease acquire -db "$DB" -repo smoke -owner smoke-b -ttl 1s >"$TMP/lease-blocked.json" 2>"$TMP/lease-blocked.err"
say "second acquire rc=$? (want 3)"
cat "$TMP/lease-blocked.err" | tee -a "$LOG"
sleep 2
say "+ $BIN mergeq lease acquire ... -owner smoke-b -ttl 1m -json"
"$BIN" mergeq lease acquire -db "$DB" -repo smoke -owner smoke-b -ttl 1m -json >"$TMP/lease-takeover.json"
say "takeover acquire rc=$?"
python3 - "$TMP/lease-takeover.json" <<'PY' || exit 1
import json,sys
d=json.load(open(sys.argv[1]))
assert d["owner"]=="smoke-b", d
assert d["taken_over"] is True, d
assert d["prev_owner"]=="smoke-a", d
print("TAKEOVER_JSON_OK owner=%s prev=%s" % (d["owner"], d["prev_owner"]))
PY
run "$BIN" mergeq lease release -db "$DB" -repo smoke -owner smoke-b || exit 1

say "== parallel merge blocked by held lease =="
run "$BIN" mergeq lease acquire -db "$DB" -repo smoke -owner smoke-holder -ttl 1m || exit 1
"$BIN" mergeq run -db "$DB" -repo smoke -dir "$REPO" -shadow=true -baseline-gate=false -tmpdir "$WORK" -owner smoke-parallel -json >"$TMP/locked.json" 2>"$TMP/locked.err"
say "parallel run rc=$? (want 3)"
python3 - "$TMP/locked.json" <<'PY'
import json,sys
d=json.load(open(sys.argv[1]))
assert d["conclusion"]=="LOCKED", d.get("conclusion")
assert d["lease"]["owner"]=="smoke-holder", d.get("lease")
assert d["gate"]["status"]=="", d.get("gate")
print("LOCK_JSON_OK conclusion=LOCKED owner=%s" % d["lease"]["owner"])
PY

run "$BIN" mergeq lease release -db "$DB" -repo smoke -owner smoke-holder || exit 1

say "== shadow run: clean batch =="
"$BIN" mergeq run -db "$DB" -repo smoke -dir "$REPO" -shadow=true -baseline-gate=false -tmpdir "$WORK" -owner smoke-run -json >"$TMP/run.json" 2>"$TMP/run.err"
RC=$?
say "shadow run rc=$RC (want 0)"
cat "$TMP/run.err" | tee -a "$LOG"
[ "$RC" -eq 0 ] || { cat "$TMP/run.json" | tee -a "$LOG"; exit 1; }
python3 - "$TMP/run.json" "$BASE" <<'PY'
import json,sys
d=json.load(open(sys.argv[1]))
assert d["schema"]=="bridge.merge.result.v1", d.get("schema")
assert d["mode"]=="shadow", d.get("mode")
assert d["conclusion"]=="PASS", d.get("conclusion")
assert d["gate"]["status"]=="PASS", d.get("gate")
assert d["beta_push"]["executed"] is False, d.get("beta_push")
assert d["would_push"]["executed"] is False, d.get("would_push")
assert d["would_push"]["fast_forward"] is True, d.get("would_push")
assert d["delete_capability"] is False, d.get("delete_capability")
assert d["check_run"]["suite"]=="merge" and d["check_run"]["trigger_source"]=="merge", d.get("check_run")
assert d["check_run"]["conclusion"]=="PASS", d.get("check_run")
assert d["base_sha"]==sys.argv[2], (d.get("base_sha"), sys.argv[2])
states={b["branch"]:b["state"] for b in d["branches"]}
assert states.get("fix/c")=="passed" and states.get("fix/d")=="passed", states
print("SHADOW_JSON_OK conclusion=PASS branches=%s delete_list=%s" % (states, d["delete_branches"]))
PY

say "== shadow run: red batch attributed to bad branch =="
run "$BIN" mergeq enqueue -db "$DB" -repo smoke -entry "fix/bad@$BAD" -lane lane-smoke -priority P0 -smoke "$TMP/smoke-bad.json" || exit 1
run "$BIN" mergeq enqueue -db "$DB" -repo smoke -entry "fix/good2@$GOOD2" -lane lane-smoke -priority P1 -smoke "$TMP/smoke-good2.json" || exit 1
"$BIN" mergeq run -db "$DB" -repo smoke -dir "$REPO" -shadow=true -baseline-gate=false -tmpdir "$WORK" -owner smoke-run2 -json >"$TMP/run-red.json" 2>"$TMP/run-red.err"
RC=$?
say "red-batch run rc=$RC (want 0)"
cat "$TMP/run-red.err" | tee -a "$LOG"
[ "$RC" -eq 0 ] || { cat "$TMP/run-red.json" | tee -a "$LOG"; exit 1; }
python3 - "$TMP/run-red.json" <<'PY'
import json,sys
d=json.load(open(sys.argv[1]))
assert d["conclusion"]=="PASS", d.get("conclusion")
assert d["outcome"]=="partial", d.get("outcome")
assert d["ejected"]==["fix/bad"], d.get("ejected")
states={b["branch"]:(b["state"],b.get("class","")) for b in d["branches"]}
assert states.get("fix/bad",("",""))[0]=="ejected", states
assert states.get("fix/bad",("",""))[1]=="code-red", states
assert states.get("fix/good2",("",""))[0]=="passed", states
assert d["beta_push"]["executed"] is False, d.get("beta_push")
print("RED_ATTRIBUTION_JSON_OK ejected=%s states=%s" % (d["ejected"], states))
PY

say "== queue status =="
run "$BIN" mergeq status -db "$DB" -repo smoke -json || exit 1

say "== unified bridge.db real rows + timestamp migration =="
python3 - "$DB" "$TMP" <<'PY' || exit 1
import os, sqlite3, sys
db, tmp = sys.argv[1], sys.argv[2]
assert os.path.basename(db) == "bridge.db", db
assert not os.path.exists(os.path.join(tmp, "lane-queue.db")), "legacy db created"
con = sqlite3.connect(db)
tables = {r[0] for r in con.execute(
    "SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'merge_%'")}
for t in ("merge_queue", "merge_leases", "merge_lease_events", "merge_runs", "merge_meta"):
    assert t in tables, (t, sorted(tables))
rows = con.execute(
    "SELECT name, version FROM schema_migrations WHERE name LIKE '%_merge_queue'").fetchall()
assert len(rows) == 1, rows
name, version = rows[0]
assert name.endswith("_merge_queue") and version > 13, rows
q = con.execute("SELECT COUNT(*) FROM merge_queue").fetchone()[0]
runs = con.execute("SELECT COUNT(*) FROM merge_runs").fetchone()[0]
assert q >= 2 and runs >= 1, (q, runs)
print("UNIFIED_DB_OK migration=%s version=%s merge_queue_rows=%d merge_runs=%d" % (name, version, q, runs))
PY
say "SMOKE_OK"
