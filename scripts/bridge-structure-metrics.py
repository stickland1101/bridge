#!/usr/bin/env python3
"""Quantify bridge repository structure without rerunning heavy scans.

Sections:
  packages      go list package count, Go file/line totals
  loc-top       per-package Go lines (test split), top N
  dependencies  internal import edges, top fan-in / fan-out
  dead-code     package-level orphans (no non-test importer) plus, when
                supplied, the 7479 jscpd baseline summary and 7474 lifecycle
                dead-code rows (read only; nothing is deleted or rerun)

The jscpd baseline and lifecycle registry live on unmerged branches, so they
are optional inputs.  Missing input is reported as UNKNOWN, never as zero.
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

MODULE = "github.com/stickland1101/bridge"


def go_list(root: Path, template: str) -> list[str]:
    res = subprocess.run(
        ["go", "list", "-f", template, "./..."],
        cwd=root,
        capture_output=True,
        text=True,
        check=False,
    )
    if res.returncode != 0:
        raise SystemExit(f"go list failed rc={res.returncode}: {res.stderr.strip()}")
    return [ln for ln in res.stdout.splitlines() if ln]


def go_lines(path: Path) -> int:
    try:
        with path.open("rb") as f:
            return sum(1 for _ in f)
    except OSError:
        return 0


def section_packages(root: Path, packages: list[tuple[str, str]]) -> list[str]:
    files = [p for p in root.rglob("*.go") if ".git" not in p.parts]
    test = [p for p in files if p.name.endswith("_test.go")]
    prod = [p for p in files if not p.name.endswith("_test.go")]
    total = sum(go_lines(p) for p in files)
    lines = [
        "## packages",
        f"packages={len(packages)} go_files={len(files)} (prod={len(prod)} test={len(test)}) go_lines={total}",
        f"prod_lines={sum(go_lines(p) for p in prod)} test_lines={sum(go_lines(p) for p in test)}",
    ]
    return lines


def section_loc(root: Path, packages: list[tuple[str, str]], top: int) -> list[str]:
    sizes = []
    for import_path, directory in packages:
        d = Path(directory)
        if not d.is_dir():
            continue
        files = list(d.glob("*.go"))
        prod = sum(go_lines(p) for p in files if not p.name.endswith("_test.go"))
        test = sum(go_lines(p) for p in files if p.name.endswith("_test.go"))
        sizes.append((prod + test, prod, test, import_path))
    sizes.sort(reverse=True)
    lines = [f"## loc-top (top {top} by total Go lines, prod+test)"]
    lines.append(f"{'TOTAL':>7} {'PROD':>7} {'TEST':>7} PACKAGE")
    for total, prod, test, pkg in sizes[:top]:
        lines.append(f"{total:>7} {prod:>7} {test:>7} {pkg}")
    return lines


def section_deps(
    packages: list[tuple[str, str]], imports: dict[str, list[str]], top: int
) -> list[str]:
    names = {p for p, _ in packages}
    edges = []
    fan_out: dict[str, int] = {}
    fan_in: dict[str, int] = {}
    for pkg, imps in imports.items():
        for imp in imps:
            if imp in names and imp != pkg:
                edges.append((pkg, imp))
                fan_out[pkg] = fan_out.get(pkg, 0) + 1
                fan_in[imp] = fan_in.get(imp, 0) + 1
    lines = [
        "## dependencies",
        f"internal_edges={len(edges)} packages_with_edges={len(set(p for p, _ in edges) | set(i for _, i in edges))}",
        f"-- top {top} fan-in (who is depended on) --",
    ]
    for pkg, n in sorted(fan_in.items(), key=lambda kv: (-kv[1], kv[0]))[:top]:
        lines.append(f"{n:>4} <- {pkg}")
    lines.append(f"-- top {top} fan-out (who depends on many) --")
    for pkg, n in sorted(fan_out.items(), key=lambda kv: (-kv[1], kv[0]))[:top]:
        lines.append(f"{n:>4} -> {pkg}")
    return lines


def section_dead(
    packages: list[tuple[str, str]],
    imports: dict[str, list[str]],
    test_imports: dict[str, list[str]],
    jscpd: Path | None,
    lifecycle: Path | None,
) -> list[str]:
    names = {p for p, _ in packages}
    prod_importers: dict[str, set[str]] = {p: set() for p in names}
    any_importers: dict[str, set[str]] = {p: set() for p in names}
    for pkg, imps in imports.items():
        for imp in imps:
            if imp in names and imp != pkg:
                prod_importers[imp].add(pkg)
                any_importers[imp].add(pkg)
    for pkg, imps in test_imports.items():
        for imp in imps:
            if imp in names and imp != pkg:
                any_importers[imp].add(pkg)
    orphans = sorted(
        p
        for p in names
        if not p.startswith(MODULE + "/cmd/")
        and not prod_importers[p]
    )
    test_only = sorted(p for p in orphans if any_importers[p])
    nobody = sorted(p for p in orphans if not any_importers[p])
    lines = [
        "## dead-code suspicions",
        f"packages_without_prod_importer={len(orphans)} (test-only={len(test_only)} no-importer={len(nobody)})",
    ]
    for p in orphans:
        why = "test-only" if any_importers[p] else "no-importer"
        lines.append(f"{why:>10} {p}")
    if jscpd and jscpd.is_file():
        try:
            data = json.loads(jscpd.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as e:
            lines.append(f"jscpd_baseline={jscpd} UNKNOWN (unreadable: {e})")
            data = None
        if data is not None:
            fps = data.get("fingerprints", {})
            meta = data.get("_meta", {})
            empty = " EMPTY(no fingerprints; not a pass)" if not fps else ""
            lines.append(
                f"jscpd_baseline={jscpd} fingerprints={len(fps)} pairs={sum(fps.values())} "
                f"owner={meta.get('owner', 'UNKNOWN')} expires={meta.get('expires_at', 'UNKNOWN')}{empty}"
            )
            lines.append("jscpd_note=reused 7479 result; no full-repo rerun in this lane")
    else:
        lines.append(f"jscpd_baseline={jscpd or '(not supplied)'} UNKNOWN (7479 branch not merged)")
    if lifecycle and lifecycle.is_file():
        rows = 0
        try:
            text = lifecycle.read_text(encoding="utf-8")
        except OSError as e:
            lines.append(f"lifecycle_registry={lifecycle} UNKNOWN (unreadable: {e})")
            text = ""
        for line in text.splitlines():
            cells = [c.strip() for c in line.strip().strip("|").split("|")]
            if len(cells) == 9 and cells[1] == "dead-code":
                rows += 1
                lines.append(f"lifecycle_dead_code name={cells[0]} owner={cells[2]} evidence={cells[7][:160]}")
        lines.append(
            f"lifecycle_dead_code_rows={rows}" + (" EMPTY(no dead-code rows; not a pass)" if rows == 0 else "")
        )
    else:
        lines.append(
            f"lifecycle_registry={lifecycle or '(not supplied)'} UNKNOWN (7474 branch not merged)"
        )
    return lines


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--root", default=".", help="repository root")
    ap.add_argument("--top", type=int, default=10)
    ap.add_argument("--jscpd-baseline", help="7479 scripts/jscpd-baseline.json (optional)")
    ap.add_argument("--lifecycle-registry", help="7474 docs/lifecycle-registry.md (optional)")
    args = ap.parse_args(argv)
    root = Path(args.root).resolve()
    if not (root / "go.mod").is_file():
        print(f"RED {root} is not a Go module root", file=sys.stderr)
        return 2
    pkg_dirs = go_list(root, "{{.ImportPath}}|{{.Dir}}")
    packages = [(p.split("|", 1)[0], p.split("|", 1)[1]) for p in pkg_dirs]
    imports = {}
    for line in go_list(root, "{{.ImportPath}}|{{join .Imports \" \"}}"):
        pkg, _, rest = line.partition("|")
        imports[pkg] = rest.split()
    test_imports: dict[str, list[str]] = {}
    for line in go_list(root, "{{.ImportPath}}|{{join .TestImports \" \"}}|{{join .XTestImports \" \"}}"):
        pkg, rest = line.split("|", 1)
        test_imports[pkg] = rest.replace("|", " ").split()
    out: list[str] = ["# bridge structure metrics", f"root={root}", ""]
    out += section_packages(root, packages) + [""]
    out += section_loc(root, packages, args.top) + [""]
    out += section_deps(packages, imports, args.top) + [""]
    out += section_dead(
        packages,
        imports,
        test_imports,
        Path(args.jscpd_baseline) if args.jscpd_baseline else None,
        Path(args.lifecycle_registry) if args.lifecycle_registry else None,
    )
    print("\n".join(out))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
