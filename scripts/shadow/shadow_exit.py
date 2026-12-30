#!/usr/bin/env python3
"""Shadow-layer exit registry: every shadow surface carries an exit
condition + deadline, or it is a violation. CLI caller: --check."""
import json, sys

SURFACES = [
    {"name": "caller", "paths": ["internal/router/shadow_caller.go"],
     "exit_condition": "shadow caller samples>=20 false-block=0 then enforce or delete",
     "deadline": "2027-01-05"},
    {"name": "instabox", "paths": ["cmd/bridge/sched_ibx_shadow.go", "internal/sched/ibxshadow.go"],
     "exit_condition": "instabox canary true row PASS then cutover, shadow sched deleted",
     "deadline": "2027-01-05"},
    {"name": "trunk", "paths": ["cmd/bridge/tasks_shadow.go"],
     "exit_condition": "trunk-gate dry_run true row PASS then tasks_shadow deleted",
     "deadline": "2027-01-05"},
    {"name": "laneqshadow", "paths": ["internal/laneqshadow/runner.go", "deploy/laneq-shadow/README.md"],
     "exit_condition": "laneq shadow samples>=20 reconcile ok then strangle or delete",
     "deadline": "2027-01-05"},
]
KNOWN = {s["name"] for s in SURFACES}

REQUIRED = ("exit_condition", "deadline", "paths")

def _surface_violations(s):
    out = [f"unknown surface {s['name']}"] if s["name"] not in KNOWN else []
    return out + [f"{s['name']}: missing {k}" for k in REQUIRED if not s.get(k)]

def violations(surfaces):
    return [v for s in surfaces for v in _surface_violations(s)]

if __name__ == "__main__":
    v = violations(SURFACES)
    print(json.dumps({"ok": not v, "surfaces": [s["name"] for s in SURFACES], "violations": v}))
    sys.exit(0 if not v else 1)
