#!/usr/bin/env python3
"""Validate and scan docs/clone-registry.md (clone-cluster registry).

The registry uses the same 9-column row format as the 7474 lifecycle
registry: Name | Type | Owner | Status | Found | Expires | Exit | Evidence |
Signal.  It registers duplicate-code clusters; it never deletes or extracts
code by itself.

Status grammar (machine checked):
    <judgement>; n=<int>; chg=<int>; inc=<1|2|3>; prio=<int>
- judgement: same-knowledge | looks-alike | unknown
- n:   occurrence count (positions, not lines)
- chg: commits touching the Evidence paths in the last 90 days
- inc: incident association grade (1 none-known, 2 suspected, 3 strong)
- prio: must equal chg * inc (priority is not line count)

Exit (disposition) must start with one of: extract | single-writer |
generate | keep | delete.

Subcommands:
  validate [registry]   schema/date/status checks (rc 0 green, 1 red, 2 IO)
  selftest              negative fixtures first, then a positive fixture
  scan [registry]       recompute n/chg/inc/prio from git, report drift,
                        expiry, owners and priority order (advisory, rc 0)
"""

from __future__ import annotations

import argparse
import datetime as dt
import re
import subprocess
import sys
from pathlib import Path

BASE_DATE = dt.date(2026, 12, 21)
# pending-evidence types get a 7-day review date; evidenced types 14 days.
TYPES = {
    "clone-t1": 14,
    "clone-t2": 14,
    "clone-config": 14,
    "clone-t3": 7,
    "clone-t4": 7,
    "clone-xlang": 7,
}
JUDGEMENTS = {"same-knowledge", "looks-alike", "unknown"}
DISPOSITIONS = ("extract", "single-writer", "generate", "keep", "delete")
REQUIRED = ["Name", "Type", "Owner", "Status", "Found", "Expires", "Exit", "Evidence", "Signal"]
DATE_RE = re.compile(r"^(\d{4}-\d{2}-\d{2})")
FILELINE_RE = re.compile(r"[\w./-]+:\d+(?:-\d+)?")
STATUS_RE = re.compile(
    r"^(same-knowledge|looks-alike|unknown);\s*n=(\d+);\s*chg=(\d+);\s*inc=([123]);\s*prio=(\d+)$"
)
PATH_RE = re.compile(
    r"(?<![\w.-])((?:[\w.-]+/)+[\w.-]+\.(?:go|py|sh|json|ya?ml|md))(?::\d+(?:-\d+)?)?"
)
CODE_EXT = {".go", ".py", ".sh", ".json", ".yml", ".yaml"}
FIX_RE = re.compile(
    r"(?i)\b(fix|fixed|bug|hotfix|revert|regress\w*|incident|panic|leak|race|deadlock|timeout)\b"
)


def split_row(line: str) -> list[str]:
    return [c.strip() for c in line.strip().strip("|").split("|")]


def registry_rows(text: str):
    """Yield (line_no, cells) for every registry table row."""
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
        elif row["Name"] in seen:
            errors.append(f"{name}: duplicate Name")
        seen.add(row["Name"])
        typ = row["Type"]
        if typ not in TYPES:
            errors.append(f"{name}: unknown Type {typ!r} (want {sorted(TYPES)})")
            continue
        if not row["Owner"]:
            errors.append(f"{name}: missing Owner (use keeper when unowned)")
        if not row["Signal"]:
            errors.append(f"{name}: missing touch/invocation Signal")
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
                age = (exp - base).days
                if age < 0:
                    errors.append(f"{name}: Expires {exp} is before base {base}")
                elif age > TYPES[typ]:
                    errors.append(
                        f"{name}: Expires {exp} is {age}d after {base}, max for {typ} is {TYPES[typ]}d"
                    )
        sm = STATUS_RE.match(row["Status"])
        if not sm:
            errors.append(
                f"{name}: Status must be '<same-knowledge|looks-alike|unknown>; "
                f"n=N; chg=N; inc=1|2|3; prio=N', got {row['Status']!r}"
            )
        else:
            chg, inc, prio = int(sm.group(3)), int(sm.group(4)), int(sm.group(5))
            if prio != chg * inc:
                errors.append(f"{name}: prio={prio} != chg={chg} * inc={inc}")
        disp = row["Exit"].split(":", 1)[0].split(" - ", 1)[0].strip()
        if disp not in DISPOSITIONS:
            errors.append(f"{name}: Exit must start with one of {DISPOSITIONS}, got {row['Exit']!r}")
        ev = row["Evidence"]
        if not ev:
            errors.append(f"{name}: missing Evidence")
        elif not FILELINE_RE.search(ev):
            errors.append(f"{name}: Evidence needs file:line, got {ev!r}")
    if rows == 0:
        errors.append("no registry rows found (need a | Name | Type | ... table)")
    return errors


