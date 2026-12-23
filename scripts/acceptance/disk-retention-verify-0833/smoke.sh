#!/usr/bin/env bash
# Acceptance smoke for the disk-retention verify lane (0833).
#
# Real CLI invocations of deploy/disk-retention.py against a disposable tree:
#   * tier criteria (normal/low/critical) driven through --disk-free-gib;
#   * dry-run leaves every data file unchanged;
#   * --apply without the policy ack is blocked (rc=2, no lock/state/heartbeat);
#   * --apply with the ack really archives a settled transcript, trims
#     session-backups and deletes a settled lane-inbox directory;
#   * the escape switch halts with zero writes.
#
# The repo policy is read-only input. Nothing outside the mktemp tree is
# written; no production data or configuration is touched.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
cd "$REPO" || exit 1
D=$(mktemp -d "${TMPDIR:-/tmp}/diskret0833-smoke.XXXXXX") || exit 1
trap 'rm -rf "$D"' EXIT

fail=0
check() { # <description> <command...>
  local label=$1; shift
  if "$@"; then printf 'SMOKE_OK %s\n' "$label"
  else printf 'SMOKE_FAIL %s\n' "$label"; fail=1; fi
}
field() { # <summary-file> <key>
  tail -1 "$1" | python3 -c 'import json,sys; print(json.load(sys.stdin).get(sys.argv[1],""))' "$2"
}

# ---- disposable fixture -------------------------------------------------
mkdir -p "$D/acp-transcripts" "$D/pi-sessions" "$D/session-backups" \
         "$D/session-git" "$D/lane-inbox/fixture-lane"
python3 - "$D/acp-transcripts/sess-old.jsonl" <<'PY'
import json, sys
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    fh.write(json.dumps({"kind": "session_start", "id": "fixture"}) + "\n")
    for i in range(200):
        fh.write(json.dumps({"kind": "message", "i": i, "text": "x" * 40}) + "\n")
    fh.write(json.dumps({"kind": "turn_end"}) + "\n")
PY
touch -d '30 days ago' "$D/acp-transcripts/sess-old.jsonl"
printf 'SETTLED-SESSIONS-MIGRATED\n' > "$D/session-backups/SETTLED-SESSIONS-MIGRATED"
for i in 1 2 3 4 5; do
  b="$D/session-backups/2026010$i-000000"
  mkdir -p "$b"
  head -c $((i * 100)) /dev/zero > "$b/data.bin"
  touch -d "$((10 + i)) days ago" "$b" "$b/data.bin"
done
printf '{"seq":1,"kind":"start","lane_id":"fixture-lane","summary":"fixture"}\n' \
  > "$D/lane-inbox/fixture-lane/1-start-20260101T000000Z.json"
printf '{"seq":2,"kind":"done","lane_id":"fixture-lane","branch":"fix/fixture","commit":"0123456789ab","marker":"FIXTURE-DONE"}\n' \
  > "$D/lane-inbox/fixture-lane/2-done-20260102T000000Z.json"
