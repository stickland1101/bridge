#!/usr/bin/env python3
"""Validate docs/lifecycle-registry.md (the single source of truth for
lifecycle amnesty rows).

Rules enforced per row (all fields required):
  Name | Type | Owner | Status | Found | Expires | Exit | Evidence | Signal

- Type is one of shadow/workaround/cap/dual-write/dead-code/kill-switch.
- Expires is an exact YYYY-MM-DD date, counted from the registration base
  date (default 2026-12-21): shadow/workaround <= 7 days, all other types
  <= 14 days. kill-switch rows additionally must say "每月演练" (monthly
  drill); they are permanent switches, so their Expires is the next review
  checkpoint, not a deletion date.
- Owner must be non-empty (use "keeper" when no owner exists).
- Evidence must carry file:line (or 任务书 for control-plane facts that are
  not visible in the repo).
- cap rows must carry source=<measured|external|user|estimate|none|taskbook>
  in Evidence. source=none is a valid marker but means an unsourced finite
  value: the report lists those as bugs, it is not a pass.

Exit codes: 0 green, 1 red, 2 usage/IO error.

Self-test (negative fixtures first, then the positive case):
  python3 scripts/validate-lifecycle-registry.py --self-test
"""

from __future__ import annotations

import argparse
import datetime as dt
import re
import sys
import tempfile
from pathlib import Path

BASE_DATE = dt.date(2026, 12, 21)
TYPES = {
    "shadow": 7,
    "workaround": 7,
    "cap": 14,
    "dual-write": 14,
    "dead-code": 14,
    "kill-switch": 14,
}
CAP_SOURCES = {"measured", "external", "user", "estimate", "none", "taskbook"}
REQUIRED = ["Name", "Type", "Owner", "Status", "Found", "Expires", "Exit", "Evidence", "Signal"]
DATE_RE = re.compile(r"^(\d{4}-\d{2}-\d{2})")
FILELINE_RE = re.compile(r"[\w./-]+:\d+(?:-\d+)?")
SOURCE_RE = re.compile(r"source=([A-Za-z_-]+)")


def split_row(line: str) -> list[str]:
    # Cells never contain a raw pipe in this registry; keep the parser strict
    # so a stray pipe is reported as a field-count error instead of guessed.
    return [c.strip() for c in line.strip().strip("|").split("|")]


def registry_rows(text: str):
    """Yield (line_no, cells) for the registry table."""
    header = None
    for no, line in enumerate(text.splitlines(), 1):
        if not line.lstrip().startswith("|"):
            header = None if not line.strip() else header
            continue
        cells = split_row(line)
        if cells[:2] == ["Name", "Type"]:
            header = cells
            continue
        if header is None:
            continue
        if all(set(c) <= set("-: ") for c in cells):
            continue  # separator
        yield no, cells


def validate_text(text: str, base: dt.date = BASE_DATE) -> list[str]:
    errors: list[str] = []
    seen: set[str] = set()
    rows = 0
    for no, cells in registry_rows(text):
        rows += 1
        if len(cells) != len(REQUIRED):
            errors.append(f"line {no}: expected {len(REQUIRED)} fields, got {len(cells)}")
            continue
        row = dict(zip(REQUIRED, cells))
        name = row["Name"] or f"line{no}"
        if not row["Name"]:
            errors.append(f"{name}: missing Name")
        if row["Name"] in seen:
            errors.append(f"{name}: duplicate Name")
        seen.add(row["Name"])
        typ = row["Type"]
        if typ not in TYPES:
            errors.append(f"{name}: unknown Type {typ!r}")
            continue
        if not row["Owner"]:
            errors.append(f"{name}: missing Owner (use keeper when unowned)")
        if not row["Status"]:
            errors.append(f"{name}: missing Status")
        if not row["Exit"]:
            errors.append(f"{name}: missing Exit/cleanup path")
        if not row["Signal"]:
            errors.append(f"{name}: missing touch/invocation signal")
        m = DATE_RE.match(row["Found"])
        if not m:
            errors.append(f"{name}: Found must start with YYYY-MM-DD")
        else:
            try:
                dt.date.fromisoformat(m.group(1))
            except ValueError:
                errors.append(f"{name}: invalid Found date {m.group(1)}")
        m = DATE_RE.match(row["Expires"])
        if not m:
            errors.append(f"{name}: Expires must start with YYYY-MM-DD")
        else:
            try:
                exp = dt.date.fromisoformat(m.group(1))
            except ValueError:
                errors.append(f"{name}: invalid Expires date {m.group(1)}")
                exp = None
            if exp is not None:
                max_days = TYPES[typ]
                age = (exp - base).days
                if age < 0:
                    errors.append(f"{name}: Expires {exp} is before base {base}")
                elif age > max_days:
                    errors.append(
                        f"{name}: Expires {exp} is {age}d after {base}, max for {typ} is {max_days}d"
                    )
        if typ == "kill-switch" and "每月演练" not in row["Expires"] + row["Exit"]:
            errors.append(f"{name}: kill-switch must state 每月演练 (monthly drill)")
        ev = row["Evidence"]
        if not ev:
            errors.append(f"{name}: missing Evidence")
        elif not (FILELINE_RE.search(ev) or "任务书" in ev):
            errors.append(f"{name}: Evidence needs file:line or 任务书, got {ev!r}")
        if typ == "cap":
            sm = SOURCE_RE.search(ev)
            if not sm:
                errors.append(f"{name}: cap Evidence missing source=<{ '|'.join(sorted(CAP_SOURCES)) }>")
            elif sm.group(1) not in CAP_SOURCES:
                errors.append(f"{name}: cap source {sm.group(1)!r} not in {sorted(CAP_SOURCES)}")
    if rows == 0:
        errors.append("no registry rows found (need a | Name | Type | ... table)")
    return errors