MINI = """\
| Name | Type | Owner | Status | Found | Expires | Exit | Evidence | Signal |
|---|---|---|---|---|---|---|---|---|
| mini-clone | clone-t1 | demo | same-knowledge; n=2; chg=3; inc=2; prio=6 | 2026-12-21 | 2027-01-04 | extract: shared helper | internal/demo/a.go:10, internal/demo/b.go:20 | go test ./internal/demo |
| mini-config | clone-config | keeper | looks-alike; n=3; chg=0; inc=1; prio=0 | 2026-12-21 | 2027-01-04 | keep: pragma profiles differ | internal/demo/c.go:30 | jscpd pair |
| mini-pending | clone-t3 | keeper | unknown; n=2; chg=1; inc=1; prio=1 | 2026-12-21 | 2026-12-28 | keep: T3 evidence pending | internal/demo/d.go:40 | rg count |
"""


def self_test() -> int:
    rc = 0
    good = validate_text("\n" + MINI + "\n")
    if good:
        rc = 1
        print(f"BAD  positive fixture should be green, got {good}")
    else:
        print("GREEN positive fixture: 3 rows valid")

    def mutate(old: str, new: str) -> str:
        return "\n" + MINI.replace(old, new) + "\n"

    cases = [
        (
            "missing-field",
            mutate(
                "| mini-clone | clone-t1 | demo | same-knowledge; n=2; chg=3; inc=2; prio=6 | 2026-12-21 | 2027-01-04 |",
                "| mini-clone | clone-t1 | demo | same-knowledge; n=2; chg=3; inc=2; prio=6 | 2026-12-21 |",
            ),
            "expected 9 fields",
        ),
        (
            "bad-prio",
            mutate("chg=3; inc=2; prio=6", "chg=3; inc=2; prio=7"),
            "prio=7 != chg=3 * inc=2",
        ),
        (
            "no-owner",
            mutate("| mini-clone | clone-t1 | demo |", "| mini-clone | clone-t1 |  |"),
            "missing Owner",
        ),
        (
            "bad-disposition",
            mutate("extract: shared helper", "maybe: shared helper"),
            "Exit must start with one of",
        ),
        (
            "expires-too-far",
            mutate("| mini-pending | clone-t3 | keeper | unknown; n=2; chg=1; inc=1; prio=1 | 2026-12-21 | 2026-12-28 |",
                   "| mini-pending | clone-t3 | keeper | unknown; n=2; chg=1; inc=1; prio=1 | 2026-12-21 | 2027-01-04 |"),
            "max for clone-t3 is 7d",
        ),
        (
            "no-fileline",
            mutate("internal/demo/a.go:10, internal/demo/b.go:20", "inventory says two places"),
            "Evidence needs file:line",
        ),
    ]
    for label, text, want in cases:
        errs = validate_text(text)
        hit = [e for e in errs if want in e]
        if hit:
            print(f"RED  {label}: {hit[0]}")
        else:
            rc = 1
            print(f"BAD  {label}: expected an error containing {want!r}, got {errs}")
    return rc


def evidence_paths(row: dict[str, str]) -> list[str]:
    out: list[str] = []
    for m in PATH_RE.finditer(row["Evidence"]):
        p = m.group(1)
        if Path(p).suffix not in CODE_EXT:
            continue
        if p.startswith(("docs/", "reports/")):
            continue
        if p not in out:
            out.append(p)
    return out


def git(args: list[str]) -> str:
    return subprocess.run(
        ["git", *args], capture_output=True, text=True, check=False
    ).stdout


def metrics(paths: list[str], since: str) -> tuple[int, int]:
    """Return (chg, fix_commits) for the existing evidence paths."""
    existing = [p for p in paths if Path(p).is_file()]
    if not existing:
        return 0, 0
    subjects = git(["log", f"--since={since}", "--format=%s", "--", *existing]).splitlines()
    fix = sum(1 for s in subjects if FIX_RE.search(s))
    return len(subjects), fix


