#!/usr/bin/env python3
"""CI 绿门 (GitHub Actions 内运行, 替代本地验证):
候选树 go build + vet/test 与 base 差分(新增失败=红) + 属性测 + 变异(改动包).
产出 ci-envelope.json artifact, 本地绿门只读它签发, 不再本地 build.
env: BASE_SHA, ROW_ID, MUTATION_THRESHOLD(默认90), MUTATION_PKGS(逗号分隔,空=改动包)
"""
import json, os, re, signal, subprocess, sys, time
from pathlib import Path

def run(cmd, cwd=".", timeout=None, stage=None):
    # 每段进度先行 flush: 挂死时日志能定位卡在哪段 (PR#148 变异段零输出跑满60m)
    print(f"[green-gate] stage={stage or cmd} timeout={timeout}s cmd={cmd}", flush=True)
    t0 = time.time()
    p = subprocess.Popen("set -o pipefail; "+cmd, shell=True, executable="/bin/bash",
                         cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                         text=True, start_new_session=True)
    try:
        out, err = p.communicate(timeout=timeout)
        rc = p.returncode
    except subprocess.TimeoutExpired:
        # 杀整个进程组, 防 gremlins/go test 子进程残留占 runner
        try:
            os.killpg(p.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        out, err = p.communicate()
        rc = 124
        err = (err or "") + f"\nTIMEOUT after {timeout}s stage={stage or cmd} (killed process group)"
        print(f"[green-gate] TIMEOUT stage={stage or cmd} after {timeout}s", flush=True)
    return {"cmd": cmd, "rc": rc, "dur_s": round(time.time()-t0, 2),
            "out": ((out or "") + (err or ""))[-200000:]}

def vet_findings(out):
    return sorted({re.sub(r":\d+:\d+:", ":", l.strip()) for l in out.splitlines()
                   if re.match(r"^\S+\.go:\d+:\d+:", l.strip())})

def test_fails(out):
    return sorted({l.split()[1] for l in out.splitlines()
                   if l.startswith(("FAIL\t", "FAIL ")) and len(l.split()) > 1})

def changed_pkgs(base):
    r = run(f"git diff --name-only {base}...HEAD -- '*.go'", timeout=120, stage="changed-pkgs")
    pkgs = sorted({"./" + str(Path(f).parent) for f in r["out"].splitlines() if f.endswith(".go")})
    return [p for p in pkgs if p != "./."]

def mutation_cmd(base, threshold, explicit_pkgs):
    # 默认 --diff 只变异 diff 触及行 (整包 gremlins PR#148 timeout900); 显式 MUTATION_PKGS 按包整包跑
    head = "~/go/bin/gremlins unleash"
    if explicit_pkgs:
        return f"{head} --timeout-coefficient 2 --threshold-efficacy {threshold} " + " ".join(explicit_pkgs)
    return f"{head} --diff {base} --timeout-coefficient 2 --threshold-efficacy {threshold}"

def mutation_status(rc):
    # gremlins exit20 = 无可变异目标 (diff 无 Go 变更行), 记 skipped 不 fail
    return {0: "pass", 20: "skipped", 124: "timeout"}.get(rc, "fail")

def changed_py_tests(base):
    r = run(f"git diff --name-only {base}...HEAD -- ':(glob)**/test_*.py' ':(glob)**/*_test.py'")
    return [f for f in r["out"].splitlines() if f.endswith(".py")]

def _gate(status, r):
    return {"status": status, "rc": r["rc"], "out": r["out"][-2000:]}

def _skip_cover_cmd(script, enforce):
    """skip-cover cmd: budget from SKIP_COVER_BUDGET (default 3, shadow window skips=0)."""
    try: budget = int(os.environ.get("SKIP_COVER_BUDGET", "3"))
    except ValueError: budget = 3
    return (f"python3 {script} --diff /tmp/skip-cover.diff --skip-budget {budget}"
            + (" --enforce" if enforce else ""))

def skip_cover_gate(base):
    """tdd-rigor-3 caller: skip budget+diff cover on candidate diff. Shadow default; SKIP_COVER_ENFORCE=1 blocks."""
    script = Path("scripts/tdd-rigor-3-skip-cover/skip_cover.py")
    if not script.exists():
        return _gate("absent", {"rc": 0, "out": ""})
    diff = run(f"git diff {base}...HEAD")
    Path("/tmp/skip-cover.diff").write_text(diff["out"])
    enforce = os.environ.get("SKIP_COVER_ENFORCE") == "1"
    r = run(_skip_cover_cmd(script, enforce))
    return _gate("enforce" if enforce else "shadow", r)

def main():
    base = os.environ.get("BASE_SHA") or "origin/main"
    head = run("git rev-parse HEAD", timeout=120, stage="head")["out"].strip()
    cmds = []
    build = run("go build ./...", timeout=600, stage="build"); cmds.append(build)
    # base 差分: worktree 跑同命令取基线
    run(f"git worktree add -f /tmp/base-wt {base}", timeout=300, stage="base-worktree")
    base_vet = run("go vet ./...", "/tmp/base-wt", timeout=600, stage="vet-base")
    cand_vet = run("go vet ./...", timeout=600, stage="vet-cand")
    base_test = run("go test ./...", "/tmp/base-wt", timeout=600, stage="test-base")
    cand_test = run("go test ./...", timeout=600, stage="test-cand")
    cmds += [cand_vet, cand_test]
    vet_new = [f for f in vet_findings(cand_vet["out"]) if f not in vet_findings(base_vet["out"])]
    test_new = [f for f in test_fails(cand_test["out"]) if f not in test_fails(base_test["out"])]
    # 属性测: rapid/gopter 命名约定, 无匹配不假绿也不判红(记 skipped)
    prop = run("go test -run 'Property|Rapid|Gopter' -count=1 ./...", timeout=600, stage="property")
    cmds.append(prop)
    prop_status = "pass" if prop["rc"] == 0 and "no tests to run" not in prop["out"] else \
                  ("skipped" if prop["rc"] == 0 else "fail")
    # Python 测: 变更的 test_*.py 逐个直跑, rc 入 envelope
    py = []
    for f in changed_py_tests(base):
        r = run(f"python3 {f}", timeout=300, stage="py-test"); cmds.append(r)
        py.append({"file": f, "rc": r["rc"]})
    sc = skip_cover_gate(base); cmds.append({"cmd": "skip_cover_gate", "rc": sc["rc"], "dur_s": 0})
    # 变异: gremlins 对改动包, 阈值门
    threshold = float(os.environ.get("MUTATION_THRESHOLD", "90"))
    explicit = [p for p in os.environ.get("MUTATION_PKGS", "").split(",") if p]
    pkgs = explicit or changed_pkgs(base)
    mut = {"pkgs": pkgs, "threshold": threshold, "score": None, "status": "skipped",
           "mode": "pkgs" if explicit else "diff"}
    if pkgs and build["rc"] == 0:
        run("go install github.com/go-gremlins/gremlins/cmd/gremlins@latest", timeout=300, stage="mutation-install")
        m = run(mutation_cmd(base, threshold, explicit), timeout=900, stage="mutation")
        cmds.append(m)
        hit = re.search(r"[Ee]fficacy[^0-9]*([\d.]+)\s*%", m["out"])
        mut["score"] = float(hit.group(1)) if hit else None
        mut["status"] = mutation_status(m["rc"])
    env = {"schema_version": 2, "row_id": os.environ.get("ROW_ID", "ci"),
           "base_sha": base, "candidate_tree": head, "head_sha": head,
           "build_rc": build["rc"],
           "vet_delta": {"base_n": len(vet_findings(base_vet["out"])),
                         "cand_n": len(vet_findings(cand_vet["out"])), "new": vet_new},
           "test_delta": {"base_fail": test_fails(base_test["out"]),
                          "cand_fail": test_fails(cand_test["out"]), "new_fail": test_new},
           "property": {"status": prop_status, "rc": prop["rc"]},
           "mutation": mut, "python_tests": py, "skip_cover": sc,
           "commands": [{k: c[k] for k in ("cmd", "rc", "dur_s")} for c in cmds],
           "ci": {"provider": "github-actions", "run_id": os.environ.get("GITHUB_RUN_ID"),
                  "repo": os.environ.get("GITHUB_REPOSITORY"), "head_sha": head}}
    Path("ci-envelope.json").write_text(json.dumps(env, ensure_ascii=False, indent=1))
    print(json.dumps(env, ensure_ascii=False, indent=1))
    ok = build["rc"] == 0 and not vet_new and not test_new \
        and prop_status != "fail" and mut["status"] not in ("fail", "timeout") \
        and all(t["rc"] == 0 for t in py) and sc["rc"] == 0
    return 0 if ok else 1

if __name__ == "__main__":
    sys.exit(main())
