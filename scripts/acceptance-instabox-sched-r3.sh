#!/usr/bin/env bash
# Acceptance for the InstaBox scheduler-entry shadow experiment (r3).
# Real bridge binary + real SQLite rows; no network, no credentials.
set -euo pipefail

repo=${1:-$(cd "$(dirname "$0")/.." && pwd)}
tmp=${TMPDIR:-/tmp}/ibx-r3-accept-$$
mkdir -p "$tmp"
trap 'rm -rf "$tmp"' EXIT
bin=$tmp/bridge
db=$tmp/bridge.db

echo "CHECK build"
(cd "$repo" && go build -o "$bin" ./cmd/bridge)

echo "CHECK register two candidates (one will have usage, one will not)"
"$bin" sched ibx-shadow register -db "$db" -backend ibx-keep -source instabox -runtime-kind instabox
"$bin" sched ibx-shadow register -db "$db" -backend ibx-drop -source instabox -runtime-kind instabox
"$bin" sched ibx-shadow record -db "$db" -backend ibx-keep \
	-sessions 2 -max-sessions 4 -cpu 8 -mem-total 16384 -mem-avail 12288 \
	-load1 0.5 -lease-remaining 3600

echo "CHECK before exit: PENDING, binary=false, applied=false"
before=$("$bin" sched ibx-shadow exit -db "$db" -now 2026-12-25T17:59:59Z -json)

echo "CHECK at exit: exactly KEEP (usage) / DROP (no usage), applied=false"
at=$("$bin" sched ibx-shadow exit -db "$db" -now 2026-12-25T18:00:00Z -json)
after=$("$bin" sched ibx-shadow status -db "$db" -json)

python3 - "$before" "$at" "$after" <<'PY'
import json, sys
before, at, after = (json.loads(a) for a in sys.argv[1:4])
exit_ms = 1798221600000  # 2026-12-25T18:00:00Z
assert before["ok"] and at["ok"] and after["ok"]
for d in before["decisions"]:
    assert d["binary"] is False and d["conclusion"] == "PENDING", d
    assert d["applied"] is False and d["exit_at_ms"] == exit_ms, d
got = {d["candidate_id"]: d for d in at["decisions"]}
assert set(got) == {"instabox/ibx-keep", "instabox/ibx-drop"}, got
for d in got.values():
    assert d["binary"] is True and d["applied"] is False and d["exit_at_ms"] == exit_ms, d
assert got["instabox/ibx-keep"]["conclusion"] == "KEEP", got["instabox/ibx-keep"]
assert got["instabox/ibx-drop"]["conclusion"] == "DROP", got["instabox/ibx-drop"]
for c in after["candidates"]:
    assert c["applied"] is False and c["state"] == "concluded", c
    assert c["cred_ref"].startswith("cred://"), c
print("CHECK json decisions: PASS")
PY

python3 - "$db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
assert con.execute("select count(*) from ibx_shadow_candidates where applied<>0").fetchone()[0] == 0
assert con.execute("select count(*) from ibx_shadow_usage where applied<>0").fetchone()[0] == 0
assert con.execute("select count(*) from ibx_shadow_usage").fetchone()[0] == 1
try:
    con.execute("update ibx_shadow_candidates set applied=1")
except sqlite3.IntegrityError:
    pass
else:
    raise SystemExit("FAIL: shadow table accepted applied=1")
print("CHECK applied=false table invariant: PASS")
PY

echo "RESULT rc=0 PASS (InstaBox shadow: registered + metered + applied=false + binary exit)"
