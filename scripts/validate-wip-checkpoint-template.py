#!/usr/bin/env python3
"""Validate a WIP-checkpoint task-book template.

The template is the reusable task book at
docs/executor-guides/wip-checkpoint-template.md.  It must require a checkpoint
at least every 15 minutes, persisting uncommitted work to a WIP branch (or an
equivalent durable bundle), and document recovery after lease/worktree loss.

Exit 0 on PASS, 1 on FAIL.  No third-party dependencies.
"""
from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

DEFAULT_TEMPLATE = (
    Path(__file__).resolve().parent.parent
    / "docs"
    / "executor-guides"
    / "wip-checkpoint-template.md"
)

RULES = [
    (
        "missing <=15min checkpoint cadence",
        lambda text: bool(
            re.search(r"(?:≤|<=)\s*15\s*(?:分钟|min)", text, re.I)
            and re.search(r"checkpoint", text, re.I)
            and ("必须" in text or "强制" in text)
        ),
    ),
    (
        "missing WIP branch push or equivalent durable persistence",
        lambda text: (
            "refs/heads/wip/" in text
            and (
                re.search(r"git\s+push\s+origin\s+HEAD:refs/heads/wip/", text)
                or (
                    "git bundle create" in text
                    and "sha256sum" in text
                    and "持久化" in text
                )
            )
        ),
    ),
    (
        "missing recovery section/steps",
        lambda text: bool(
            re.search(r"^##\s+.*恢复", text, re.M)
            and "ls-remote" in text
            and re.search(r"git\s+fetch\s+origin\s+refs/heads/", text)
            and "--filter=tree:0" in text
            and re.search(r"git\s+(?:switch|checkout|clone)", text)
        ),
    ),
    (
        "missing bundle restore steps",
        lambda text: "git bundle verify" in text and "sha256sum" in text,
    ),
    (
        "missing final-branch/marker/done ordering rule",
        lambda text: (
            "最终" in text
            and "marker" in text
            and "done" in text
            and "已推送" in text
            and "ls-remote" in text
        ),
    ),
    (
        "missing safety boundaries",
        lambda text: (
            "main" in text
            and "beta" in text
            and "匿名克隆" in text
            and ("capability broker" in text or "cred-git-helper" in text)
            and all(flag in text for flag in ("--no-filter", "--unshallow", "--find-object"))
        ),
    ),
    (
        "missing acceptance checklist",
        lambda text: bool(
            re.search(r"^##\s+.*验收", text, re.M)
            and "[ ]" in text
            and "新问题" in text
        ),
    ),
]

MIN_CHARS = 500


def validate_text(text: str) -> list[str]:
    """Return a list of validation failures (empty means PASS)."""
    failures: list[str] = []
    if len(text.strip()) < MIN_CHARS:
        failures.append(f"template shorter than {MIN_CHARS} chars")
    for message, predicate in RULES:
        try:
            ok = predicate(text)
        except Exception as exc:  # defensive: a broken rule must fail closed
            failures.append(f"{message}: rule error: {exc}")
            continue
        if not ok:
            failures.append(message)
    return failures


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "paths",
        nargs="*",
        type=Path,
        default=[DEFAULT_TEMPLATE],
        help="template file(s) to validate (default: repository template)",
    )
    args = parser.parse_args(argv)
    rc = 0
    for path in args.paths:
        try:
            text = path.read_text(encoding="utf-8")
        except OSError as exc:
            print(f"FAIL: {path}: cannot read: {exc}")
            rc = 1
            continue
        failures = validate_text(text)
        if failures:
            rc = 1
            for failure in failures:
                print(f"FAIL: {path}: {failure}")
        else:
            print(f"PASS: {path}: WIP checkpoint template valid")
    return rc


if __name__ == "__main__":
    sys.exit(main())
