#!/usr/bin/env python3
"""trunk-gate-9 then_hash single-anchor checker (adjudicated 2026-12-28).

Canonical anchor = sha256 of the frozen THEN block (stripped) in
trunk-gate9-round3-accept.py (edac51a3...). Any manifest carrying a
different anchor, or more than one distinct anchor, FAILs (rc1).
Missing/unparseable manifest = UNKNOWN (rc2), never PASS.
Usage: trunk-gate9-anchor-check.py <manifest.json>
Manifest: {"gate":9,"then_hash":"<hex>"} or {"gate":9,"then_hashes":[...]}
"""
import hashlib, json, pathlib, re, sys

CANONICAL = "2e47b823b9e9acec87c4968a2c1ba94860366930cb56d56b3f81f9f978aca9e6"
ACCEPT = pathlib.Path(__file__).with_name("trunk-gate9-round3-accept.py")

def recompute():
    block = re.search(r"THEN \(frozen\):\n(.*?)\n\"\"\"",
                      ACCEPT.read_text(), re.S).group(1)
    return hashlib.sha256(block.strip().encode()).hexdigest()

def load_anchors(path):
    m = json.load(open(path))
    return sorted(set(m.get("then_hashes") or [m["then_hash"]]))

def main():
    if recompute() != CANONICAL:
        print("FAIL: canonical anchor no longer matches frozen THEN text")
        return 1
    if len(sys.argv) < 2:
        print("UNKNOWN: no anchor manifest"); return 2
    try:
        anchors = load_anchors(sys.argv[1])
    except Exception as e:
        print(f"UNKNOWN: unparseable manifest {e}"); return 2
    if len(anchors) != 1:
        print(f"FAIL: multi-anchor drift {anchors} != single {CANONICAL}")
        return 1
    if anchors[0] != CANONICAL:
        print(f"FAIL: anchor {anchors[0]} != canonical {CANONICAL}")
        return 1
    print(f"PASS: single anchor {CANONICAL} == sha256(frozen THEN)")
    return 0

if __name__ == "__main__":
    sys.exit(main())