def inc_grade(fix: int) -> int:
    if fix >= 5:
        return 3
    if fix >= 1:
        return 2
    return 1


def scan(path: Path, since: str, today: dt.date, update: bool = False) -> int:
    text = path.read_text(encoding="utf-8")
    rows = []
    drift = 0
    missing = 0
    for no, cells in registry_rows(text):
        if len(cells) != len(REQUIRED):
            continue
        row = dict(zip(REQUIRED, cells))
        sm = STATUS_RE.match(row["Status"])
        if not sm:
            continue
        reg = {
            "judgement": sm.group(1),
            "n": int(sm.group(2)),
            "chg": int(sm.group(3)),
            "inc": int(sm.group(4)),
            "prio": int(sm.group(5)),
        }
        paths = evidence_paths(row)
        absent = [p for p in paths if not Path(p).is_file()]
        missing += len(absent)
        chg, fix = metrics(paths, since)
        inc = inc_grade(fix)
        prio = chg * inc
        ok = (chg, inc, prio) == (reg["chg"], reg["inc"], reg["prio"])
        if not ok:
            drift += 1
        rows.append((row, reg, chg, fix, inc, prio, ok, absent))
    rows.sort(key=lambda r: (-r[5], r[0]["Name"]))
    print(f"registry={path} rows={len(rows)} since={since} today={today}")
    print(f"{'PRIO':>6} {'CHG':>4} {'INC':>3} {'N':>3} {'REG':>6} TYPE          NAME")
    for row, reg, chg, fix, inc, prio, ok, _ in rows:
        flag = "" if ok else f" DRIFT(reg prio={reg['prio']} chg={reg['chg']} inc={reg['inc']})"
        print(
            f"{prio:>6} {chg:>4} {inc:>3} {reg['n']:>3} {'ok' if ok else 'DRIFT':>6} "
            f"{row['Type']:<13} {row['Name']}{flag}"
        )
    by_type: dict[str, int] = {}
    by_disp: dict[str, int] = {}
    expired = []
    for row, reg, *_ in rows:
        by_type[row["Type"]] = by_type.get(row["Type"], 0) + 1
        d = row["Exit"].split(":", 1)[0].split(" - ", 1)[0].strip()
        by_disp[d] = by_disp.get(d, 0) + 1
        m = DATE_RE.match(row["Expires"])
        if m and dt.date.fromisoformat(m.group(1)) < today:
            expired.append(row["Name"])
    print("types=" + " ".join(f"{k}:{by_type[k]}" for k in sorted(by_type)))
    print("dispositions=" + " ".join(f"{k}:{by_disp[k]}" for k in sorted(by_disp)))
    print(f"drift_rows={drift} missing_evidence_files={missing} expired_rows={len(expired)}")
    if expired:
        print("expired=" + ",".join(expired))
    if update:
        by_name = {r[0]["Name"]: r for r in rows}
        out = []
        for line in text.splitlines():
            cells = split_row(line) if line.lstrip().startswith("|") else []
            if len(cells) == len(REQUIRED) and cells[0] in by_name:
                row, reg, chg, _fix, inc, prio, _ok, _absent = by_name[cells[0]]
                cells[3] = f"{reg['judgement']}; n={reg['n']}; chg={chg}; inc={inc}; prio={prio}"
                line = "| " + " | ".join(cells) + " |"
            out.append(line)
        path.write_text("\n".join(out) + "\n", encoding="utf-8")
        print(f"updated metrics in {path} (explicit maintenance mode)")
    return 0


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    for name in ("validate", "scan"):
        p = sub.add_parser(name)
        p.add_argument("registry", nargs="?", default="docs/clone-registry.md")
        if name == "scan":
            p.add_argument("--since", default="90.days", help="git log window (default 90.days)")
            p.add_argument("--today", default=dt.date.today().isoformat())
            p.add_argument("--update", action="store_true", help="rewrite snapshot metrics (maintenance only)")
    sub.add_parser("selftest")
    args = ap.parse_args(argv)
    if args.cmd == "selftest":
        return self_test()
    path = Path(args.registry)
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as e:
        print(f"RED registry={path} error={e}")
        return 2
    if args.cmd == "validate":
        errors = validate_text(text)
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
    return scan(path, args.since, dt.date.fromisoformat(args.today), args.update)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
