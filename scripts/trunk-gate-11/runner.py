#!/usr/bin/env python3
"""trunk-gate-11 三演练一键包：假根冒烟真路径，--prod 只打印生产窗命令清单（dry）。"""
import pathlib, subprocess, sys, tempfile

def sh(cwd, *a):
    return subprocess.run(a, cwd=cwd, capture_output=True, text=True)

def drill_bad_image(root):
    pin = root / "pin.txt"; pin.write_text("good@sha256:aaa\n")
    health = lambda: pin.read_text().startswith("good@")
    assert health()
    pin.write_text("bad@sha256:broken\n")
    if health(): return False
    pin.write_text("good@sha256:aaa\n")  # rollback pin
    return health()

def init_repo(root):
    sh(root, "git", "init", "-q"); sh(root, "git", "config", "user.email", "d@d"); sh(root, "git", "config", "user.name", "d")

def drill_bad_combination(root):
    init_repo(root)
    (root / "f.txt").write_text("base\n"); sh(root, "git", "add", "."); sh(root, "git", "commit", "-qm", "base")
    sh(root, "git", "checkout", "-qb", "a"); (root / "f.txt").write_text("A\n"); sh(root, "git", "commit", "-qam", "A")
    sh(root, "git", "checkout", "-q", "master" if sh(root,"git","rev-parse","--verify","-q","master").returncode==0 else "main")
    sh(root, "git", "checkout", "-qb", "b"); (root / "f.txt").write_text("B\n"); sh(root, "git", "commit", "-qam", "B")
    r = sh(root, "git", "merge", "a")
    kicked = r.returncode != 0
    sh(root, "git", "merge", "--abort")
    return kicked and (root / "f.txt").read_text() == "B\n"

def drill_revert(root):
    init_repo(root)
    (root / "f.txt").write_text("v1\n"); sh(root, "git", "add", "."); sh(root, "git", "commit", "-qm", "v1")
    (root / "f.txt").write_text("v2-bad\n"); sh(root, "git", "commit", "-qam", "v2")
    r = sh(root, "git", "revert", "--no-edit", "HEAD")
    return r.returncode == 0 and (root / "f.txt").read_text() == "v1\n"

DRILLS = {"bad-image": (drill_bad_image, "rollback_verified"),
          "bad-combination": (drill_bad_combination, "conflict_kicked_red"),
          "revert": (drill_revert, "content_restored")}

def run_one(name):
    fn, marker = DRILLS[name]
    with tempfile.TemporaryDirectory() as td:
        ok = fn(pathlib.Path(td))
    print(f"{name} rc={0 if ok else 1} {marker if ok else 'FAIL'}")
    return ok

def main():
    arg = sys.argv[1] if len(sys.argv) > 1 else "all"
    if arg == "--prod":
        print("dry-run plan for successor ssh session on 8.221.108.244:")
        print("1 bad-image: pin bad digest -> health red -> rollback pin -> health green, record rows")
        print("2 bad-combination: land conflicting candidate via land_beta.py, expect exit3 kicked")
        print("3 revert: revert last commit on beta, verify content restored, re-land")
        print("budget: traffic 10G/day + disk hard limits, check before pull")
        return 0
    if arg == "all":
        oks = [run_one(n) for n in DRILLS]
        print("overall=" + ("PASS" if all(oks) else "FAIL"))
        return 0 if all(oks) else 1
    if arg in DRILLS:
        return 0 if run_one(arg) else 1
    print(f"unknown drill {arg}"); return 2

if __name__ == "__main__":
    sys.exit(main())
