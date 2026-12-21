#!/usr/bin/env bash
# Acceptance for merge-source precheck (2026-12-20):
#   F2P: a source branch that does not exist on origin must be blocked before a
#        merge lane is enqueued, and the blocked attempt must be recorded.
#   P2P: an existing source branch still enqueues normally.
#   Settlement: a lane whose branch is not pushed must not settle.
# Usage: scripts/acceptance-merge-source-precheck-20261220.sh [repo-dir]
set -euo pipefail

repo="${1:-$(cd "$(dirname "$0")/.." && pwd)}"
repo="$(cd "$repo" && pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/merge-source-precheck.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

bin="$tmp/bridge"
go build -o "$bin" "$repo/cmd/bridge"

remote="$tmp/remote.git"
work="$tmp/work"
git init -q --bare "$remote"
git clone -q "$remote" "$work"
git -C "$work" config user.email "acceptance@example.invalid"
git -C "$work" config user.name "merge-source-precheck"
printf 'base\n' >"$work/base.txt"
git -C "$work" add base.txt
git -C "$work" commit -q -m base
git -C "$work" push -q origin HEAD:main
git -C "$work" checkout -q -b fix/exists
printf 'exists\n' >"$work/exists.txt"
git -C "$work" add exists.txt
git -C "$work" commit -q -m exists
git -C "$work" push -q -u origin fix/exists
git -C "$work" checkout -q main

record="$tmp/precheck.jsonl"
run_precheck() {
  local name="$1" source="$2" out="$tmp/$1.out" rc=0
  set +e
  "$bin" branch precheck -dir "$work" -remote origin -source "$source" \
    -record "$record" -dispatch-id "merge-batch-$name" -json >"$out" 2>"$tmp/$name.err"
  rc=$?
  set -e
  printf '%s\n' "$rc" >"$tmp/$name.rc"
  echo "=== PRECHECK $name source=$source rc=$rc ==="
  cat "$out" "$tmp/$name.err"
  return 0
}

run_precheck exists fix/exists
exists_rc=$(cat "$tmp/exists.rc")
python3 - "$tmp/exists.out" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
if not res.get("dispatchable") or not res["sources"][0].get("exists"):
    raise SystemExit("FAIL: existing source not reported exists: %r" % res)
PY
run_precheck missing fix/missing
missing_rc=$(cat "$tmp/missing.rc")
python3 - "$tmp/missing.out" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
if res.get("dispatchable") or res["sources"][0].get("exists"):
    raise SystemExit("FAIL: missing source not reported missing: %r" % res)
PY
echo "PRECHECK_EXISTS_RC=$exists_rc PRECHECK_MISSING_RC=$missing_rc"
[ "$exists_rc" -eq 0 ] || { echo "FAIL: existing source precheck rc=$exists_rc, want 0" >&2; exit 1; }
[ "$missing_rc" -eq 3 ] || { echo "FAIL: missing source precheck rc=$missing_rc, want 3 (blocked)" >&2; exit 1; }
if ! grep -q 'fix/missing' "$record"; then
  echo "FAIL: blocked source was not recorded in $record" >&2
  exit 1
fi

queue="$tmp/laneq.db"
ledger="$tmp/dispatch.jsonl"
record2="$tmp/enqueue.jsonl"
enqueue() {
  local name="$1" source="$2" rc=0
  set +e
  "$bin" laneq -db "$queue" -ledger "$ledger" enqueue -dispatch-id "merge-$name" \
    -agent pi -dir "$work" -prompt "merge $source" \
    -merge-source "$source" -merge-source-record "$record2" -json \
    >"$tmp/enq-$name.out" 2>"$tmp/enq-$name.err"
  rc=$?
  set -e
  printf '%s\n' "$rc" >"$tmp/enq-$name.rc"
  echo "=== ENQUEUE $name source=$source rc=$rc ==="
  cat "$tmp/enq-$name.out" "$tmp/enq-$name.err"
  return 0
}
enqueue missing fix/missing
enqueue exists fix/exists
missing_enq_rc=$(cat "$tmp/enq-missing.rc")
exists_enq_rc=$(cat "$tmp/enq-exists.rc")
echo "ENQUEUE_MISSING_RC=$missing_enq_rc ENQUEUE_EXISTS_RC=$exists_enq_rc"
[ "$missing_enq_rc" -eq 3 ] || { echo "FAIL: missing-source enqueue rc=$missing_enq_rc, want 3" >&2; exit 1; }
[ "$exists_enq_rc" -eq 0 ] || { echo "FAIL: existing-source enqueue rc=$exists_enq_rc, want 0" >&2; exit 1; }

list_json="$("$bin" laneq -db "$queue" -ledger "$ledger" list -json)"
echo "=== LANEQ LIST ==="
printf '%s\n' "$list_json"
python3 - "$list_json" <<'PY'
import json, sys
view = json.loads(sys.argv[1])
ids = [t.get("dispatch_id") for t in view.get("tickets", [])]
if "merge-missing" in ids:
    raise SystemExit("FAIL: missing-source merge lane was enqueued: %r" % ids)
if "merge-exists" not in ids:
    raise SystemExit("FAIL: existing-source merge lane was not enqueued: %r" % ids)
print("PASS: missing source blocked, existing source enqueued")
PY
if ! grep -q 'fix/missing' "$record2"; then
  echo "FAIL: blocked enqueue was not recorded in $record2" >&2
  exit 1
fi

# Settlement must refuse an unpushed branch (real git remote fixture).
go test "$repo/internal/lanelledger" -run '^TestSettleRefusesUnpushedBranch$' -count=1
echo "SETTLE_UNPUSHED_TEST_RC=0"
