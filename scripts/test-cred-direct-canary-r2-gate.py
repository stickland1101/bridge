#!/usr/bin/env python3
"""Unit-level regression checks for the cred-direct R2 gate helpers.

The real verification is scripts/cred-direct-canary-r2-gate.py; this lightweight
test pins the fail-first predicates themselves (narrowing, TTL, ref_allow).
"""
import datetime as dt
import importlib.util
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("r2gate", ROOT / "scripts" / "cred-direct-canary-r2-gate.py")
gate = importlib.util.module_from_spec(spec)
assert spec.loader
spec.loader.exec_module(gate)

now = dt.datetime(2026, 12, 23, 0, 0, 0, tzinfo=dt.timezone.utc)
good_body = {"repository_ids": [gate.REPO_ID], "permissions": {"contents": "read", "metadata": "read"}}
assert gate.mint_body_narrowed(good_body)
assert not gate.mint_body_narrowed({"repository_ids": [gate.REPO_ID, 2], "permissions": good_body["permissions"]})
assert not gate.mint_body_narrowed({"repository_ids": [gate.REPO_ID], "permissions": {"contents": "write", "metadata": "read"}})
assert gate.ttl_within_limit("2026-12-23T01:00:00Z", now)
assert not gate.ttl_within_limit("2026-12-23T01:10:00Z", now)
assert gate.ref_matches("refs/heads/fix/x", ["refs/heads/fix/*"])
assert not gate.ref_matches("refs/heads/release/x", ["refs/heads/fix/*"])
print("R2_GATE_UNIT_PASS cases=7")
sys.exit(0)
