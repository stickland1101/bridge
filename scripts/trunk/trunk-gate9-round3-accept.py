#!/usr/bin/env python3
"""trunk-gate-9 round3 acceptance (frozen Then, session must not edit).

THEN (frozen):
  PASS iff input JSON has two snapshots (snap1,snap2, >=60s apart) from
  8.221.108.244, each with integer counts for changes/trains/train_changes/
  gate_runs/pipeline_events (MISSING/absent => UNKNOWN, never 0),
  all five deltas >=0, changes==trains==train_changes in both snapshots,
  snap2 changes/trains/train_changes >=2880 and pipeline_events >=12515
  (gate_runs first-measure: integer >=0, no baseline),
  tick_errors==0 and tick age at snap2 <=300s.
  Any violated numeric condition => FAIL. Missing/unparseable evidence
  => UNKNOWN. Exit: PASS 0, FAIL 1, UNKNOWN 2.
"""
import json, sys
from datetime import datetime

TABLES = ["changes", "trains", "train_changes", "gate_runs", "pipeline_events"]
BASE = {"changes": 2880, "trains": 2880, "train_changes": 2880,
        "pipeline_events": 12515}

def ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00"))

def main(path=None):
    if not path:
        print("UNKNOWN: no true-row input"); return 2
    try:
        d = json.load(open(path))
        s1, s2 = d["snap1"], d["snap2"]
        if d.get("host") != "8.221.108.244":
            print("UNKNOWN: host not 8.221.108.244"); return 2
        gap = (ts(s2["ts"]) - ts(s1["ts"])).total_seconds()
    except Exception as e:
        print(f"UNKNOWN: unparseable input {e}"); return 2
    if gap < 60:
        print(f"UNKNOWN: snapshot gap {gap}s <60s"); return 2
    for name, s in (("snap1", s1), ("snap2", s2)):
        for t in TABLES:
            v = s.get("counts", {}).get(t)
            if v == "MISSING" or v is None:
                print(f"UNKNOWN: {name}.{t}=MISSING"); return 2
            if not isinstance(v, int) or isinstance(v, bool) or v < 0:
                print(f"UNKNOWN: {name}.{t} not nonneg int: {v!r}"); return 2
    fails = []
    for t in TABLES:
        delta = s2["counts"][t] - s1["counts"][t]
        print(f"{t}: {s1['counts'][t]}->{s2['counts'][t]} delta={delta}")
        if delta < 0: fails.append(f"{t} delta<0")
    for name, s in (("snap1", s1), ("snap2", s2)):
        c = s["counts"]
        if not (c["changes"] == c["trains"] == c["train_changes"]):
            fails.append(f"{name} three-table diff!=0")
    for t, b in BASE.items():
        if s2["counts"][t] < b: fails.append(f"{t} {s2['counts'][t]}<baseline {b}")
    tick = s2.get("tick") or {}
    if tick.get("errors") is None or not tick.get("ts"):
        print("UNKNOWN: tick errors/ts missing"); return 2
    age = (ts(s2["ts"]) - ts(tick["ts"])).total_seconds()
    print(f"tick errors={tick['errors']} age_s={age}")
    if tick["errors"] != 0: fails.append("tick errors!=0")
    if age > 300 or age < 0: fails.append(f"tick stale age={age}s")
    if fails:
        print("FAIL: " + "; ".join(fails)); return 1
    print("PASS: gate9 criteria all met"); return 0

if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else None))