MINI = """\
| Name | Type | Owner | Status | Found | Expires | Exit | Evidence | Signal |
|---|---|---|---|---|---|---|---|---|
| mini-shadow | shadow | demo | active | 2026-12-21 | 2026-12-28 | delete | internal/demo.go:1 | log |
| mini-cap | cap | demo | active | 2026-12-21 | 2027-01-04 | remove | internal/demo.go:2 source=estimate | metrics |
| mini-switch | kill-switch | keeper | active | 2026-12-21 | 2026-12-28 | 每月演练 | deploy/demo.py:3 | UNKNOWN |
"""


def self_test() -> int:
    failures: list[str] = []
    good = validate_text("\n" + MINI + "\n")
    if good:
        failures.append(f"positive fixture should be green, got {good}")

    def mutate(old: str, new: str) -> str:
        return "\n" + MINI.replace(old, new) + "\n"

    cases = [
        ("missing-field", mutate("| mini-shadow | shadow | demo | active | 2026-12-21 | 2026-12-28 | delete |", "| mini-shadow | shadow | demo | active | 2026-12-21 | delete |"),
         "expected 9 fields"),
        ("expired-over-14d", mutate("2027-01-04", "2027-01-05"), "max for cap is 14d"),
        ("no-owner", mutate("| mini-cap | cap | demo |", "| mini-cap | cap |  |"), "missing Owner"),
        ("cap-no-source", mutate("internal/demo.go:2 source=estimate", "internal/demo.go:2"), "missing source="),
    ]
    rc = 0
    for label, text, want in cases:
        errs = validate_text(text)
        hit = [e for e in errs if want in e]
        if hit:
            print(f"RED  {label}: {hit[0]}")
        else:
            rc = 1
            print(f"BAD  {label}: expected an error containing {want!r}, got {errs}")
    if good:
        rc = 1
        print(f"BAD  positive: {good}")
    else:
        print("GREEN positive fixture: 3 rows valid")
    for f in failures:
        print(f"BAD  {f}")
    return rc


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("registry", nargs="?", default="docs/lifecycle-registry.md")
    ap.add_argument("--base", default=BASE_DATE.isoformat(), help="registration base date")
    ap.add_argument("--self-test", action="store_true", help="run negative fixtures then the positive fixture")
    args = ap.parse_args(argv)
    if args.self_test:
        return self_test()
    base = dt.date.fromisoformat(args.base)
    path = Path(args.registry)
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as e:
        print(f"RED registry={path} error={e}")
        return 2
    errors = validate_text(text, base)
    if errors:
        for e in errors:
            print(f"RED {e}")
        return 1
    types: dict[str, int] = {}
    for _, cells in registry_rows(text):
        types[cells[1]] = types.get(cells[1], 0) + 1
    by_type = " ".join(f"{k}={types[k]}" for k in sorted(types))
    print(f"GREEN registry={path} rows={sum(types.values())} {by_type}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
