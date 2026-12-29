#!/usr/bin/env python3
"""Resident expire-scan caller (keeper round / systemd timer entry point).
Each invocation: expire_scan(record=True) -> flag_expire_runs DB row +
optional evidence JSON export for trunk-gate-4 red test. Exit 1 naming
P0 (>24h overdue) flags so the caller surfaces successor work, else 0.
Production wiring (timer/keeper hook on new server) is the successor step;
this file is the caller that wiring invokes, no logic duplicated here.
"""
import argparse, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import registry as R

def main():
    a = argparse.ArgumentParser()
    a.add_argument("--db", required=True)
    a.add_argument("--evidence-out")
    a.add_argument("--unregistered-count", type=int, default=None)
    a.add_argument("--now", type=int, default=None)
    x = a.parse_args()
    c = R.db(x.db)
    expired = R.expire_scan(c, now=x.now)
    for e in expired:
        print(f"EXPIRED {e['name']} owner={e['owner']} state={e['state']} "
              f"overdue_h={e['overdue_h']} p0={e['p0']} successor={e['successor']}")
    if x.evidence_out:
        with open(x.evidence_out, "w") as f:
            json.dump(R.export_evidence(c, x.unregistered_count), f, ensure_ascii=False)
    p0 = [e["name"] for e in expired if e["p0"]]
    if p0:
        print(f"P0 overdue>24h: {','.join(p0)}")
        return 1
    print(f"expire-scan ok expired={len(expired)}")
    return 0

if __name__ == "__main__":
    sys.exit(main())
