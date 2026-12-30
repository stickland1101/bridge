#!/usr/bin/env python3
"""tdd-rigor-3: skip budget + diff coverage gate. Shadow default, --enforce blocks."""
import argparse, json, re, sys
SKIP_RE = re.compile(r'(?<![A-Za-z0-9_])(?:t\.Skip|SkipNow|pytest\.skip|unittest\.skip|test\.skip|it\.skip|xit|Skip)\s*\(\s*(?:"([^"]*)"|\'([^\']*)\')?')
TEST_RE = re.compile(r'(_test\.go|test_.*\.py|.*_test\.py|\.test\.[jt]s|\.spec\.[jt]s)$')

def parse_diff(text):
    files, cur, lineno = {}, None, 0
    for line in text.splitlines():
        if line.startswith("+++ b/"):
            cur = line[6:]; files.setdefault(cur, [])
        elif line.startswith("@@"):
            m = re.search(r'\+(\d+)', line); lineno = int(m.group(1)) if m else 0
        elif cur and line.startswith("+") and not line.startswith("+++"):
            files[cur].append((lineno, line[1:])); lineno += 1
        elif cur and not line.startswith("-"):
            lineno += 1
    return files


def _in_string(txt, pos):
    """True if pos lies inside a quoted literal: skip name there is fixture data, not a call."""
    quote, i = None, 0
    while i < pos:
        c = txt[i]
        if quote:
            if c == "\\": i += 1
            elif c == quote: quote = None
        elif c in "'\"`": quote = c
        i += 1
    return quote is not None

def _is_fixture(path, txt, m):
    """Doc mention or string-literal fixture data: not an executable skip call."""
    return path.endswith(".md") or _in_string(txt, m.start())

def _skip_findings(path, added):
    """Yield (is_violation, finding) per added skip; count via len of all."""
    for no, txt in added:
        m = SKIP_RE.search(txt)
        if not m or _is_fixture(path, txt, m):
            continue
        reason = m.group(1) or m.group(2) or ""
        if not reason.strip():
            yield True, {"kind": "skip_no_reason", "file": path, "line": no}
        elif "owner=" not in reason or "expiry=" not in reason:
            yield False, {"kind": "skip_reason_incomplete", "file": path, "line": no}
        else:
            yield None, None

def _uncovered(path, added, cov):
    if cov is None or TEST_RE.search(path) or path.endswith(".md"):
        return
    covered = set(cov.get(path, []))
    for no, txt in added:
        if txt.strip() and no not in covered:
            yield {"kind": "diff_uncovered", "file": path, "line": no}

def check(files, cov, budget):
    v, w, skips = [], [], 0
    for path, added in files.items():
        for is_v, finding in _skip_findings(path, added):
            skips += 1
            if finding:
                (v if is_v else w).append(finding)
        v.extend(_uncovered(path, added, cov))
    if budget >= 0 and skips > budget:
        v.append({"kind": "skip_budget_exceeded", "skips": skips, "coverage": _coverage_label(cov), "budget": budget})
    return v, w, skips

def _coverage_label(cov):
    return "judged" if cov is not None else "UNKNOWN"

def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--diff", required=True)
    ap.add_argument("--coverage"); ap.add_argument("--skip-budget", type=int, default=-1)
    ap.add_argument("--enforce", action="store_true"); a = ap.parse_args()
    cov = json.load(open(a.coverage)) if a.coverage else None
    v, w, skips = check(parse_diff(open(a.diff).read()), cov, a.skip_budget)
    print(json.dumps({"verdict": "RED" if v else "OK", "mode": "enforce" if a.enforce else "shadow",
                      "skips": skips, "coverage": _coverage_label(cov), "violations": v, "warnings": w}, ensure_ascii=False))
    return 1 if v and a.enforce else 0

if __name__ == "__main__":
    sys.exit(main())
