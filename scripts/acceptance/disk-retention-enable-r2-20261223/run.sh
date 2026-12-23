#!/usr/bin/env bash
# Disposable acceptance for disk-retention enable R2 wiring.
#
# Real retention run (installed apply line, isolated HOME/tree), implicit
# freshness check, then systemd timer activation/check with a fake systemctl
# (this executor has no running user systemd). No production path is touched.
set -euo pipefail

REPO=$(cd "$(dirname "$0")/../../.." && pwd)
INSTALLER="$REPO/deploy/disk-retention-cron/install.sh"
ACK=keeper-reviewed-dryrun
SMOKE=$(mktemp -d "${TMPDIR:-/tmp}/disk-retention-enable-r2.XXXXXX")
trap 'if [ "${KEEP:-0}" = 1 ]; then echo "KEEP_DIR=$SMOKE"; else rm -rf "$SMOKE"; fi' EXIT

HOME_DIR="$SMOKE/home"
STATE="$HOME_DIR/.local/state/bridge"
TRANSCRIPTS="$HOME_DIR/.local/share/codeg/acp-transcripts/agent"
BACKUPS="$HOME_DIR/.local/state/colab-lab/session-backups"
CRON="$SMOKE/cron.d/bridge-disk-retention"
LOG="$STATE/disk-retention.log"
mkdir -p "$TRANSCRIPTS" "$BACKUPS" "$STATE" "$SMOKE/tmp"

python3 - "$TRANSCRIPTS/settled-old.jsonl" <<'PY'
import json
import sys
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    fh.write(json.dumps({"v": 1, "sessionId": "s1"}) + "\n")
    for i in range(40):
        fh.write(json.dumps({"kind": "progress", "i": i, "pad": "x" * 120}) + "\n")
    fh.write(json.dumps({"kind": "turn_end"}) + "\n")
PY
touch -d '30 days ago' "$TRANSCRIPTS/settled-old.jsonl"
for i in $(seq 10 19); do
  d="$BACKUPS/202612${i}-000000"
  mkdir -p "$d"
  head -c 4096 /dev/zero >"$d/payload.bin"
done
printf 'ok\n' >"$BACKUPS/SETTLED-SESSIONS-MIGRATED"

echo "== install apply cron (temp target) =="
bash "$INSTALLER" --enable --apply --apply-ack "$ACK" \
  --cron-file "$CRON" --log "$LOG"

LINE=$(grep -vE '^[[:space:]]*(#|$|[A-Za-z_]+=)' "$CRON" | tail -1)
CMD=$(printf '%s\n' "$LINE" | awk '{$1=$2=$3=$4=$5=$6=""; sub(/^ +/, ""); print}')
CMD=${CMD%%>>*}
CMD=${CMD//\/home\/collin\/bridge/$REPO}
CMD=${CMD//\/home\/collin/$HOME_DIR}
read -r -a ARGV <<<"$CMD"

echo "== real apply run from installed line =="
HOME="$HOME_DIR" TMPDIR="$SMOKE/tmp" "${ARGV[@]}" \
  --index "$SMOKE/index.jsonl" --lock "$SMOKE/retention.lock" \
  --state "$SMOKE/state.json" --disk-free-gib 8.0 \
  --lane-inbox-root "$STATE/lane-inbox" >"$SMOKE/apply.out" 2>&1
APPLY_RC=$?
echo "APPLY_RC=$APPLY_RC"
tail -n 1 "$SMOKE/apply.out"

python3 - "$SMOKE/apply.out" "$BACKUPS" <<'PY'
import json
import sys
from pathlib import Path
events = []
for line in Path(sys.argv[1]).read_text(encoding="utf-8", errors="replace").splitlines():
    try:
        events.append(json.loads(line))
    except Exception:
        pass
sums = [e for e in events if e.get("event") == "summary"]
assert sums, "no summary"
s = sums[-1]
assert s.get("mode") == "apply", s
assert s.get("apply_gate") == "passed", s
assert s.get("reclaimed_bytes", 0) > 0, s
kept = [d for d in Path(sys.argv[2]).iterdir()
        if d.is_dir() and d.name.startswith("202612")]
assert len(kept) == 3, sorted(d.name for d in kept)
print("ASSERT ok mode=apply reclaimed=%s backups=%d" %
      (s.get("reclaimed_bytes"), len(kept)))
PY

echo "== apply check without --require-fresh must pass only with a real apply heartbeat =="
# The installed cron line spells the production HOME; point the check at the
# disposable heartbeat explicitly (same override operators use for audits).
bash "$INSTALLER" --check --apply --apply-ack "$ACK" \
  --cron-file "$CRON" --log "$LOG" --no-smoke \
  --heartbeat "$STATE/disk-retention-heartbeat.json"
CHECK_OK_RC=$?
echo "CHECK_WITH_HEARTBEAT_RC=$CHECK_OK_RC"

mv "$STATE/disk-retention-heartbeat.json" "$SMOKE/heartbeat.saved"
set +e
bash "$INSTALLER" --check --apply --apply-ack "$ACK" \
  --cron-file "$CRON" --log "$LOG" --no-smoke \
  --heartbeat "$STATE/disk-retention-heartbeat.json" >"$SMOKE/check-missing.out" 2>&1
CHECK_MISSING_RC=$?
set -e
echo "CHECK_MISSING_HEARTBEAT_RC=$CHECK_MISSING_RC"
grep -m1 'heartbeat missing' "$SMOKE/check-missing.out" || true
[ "$CHECK_MISSING_RC" -ne 0 ]
mv "$SMOKE/heartbeat.saved" "$STATE/disk-retention-heartbeat.json"

echo "== systemd owner: timer activation + %h heartbeat + active timer check =="
FAKEBIN="$SMOKE/bin"
mkdir -p "$FAKEBIN"
cat >"$FAKEBIN/systemctl" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >> "$SMOKE/systemctl.log"
exit 0
EOF
chmod 0755 "$FAKEBIN/systemctl"
UNIT_DIR="$HOME_DIR/.config/systemd/user"
PATH="$FAKEBIN:$PATH" HOME="$HOME_DIR" bash "$INSTALLER" --enable --apply \
  --apply-ack "$ACK" --systemd-dir "$UNIT_DIR" >"$SMOKE/systemd-enable.out" 2>&1
grep -q -- '--user daemon-reload' "$SMOKE/systemctl.log"
grep -q -- '--user enable --now bridge-disk-retention.timer' "$SMOKE/systemctl.log"
PATH="$FAKEBIN:$PATH" HOME="$HOME_DIR" bash "$INSTALLER" --check --apply \
  --apply-ack "$ACK" --systemd-dir "$UNIT_DIR" --no-smoke >"$SMOKE/systemd-check.out" 2>&1
grep -q 'timer active: bridge-disk-retention.timer' "$SMOKE/systemd-check.out"
grep -q 'heartbeat fresh:' "$SMOKE/systemd-check.out"
echo "SYSTEMD_TIMER_SMOKE_RC=0"

echo "SMOKE_RC=0"
