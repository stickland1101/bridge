#!/usr/bin/env bash
# Acceptance/smoke for merge-lane source deletion (2026-12-22):
#   - real bare remote + real `git merge --no-ff` merge shape
#   - real built `bridge branch cleanup` binary deletes merged sources and
#     verifies absence with `git ls-remote` (source branch really gone)
#   - multi-source batch catches every source (no silent漏删)
#   - broker-style delete-denied (403 hook) leaves branch + records pending JSONL
#   - unmerged source refused + recorded; crawl/in-flight protected never touched
# Usage: scripts/acceptance-merge-lane-delete-branch-20261222.sh [repo-dir]
set -euo pipefail

repo="${1:-$(cd "$(dirname "$0")/.." && pwd)}"
repo="$(cd "$repo" && pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/merge-lane-delete-branch.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

bin="$tmp/bridge"
go build -o "$bin" "$repo/cmd/bridge"
echo "BUILD_BRIDGE_RC=0"

remote="$tmp/remote.git"
work="$tmp/work"
git init -q --bare "$remote"
git init -q "$work"
git -C "$work" config user.name "merge-lane-smoke"
git -C "$work" config user.email "merge-lane-smoke@example.invalid"
printf 'base\n' >"$work/base.txt"
git -C "$work" add base.txt
git -C "$work" commit -q -m base
git -C "$work" branch -M beta
git -C "$work" remote add origin "$remote"
git -C "$work" push -q origin beta

make_source() {
  local name="$1"
  git -C "$work" checkout -q -b "$name" beta
  printf '%s\n' "$name" >"$work/$(printf '%s' "$name" | tr '/' '-').txt"
  git -C "$work" add .
  git -C "$work" commit -q -m "$name"
  git -C "$work" push -q -u origin "$name"
}
merge_source() {
  local name="$1"
  git -C "$work" checkout -q beta
  git -C "$work" merge -q --no-ff "$name" -m "merge $name"
  git -C "$work" push -q origin beta
}

make_source fix/smoke-a
merge_source fix/smoke-a
make_source fix/smoke-b
merge_source fix/smoke-b
make_source fix/smoke-denied
merge_source fix/smoke-denied
make_source fix/smoke-unmerged
make_source crawl/topic
make_source in-flight/lane-1

# Reject deletion of fix/smoke-denied with a broker-shaped delete-denied error.
mkdir -p "$remote/hooks"
cat >"$remote/hooks/pre-receive" <<'HOOK'
#!/bin/sh
while read old new ref; do
  if [ "$ref" = "refs/heads/fix/smoke-denied" ] && [ "$new" = "0000000000000000000000000000000000000000" ]; then
    echo "remote: {\"code\":\"delete-denied\",\"hint\":\"merge-lane smoke denial\"}" >&2
    exit 1
  fi
done
exit 0
HOOK
chmod 0755 "$remote/hooks/pre-receive"
git -C "$work" checkout -q beta

record="$tmp/cleanup-ledger.jsonl"
run_cleanup() {
  local name="$1" sources="$2" out rc=0
  out="$tmp/$name.out"
  set +e
  "$bin" branch cleanup -dir "$work" -remote origin -source "$sources" \
    -merged-into beta -record "$record" \
    -dispatch-id "smoke-$name" -lane-id "lane-merge-lane-delete-branch-20261222" \
    -json >"$out" 2>"$tmp/$name.err"
  rc=$?
  set -e
  printf '%s\n' "$rc" >"$tmp/$name.rc"
  echo "=== CLEANUP $name sources=$sources rc=$rc ==="
  cat "$out" "$tmp/$name.err"
  return 0
}

run_cleanup merge fix/smoke-a,fix/smoke-b
merge_rc=$(cat "$tmp/merge.rc")
python3 - "$tmp/merge.out" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
results = res.get("results") or []
if not res.get("ok") or res.get("exit_code") != 0 or len(results) != 2:
    raise SystemExit("FAIL: merge batch result %r" % res)
for item in results:
    if item.get("status") != "deleted" or not item.get("deleted") or not item.get("verified_absent"):
        raise SystemExit("FAIL: source not deleted+verified %r" % item)
print("PASS: merged sources deleted and ls-remote verified absent")
PY
if [ -s "$record" ]; then
  echo "FAIL: successful merge cleanup wrote failure ledger:" >&2
  cat "$record" >&2
  exit 1
fi
for src in fix/smoke-a fix/smoke-b; do
  advertised="$(git -C "$work" ls-remote --heads origin "refs/heads/$src")"
  echo "LS_REMOTE_ABSENT $src=$(printf '%q' "$advertised")"
  [ -z "$advertised" ] || { echo "FAIL: $src still advertised" >&2; exit 1; }
done

run_cleanup mixed fix/smoke-denied,fix/smoke-unmerged,crawl/topic,in-flight/lane-1
mixed_rc=$(cat "$tmp/mixed.rc")
python3 - "$tmp/mixed.out" <<'PY'
import json, sys
res = json.load(open(sys.argv[1]))
results = res.get("results") or []
want = ["pending-delete-denied", "skipped-not-merged", "skipped-protected", "skipped-protected"]
if res.get("ok") or res.get("exit_code") != 4 or len(results) != len(want):
    raise SystemExit("FAIL: mixed batch result %r" % res)
for item, status in zip(results, want):
    if item.get("status") != status:
        raise SystemExit("FAIL: got %r want %r" % (item, status))
denied = results[0]
if denied.get("denial_code") != "delete-denied" or not denied.get("post_delete_tip"):
    raise SystemExit("FAIL: denied result missing evidence %r" % denied)
print("PASS: pending denied + unmerged refused + crawl/in-flight protected")
PY
for src in fix/smoke-denied fix/smoke-unmerged crawl/topic in-flight/lane-1; do
  advertised="$(git -C "$work" ls-remote --heads origin "refs/heads/$src")"
  echo "LS_REMOTE_KEPT $src=$(printf '%q' "$advertised")"
  [ -n "$advertised" ] || { echo "FAIL: $src was deleted" >&2; exit 1; }
done
python3 - "$record" <<'PY'
import json, sys
lines = [json.loads(x) for x in open(sys.argv[1]) if x.strip()]
kinds = [x["kind"] for x in lines]
if kinds != ["branch-delete-pending", "branch-delete-refused"]:
    raise SystemExit("FAIL: ledger kinds %r" % kinds)
if lines[0]["source_ref"] != "refs/heads/fix/smoke-denied" or lines[0]["denial_code"] != "delete-denied":
    raise SystemExit("FAIL: pending record %r" % lines[0])
if lines[1]["source_ref"] != "refs/heads/fix/smoke-unmerged" or lines[1]["status"] != "skipped-not-merged":
    raise SystemExit("FAIL: refused record %r" % lines[1])
if any("crawl/topic" in str(x) or "in-flight/lane-1" in str(x) for x in lines):
    raise SystemExit("FAIL: protected branch recorded as cleanup debt")
print("PASS: failure ledger has pending+refused only")
PY

echo "CLEANUP_MERGE_RC=$merge_rc CLEANUP_MIXED_RC=$mixed_rc"
[ "$merge_rc" -eq 0 ] || { echo "FAIL: merge cleanup rc=$merge_rc want 0" >&2; exit 1; }
[ "$mixed_rc" -eq 4 ] || { echo "FAIL: mixed cleanup rc=$mixed_rc want 4" >&2; exit 1; }
echo "ACCEPTANCE_MERGE_LANE_DELETE_BRANCH_OK"
