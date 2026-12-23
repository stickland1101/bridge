#!/usr/bin/env bash
# Real disposable-root smoke for the retention apply manifest slice.
# Runs the production wrapper -> modified deploy/disk-retention.py twice:
#   1) dry-run writes a reviewed 0600 planned manifest with per-item rollback;
#   2) apply reuses that manifest (--expect-manifest), reconciles the plan
#      digest/items, then completes with applied bytes == planned bytes;
#   3) escape switch stays default-off and fully inert (no manifest/tree writes).
# No production path is touched; everything lives under $SMOKE_DIR.
set -euo pipefail

REPO=$(cd "$(dirname "$0")/../../.." && pwd)
SMOKE_DIR=${SMOKE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/disk-retention-manifest.XXXXXX")}
SMOKE_NOW=${SMOKE_NOW:-1797975000} # 2026-12-22 21:30 UTC, before 2026-12-28 hard exit
ACK=keeper-reviewed-dryrun
MANIFEST="$SMOKE_DIR/apply-manifest.json"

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

p = tree / "acp-transcripts" / "a" / "old.jsonl"
with open(p, "w", encoding="utf-8") as fh:
    fh.write(json.dumps({"v": 1, "sessionId": "manifest-smoke"}) + "\n")
    for i in range(20):
        fh.write(json.dumps({"kind": "progress", "i": i, "pad": "x" * 400}) + "\n")
    fh.write(json.dumps({"kind": "turn_end", "n": 20}) + "\n")
os.utime(p, (now - 40 * 86400, now - 40 * 86400))

backups = tree / "session-backups"
(backups / "SETTLED-SESSIONS-MIGRATED").write_text(
    "settled-sessions-migrated: manifest smoke\n", encoding="utf-8")
for i in range(5):
    d = backups / ("202612%02d-000000" % (18 + i))
    d.mkdir()
    payload = d / "payload.bin"
    payload.write_bytes(bytes([65 + i]) * 4096)
    ts = now - (5 - i) * 3600
    os.utime(d, (ts, ts))
    os.utime(payload, (ts, ts))
os.utime(backups, (now, now))
PY

TREE_DIGEST_BEFORE=$(python3 - "$SMOKE_DIR/tree" <<'PY'
import hashlib, sys
from pathlib import Path
h = hashlib.sha256()
for p in sorted(Path(sys.argv[1]).rglob("*")):
    h.update(str(p.relative_to(sys.argv[1])).encode())
    h.update(p.read_bytes() if p.is_file() else b"<dir>")
print(h.hexdigest())
PY
)

run_wrapper() {
  local tag=$1; shift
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
    --skip-images --no-alert \
    --apply-manifest "$MANIFEST" \
    --evidence "$SMOKE_DIR/evidence-$tag.json" \
    "$@" >"$SMOKE_DIR/$tag.jsonl" 2>"$SMOKE_DIR/$tag.err"
}

set +e
run_wrapper dry
DRY_RC=$?
set -e

python3 - "$SMOKE_DIR" "$MANIFEST" "$TREE_DIGEST_BEFORE" <<'PY'
import hashlib, json, stat, sys
from pathlib import Path
smoke, manifest = Path(sys.argv[1]), Path(sys.argv[2])
h = hashlib.sha256()
for p in sorted((smoke / "tree").rglob("*")):
    h.update(str(p.relative_to(smoke / "tree")).encode())
    h.update(p.read_bytes() if p.is_file() else b"<dir>")
assert h.hexdigest() == sys.argv[3], "dry-run mutated tree"
doc = json.loads(manifest.read_text(encoding="utf-8"))
assert doc["schema"] == "bridge-disk-retention-apply-manifest/v1", doc
assert doc["mode"] == "dry-run" and doc["phase"] == "planned", doc
assert len(doc["plan_sha256"]) == 64, doc
assert stat.S_IMODE(manifest.stat().st_mode) == 0o600, oct(manifest.stat().st_mode)
assert doc["items"] and all(
    i["reclaimable"] and i["rollback"] and i["recovery"]
    for i in doc["items"]), doc["items"]
assert doc["safety"]["in_flight"] >= 0 and doc["safety"]["not_expired"] >= 0
print("DRY_MANIFEST_OK items=%d planned_bytes=%d sha=%s" %
      (len(doc["items"]), doc["summary"]["planned_bytes"], doc["plan_sha256"][:12]))
PY

set +e
run_wrapper apply --apply --apply-ack "$ACK" --expect-manifest "$MANIFEST"
APPLY_RC=$?
set -e

python3 - "$SMOKE_DIR" "$MANIFEST" "$APPLY_RC" <<'PY'
import json, stat, sys
from pathlib import Path
smoke, manifest = Path(sys.argv[1]), Path(sys.argv[2])
apply_rc = int(sys.argv[3])
assert apply_rc == 0, "apply rc=%d stderr=%s" % (
    apply_rc, (smoke / "apply.err").read_text(encoding="utf-8")[-800:])
dry = json.loads((smoke / "evidence-dry.json").read_text(encoding="utf-8"))
apply_ev = json.loads((smoke / "evidence-apply.json").read_text(encoding="utf-8"))
doc = json.loads(manifest.read_text(encoding="utf-8"))
assert doc["mode"] == "apply" and doc["phase"] == "completed", doc
assert doc["plan_sha256"] == dry["apply_manifest"]["plan_sha256"], doc
rec = doc["reconcile"]
assert rec["matched"] is True and rec["same_caliber"] is True, rec
assert rec["expected_plan_sha256"] == rec["actual_plan_sha256"] == doc["plan_sha256"], rec
assert all(i.get("applied") is True for i in doc["items"]), doc["items"]
s = doc["summary"]
assert s["planned_count"] == s["applied_count"] == len(doc["items"]), s
assert s["planned_bytes"] == s["applied_bytes"] == s["reclaimed_bytes"], s
assert stat.S_IMODE((smoke / "evidence-apply.json").stat().st_mode) == 0o600
assert apply_ev["apply_manifest"]["path"] == str(manifest), apply_ev["apply_manifest"]
assert apply_ev["apply_manifest"]["plan_sha256"] == doc["plan_sha256"]
assert apply_ev["apply_manifest"]["reconcile"]["matched"] is True
assert apply_ev["disk"]["summary"]["manifest_path"] == str(manifest)
plain = smoke / "tree" / "acp-transcripts" / "a" / "old.jsonl"
assert not plain.exists() and Path(str(plain) + ".gz").exists()
kept = sorted(p.name for p in (smoke / "tree" / "session-backups").iterdir()
              if p.is_dir() and p.name.startswith("202612"))
assert len(kept) == 3, kept
print("APPLY_MANIFEST_OK items=%d reclaimed=%d backups=%s" %
      (len(doc["items"]), s["reclaimed_bytes"], ",".join(kept)))
PY

TREE_DIGEST_AFTER_APPLY=$(python3 - "$SMOKE_DIR/tree" <<'PY'
import hashlib, sys
from pathlib import Path
h = hashlib.sha256()
for p in sorted(Path(sys.argv[1]).rglob("*")):
    h.update(str(p.relative_to(sys.argv[1])).encode())
    h.update(p.read_bytes() if p.is_file() else b"<dir>")
print(h.hexdigest())
PY
)
ESC_MANIFEST="$SMOKE_DIR/escape-manifest.json"
set +e
BRIDGE_DISK_RETENTION_DISABLED=1 python3 "$REPO/deploy/retention-apply-prod.py" \
  --config "$REPO/deploy/disk-retention-policy.json" \
  --root "$SMOKE_DIR/tree" --index "$SMOKE_DIR/index.jsonl" \
  --lock "$SMOKE_DIR/retention.lock" --state "$SMOKE_DIR/state.json" \
  --heartbeat "$SMOKE_DIR/heartbeat.json" --lane-inbox-root "$SMOKE_DIR/lane-inbox" \
  --bridge-db "$SMOKE_DIR/bridge.db" --bridge-bin "$SMOKE_DIR/no-bridge-bin" \
  --df-path "$SMOKE_DIR" --disk-free-gib 9.0 --now "$SMOKE_NOW" \
  --skip-images --no-alert --apply-manifest "$ESC_MANIFEST" \
  --apply --apply-ack "$ACK" >"$SMOKE_DIR/escape.jsonl" 2>"$SMOKE_DIR/escape.err"
ESC_RC=$?
set -e

python3 - "$SMOKE_DIR" "$ESC_MANIFEST" "$ESC_RC" "$TREE_DIGEST_AFTER_APPLY" <<'PY'
import hashlib, json, sys
from pathlib import Path
smoke, manifest, esc_rc = Path(sys.argv[1]), Path(sys.argv[2]), int(sys.argv[3])
assert esc_rc == 0, esc_rc
events = [json.loads(l) for l in (smoke / "escape.jsonl").read_text(
    encoding="utf-8").splitlines() if l.strip()]
s = [e for e in events if e.get("event") == "summary"][-1]
assert s["escape"] == "on" and s["halted"] is True and s["writes"] == 0, s
assert not manifest.exists(), "escape wrote manifest"
h = hashlib.sha256()
for p in sorted((smoke / "tree").rglob("*")):
    h.update(str(p.relative_to(smoke / "tree")).encode())
    h.update(p.read_bytes() if p.is_file() else b"<dir>")
assert h.hexdigest() == sys.argv[4], "escape mutated tree"
print("ESCAPE_OK rc=0 escape=on halted=true writes=0 manifest_absent=true")
PY

echo "SMOKE_RC=0 SMOKE_DIR=$SMOKE_DIR"
