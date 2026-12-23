#!/usr/bin/env python3
"""Strict validator for a "true line" watermark alert.

A status JSON file, a directory name, or a symlink is not evidence.  A true
line is a regular lane-inbox event file whose JSON body is internally
consistent: v=1, the expected lane/external_id/kind/marker, a positive integer
seq, a parseable UTC timestamp, and a non-empty summary.

Exit codes: 0 = at least one matching true line, 1 = no matching true line,
2 = usage/root error.
"""
import argparse
import datetime as dt
import json
import os
import sys


def parse_ts(value):
    if not isinstance(value, str) or not value:
        return None
    text = value[:-1] + "+00:00" if value.endswith("Z") else value
    try:
        parsed = dt.datetime.fromisoformat(text)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--root", required=True, help="lane-inbox root")
    ap.add_argument("--lane", required=True)
    ap.add_argument("--external-id", required=True)
    ap.add_argument("--marker", required=True)
    ap.add_argument("--kind", default="blocked")
    args = ap.parse_args(argv)

    lane_dir = os.path.join(args.root, args.lane)
    if not os.path.isdir(lane_dir) or os.path.islink(lane_dir):
        print("TRUE_LINE=missing reason=lane-dir-missing path=%s" % lane_dir)
        return 1

    matches = []
    rejected = []
    for name in sorted(os.listdir(lane_dir)):
        path = os.path.join(lane_dir, name)
        if os.path.islink(path) or not os.path.isfile(path):
            rejected.append("%s:not-regular" % name)
            continue
        try:
            with open(path, "r", encoding="utf-8") as fh:
                doc = json.load(fh)
        except (OSError, ValueError) as exc:
            rejected.append("%s:bad-json:%s" % (name, exc))
            continue
        if not isinstance(doc, dict):
            rejected.append("%s:not-object" % name)
            continue
        problems = []
        if doc.get("v") != 1:
            problems.append("v")
        if doc.get("lane_id") != args.lane:
            problems.append("lane_id")
        if doc.get("external_id") != args.external_id:
            problems.append("external_id")
        if doc.get("kind") != args.kind:
            problems.append("kind")
        if doc.get("marker") != args.marker:
            problems.append("marker")
        seq = doc.get("seq")
        if not isinstance(seq, int) or isinstance(seq, bool) or seq <= 0:
            problems.append("seq")
        if parse_ts(doc.get("ts")) is None:
            problems.append("ts")
        if not isinstance(doc.get("summary"), str) or not doc.get("summary").strip():
            problems.append("summary")
        if problems:
            rejected.append("%s:fields=%s" % (name, ",".join(problems)))
            continue
        matches.append((seq, name))

    if not matches:
        print("TRUE_LINE=missing lane=%s external_id=%s marker=%s rejected=%d"
              % (args.lane, args.external_id, args.marker, len(rejected)))
        for item in rejected[:5]:
            print("TRUE_LINE_REJECT %s" % item)
        return 1

    matches.sort()
    print("TRUE_LINE=ok lane=%s external_id=%s marker=%s count=%d seq=%d file=%s"
          % (args.lane, args.external_id, args.marker, len(matches),
             matches[-1][0], matches[-1][1]))
    return 0


if __name__ == "__main__":
    sys.exit(main())
