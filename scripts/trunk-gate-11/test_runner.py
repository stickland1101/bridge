import subprocess, sys, pathlib
ROOT = pathlib.Path(__file__).parent
def run(*a):
    return subprocess.run([sys.executable, str(ROOT/"runner.py"), *a], capture_output=True, text=True)
def main():
    fails = 0
    for drill, marker in [("bad-image","rollback_verified"),("bad-combination","conflict_kicked_red"),("revert","content_restored")]:
        r = run(drill)
        ok = r.returncode == 0 and marker in r.stdout
        print(drill, "PASS" if ok else f"FAIL rc={r.returncode} {r.stdout} {r.stderr}")
        fails += 0 if ok else 1
    r = run("all")
    ok = r.returncode == 0 and "overall=PASS" in r.stdout
    print("all", "PASS" if ok else f"FAIL rc={r.returncode} {r.stdout}")
    fails += 0 if ok else 1
    r = run("--prod")
    ok = r.returncode == 0 and "8.221.108.244" in r.stdout and "dry" in r.stdout.lower()
    print("prod-plan", "PASS" if ok else f"FAIL rc={r.returncode} {r.stdout}")
    fails += 0 if ok else 1
    sys.exit(1 if fails else 0)
if __name__ == "__main__":
    main()
