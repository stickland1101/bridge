#!/usr/bin/env bash
# Real disposable-root retention round smoke for R2 (apply mode).
# Creates only under $SMOKE_DIR, runs the production wrapper with explicit
# ack and --skip-images, and asserts reclamation + 0600 df/reclaimed evidence.
set -euo pipefail

REPO=$(cd "$(dirname "$0")/../../.." && pwd)
SMOKE_DIR=${SMOKE_DIR:-$(mktemp -d /tmp/disk-retention-apply-r2.XXXXXX)}
SMOKE_NOW=${SMOKE_NOW:-1797975000} # 2026-12-22 21:30:00 UTC (before 2026-12-28 exit)
ACK=keeper-reviewed-dryrun

rm -rf "$SMOKE_DIR"
mkdir -p "$SMOKE_DIR/tree/acp-transcripts/a" "$SMOKE_DIR/tree/session-backups" "$SMOKE_DIR/lane-inbox"
chmod 700 "$SMOKE_DIR"

python3 - "$SMOKE_DIR/tree" "$SMOKE_NOW" <<'PY'
import json
import os
import sys
from pathlib import Path

tree = Path(sys.argv[1])
now = int(sys.argv[2])

# One settled old transcript (~9 KiB plain, compresses to a few hundred bytes).
p = tree / "acp-transcripts" / "a" / "old.jsonl"
with open(p, "w", encoding="utf-8") as fh:
    fh.write(json.dumps({"v": 1, "sessionId": "old"}) + "\n")
    for i in range(20):
        fh.write(json.dumps({"kind": "progress", "i": i, "pad": "x" * 400}) + "\n")
    fh.write(json.dumps({"kind": "turn_end", "n": 20}) + "\n")
os.utime(p, (now - 40 * 86400, now - 40 * 86400))

# Five small settled backups; max_count=3 should trim the two oldest.
backups = tree / "session-backups"
(backups / "SETTLED-SESSIONS-MIGRATED").write_text(
    "settled-sessions-migrated: smoke\n", encoding="utf-8")
for i in range(5):
    d = backups / ("202612%02d-000000" % (18 + i))
    d.mkdir()
    payload = d / "payload.bin"
    payload.write_bytes(bytes([65 + i]) * 4096)
    age_h = 1 + (4 - i)  # 5h oldest .. 1h newest, all under 24h
    ts = now - age_h * 3600
    os.utime(d, (ts, ts))
    os.utime(payload, (ts, ts))
os.utime(backups, (now, now))
PY

set +e
python3 "$REPO/deploy/retention-apply-prod.py" \
  --config "$REPO/deploy/disk-retention-policy.json" \
  --root "$SMOKE_DIR/tree" \
  --index "$SMOKE_DIR/index.jsonl" \
  --lock "$SMOKE_DIR/retention.lock" \
  --state "$SMOKE_DIR/state.json" \
  --heartbeat "$SMOKE_DIR/heartbeat.json" \
  --lane-inbox-root "$SMOKE_DIR/lane-inbox" \
  --bridge-db "$SMOKE_DIR/bridge.db" \
  --bridge-bin "$SMOKE_DIR/no-bridge-bin" \
  --df-path "$SMOKE_DIR" \
  --disk-free-gib 9.0 \
  --now "$SMOKE_NOW" \
  --apply --apply-ack "$ACK" \
  --skip-images --no-alert \
  --evidence "$SMOKE_DIR/evidence.json" \
  >"$SMOKE_DIR/run.jsonl" 2>"$SMOKE_DIR/run.err"
RC=$?
set -e

python3 - "$SMOKE_DIR" "$RC" <<'PY'
import json
import os
import stat
import sys
from pathlib import Path

smoke = Path(sys.argv[1])
rc = int(sys.argv[2])
events = []
for line in (smoke / "run.jsonl").read_text(encoding="utf-8").splitlines():
    line = line.strip()
    if line:
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
summary = [e for e in events if e.get("event") == "summary"]
assert rc == 0, "smoke rc=%d stderr=%s" % (
    rc, (smoke / "run.err").read_text(encoding="utf-8")[-800:])
assert summary, "missing wrapper summary event"
summary = summary[-1]
evidence_path = smoke / "evidence.json"
assert evidence_path.exists(), "missing evidence JSON"
assert stat.S_IMODE(evidence_path.stat().st_mode) == 0o600, "evidence mode != 0600"
evidence = json.loads(evidence_path.read_text(encoding="utf-8"))
disk = evidence.get("disk", {}).get("summary", {})
plain = smoke / "tree" / "acp-transcripts" / "a" / "old.jsonl"
gz = Path(str(plain) + ".gz")
assert not plain.exists() and gz.exists(), "old transcript not archived+removed"
remaining = sorted(p.name for p in (smoke / "tree" / "session-backups").iterdir()
                   if p.is_dir())
assert len(remaining) == 3, "expected 3 backups after trim, got %r" % remaining
reclaimed = int(summary.get("reclaimed_bytes", 0))
assert reclaimed > 0, "no reclaimed bytes"
assert int(disk.get("reclaimed_bytes", 0)) == reclaimed
assert disk.get("mode") == "apply" and disk.get("apply_gate") == "passed"
assert disk.get("retention_exit", {}).get("expired") is False
df = evidence.get("df", {})
assert "before" in df and "after" in df and "delta_free_bytes" in df
out = {
    "smoke_dir": str(smoke),
    "command_rc": rc,
    "mode": summary.get("mode"),
    "apply_gate": disk.get("apply_gate"),
    "reclaimed_bytes": reclaimed,
    "actions": disk.get("actions"),
    "action_events": [e.get("action") for e in events
                      if e.get("event") == "action"],
    "transcript_plain_removed": True,
    "transcript_gz_bytes": gz.stat().st_size,
    "session_backups_remaining": remaining,
    "evidence": str(evidence_path),
    "evidence_mode": oct(stat.S_IMODE(evidence_path.stat().st_mode)),
    "df_before_free_bytes": df["before"]["free_bytes"],
    "df_after_free_bytes": df["after"]["free_bytes"],
    "df_delta_free_bytes": df["delta_free_bytes"],
    "heartbeat_mode": json.loads((smoke / "heartbeat.json").read_text(
        encoding="utf-8")).get("mode"),
    "retention_exit": disk.get("retention_exit"),
}
print("SMOKE_JSON=" + json.dumps(out, ensure_ascii=False, sort_keys=True))
PY

echo "SMOKE_RC=$RC SMOKE_DIR=$SMOKE_DIR"