touch -d '10 days ago' "$D/lane-inbox/fixture-lane" "$D/lane-inbox/fixture-lane"/*.json
: > "$D/index.jsonl"
NOW=$(date +%s)
common=(--root "$D" --config deploy/disk-retention-policy.json
        --index "$D/index.jsonl" --lock "$D/lock" --state "$D/state.json"
        --shadow-records "$D/shadow.json" --now "$NOW" --no-alert
        --max-reclaim-bytes 1048576)

# Hash data files only: lock/state/shadow/out/err are the runner's side files.
tree_hash() {
  find "$D" -type f ! -name lock ! -name state.json ! -name shadow.json \
    ! -name 'out-*' ! -name 'err-*' -printf '%P %s %T@ %i\n' | sort | sha256sum | cut -d' ' -f1
}

# ---- 1. dry-run at all three tiers --------------------------------------
run_dry() { # <gib> <label> <tier> <archive-bool> <trim-backups-bool>
  local gib=$1 label=$2 tier=$3 arch=$4 trim=$5 out="$D/out-$2.jsonl" rc before after log
  before=$(tree_hash)
  python3 deploy/disk-retention.py "${common[@]}" --disk-free-gib "$gib" >"$out" 2>"$D/err-$2.txt"
  rc=$?
  after=$(tree_hash)
  log=$(field "$out" actions_log)
  printf 'DRYRUN %s RC=%s tier=%s mode=%s actions_log=%s\n' \
    "$label" "$rc" "$(field "$out" tier)" "$(field "$out" mode)" "$log"
  check "dryrun-$label-rc=0" test "$rc" -eq 0
  check "dryrun-$label-mode=dry-run" test "$(field "$out" mode)" = dry-run
  check "dryrun-$label-tier=$tier" test "$(field "$out" tier)" = "$tier"
  case "$log" in
    *"archive=$arch"*"trim_backups=$trim"*) check "dryrun-$label-actions" true ;;
    *) printf 'SMOKE_FAIL dryrun-%s-actions want archive=%s trim_backups=%s\n' "$label" "$arch" "$trim"; fail=1 ;;
  esac
  check "dryrun-$label-zero-write" test "$before" = "$after"
}

run_dry 20 normal normal True False
run_dry 9 low low True True
run_dry 8 critical critical True True
LANE_PLANNED=$(grep -c '"action": "delete-lane-inbox"' "$D/out-critical.jsonl" || true)
BACKUP_PLANNED=$(grep -c '"action": "delete-backup"' "$D/out-critical.jsonl" || true)
printf 'PLANNED critical lane_inbox=%s session_backups=%s shadow_would_delete=%s reclaimed_bytes=%s\n' \
  "$LANE_PLANNED" "$BACKUP_PLANNED" "$(field "$D/out-critical.jsonl" shadow_would_delete_count)" \
  "$(field "$D/out-critical.jsonl" reclaimed_bytes)"

# ---- 2. apply gate blocked: rc=2 and zero writes ------------------------
rm -f "$D/lock" "$D/state.json" "$D/hb-blocked.json"
before=$(tree_hash)
python3 deploy/disk-retention.py "${common[@]}" --disk-free-gib 8.0 \
  --apply --heartbeat "$D/hb-blocked.json" >"$D/out-gate.jsonl" 2>"$D/err-gate.txt"
rc=$?
after=$(tree_hash)
printf 'APPLY_GATE_BLOCKED RC=%s apply_gate=%s reason=%s mode=%s halted=%s\n' \
  "$rc" "$(field "$D/out-gate.jsonl" apply_gate)" "$(field "$D/out-gate.jsonl" apply_gate_reason)" \
  "$(field "$D/out-gate.jsonl" mode)" "$(field "$D/out-gate.jsonl" halted)"
check gate-blocked-rc=2 test "$rc" -eq 2
check gate-blocked-no-lock-state-heartbeat \
  test ! -e "$D/lock" -a ! -e "$D/state.json" -a ! -e "$D/hb-blocked.json"
check gate-blocked-zero-write test "$before" = "$after"

# ---- 3. real apply on the disposable tree -------------------------------
python3 deploy/disk-retention.py "${common[@]}" --disk-free-gib 8.0 \
  --apply --apply-ack keeper-reviewed-dryrun >"$D/out-apply.jsonl" 2>"$D/err-apply.txt"
rc=$?
LEFT_BACKUPS=$(ls -d "$D/session-backups"/2026* 2>/dev/null | wc -l)
printf 'APPLY RC=%s mode=%s apply_gate=%s actions=%s skipped=%s reclaimed_bytes=%s backups_left=%s\n' \
  "$rc" "$(field "$D/out-apply.jsonl" mode)" "$(field "$D/out-apply.jsonl" apply_gate)" \
  "$(field "$D/out-apply.jsonl" actions)" "$(field "$D/out-apply.jsonl" skipped)" \
  "$(field "$D/out-apply.jsonl" reclaimed_bytes)" "$LEFT_BACKUPS"
check apply-rc=0 test "$rc" -eq 0
check apply-mode=apply test "$(field "$D/out-apply.jsonl" mode)" = apply
check apply-transcript-archived test ! -e "$D/acp-transcripts/sess-old.jsonl"
check apply-archive-written bash -c 'ls "$1"/*.jsonl.gz >/dev/null 2>&1' _ "$D/acp-transcripts"
check "apply-backups-remaining=$LEFT_BACKUPS" test "$LEFT_BACKUPS" -eq $((5 - BACKUP_PLANNED))
check apply-lane-inbox-deleted test ! -d "$D/lane-inbox/fixture-lane"
check apply-state-index-written test -s "$D/state.json" -a -s "$D/index.jsonl"

# ---- 4. escape switch: zero writes --------------------------------------
rm -f "$D/lock" "$D/state.json"
before=$(tree_hash)
BRIDGE_DISK_RETENTION_DISABLED=1 python3 deploy/disk-retention.py "${common[@]}" \
  --disk-free-gib 8.0 --apply --apply-ack keeper-reviewed-dryrun \
  >"$D/out-escape.jsonl" 2>"$D/err-escape.txt"
rc=$?
after=$(tree_hash)
printf 'ESCAPE RC=%s escape=%s halted=%s mode=%s reclaimed_bytes=%s\n' \
  "$rc" "$(field "$D/out-escape.jsonl" escape)" "$(field "$D/out-escape.jsonl" halted)" \
  "$(field "$D/out-escape.jsonl" mode)" "$(field "$D/out-escape.jsonl" reclaimed_bytes)"
check escape-rc=0 test "$rc" -eq 0
check escape-halted test "$(field "$D/out-escape.jsonl" halted)" = True
check escape-zero-write test "$before" = "$after"

# ---- 5. measured statvfs criteria (no injection) ------------------------
before=$(tree_hash)
python3 deploy/disk-retention.py "${common[@]}" --disk-path "$D" \
  >"$D/out-realdf.jsonl" 2>"$D/err-realdf.txt"
rc=$?
after=$(tree_hash)
printf 'REAL_DF RC=%s tier=%s free_source=%s free_bytes=%s mode=%s\n' \
  "$rc" "$(field "$D/out-realdf.jsonl" tier)" "$(field "$D/out-realdf.jsonl" free_source)" \
  "$(field "$D/out-realdf.jsonl" free_bytes)" "$(field "$D/out-realdf.jsonl" mode)"
check realdf-rc=0 test "$rc" -eq 0
check realdf-mode=dry-run test "$(field "$D/out-realdf.jsonl" mode)" = dry-run
check realdf-zero-write test "$before" = "$after"

printf 'SMOKE_RESULT=%s\n' "$([ "$fail" -eq 0 ] && echo PASS || echo FAIL)"
exit "$fail"
