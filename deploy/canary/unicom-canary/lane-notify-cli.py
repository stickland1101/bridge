#!/usr/bin/env python3
"""Thin CLI wrapper around deploy/codeg-mcp-workspace.py's lane_notify().

Reuses the same validation, atomic write, lane-dir containment, rate limiting
and done-field gate as the MCP workspace tool. No credential values.
"""
import argparse
import importlib.util
import json
import sys
from pathlib import Path


def load_workspace_module():
    root = Path(__file__).resolve().parents[3]
    mod_path = root / "deploy" / "codeg-mcp-workspace.py"
    if not mod_path.is_file():
        raise SystemExit(f"lane_notify wrapper: module not found: {mod_path}")
    spec = importlib.util.spec_from_file_location("codeg_mcp_workspace", mod_path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def main():
    ap = argparse.ArgumentParser(description="lane_notify CLI over workspace module")
    ap.add_argument("--kind", required=True, choices=["start", "milestone", "done", "blocked"])
    ap.add_argument("--lane-id", required=True)
    ap.add_argument("--external-id")
    ap.add_argument("--summary")
    ap.add_argument("--trace")
    ap.add_argument("--branch")
    ap.add_argument("--commit")
    ap.add_argument("--marker")
    ap.add_argument("--seq", type=int)
    args = ap.parse_args()

    payload = {"kind": args.kind, "lane_id": args.lane_id}
    if args.external_id is not None:
        payload["external_id"] = args.external_id
    if args.summary is not None:
        payload["summary"] = args.summary
    if args.trace is not None:
        payload["trace"] = args.trace
    if args.branch is not None:
        payload["branch"] = args.branch
    if args.commit is not None:
        payload["commit"] = args.commit
    if args.marker is not None:
        payload["marker"] = args.marker
    if args.seq is not None:
        payload["seq"] = args.seq

    mod = load_workspace_module()
    result = mod.lane_notify(payload)
    text = ""
    try:
        text = result["content"][0]["text"]
    except Exception:
        text = json.dumps(result, ensure_ascii=False)
    if result.get("isError"):
        sys.stderr.write(text + "\n")
        return 1
    sys.stdout.write(text + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
