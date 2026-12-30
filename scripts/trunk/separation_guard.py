#!/usr/bin/env python3
"""ci-6-trunk-sep guard: trunk-gate keeps queue semantics + combination
judgement + FF land only; test/vet execution belongs to green-gate Actions.
Violations are explicit, never UNKNOWN-as-pass."""
import re

_TEST_EXEC = re.compile(r'"go",\s*"(test|vet)"|go (test|vet) \./')

def _violations(yml):
    return [f"trunk-gate.yml:{i}: test execution in gate: {l.strip()[:80]}"
            for i, l in enumerate(yml.splitlines(), 1)
            if _TEST_EXEC.search(l) and not l.lstrip().startswith("#")]

def check_separation(trunk_gate_yml, green_gate_yml):
    v = _violations(trunk_gate_yml)
    if "green-gate" not in green_gate_yml:
        v.append("green-gate.yml: testing owner not identifiable")
    return {"violations": v,
            "queue_semantics": "trunk-land" in trunk_gate_yml and "prefix" in trunk_gate_yml,
            "ff_land": "FF" in trunk_gate_yml}

if __name__ == "__main__":
    import json, sys
    r = check_separation(open(sys.argv[1]).read(), open(sys.argv[2]).read())
    print(json.dumps(r, ensure_ascii=False))
    sys.exit(1 if r["violations"] else 0)
