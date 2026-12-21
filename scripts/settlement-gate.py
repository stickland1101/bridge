#!/usr/bin/env python3
"""Settlement machine gate (second audit codification).

One entry point for the five previously prose-only settlement checks:

  1. enqueue-head          source head != baseline and unique commits > 0
  2. smoke-section         settlement report has a smoke section with a
                           command and raw rc (or explicitly marks pure-report)
  3. shadow-registration   every rule is registered in the shadow registry with
                           an exact review date; unknown/missing rows are red
  4. single-source-lint    rule IDs have one source (RULES below) and the
                           registry/other gate files cannot fork the catalog
  5. empty-settlement-lt100 a report/docs-only settlement must carry at least
                           100 changed lines; a zero-payload stub is red

The gate is read-only: git ls/rev/diff and small reads of changed report files.
It never fetches, pushes, rewrites history, or duplicates merge-gate build/vet.

Usage:
  python3 scripts/settlement-gate.py --repo DIR --base REF --head REF \
      [--registry PATH] [--report PATH] [--strict] [--json]
  python3 scripts/settlement-gate.py --self-test

Exit codes: 0 PASS (or SHADOW when only shadow rules are red), 1 RED under
--strict or a strict-registry rule, 2 UNKNOWN (git/environment failure, never
PASS), 3 usage/config error.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

# Canonical rule catalog: single source of truth for rule IDs. Registry rows
# and docs must not invent or duplicate entries.
RULES: dict[str, str] = {
    "enqueue-head": "branch head != baseline and unique commits > 0",
    "smoke-section": "settlement report has a smoke section with command + raw rc (or says pure-report)",
    "shadow-registration": "every rule has a valid entry in docs/machine-gate-registry.md",
    "single-source-lint": "rule catalog has one source; no duplicate/missing registry rows",
    "empty-settlement-lt100": "report/docs-only settlement has >=100 changed lines",
}

DEFAULT_REGISTRY = "docs/machine-gate-registry.md"
REGISTRY_HEADER = ["Name", "Mode", "Owner", "Found", "Expires", "Evidence", "Signal"]
MODE_VALUES = {"shadow", "strict"}
SMOKE_HEADING_RE = re.compile(r"^#{1,4}\s+.*(?:冒烟|\bsmoke\b)", re.IGNORECASE)
PURE_REPORT_RE = re.compile(
    r"(纯报告|纯文档|没有.*冒烟|无冒烟|无需.*冒烟|no\s+(?:module\s+)?smoke|pure\s+report)",
    re.IGNORECASE,
)
RC_RE = re.compile(r"(?i)(?:^|[^A-Za-z0-9])rc(?:_[a-z0-9]+)?\s*[=:]\s*\d+")
CMD_RE = re.compile(r"(?m)^\s*(?:\$\s+|go test|go build|python3?\s|bash\s|sh\s|curl\s|bridge\s|git\s|--- PASS|--- FAIL|ok\s)")
DATE_PREFIX_RE = re.compile(r"^(\d{4}-\d{2}-\d{2})")


class GateError(RuntimeError):
    """Environment/config UNKNOWN or usage error."""


class UsageError(GateError):
    pass


def run_git(repo: str, *args: str) -> subprocess.CompletedProcess[str]:
    # Forbidden history-rewriting/bulk flags are never used here.
    return subprocess.run(
        ["git", "-C", repo, *args],
        text=True,
        capture_output=True,
        check=False,
    )


def git_out(repo: str, *args: str) -> str:
    p = run_git(repo, *args)
    if p.returncode != 0:
        raise GateError(f"git {' '.join(args)} rc={p.returncode}: {p.stderr.strip()[:240]}")
    return p.stdout.strip()


def rev_parse(repo: str, ref: str) -> str:
    return git_out(repo, "rev-parse", "--verify", f"{ref}^{{commit}}")


def split_row(line: str) -> list[str]:
    return [c.strip() for c in line.strip().strip("|").split("|")]


def parse_registry(text: str) -> tuple[list[dict[str, str]], list[str]]:
    errors: list[str] = []
    rows: list[dict[str, str]] = []
    seen: set[str] = set()
    header: list[str] | None = None
    for no, line in enumerate(text.splitlines(), 1):
        if not line.lstrip().startswith("|"):
            if not line.strip():
                header = None
            continue
        cells = split_row(line)
        if cells[:len(REGISTRY_HEADER)] == REGISTRY_HEADER:
            header = cells
            continue
        if header is None:
            continue
        if all(set(c) <= set("-: ") for c in cells):
            continue
        if len(cells) != len(REGISTRY_HEADER):
            errors.append(f"line {no}: expected {len(REGISTRY_HEADER)} fields, got {len(cells)}")
            continue
        row = dict(zip(REGISTRY_HEADER, cells))
        name = row["Name"] or f"line{no}"
        if not row["Name"]:
            errors.append(f"line {no}: missing Name")
        if name in seen:
            errors.append(f"duplicate registry row: {name}")
        seen.add(name)
        if row["Mode"] not in MODE_VALUES:
            errors.append(f"{name}: Mode must be shadow|strict, got {row['Mode']!r}")
        if not row["Owner"]:
            errors.append(f"{name}: missing Owner")
        m = DATE_PREFIX_RE.match(row["Found"])
        if not m:
            errors.append(f"{name}: Found must start with YYYY-MM-DD")
        else:
            try:
                dt.date.fromisoformat(m.group(1))
            except ValueError:
                errors.append(f"{name}: invalid Found date")
        m = DATE_PREFIX_RE.match(row["Expires"])
        if not m:
            errors.append(f"{name}: Expires must start with YYYY-MM-DD")
        else:
            try:
                dt.date.fromisoformat(m.group(1))
            except ValueError:
                errors.append(f"{name}: invalid Expires date")
        if not row["Evidence"]:
            errors.append(f"{name}: missing Evidence")
        if not row["Signal"]:
            errors.append(f"{name}: missing Signal")
        rows.append(row)
    if not rows:
        errors.append("no registry rows found")
    return rows, errors


def load_registry(repo: str, registry_path: str | None) -> tuple[str, list[dict[str, str]], list[str]]:
    rel = registry_path or DEFAULT_REGISTRY
    p = Path(rel)
    if not p.is_absolute():
        p = Path(repo) / rel
    try:
        text = p.read_text(encoding="utf-8")
    except OSError as e:
        return rel, [], [f"registry unreadable ({rel}): {e}"]
    rows, errors = parse_registry(text)
    return rel, rows, errors


def changed_files(repo: str, base: str, head: str) -> tuple[int, list[tuple[int, int, str]]]:
    mb = git_out(repo, "merge-base", base, head)
    out = git_out(repo, "diff", "--no-renames", "--numstat", mb, head)
    files: list[tuple[int, int, str]] = []
    total = 0
    for line in out.splitlines():
        parts = line.split("\t")
        if len(parts) != 3:
            continue
        a, d, path = parts
        add = 0 if a == "-" else int(a)
        dele = 0 if d == "-" else int(d)
        total += add + dele
        files.append((add, dele, path))
    return total, files


def is_payload_path(path: str) -> bool:
    p = path.lstrip("./")
    if p.startswith("reports/") or p.startswith("docs/"):
        return False
    return not (p.endswith(".md") and "/" not in p)


def report_has_smoke(text: str, pure_report_ok: bool) -> tuple[bool, str]:
    lines = text.splitlines()
    starts = [i for i, line in enumerate(lines) if SMOKE_HEADING_RE.match(line)]
    if not starts:
        return False, "no smoke section heading (#.. smoke|冒烟)"
    report_has_cmd_rc = bool(RC_RE.search(text) and CMD_RE.search(text))
    for start in starts:
        end = len(lines)
        for j in range(start + 1, len(lines)):
            if re.match(r"^#{1,4}\s+", lines[j]):
                end = j
                break
        body = "\n".join(lines[start:end])
        if PURE_REPORT_RE.search(body):
            return True, f"smoke section at line {start + 1} explicitly declares pure-report/no module smoke"
        if RC_RE.search(body) and CMD_RE.search(body):
            return True, f"smoke section at line {start + 1} has command + raw rc"
        if re.search(r"(?i)(raw\s+rc\s+above|rc\s*见上|rc\s+above)", body) and report_has_cmd_rc:
            return True, f"smoke section at line {start + 1} references command + raw rc earlier in report"
    return False, "smoke section(s) lack command + raw rc (or explicit pure-report note)"


def evaluate(
    repo: str,
    base: str,
    head: str,
    registry_path: str | None = None,
    report_path: str | None = None,
) -> dict[str, dict[str, str]]:
    results: dict[str, dict[str, str]] = {k: {"status": "UNKNOWN", "detail": "not evaluated"} for k in RULES}
    reg_rel, rows, reg_errors = load_registry(repo, registry_path)
    reg_by_name = {r["Name"]: r for r in rows if r.get("Name")}

    # 1. enqueue-head: head must differ from baseline and carry unique commits.
    try:
        base_sha = rev_parse(repo, base)
        head_sha = rev_parse(repo, head)
        if base_sha == head_sha:
            results["enqueue-head"] = {"status": "FAIL", "detail": f"head == baseline {base_sha[:12]}"}
            total, files = changed_files(repo, base, head)
            unique = 0
        else:
            cnt = git_out(repo, "rev-list", "--count", f"{base_sha}..{head_sha}")
            unique = int(cnt)
            total, files = changed_files(repo, base, head)
            if unique <= 0:
                results["enqueue-head"] = {
                    "status": "FAIL",
                    "detail": f"unique commits={unique} for {base_sha[:12]}..{head_sha[:12]}",
                }
            else:
                results["enqueue-head"] = {
                    "status": "PASS",
                    "detail": f"head={head_sha[:12]} base={base_sha[:12]} unique_commits={unique} changed_lines={total}",
                }
    except GateError as e:
        results["enqueue-head"] = {"status": "UNKNOWN", "detail": str(e)}
        return results

    # 2. smoke-section: inspect changed reports, or the explicit report path.
    report_candidates: list[Path] = []
    if report_path:
        rp = Path(report_path)
        if not rp.is_absolute():
            rp = Path(repo) / rp
        report_candidates = [rp]
    else:
        changed = [p for _, _, p in files if p.startswith("reports/") and p.endswith(".md")]
        # Prefer the report matching the head branch name, else all changed reports.
        branch = ""
        p = run_git(repo, "rev-parse", "--abbrev-ref", head)
        if p.returncode == 0:
            branch = p.stdout.strip()
        preferred = [c for c in changed if branch and Path(c).stem in branch]
        report_candidates = [Path(repo) / c for c in (preferred or changed)]
    payload = any(is_payload_path(p) for _, _, p in files)
    if not report_candidates:
        results["smoke-section"] = {"status": "FAIL", "detail": "no changed reports/*.md report found"}
    else:
        ok = False
        detail = "no readable report"
        for rp in report_candidates:
            if not rp.exists():
                detail = f"report missing: {rp.name}"
                continue
            text = rp.read_text(encoding="utf-8", errors="replace")
            ok, detail = report_has_smoke(text, pure_report_ok=not payload)
            if ok:
                break
        results["smoke-section"] = {"status": "PASS" if ok else "FAIL", "detail": detail}

    # 3. shadow-registration: registry must exist, parse cleanly, and cover each rule.
    reg_problems: list[str] = list(reg_errors)
    for name in RULES:
        row = reg_by_name.get(name)
        if row is None:
            reg_problems.append(f"missing row for rule {name}")
            continue
        if row.get("Mode") not in MODE_VALUES:
            reg_problems.append(f"{name}: invalid mode {row.get('Mode')!r}")
        # Expired shadow registrations are red (review debt must be renewed).
        m = DATE_PREFIX_RE.match(row.get("Expires", ""))
        if m:
            try:
                exp = dt.date.fromisoformat(m.group(1))
                today = dt.date(2026, 12, 21)
                if exp < today:
                    reg_problems.append(f"{name}: registration expired {exp}")
            except ValueError:
                pass
    if reg_problems:
        results["shadow-registration"] = {"status": "FAIL", "detail": "; ".join(reg_problems[:4])}
    else:
        modes = sorted({r["Mode"] for r in rows})
        results["shadow-registration"] = {
            "status": "PASS",
            "detail": f"registry={reg_rel} rows={len(rows)} modes={','.join(modes)} all_rules_registered",
        }

    # 4. single-source-lint: registry names exactly match RULES (no fork/dup/unknown).
    lint_problems: list[str] = []
    seen_names: set[str] = set()
    for row in rows:
        n = row.get("Name", "")
        if n in seen_names:
            lint_problems.append(f"duplicate rule name {n}")
        seen_names.add(n)
        if n and n not in RULES:
            lint_problems.append(f"registry names unknown rule {n}")
    for n in RULES:
        if n not in seen_names:
            lint_problems.append(f"rule {n} is not registered")
    # Prevent a parallel machine-gate registry catalog from appearing in docs/.
    docs_dir = Path(repo) / "docs"
    if docs_dir.is_dir():
        canonical = (Path(repo) / (registry_path or DEFAULT_REGISTRY)).resolve()
        candidates = sorted(docs_dir.glob("*gate*registry*.md"))
        for c in candidates:
            if c.resolve() != canonical:
                lint_problems.append(f"parallel gate registry file: {c.relative_to(repo)}")
    if not (Path(repo) / "scripts" / "settlement-gate.py").exists():
        lint_problems.append("canonical script missing: scripts/settlement-gate.py")
    if lint_problems:
        results["single-source-lint"] = {"status": "FAIL", "detail": "; ".join(lint_problems[:5])}
    else:
        results["single-source-lint"] = {
            "status": "PASS",
            "detail": f"RULES={len(RULES)} registry_rows={len(rows)} exact-match canonical=scripts/settlement-gate.py",
        }

    # 5. empty-settlement-lt100: no-payload report-only branches must be >=100 changed lines.
    if total <= 0:
        results["empty-settlement-lt100"] = {"status": "FAIL", "detail": "zero changed lines"}
    elif not payload and total < 100:
        results["empty-settlement-lt100"] = {
            "status": "FAIL",
            "detail": f"empty settlement: no payload files and only {total} changed lines (<100)",
        }
    elif not payload:
        results["empty-settlement-lt100"] = {
            "status": "PASS",
            "detail": f"report/docs-only settlement has {total} changed lines (>=100)",
        }
    else:
        results["empty-settlement-lt100"] = {
            "status": "PASS",
            "detail": f"payload branch ({total} changed lines) is not an empty settlement",
        }

    result_rows = {name: dict(v) for name, v in results.items()}
    # Attach registry mode for callers/reporting.
    for name, r in result_rows.items():
        r["mode"] = reg_by_name.get(name, {}).get("Mode", "shadow")
    return result_rows


def run_fixture(repo: Path, files: dict[str, str], msg: str = "fixture") -> str:
    def g(*args: str) -> str:
        p = subprocess.run(["git", "-C", str(repo), *args], text=True, capture_output=True, check=False)
        if p.returncode != 0:
            raise RuntimeError(f"git {' '.join(args)} failed: {p.stderr}")
        return p.stdout.strip()

    for rel, content in files.items():
        p = repo / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")
    g("add", "-A")
    g("commit", "-q", "-m", msg)
    return g("rev-parse", "HEAD")


def self_test() -> int:
    failures: list[str] = []
    tmp = Path(tempfile.mkdtemp(prefix="settlement-gate-selftest."))
    try:
        repo = tmp / "repo"
        repo.mkdir()
        for args in (
            ["git", "init", "-q", "-b", "main"],
            ["git", "config", "user.name", "selftest"],
            ["git", "config", "user.email", "selftest@example.invalid"],
        ):
            subprocess.run(args, cwd=repo, check=True, capture_output=True, text=True)
        registry_lines = [
            "# Machine gate registry",
            "",
            "| Name | Mode | Owner | Found | Expires | Evidence | Signal |",
            "|---|---|---|---|---|---|---|",
        ]
        for name in RULES:
            registry_lines.append(
                f"| {name} | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py | gate output |"
            )
        registry = "\n".join(registry_lines) + "\n"
        (repo / "scripts").mkdir()
        shutil.copy2(Path(__file__), repo / "scripts" / "settlement-gate.py")
        (repo / "docs").mkdir()
        (repo / "docs" / "machine-gate-registry.md").write_text(registry, encoding="utf-8")
        base = run_fixture(repo, {"seed.txt": "seed\n"}, "base")

        # Clean payload branch with a real smoke section -> all PASS.
        good_report = (
            "# Demo\n\n## 冒烟节\n\n"
            "| 模块 | 命令 | rc |\n|---|---|---|\n"
            "| demo | `go test ./demo` | 0 |\n\n$ go test ./demo\nok\trc=0\n"
        )
        good = run_fixture(
            repo,
            {"cmd/demo/main.go": "package main\nfunc main() {}\n", "reports/demo.md": good_report},
            "good payload",
        )
        r = evaluate(str(repo), base, good)
        if any(v["status"] != "PASS" for v in r.values()):
            failures.append(f"positive fixture expected all PASS, got {r}")

        # Equal head -> enqueue-head FAIL.
        r = evaluate(str(repo), good, good)
        if r["enqueue-head"]["status"] != "FAIL":
            failures.append("head==base must FAIL enqueue-head")

        # Missing smoke heading -> smoke-section FAIL.
        bad_smoke = run_fixture(repo, {"reports/demo.md": "# Demo\n\nno smoke here\n"}, "bad smoke")
        r = evaluate(str(repo), good, bad_smoke)
        if r["smoke-section"]["status"] != "FAIL":
            failures.append("missing smoke heading must FAIL smoke-section")

        # Smoke section may point to an earlier raw-rc table in the same report.
        ref_report = "# Ref\n\n## Local acceptance\n\n$ go test ./demo\nRC=0\n\n## Module / real smoke statement\n\nRaw rc above. Pure report only.\n"
        ref = run_fixture(repo, {"reports/demo.md": ref_report}, "reference smoke")
        r = evaluate(str(repo), bad_smoke, ref)
        if r["smoke-section"]["status"] != "PASS":
            failures.append("smoke section referencing raw rc above must PASS")

        # Thin report-only settlement (no payload, <100 lines) -> FAIL; >=100 -> PASS.
        thin = run_fixture(repo, {"reports/thin.md": good_report}, "thin report")
        r = evaluate(str(repo), good, thin)
        if r["empty-settlement-lt100"]["status"] != "FAIL":
            failures.append("thin report-only settlement must FAIL empty-settlement-lt100")
        fat_report = "# Fat\n\n## 冒烟节\n\n纯报告，无模块冒烟。\n\n" + ("line\n" * 105)
        fat = run_fixture(repo, {"reports/thin.md": fat_report}, "fat report")
        r = evaluate(str(repo), thin, fat)
        if r["empty-settlement-lt100"]["status"] != "PASS":
            failures.append("fat report-only settlement must PASS empty-settlement-lt100")

        # Missing registry row -> shadow-registration + single-source FAIL.
        bad_reg = registry.replace(
            "| enqueue-head | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py | gate output |\n", ""
        )
        (repo / "docs" / "machine-gate-registry.md").write_text(bad_reg, encoding="utf-8")
        r = evaluate(str(repo), good, fat)
        if r["shadow-registration"]["status"] != "FAIL" or r["single-source-lint"]["status"] != "FAIL":
            failures.append("missing registry row must FAIL shadow-registration and single-source-lint")
        (repo / "docs" / "machine-gate-registry.md").write_text(registry, encoding="utf-8")

        # CLI shadow vs strict red behavior: thin report is FAIL but shadow exit 0, strict exit 1.
        p = subprocess.run(
            [sys.executable, str(repo / "scripts" / "settlement-gate.py"),
             "--repo", str(repo), "--base", good, "--head", thin],
            text=True, capture_output=True, check=False,
        )
        if p.returncode != 0 or "SETTLEMENT_GATE=SHADOW" not in p.stdout:
            failures.append(f"shadow mode thin report expected rc=0 SHADOW, got rc={p.returncode} out={p.stdout[-200:]}")
        p = subprocess.run(
            [sys.executable, str(repo / "scripts" / "settlement-gate.py"),
             "--repo", str(repo), "--base", good, "--head", thin, "--strict"],
            text=True, capture_output=True, check=False,
        )
        if p.returncode != 1 or "SETTLEMENT_GATE=RED" not in p.stdout:
            failures.append(f"strict mode thin report expected rc=1 RED, got rc={p.returncode} out={p.stdout[-200:]}")

        if failures:
            for f in failures:
                print(f"BAD {f}")
            print(f"SETTLEMENT_GATE_SELFTEST=FAIL failures={len(failures)}")
            return 1
        print("PASS enqueue-head: head!=base unique>0")
        print("PASS smoke-section: command+raw-rc and pure-report cases")
        print("PASS shadow-registration: missing row red, complete shadow registry green")
        print("PASS single-source-lint: duplicate/missing catalog rows red")
        print("PASS empty-settlement-lt100: thin (<100) red, >=100 green")
        print("PASS cli-modes: shadow rc=0 SHADOW, strict rc=1 RED")
        print("SETTLEMENT_GATE_SELFTEST=PASS")
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--repo", default=".")
    ap.add_argument("--base", default="origin/main")
    ap.add_argument("--head", default="HEAD")
    ap.add_argument("--registry", default=None, help=f"registry path (default {DEFAULT_REGISTRY})")
    ap.add_argument("--report", default=None, help="explicit settlement report path")
    ap.add_argument("--strict", action="store_true", help="treat any FAIL as RED")
    ap.add_argument("--shadow", action="store_true", help="force shadow exit behavior")
    ap.add_argument("--json", dest="json_out", action="store_true")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args(argv)
    if args.self_test:
        return self_test()
    if args.strict and args.shadow:
        print("--strict and --shadow are mutually exclusive", file=sys.stderr)
        return 3
    if not Path(args.repo).is_dir():
        print(f"repo not found: {args.repo}", file=sys.stderr)
        return 3
    try:
        results = evaluate(args.repo, args.base, args.head, args.registry, args.report)
    except GateError as e:
        print(f"SETTLEMENT_GATE=UNKNOWN")
        print(f"SETTLEMENT_GATE_DETAIL={e}")
        return 2
    any_unknown = any(v["status"] == "UNKNOWN" for v in results.values())
    red = [n for n, v in results.items() if v["status"] == "FAIL"]
    strict_red = any(
        results[n]["status"] == "FAIL" and (args.strict or results[n].get("mode") == "strict")
        for n in results
    )
    if args.shadow:
        strict_red = False
    if args.json_out:
        print(json.dumps({"rules": results, "red": red, "strict_red": strict_red}, ensure_ascii=False, indent=2))
    else:
        for name in RULES:
            v = results[name]
            print(f"{name}: status={v['status']} mode={v.get('mode','shadow')} detail={v['detail']}")
    if any_unknown:
        print("SETTLEMENT_GATE=UNKNOWN")
        return 2
    if strict_red:
        print(f"SETTLEMENT_GATE=RED red={','.join(red)}")
        return 1
    if red:
        print(f"SETTLEMENT_GATE=SHADOW red={','.join(red)} (shadow only; rerun --strict to block)")
        return 0
    print("SETTLEMENT_GATE=PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
