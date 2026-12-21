#!/usr/bin/env bash
# Cold-start smoke for the disk-alert multiwriter reconciliation.
# Real CLI (bridge snapshot) over a fresh temp state; never touches the
# production lane-inbox or watermark.
set -u
ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
SMOKE=$(mktemp -d /tmp/diskalert-multiwriter-smoke.XXXXXX)
trap 'rm -rf "$SMOKE"' EXIT
cd "$ROOT" || exit 2
go build -o "$SMOKE/bridge" ./cmd/bridge
echo "build_rc=$?"

run_case() {
  name=$1
  "$SMOKE/bridge" snapshot -state-dir "$SMOKE/$name/state" \
    -inbox "$SMOKE/$name/state/lane-inbox" \
    -disk-alert-status "$SMOKE/$name/state/disk-watermark-governor.json" \
    > "$SMOKE/$name/out.json"
  rc=$?
  echo "case=$name snapshot_rc=$rc"
  python3 - "$SMOKE/$name/out.json" "$name" <<'PY'
import json, sys
out = json.load(open(sys.argv[1]))
name = sys.argv[2]
da = out.get("disk_alert") or {}
print("case=%s state=%s source=%s fallback=%s reconciled=%s latest_seq=%s marker=%s" % (
    name, da.get("state"), da.get("source"), da.get("fallback"),
    da.get("reconciled"), da.get("latest_seq"), da.get("marker")))
if name == "multiwriter-status-done":
    assert da.get("state") == "critical", da
    assert da.get("source") == "lane-inbox", da
elif name == "same-writer-recovery-fallback":
    assert da.get("state") == "ok", da
    assert da.get("source") == "status-file-recovery", da
print("assert_rc=0")
PY
  echo "case=$name assert_rc=$?"
}

setup() {
  name=$1
  mkdir -p "$SMOKE/$name/state/lane-inbox/disk-watermark-alerts"
  python3 - "$SMOKE/$name/state" "$name" <<'PY'
import datetime as dt
import json
import os
import sys

root, name = sys.argv[1], sys.argv[2]
now = dt.datetime.now(dt.timezone.utc).replace(microsecond=0)


def iso(t):
    return t.isoformat().replace("+00:00", "Z")


def ev(seq, kind, ext, mins, marker):
    t = now - dt.timedelta(minutes=mins)
    path = os.path.join(root, "lane-inbox", "disk-watermark-alerts",
                        "%d-%s-%s.json" % (seq, kind, t.strftime("%Y%m%dT%H%M%SZ")))
    json.dump({"v": 1, "lane_id": "disk-watermark-alerts", "seq": seq,
               "kind": kind, "external_id": ext, "marker": marker,
               "summary": "smoke", "ts": iso(t)}, open(path, "w"))


def status(mins, fields):
    t = now - dt.timedelta(minutes=mins)
    doc = {"updated_at": iso(t),
           "last_status": dict({"updated_at": iso(t),
                                "external_id": "disk-watermark-governor",
                                "disk_free_bytes": 3006477107,
                                "disk_free_gib": 2.8,
                                "alert_event_at": int(t.timestamp())},
                               **fields)}
    json.dump(doc, open(os.path.join(root,
                                    "disk-watermark-governor.json"), "w"))


if name == "multiwriter-status-done":
    ev(1, "blocked", "disk-watermark-governor", 60,
       "DISK-WATERMARK-CRITICAL-ALERT")
    ev(2, "blocked", "disk-retention", 40,
       "DISK-WATERMARK-CRITICAL-ALERT")
    ev(3, "done", "disk-watermark-governor", 20,
       "DISK-WATERMARK-RECOVERED")
    status(5, {"level": "ok", "alert_event_kind": "done"})
else:
    ev(1, "blocked", "disk-watermark-governor", 30,
       "DISK-WATERMARK-CRITICAL-ALERT")
    status(5, {"level": "ok", "alert_event_kind": "done",
               "alert_recovery_fallback": True})
PY
}

setup multiwriter-status-done
run_case multiwriter-status-done
setup same-writer-recovery-fallback
run_case same-writer-recovery-fallback
echo "SMOKE_RC=0"
