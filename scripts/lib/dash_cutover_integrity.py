#!/usr/bin/env python3
"""Strict integrity checks for dash cutover evidence.

Malformed evidence is rejected (exit 2) before any caller interprets it as
PASS/FAIL/UNKNOWN.  A well-formed file exits 0 and prints a short summary.

Usage:
  dash_cutover_integrity.py shadow FILE|-   # /api/state db_read_shadow object
  dash_cutover_integrity.py marker FILE     # persistent applied marker
  dash_cutover_integrity.py ledger FILE     # append-only shadow JSONL ledger
"""
import json
import os
import re
import stat
import sys

STATUSES = {"match", "diff", "stale", "UNKNOWN"}
SECRET_KEY = re.compile(r"(token|secret|password|credential|authorization|api[_-]?key)", re.I)


def fail(msg):
    print("INTEGRITY_FAIL: " + msg)
    sys.exit(2)


def load_json(path):
    if path == "-":
        try:
            return json.load(sys.stdin)
        except Exception as e:
            fail("malformed JSON on stdin: %s" % e)
    if not os.path.exists(path):
        fail("missing %s" % path)
    try:
        with open(path) as f:
            return json.load(f)
    except Exception as e:
        fail("malformed JSON %s: %s" % (path, e))


def no_secrets(obj, where="$"):
    if isinstance(obj, dict):
        for k, v in obj.items():
            if SECRET_KEY.search(str(k)):
                fail("secret-like key %s.%s" % (where, k))
            no_secrets(v, "%s.%s" % (where, k))
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            no_secrets(v, "%s[%d]" % (where, i))


def check_shadow(rep):
    if not isinstance(rep, dict):
        fail("db_read_shadow is not an object")
    for key, typ in (("applied", bool), ("read_only", bool), ("status", str),
                     ("pools", list), ("freshness", dict)):
        if key not in rep or not isinstance(rep[key], typ):
            fail("db_read_shadow.%s missing or wrong type" % key)
    if rep["read_only"] is not True:
        fail("db_read_shadow.read_only must be true (shadow is observe-only)")
    if rep["status"] not in STATUSES:
        fail("db_read_shadow.status invalid: %r" % (rep["status"],))
    for pool in rep["pools"]:
        if not isinstance(pool, dict):
            fail("db_read_shadow.pools entry is not an object")
        if not isinstance(pool.get("pool"), str) or pool.get("status") not in STATUSES:
            fail("db_read_shadow pool malformed: %r" % (pool,))
        if not isinstance(pool.get("metrics"), dict):
            fail("db_read_shadow pool %s metrics malformed" % pool.get("pool"))
    no_secrets(rep)
    print("shadow_integrity=OK applied=%s read_only=%s status=%s pools=%d" % (
        rep["applied"], rep["read_only"], rep["status"], len(rep["pools"])))


def check_marker(path):
    obj = load_json(path)
    mode = stat.S_IMODE(os.stat(path).st_mode)
    if mode & 0o077:
        fail("marker mode %04o is group/world accessible (want 0600)" % mode)
    if not isinstance(obj, dict):
        fail("marker is not an object")
    if obj.get("version") != 1:
        fail("marker.version must be 1")
    if not isinstance(obj.get("applied"), bool):
        fail("marker.applied must be bool")
    if not isinstance(obj.get("reason"), str) or not obj["reason"].strip():
        fail("marker.reason must be non-empty")
    if not isinstance(obj.get("computed_at"), (int, float)):
        fail("marker.computed_at must be numeric")
    no_secrets(obj)
    print("marker_integrity=OK applied=%s reason=%s" % (obj["applied"], obj["reason"]))


def check_ledger(path):
    if not os.path.exists(path):
        fail("missing ledger %s" % path)
    rows = 0
    last = None
    with open(path) as f:
        for lineno, line in enumerate(f, 1):
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except Exception as e:
                fail("ledger line %d malformed: %s" % (lineno, e))
            if not isinstance(obj, dict):
                fail("ledger line %d is not an object" % lineno)
            if not isinstance(obj.get("ts"), (int, float)):
                fail("ledger line %d ts missing/not numeric" % lineno)
            if obj.get("applied") is not False:
                fail("ledger line %d applied != false" % lineno)
            if obj.get("status") not in STATUSES:
                fail("ledger line %d status invalid: %r" % (lineno, obj.get("status")))
            if last is not None and obj["ts"] < last:
                fail("ledger line %d ts goes backwards" % lineno)
            last = obj["ts"]
            no_secrets(obj, "line%d" % lineno)
            rows += 1
    if rows == 0:
        fail("ledger is empty")
    print("ledger_integrity=OK rows=%d" % rows)


if __name__ == "__main__":
    if len(sys.argv) != 3 or sys.argv[1] not in ("shadow", "marker", "ledger"):
        print(__doc__, file=sys.stderr)
        sys.exit(64)
    mode, path = sys.argv[1], sys.argv[2]
    if mode == "shadow":
        check_shadow(load_json(path))
    elif mode == "marker":
        check_marker(path)
    else:
        check_ledger(path)
