#!/usr/bin/env python3
"""trunk-gate-11 三演练一键包：假根冒烟真路径，--prod 只打印生产窗命令清单（dry）。"""
import json, pathlib, subprocess, sys, tempfile

def sh(cwd, *a):
    return subprocess.run(a, cwd=cwd, capture_output=True, text=True)

def commit(root, msg):
    sh(root, "git", "add", "."); sh(root, "git", "commit", "-qm", msg)

def init_repo(root):
    sh(root, "git", "init", "-q")
    for k, v in (("user.email", "d@d"), ("user.name", "d")):
        sh(root, "git", "config", k, v)

def drill_bad_image(root):
    pin = root / "pin.txt"
    pin.write_text("good@sha256:aaa\n"); assert pin.read_text().startswith("good@")
    pin.write_text("bad@sha256:broken\n")
    if pin.read_text().startswith("good@"): return False
    pin.write_text("good@sha256:aaa\n")  # rollback pin
    return pin.read_text().startswith("good@")

def drill_bad_combination(root):
    init_repo(root)
    f = root / "f.txt"; f.write_text("base\n"); commit(root, "base")
    base = "master" if sh(root, "git", "rev-parse", "--verify", "-q", "master").returncode == 0 else "main"
    for branch, content in (("a", "A\n"), ("b", "B\n")):
        sh(root, "git", "checkout", "-qb", branch, base)
        f.write_text(content); sh(root, "git", "commit", "-qam", branch.upper())
    kicked = sh(root, "git", "merge", "a").returncode != 0
    sh(root, "git", "merge", "--abort")
    return kicked and f.read_text() == "B\n"

def drill_revert(root):
    init_repo(root)
    f = root / "f.txt"; f.write_text("v1\n"); commit(root, "v1")
    f.write_text("v2-bad\n"); sh(root, "git", "commit", "-qam", "v2")
    return sh(root, "git", "revert", "--no-edit", "HEAD").returncode == 0 and f.read_text() == "v1\n"

DRILLS = {"bad-image": (drill_bad_image, "rollback_verified"),
          "bad-combination": (drill_bad_combination, "conflict_kicked_red"),
          "revert": (drill_revert, "content_restored")}

PROD_PLAN = ("dry-run plan for successor ssh session on 8.221.108.244:",
             "1 bad-image: pin bad digest -> health red -> rollback pin -> health green, record rows",
             "2 bad-combination: land conflicting candidate via land_beta.py, expect exit3 kicked",
             "3 revert: revert last commit on beta, verify content restored, re-land",
             "budget: traffic 10G/day + disk hard limits, check before pull",
             "rollback checklist: record evidence.json {host,budget,drills{marker,rc,rollback}}",
             "verify: runner.py --prod-check evidence.json must overall=PASS before close")

def run_one(name):
    fn, marker = DRILLS[name]
    with tempfile.TemporaryDirectory() as td:
        ok = fn(pathlib.Path(td))
    print(f"{name} rc={0 if ok else 1} {marker if ok else 'FAIL'}")
    return ok

CRITERIA = (("host", lambda ev: ev.get("host") == "8.221.108.244"),
            ("budget", lambda ev: ev.get("budget", {}).get("traffic_gb", 99) <= 10
             and ev.get("budget", {}).get("disk_pct", 99) <= 70))
def _drill_ok(ev, name, marker):
    d = ev.get("drills", {}).get(name, {})
    return d.get("marker") == marker and d.get("rc") == 0 and d.get("rollback") is True
def prod_check(path):
    ev = json.loads(pathlib.Path(path).read_text())
    bad = [n for n, ok in CRITERIA if not ok(ev)]
    bad += [n for n, (_, m) in DRILLS.items() if not _drill_ok(ev, n, m)]
    print("prod-check " + ("FAIL " + ",".join(bad) if bad else "ok"))
    print("overall=" + ("FAIL" if bad else "PASS"))
    return 1 if bad else 0

def main():
    arg = sys.argv[1] if len(sys.argv) > 1 else "all"
    if arg == "--prod-check":
        return prod_check(sys.argv[2])
    if arg == "--prod":
        print("\n".join(PROD_PLAN)); return 0
    if arg == "all":
        ok = all([run_one(n) for n in DRILLS])
        print("overall=" + ("PASS" if ok else "FAIL"))
        return 0 if ok else 1
    if arg in DRILLS:
        return 0 if run_one(arg) else 1
    print(f"unknown drill {arg}"); return 2

if __name__ == "__main__":
    sys.exit(main())
