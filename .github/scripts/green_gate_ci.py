#!/usr/bin/env python3
"""CI 绿门 (GitHub Actions 内运行, 替代本地验证):
候选树 go build + vet/test 与 base 差分(新增失败=红) + 属性测 + 变异(改动包).
产出 ci-envelope.json artifact, 本地绿门只读它签发, 不再本地 build.
env: BASE_SHA, ROW_ID, MUTATION_THRESHOLD(默认90), MUTATION_PKGS(逗号分隔,空=改动包)
"""
import json, os, re, subprocess, sys, time
from pathlib import Path

def run(cmd, cwd="."):
    t0 = time.time()
    r = subprocess.run("set -o pipefail; "+cmd, shell=True, executable="/bin/bash", cwd=cwd, capture_output=True, text=True)
    return {"cmd": cmd, "rc": r.returncode, "dur_s": round(time.time()-t0, 2),
            "out": (r.stdout + r.stderr)[-200000:]}

def vet_findings(out):
    return sorted({re.sub(r":\d+:\d+:", ":", l.strip()) for l in out.splitlines()
                   if re.match(r"^\S+\.go:\d+:\d+:", l.strip())})

def test_fails(out):
    return sorted({l.split()[1] for l in out.splitlines()
                   if l.startswith(("FAIL\t", "FAIL ")) and len(l.split()) > 1})

def changed_pkgs(base):
    r = run(f"git diff --name-only {base}...HEAD -- '*.go'")
    pkgs = sorted({"./" + str(Path(f).parent) for f in r["out"].splitlines() if f.endswith(".go")})
    return [p for p in pkgs if p != "./."]

def changed_py_tests(base):
    r = run(f"git diff --name-only {base}...HEAD -- ':(glob)**/test_*.py' ':(glob)**/*_test.py'")
    return [f for f in r["out"].splitlines() if f.endswith(".py")]

def _gate(status, r):
    return {"status": status, "rc": r["rc"], "out": r["out"][-2000:]}

def trunk_drills_gate():
    """trunk-gate-11 caller: three drills (bad-image/bad-combination/revert) acceptance in gate."""
    script = Path("scripts/trunk-gate-11/runner.py")
    if not script.exists():
        return _gate("absent", {"rc": 0, "out": ""})
    return _gate("drills", run(f"python3 {script} all"))

def _wiring():
    """caller 接线声明 (validator R5 口径 env.wiring.caller_refs), 单一真相."""
    return {"caller_refs": [
        ".github/scripts/green_gate_ci.py trunk_drills_gate() in main, ci-envelope trunk_gate_11",
        ".github/workflows/trunk-gate.yml scripts/trunk-gate-11/runner.py all"]}

def main():
    base = os.environ.get("BASE_SHA") or "origin/main"
    head = run("git rev-parse HEAD")["out"].strip()
    cmds = []
    build = run("go build ./..."); cmds.append(build)
    # base 差分: worktree 跑同命令取基线
    run(f"git worktree add -f /tmp/base-wt {base}")
    base_vet = run("go vet ./...", "/tmp/base-wt"); cand_vet = run("go vet ./...")
    base_test = run("go test ./...", "/tmp/base-wt")
    cand_test = run("go test ./...")
    cmds += [cand_vet, cand_test]
    vet_new = [f for f in vet_findings(cand_vet["out"]) if f not in vet_findings(base_vet["out"])]
    test_new = [f for f in test_fails(cand_test["out"]) if f not in test_fails(base_test["out"])]
    # 属性测: rapid/gopter 命名约定, 无匹配不假绿也不判红(记 skipped)
    prop = run("go test -run 'Property|Rapid|Gopter' -count=1 ./...")
    cmds.append(prop)
    prop_status = "pass" if prop["rc"] == 0 and "no tests to run" not in prop["out"] else \
                  ("skipped" if prop["rc"] == 0 else "fail")
    # Python 测: 变更的 test_*.py 逐个直跑(unittest.main/脚本式均可), rc 入 envelope
    py = []
    for f in changed_py_tests(base):
        r = run(f"python3 {f}"); cmds.append(r)
        py.append({"file": f, "rc": r["rc"]})
    td = trunk_drills_gate(); cmds.append({"cmd": "trunk_drills_gate", "rc": td["rc"], "dur_s": 0})
    # 变异: gremlins 对改动包, 阈值门
    threshold = float(os.environ.get("MUTATION_THRESHOLD", "90"))
    pkgs = [p for p in os.environ.get("MUTATION_PKGS", "").split(",") if p] or changed_pkgs(base)
    mut = {"pkgs": pkgs, "threshold": threshold, "score": None, "status": "skipped"}
    if pkgs and build["rc"] == 0:
        run("go install github.com/go-gremlins/gremlins/cmd/gremlins@latest")
        m = run(f"~/go/bin/gremlins unleash --threshold-efficacy {threshold} " + " ".join(pkgs))
        cmds.append(m)
        hit = re.search(r"[Ee]fficacy[^0-9]*([\d.]+)\s*%", m["out"])
        mut["score"] = float(hit.group(1)) if hit else None
        mut["status"] = "pass" if m["rc"] == 0 else "fail"
    env = {"schema_version": 2, "row_id": os.environ.get("ROW_ID", "ci"),
           "base_sha": base, "candidate_tree": head, "head_sha": head,
           "build_rc": build["rc"],
           "vet_delta": {"base_n": len(vet_findings(base_vet["out"])),
                         "cand_n": len(vet_findings(cand_vet["out"])), "new": vet_new},
           "test_delta": {"base_fail": test_fails(base_test["out"]),
                          "cand_fail": test_fails(cand_test["out"]), "new_fail": test_new},
           "property": {"status": prop_status, "rc": prop["rc"]},
           "python_tests": py, "trunk_gate_11": td,
           "wiring": _wiring(),
           "mutation": mut,
           "commands": [{k: c[k] for k in ("cmd", "rc", "dur_s")} for c in cmds],
           "ci": {"provider": "github-actions", "run_id": os.environ.get("GITHUB_RUN_ID"),
                  "repo": os.environ.get("GITHUB_REPOSITORY"), "head_sha": head}}
    Path("ci-envelope.json").write_text(json.dumps(env, ensure_ascii=False, indent=1))
    print(json.dumps(env, ensure_ascii=False, indent=1))
    ok = build["rc"] == 0 and not vet_new and not test_new \
        and prop_status != "fail" and mut["status"] != "fail" \
        and all(t["rc"] == 0 for t in py) and td["rc"] == 0
    return 0 if ok else 1

if __name__ == "__main__":
    sys.exit(main())
