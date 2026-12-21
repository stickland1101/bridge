#!/usr/bin/env python3
"""Validate a live-shape gate research/task-book template.

The template is the reusable task book at
docs/executor-guides/live-shape-gate-template.md.  Keeper must run this before
dispatching the task book.  It fails closed when any required section or
item is missing, or when a literal UNKNOWN value is not annotated inline.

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
    / "live-shape-gate-template.md"
)

# (key, human label, heading-line regex).  Every entry is mandatory.
REQUIRED_SECTIONS = [
    ("goal", "目标与边界", r"^##\s+.*目标与边界"),
    ("gate0", "Gate0（正面核验落点）", r"^##\s+.*Gate0"),
    ("isolation", "隔离目录与克隆配方", r"^##\s+.*(?:隔离|克隆)"),
    ("assumptions", "假设表", r"^##\s+.*假设表"),
    ("invariants", "不变式清单", r"^##\s+.*不变式"),
    ("raw_package", "现网原文包清单", r"^##\s+.*现网原文包"),
    ("caller_env", "调用方环境表", r"^##\s+.*调用方环境"),
    ("failure_modes", "失败模式表", r"^##\s+.*失败模式"),
    ("migration_order", "迁移序表", r"^##\s+.*迁移序"),
    ("fail_to_pass", "FAIL_TO_PASS 段", r"^##\s+.*FAIL_TO_PASS"),
    ("pass_to_pass", "PASS_TO_PASS 段", r"^##\s+.*PASS_TO_PASS"),
    ("smoke", "验收与冒烟段", r"^##\s+.*冒烟"),
    ("settlement", "收尾与结算报告段", r"^##\s+.*结算"),
    ("new_issues", "新问题节", r"^###\s+.*新问题"),
]

# Per-section required items: (label, regex).  Missing items are reported
# individually so keeper can see exactly what the task book lacks.
SECTION_ITEMS = {
    "gate0": [
        ("hostname 核验", r"\bhostname\b"),
        ("/work 目标仓正面核验", r"/work"),
        (".git 完整性核验", r"\.git"),
        ("磁盘预检 df", r"\bdf\b"),
        (">=20G 余量要求", r"20\s*G"),
        ("BRIDGE_CRED_* 键存在性检查", r"BRIDGE_CRED_"),
        ("失败零写入 + lane_notify", r"lane_notify"),
        ("blocked 上报", r"\bblocked\b"),
    ],
    "isolation": [
        ("唯一后缀隔离目录", r"唯一后缀|YYYYMMDD|日期.{0,4}时分"),
        ("会话专属 /tmp/lane-*", r"/tmp/lane-"),
        ("隔离克隆（禁共用 checkout）", r"\bclone\b"),
        ("rewrite 核验命令", r"git\s+config\s+(?:--global\s+)?--get-regexp"),
        ("insteadOf 配置", r"instead[Oo]f"),
        ("broker rewrite 域名 code.stickland.top", r"code\.stickland\.top"),
        ("credential.helper 核验", r"credential\.helper"),
        ("禁匿名直连 github.com", r"github\.com"),
        ("只核 BRIDGE_CRED_* 键存在性", r"BRIDGE_CRED_"),
    ],
    "assumptions": [
        (
            "假设表表头（假设/probe 命令/结果）",
            r"\|[^\n]*假设[^\n]*\|[^\n]*probe[^\n]*\|[^\n]*结果[^\n]*\|",
        ),
        ("假设表数据行", r"\|\s*-{2,}"),
    ],
    "invariants": [
        ("不变式勾选项", r"- \[ \]"),
    ],
    "raw_package": [
        ("调用方脚本", r"调用方脚本"),
        ("argv", r"\bargv\b"),
        ("env 键名", r"env\s*键名"),
        ("HOME", r"\bHOME\b"),
        ("cwd", r"\bcwd\b"),
        ("gitconfig", r"gitconfig|git\s*config"),
        ("binary version", r"binary\s+version|二进制\s*version"),
        ("sha256", r"sha256"),
    ],
    "caller_env": [
        (
            "调用方环境表表头（调用方/环境/证据）",
            r"\|[^\n]*调用方[^\n]*\|[^\n]*环境[^\n]*\|[^\n]*证据[^\n]*\|",
        ),
        ("调用方环境表数据行", r"\|\s*-{2,}"),
    ],
    "failure_modes": [
        (
            "失败模式表表头（失败模式/触发/影响）",
            r"\|[^\n]*失败模式[^\n]*\|[^\n]*触发[^\n]*\|[^\n]*影响[^\n]*\|",
        ),
        ("失败模式表数据行", r"\|\s*-{2,}"),
    ],
    "migration_order": [
        (
            "迁移序表表头（顺序/步骤/回滚）",
            r"\|[^\n]*顺序[^\n]*\|[^\n]*步骤[^\n]*\|[^\n]*回滚[^\n]*\|",
        ),
        ("迁移序表数据行", r"\|\s*-{2,}"),
    ],
    "fail_to_pass": [
        ("用例/命令列", r"\|[^\n]*用例[^\n]*\|[^\n]*命令[^\n]*\|"),
        ("失败原文", r"失败原文"),
        ("rc/状态码", r"\brc\b|状态码"),
        ("脱敏说明", r"脱敏"),
        ("修复后转绿", r"转绿|先失败"),
    ],
    "pass_to_pass": [
        ("用例/命令/结果列", r"\|[^\n]*用例[^\n]*\|[^\n]*命令[^\n]*\|[^\n]*结果[^\n]*\|"),
        ("真跑要求", r"真跑"),
        ("PASS 结果", r"\bPASS\b"),
    ],
    "smoke": [
        ("冒烟说明", r"冒烟"),
        ("确切命令", r"命令"),
        ("结果原文", r"结果原文"),
        ("rc/状态码", r"\brc\b|状态码"),
        ("脱敏说明", r"脱敏"),
    ],
    "settlement": [
        ("分支@头自核 ls-remote", r"ls-remote"),
        ("marker", r"marker"),
        ("合入目标 beta", r"\bbeta\b"),
        ("不直推 main", r"\bmain\b"),
        ("lane_notify", r"lane_notify"),
        ("done 调用", r"\bdone\b"),
    ],
    "new_issues": [
        ("新问题内容/无则写无", r"新问题|无"),
    ],
}

UNKNOWN_RE = re.compile(r"\bUNKNOWN\b", re.IGNORECASE)
ANNOTATION_KEYWORD = (
    r"(?:已?标注|annotated|annotation|note|原因|证据|补测(?:计划)?|负责人|owner)"
)
ANNOTATED_AFTER_RE = re.compile(
    rf"^\s*(?:"
    rf"\[\s*{ANNOTATION_KEYWORD}\s*[：:=][^\]\n]+\]|"
    rf"（\s*{ANNOTATION_KEYWORD}\s*[：:=][^）\n]+）|"
    rf"\(\s*{ANNOTATION_KEYWORD}\s*[：:=][^)\n]+\)"
    rf")",
    re.IGNORECASE,
)


def section_body(text: str, heading_pattern: str) -> str | None:
    """Return the body under the first matching heading, excluding heading.

    The section ends at the next Markdown heading of the same or higher level.
    Returns None when no heading matches.
    """
    lines = text.splitlines()
    start: int | None = None
    level = 0
    in_fence = False
    for index, line in enumerate(lines):
        if line.lstrip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        match = re.match(r"^(#{1,6})\s+.*$", line)
        if not match:
            continue
        if start is None:
            if re.search(heading_pattern, line):
                start = index + 1
                level = len(match.group(1))
        elif len(match.group(1)) <= level:
            return "\n".join(lines[start:index])
    if start is not None:
        return "\n".join(lines[start:])
    return None


def unknown_failures(text: str) -> list[str]:
    """Return one failure per literal UNKNOWN without an inline annotation."""
    failures: list[str] = []
    for lineno, line in enumerate(text.splitlines(), 1):
        for match in UNKNOWN_RE.finditer(line):
            if ANNOTATED_AFTER_RE.match(line[match.end():]):
                continue
            snippet = line.strip()
            if len(snippet) > 160:
                snippet = snippet[:157] + "..."
            failures.append(
                f"UNKNOWN without annotation at line {lineno}: {snippet}"
            )
    return failures


def validate_text(text: str) -> list[str]:
    """Return a list of validation failures (empty means PASS)."""
    failures: list[str] = []
    bodies: dict[str, str] = {}

    for key, label, pattern in REQUIRED_SECTIONS:
        body = section_body(text, pattern)
        if body is None:
            failures.append(f"missing required section: {label}")
        else:
            bodies[key] = body

    for key, items in SECTION_ITEMS.items():
        body = bodies.get(key)
        if body is None:
            continue
        for label, pattern in items:
            try:
                ok = re.search(pattern, body, re.IGNORECASE | re.MULTILINE) is not None
            except re.error as exc:  # a broken rule must fail closed
                failures.append(
                    f"missing {key} item: {label} (rule error: {exc})"
                )
                continue
            if not ok:
                failures.append(f"missing {key} item: {label}")

    failures.extend(unknown_failures(text))
    return failures


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "paths",
        nargs="*",
        type=Path,
        default=[DEFAULT_TEMPLATE],
        help="template/task-book file(s) to validate (default: repository template)",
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
            print(f"PASS: {path}: live-shape gate template valid")
    return rc


if __name__ == "__main__":
    sys.exit(main())
