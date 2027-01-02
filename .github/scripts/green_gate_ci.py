#!/usr/bin/env python3
"""CI 绿门 (GitHub Actions 内运行, 替代本地验证):
候选树 go build + vet/test 与 base 差分(新增失败=红) + 属性测 + 变异(改动包).
产出 ci-envelope.json artifact, 本地绿门只读它签发, 不再本地 build.
静默口径(2026-12-29用户裁决): 永不exit非0不发fail邮件, 结论走envelope ok/verdict
(pass/fail/error)+日志尾VERDICT行+verdict文件artifact; run success alone不算绿.
env: BASE_SHA, ROW_ID, MUTATION_THRESHOLD(默认90), MUTATION_PKGS(逗号分隔,空=改动包)
GATE_MODE=fast(push快道: build/vet/test差分+property, 跳变异<3m) | full(PR慢道merge门: +mutation)
"""
import json, os, re, signal, subprocess, sys, time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

def mutation_enabled(mode):
    return (mode or "full") != "fast"

def shard_pkgs(pkgs, shard):
    # test 分片: 包名 hash 确定性分区, 4 runner 并行跑 go test
    if not shard or "/" not in shard:
        return pkgs
    i, n = (int(x) for x in shard.split("/", 1))
    import hashlib
    return [p for p in pkgs if int(hashlib.md5(p.encode()).hexdigest(), 16) % n == i]

def needs_base(cand_findings):
    # cand-first 差分: cand 无失败/发现时 base 基线无意义, 跳过省一半 test 时间
    return bool(cand_findings)

def stage_valid(stage):
    return (stage or "") in ("", "build", "vet", "test", "property")

def run_stage(stage, base):
    # 快道并行 job 单段: vet/test 含 base 差分, 新增失败=红
    if stage == "build":
        return run("go build ./...", timeout=600, stage="build")["rc"]
    if stage == "property":
        p = run("go test -run 'Property|Rapid|Gopter' -count=1 ./...", timeout=600, stage="property")
        print(p["out"][-2000:], flush=True)
        print(f"[green-gate] property fail_lines={fail_lines(p['out'])}", flush=True)
        return 0 if p["rc"] == 0 else 1
    if stage == "vet":
        cmd = "go vet ./..."
    else:
        shard = os.environ.get("TEST_SHARD") or ""
        if shard:
            pkgs = run("go list ./...", timeout=300, stage="list-pkgs")["out"].split()
            sel = shard_pkgs(pkgs, shard)
            print(f"[green-gate] test shard {shard} pkgs={len(sel)}/{len(pkgs)}", flush=True)
            cmd = "go test " + " ".join(sel) if sel else "true"
        else:
            cmd = "go test ./..."
    parse = vet_findings if stage == "vet" else test_fails
    c = run(cmd, ".", 600, f"{stage}-cand")
    if not needs_base(parse(c["out"])):
        print(f"[green-gate] stage={stage} cand clean, base skipped", flush=True)
        print("\n".join(l for l in c["out"].splitlines() if l.startswith(("ok", "FAIL", "?")))[-3000:], flush=True)
        return 0
    run(f"git fetch -q origin {base} || true", timeout=300, stage="base-fetch")
    run("git worktree remove --force /tmp/base-wt || true", timeout=120, stage="base-wt-clean")
    w = run(f"git worktree add -f /tmp/base-wt {base}", timeout=300, stage="base-worktree")
    if w["rc"] != 0 or not os.path.isdir("/tmp/base-wt"):
        print(f"[green-gate] base worktree failed rc={w['rc']} out={w['out'][-500:]}", flush=True)
        return 1
    b = run(cmd, "/tmp/base-wt", 600, f"{stage}-base")
    new = [x for x in parse(c["out"]) if x not in parse(b["out"])]
    print(f"[green-gate] stage={stage} new={new}", flush=True)
    if new:
        print(c["out"][-3000:], flush=True)
        print(f"[green-gate] stage={stage} fail_lines={fail_lines(c['out'])}", flush=True)
    return 1 if new else 0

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
    full = (out or "") + (err or "")
    fl = [l.strip() for l in full.splitlines() if l.strip().startswith("--- FAIL")][:40]
    if fl: print(f"[green-gate] stage={stage} fail_lines={fl} fail_context={fail_context(full)}", flush=True)
    return {"cmd": cmd, "rc": rc, "dur_s": round(time.time()-t0, 2),
            "out": full[-200000:], "fail_lines": fl,
            "fail_context": fail_context(full)}

def vet_findings(out):
    # go vet编译错行带"vet: "前缀(run52501232684红测假绿根因), 剥前缀再匹配
    lines = [re.sub(r"^vet:\s*", "", l.strip()) for l in out.splitlines()]
    return sorted({re.sub(r":\d+:\d+:", ":", l) for l in lines
                   if re.match(r"^\S+\.go:\d+:\d+:", l)})

def test_fails(out):
    return sorted({l.split()[1] for l in out.splitlines()
                   if l.startswith(("FAIL\t", "FAIL ")) and len(l.split()) > 1})


def fail_lines(out):
    return [l.strip() for l in out.splitlines() if l.strip().startswith("--- FAIL")][:40]

def fail_context(out):
    """失败断言上下文: --- FAIL 行 + 其前最近的 _test.go 断言行。

    只报 FAIL 行无法定位断言 (run 52677581826 两测 flake 无从判因);
    有界 80 行, 无失败返回 []。"""
    lines = out.splitlines()
    ctx = []
    for i, l in enumerate(lines):
        if not l.strip().startswith("--- FAIL"):
            continue
        for prev in lines[i + 1:i + 40]:  # go test断言行在--- FAIL之后
            ps = prev.strip()
            if "_test.go:" in ps and ps not in ctx:
                ctx.append(ps[:500])
        ctx.append(l.strip()[:500])
        if len(ctx) >= 80:
            break
    return ctx[:80]

def changed_pkgs(base):
    r = run(f"git diff --name-only --diff-filter=d {base}...HEAD -- '*.go'", timeout=120, stage="changed-pkgs")
    pkgs = sorted({"./" + str(Path(f).parent) for f in r["out"].splitlines() if f.endswith(".go")})
    # 已删包目录不存在 / 纯测试包 (bdd 外环) 无 non-test .go: gremlins coverage setup fail, 排除
    return [p for p in pkgs if p != "./." and Path(p[2:]).is_dir()
            and any(not f.name.endswith("_test.go") for f in Path(p[2:]).glob("*.go"))]

def mutation_cmd(base, threshold, explicit_pkgs, changed_pkgs_list=None):
    # 默认 --diff 只变异 diff 触及行 (整包 gremlins PR#148 timeout900); 显式 MUTATION_PKGS 按包整包跑
    # diff 模式带改动包 positional 限 walk: 整仓 coverage 基线被存量红包(cmd/acp-remote)拖死 rc1 (run52401594402)
    head = "~/go/bin/gremlins unleash"
    if explicit_pkgs:
        return f"{head} --timeout-coefficient 2 --threshold-efficacy {threshold} " + " ".join(explicit_pkgs)
    cmd = f"{head} --diff {base} --timeout-coefficient 2 --threshold-efficacy {threshold}"
    if changed_pkgs_list:
        cmd += " " + " ".join(changed_pkgs_list)
    return cmd

def mutation_status(rc):
    # gremlins exit20 = 无可变异目标 (diff 无 Go 变更行), 记 skipped 不 fail
    return {0: "pass", 20: "skipped", 124: "timeout"}.get(rc, "fail")

def changed_py_tests(base):
    r = run(f"git diff --name-only --diff-filter=d {base}...HEAD -- ':(glob)**/test_*.py' ':(glob)**/*_test.py'")
    # diff含已删文件(run52799933838 scripts/trunk五测rc2): 只跑仍存在者
    return [f for f in r["out"].splitlines()
            if f.endswith(".py") and Path(f).exists()]

def property_status(rc, out):
    # go test -run Property ./...: 多数包无匹配测输出 [no tests to run],
    # 任一包真跑 (ok 行无该标记) 即 pass; 全部无测才 skipped (pr354/tdd-rigor-4)
    if rc != 0:
        return "fail"
    # ok 行以 [no tests to run] 结尾 = 该包无匹配测; 其余 ok = 真跑过
    ran = any(l.startswith("ok") and not l.rstrip().endswith("[no tests to run]")
              for l in (out or "").splitlines())
    return "pass" if ran else "skipped"

def _gate(status, r):
    return {"status": status, "rc": r["rc"], "out": r["out"][-2000:]}

def _skip_cover_cmd(script, enforce):
    """skip-cover cmd: budget from SKIP_COVER_BUDGET (default 3, shadow window skips=0)."""
    try: budget = int(os.environ.get("SKIP_COVER_BUDGET", "3"))
    except ValueError: budget = 3
    return (f"python3 {script} --diff /tmp/skip-cover.diff --skip-budget {budget}"
            + (" --enforce" if enforce else ""))

def skip_cover_probe(out):
    """Structured true-row probe from skip_cover JSON; unparseable=UNKNOWN, never 0."""
    data = next((v for line in reversed((out or "").splitlines())
                 for v in [ _try_json(line) ] if isinstance(v, dict) and "verdict" in v), None)
    if data is None:
        return {"verdict": "UNKNOWN", "mode": None, "skips": None, "coverage": "UNKNOWN",
                "violations_n": None, "warnings_n": None,
                "keyword": "skip_cover_probe verdict=UNKNOWN"}
    verdict, cov = data.get("verdict") or "UNKNOWN", data.get("coverage") or "UNKNOWN"
    return {"verdict": verdict, "mode": data.get("mode"), "skips": data.get("skips"),
            "coverage": cov, "violations_n": len(data.get("violations") or []),
            "warnings_n": len(data.get("warnings") or []),
            "keyword": f"skip_cover_probe verdict={verdict} skips={data.get('skips')} coverage={cov}"}

def _try_json(line):
    try: return json.loads(line)
    except Exception: return None

def skip_cover_gate(base):
    """tdd-rigor-3 caller: skip budget+diff cover on candidate diff. Shadow default; SKIP_COVER_ENFORCE=1 blocks."""
    script = Path("scripts/tdd-rigor-3-skip-cover/skip_cover.py")
    if not script.exists():
        return _gate("absent", {"rc": 0, "out": ""})
    diff = run(f"git diff {base}...HEAD")
    Path("/tmp/skip-cover.diff").write_text(diff["out"])
    enforce = os.environ.get("SKIP_COVER_ENFORCE") == "1"
    r = run(_skip_cover_cmd(script, enforce))
    g = _gate("enforce" if enforce else "shadow", r); g["probe"] = skip_cover_probe(r["out"])
    print(g["probe"]["keyword"], flush=True)
    return g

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
        ".github/workflows/trunk-gate.yml scripts/trunk-gate-11/runner.py all",
        ".github/scripts/green_gate_ci.py bdd_gate() in extra_gates, ci-envelope bdd{feature_hash,scenario_count,scenarios,trace_bound,trace_total,bindings,bdd_trace,then_matrix} + bdd-artifacts/bdd-trace.json"]}


# --- BDD 外环 (2027-01-01 路3): godog Strict + cucumber JSON + 漂移三查 ---
def bdd_feature_files(root="."):
    return sorted(str(f) for f in Path(root, "bdd", "features").glob("*.feature"))

def bdd_feature_hash(root="."):
    """feature 入 then_hash: 全部 .feature 内容 sha256, 绿蓝期只读靠此锚."""
    import hashlib
    h = hashlib.sha256()
    for f in bdd_feature_files(root):
        h.update(Path(f).read_bytes())
    return h.hexdigest()

def _bdd_feature_steps(root="."):
    steps = []
    for f in bdd_feature_files(root):
        for line in Path(f).read_text().splitlines():
            m = re.match(r"\s*(?:Given|When|Then|And|But)\s+(.*\S)\s*$", line)
            if m:
                steps.append(m.group(1))
    return steps

def _bdd_step_patterns(root="."):
    pats = []
    for go in sorted(Path(root, "bdd").glob("*_test.go")):
        pats += re.findall(r"ctx\.Step\(`([^`]+)`", go.read_text())
    return pats

def bdd_drift_check(root=".", changed_features=None, phase=None):
    """漂移三查: undefined step 红 / 孤儿 step 打回 / .feature 绿蓝期只读."""
    fails = []
    steps, pats = _bdd_feature_steps(root), _bdd_step_patterns(root)
    for st in steps:
        if not any(re.match(p, st) for p in pats):
            fails.append(f"bdd undefined step: {st}")
    for p in pats:
        if not any(re.match(p, st) for st in steps):
            fails.append(f"bdd orphan step definition: {p}")
    if phase in ("green", "blue") and changed_features:
        fails.append(f"bdd feature readonly in {phase} phase, changed: {changed_features}")
    return fails

def bdd_scenario_count(cucumber_json):
    try:
        data = json.loads(Path(cucumber_json).read_text())
    except Exception:
        return 0
    return sum(1 for feat in data for el in feat.get("elements", [])
               if el.get("type") == "scenario")

def bdd_count_verdict(count):
    return "pass" if count and count > 0 else "fail"  # 0 场景假绿封死


def _bdd_scenarios(cucumber_json):
    """cucumber JSON -> [{name,status}] 场景清单 (envelope bdd.scenarios)."""
    try:
        data = json.loads(Path(cucumber_json).read_text())
    except Exception:
        return []
    return [{"name": el.get("name"),
             "status": "passed" if all(s.get("result", {}).get("status") == "passed"
                                        for s in el.get("steps", [])) else "failed"}
            for feat in data for el in feat.get("elements", [])
            if el.get("type") == "scenario"]

# --- Then->断言追溯矩阵 (2027-01-02 BDD机器化, 契约 bdd/THEN-ASSERTION-MATRIX.md) ---
def _bdd_then_steps(root="."):
    """feature Then 段步骤 (Then + 其后 And/But), 带 scenario/feature 归属."""
    out = []
    for f in bdd_feature_files(root):
        scenario, in_then, idx = "", False, 0
        lines = Path(f).read_text().splitlines()
        examples, in_examples = [], False
        for line in lines:
            if re.match(r"\s*Examples:", line):
                in_examples = True
                continue
            if in_examples:
                cells = [c.strip() for c in line.strip().strip("|").split("|")]
                if len(cells) >= 1 and cells[0] and set(cells[0]) != {"-"}:
                    examples.append(cells)
        ex_rows = examples[1:] if len(examples) > 1 else []
        ex_head = examples[0] if examples else []
        for line in lines:
            m = re.match(r"\s*Scenario(?: Outline)?:\s*(.*\S)\s*$", line)
            if m:
                scenario, in_then, idx = m.group(1), False, 0
                continue
            m = re.match(r"\s*(Given|When|Then|And|But)\s+(.*\S)\s*$", line)
            if not m:
                continue
            kw, text = m.group(1), m.group(2)
            if kw == "Then":
                in_then = True
            elif kw in ("Given", "When"):
                in_then = False
            if in_then:
                variants = [text]
                if ex_rows and "<" in text:
                    variants = []
                    for row in ex_rows:
                        v = text
                        for k, val in zip(ex_head, row):
                            v = v.replace(f"<{k}>", val)
                        variants.append(v)
                for v in variants:
                    idx += 1
                    out.append({"then_id": f"{Path(f).stem}:{scenario}:T{idx}",
                                "scenario": scenario, "feature": f, "then_text": v})
    return out

def _bdd_step_bindings(root="."):
    """ctx.Step pattern -> handler 位置 (file:func), 断言位置单一真相."""
    bindings = []
    for go in sorted(Path(root, "bdd").glob("*_test.go")):
        text = go.read_text()
        for m in re.finditer(r"ctx\.Step\(`([^`]+)`,\s*([\w.]+)\)", text):
            pat, handler = m.group(1), m.group(2)
            fn = handler.split(".")[-1]
            kind = "playwright" if "playwright" in pat.lower() or "渲染文本" in pat or "截图" in pat else "godog"
            if "snapshot" in pat.lower():
                kind = "snapshot"
            dm = re.search(r"func\s+(?:\([^)]*\)\s*)?" + re.escape(fn) + r"\s*\(", text)
            line = text.count("\n", 0, (dm or m).start()) + 1
            bindings.append({"pattern": pat, "kind": kind, "file": str(go),
                             "line": line, "name": fn,
                             "location": f"{go}:{fn}"})
    return bindings

def _bdd_cucumber_results(cucumber_json):
    """cucumber JSON step name -> status (断言是否真跑)."""
    try:
        data = json.loads(Path(cucumber_json).read_text())
    except Exception:
        return {}
    return {st.get("name"): (st.get("result") or {}).get("status")
            for feat in data for el in feat.get("elements", [])
            if el.get("type") == "scenario" for st in el.get("steps", [])}

def bdd_then_matrix(root=".", cucumber_json="bdd-artifacts/cucumber.json", run_id=None):
    """Then->断言追溯矩阵 v1: 每条 Then 绑定+执行结果, 覆盖率机器判."""
    bindings, results = _bdd_step_bindings(root), _bdd_cucumber_results(cucumber_json)
    rows = []
    for t in _bdd_then_steps(root):
        hit = next((b for b in bindings if re.match(b["pattern"], t["then_text"])), None)
        if hit is None:
            rows.append({**t, "assertion": None, "result": "unbound"})
            continue
        status = results.get(t["then_text"])
        result = {"passed": "passed", "failed": "failed"}.get(status, "not_run")
        layer = {"playwright": "S8-page-text", "snapshot": "S7-db-state"}.get(hit["kind"], "S6-interface")
        rows.append({**t, "assertion": {"kind": hit["kind"], "layer": layer, "location": hit["location"],
                                        "file": hit["file"], "line": hit["line"],
                                        "name": hit["name"],
                                        "pattern": hit["pattern"]}, "result": result})
    return {"schema": "then-assertion-matrix/v1", "feature_hash": bdd_feature_hash(root),
            "run_id": run_id or os.environ.get("GITHUB_RUN_ID"),
            "coverage": _bdd_matrix_coverage(rows), "rows": rows}

def _bdd_matrix_coverage(rows):
    total = len(rows)
    passed = sum(1 for r in rows if r["result"] == "passed")
    return {"then_total": total,
            "bound": len({r["assertion"]["location"] for r in rows if r["assertion"]}),
            "bound_rows": sum(1 for r in rows if r["assertion"]),
            "executed": sum(1 for r in rows if r["result"] in ("passed", "failed")),
            "passed": passed,
            "coverage_pct": round(100.0 * passed / total, 1) if total else 0.0}


def bdd_trace(matrix, scenario_count=None, row_id=None):
    """契约 bdd-trace.json v1: Then->断言 bindings, bound=pass且断言点唯一数
    (多Then共用同一断言点不计bound, 与validator R15同口径)."""
    # 契约§6: Examples参数化bound按Then计不膨胀 -> 相同Then+断言去重;
    # 同handler不同参数(Error/No Data)断言名带参数区分断言点.
    rows, dedup = [], set()
    for r in matrix.get("rows") or []:
        a = r.get("assertion") or {}
        key = (r.get("then_text"), a.get("file"), a.get("line"), a.get("name"))
        if key not in dedup:
            dedup.add(key); rows.append(r)
    from collections import Counter
    shared = Counter((r["assertion"].get("file"), r["assertion"].get("line"),
                      r["assertion"].get("name")) for r in rows if r.get("assertion"))
    bindings, unbound, seen = [], [], set()
    for r in rows:
        a = r.get("assertion")
        if not a:
            unbound.append({"scenario_id": r.get("then_id"), "then": r.get("then_text")})
            continue
        status = "pass" if r.get("result") == "passed" else "fail"
        name = a.get("name")
        if shared[(a.get("file"), a.get("line"), name)] > 1:
            name = f"{name}[{r.get('then_text')}]"
        if status == "pass":
            seen.add((a.get("file"), a.get("line"), name))
        bindings.append({"scenario_id": r.get("then_id"), "then": r.get("then_text"),
                         "assertion": {"kind": a.get("kind"), "file": a.get("file"),
                                       "line": a.get("line"), "name": name},
                         "status": status})
    total = len(rows)
    bound = len(seen)
    return {"schema_version": 1, "row_id": row_id or os.environ.get("ROW_ID"),
            "then_hash": matrix.get("feature_hash"), "feature_hash": matrix.get("feature_hash"),
            "scenario_count": scenario_count, "bindings": bindings, "unbound": unbound,
            "coverage": {"bound": bound, "total": total,
                         "pct": round(100.0 * bound / total, 1) if total else 0.0}}

def bdd_matrix_verdict(matrix):
    """任一 Then 无绑定/未跑/失败或 0 Then = 红 (防假绿)."""
    cov = matrix.get("coverage") or {}
    ok = cov.get("then_total", 0) > 0 and cov.get("bound_rows", cov.get("bound")) == cov.get("then_total") \
        and cov.get("executed") == cov.get("then_total") and cov.get("passed") == cov.get("then_total")
    return "pass" if ok else "fail"


def bdd_gate(base):
    """caller: 漂移三查 + godog 真跑 (Playwright dash 场景) + cucumber JSON 计数."""
    if not Path("bdd/features").is_dir():
        return {"status": "absent", "rc": 0, "scenario_count": None}
    changed = run(f"git diff --name-only {base}...HEAD -- 'bdd/features/*.feature'")["out"].splitlines()
    drift = bdd_drift_check(".", changed_features=changed,
                            phase=os.environ.get("BDD_PHASE") or None)
    r = run("go test -tags bdd ./bdd -run TestBDD -count=1", timeout=600, stage="bdd-godog")
    count = bdd_scenario_count("bdd-artifacts/cucumber.json")
    scenarios = _bdd_scenarios("bdd-artifacts/cucumber.json")
    matrix = bdd_then_matrix(".", "bdd-artifacts/cucumber.json")
    trace = bdd_trace(matrix, scenario_count=count)
    for name, obj in (("then-assertion-matrix.json", matrix),
                      ("bdd-trace.json", trace)):
        Path("bdd-artifacts", name).write_text(
            json.dumps(obj, ensure_ascii=False, indent=1))
    ok = not drift and r["rc"] == 0 and bdd_count_verdict(count) == "pass" \
        and bdd_matrix_verdict(matrix) == "pass"
    gate = {"status": "pass" if ok else "fail", "rc": 0 if ok else 1,
            "feature_hash": bdd_feature_hash("."), "scenario_count": count,
            "scenarios": scenarios, "drift": drift,
            "screenshot": "bdd-artifacts/dash-overview.png",
            "cucumber_json": "bdd-artifacts/cucumber.json",
            "trace_bound": trace["coverage"]["bound"],
            "trace_total": trace["coverage"]["total"],
            "bindings": trace["bindings"], "unbound": trace["unbound"],
            "bdd_trace": {"path": "bdd-artifacts/bdd-trace.json",
                          "schema_version": 1, "coverage": trace["coverage"]},
            "then_matrix": {"path": "bdd-artifacts/then-assertion-matrix.json",
                            "schema": matrix["schema"], "coverage": matrix["coverage"],
                            "rows": matrix["rows"]},
            "out": r["out"][-2000:]}
    print(f"[green-gate] bdd_gate status={gate['status']} scenario_count={count} "
          f"feature_hash={gate['feature_hash'][:12]} drift={drift}", flush=True)
    return gate

def extra_gates(base, cmds):
    """full道附加门: python测+skip-cover+trunk三演练, 返回(py,sc,td)."""
    py = []
    for f in changed_py_tests(base):
        r = run(f"python3 {f}", timeout=300, stage="py-test"); cmds.append(r)
        py.append({"file": f, "rc": r["rc"]})
    sc = skip_cover_gate(base); cmds.append({"cmd": "skip_cover_gate", "rc": sc["rc"], "dur_s": 0})
    td = trunk_drills_gate(); cmds.append({"cmd": "trunk_drills_gate", "rc": td["rc"], "dur_s": 0})
    bd = bdd_gate(base); cmds.append({"cmd": "bdd_gate", "rc": bd["rc"], "dur_s": 0})
    return py, sc, td, bd

def emit(verdict, failures, extra=None):
    """静默结论出口: envelope ok/verdict+失败明细, VERDICT行, verdict文件, 恒rc0."""
    env = {"ok": verdict == "pass", "verdict": verdict, "failures": failures,
           "row_id": os.environ.get("ROW_ID", "ci"),
           "gate_mode": os.environ.get("GATE_MODE") or "full",
           "gate_stage": os.environ.get("GATE_STAGE") or "",
           "ci": {"provider": "github-actions", "run_id": os.environ.get("GITHUB_RUN_ID"),
                  "repo": os.environ.get("GITHUB_REPOSITORY"),
                  "head_sha": os.environ.get("GITHUB_SHA")}}
    if extra:
        env.update(extra)
    try:
        Path("ci-envelope.json").write_text(json.dumps(env, ensure_ascii=False, indent=1))
        shard = (os.environ.get("TEST_SHARD") or "").replace("/", "-")
        name = f"verdict-{env['gate_stage'] or 'full'}{'-' + shard if shard else ''}.txt"
        Path(name).write_text(f"VERDICT={verdict} stage={env['gate_stage']} failures={failures}\n")
        out = os.environ.get("GITHUB_OUTPUT")
        if out:
            with open(out, "a") as f:
                f.write(f"verdict={verdict}\n")
    except Exception as e:
        print(f"[green-gate] emit error: {e}", flush=True)
    print(json.dumps(env, ensure_ascii=False, indent=1), flush=True)
    print(f"VERDICT={verdict} failures={failures}", flush=True)
    return 0

def main():
    # try/if式静默: 任何异常记error字段出VERDICT=error, 永不exit非0
    try:
        return main_inner()
    except Exception as e:
        import traceback; traceback.print_exc()
        return emit("error", [f"exception: {e!r}"])

def main_inner():
    base = os.environ.get("BASE_SHA") or "origin/main"
    stage = os.environ.get("GATE_STAGE") or ""
    if stage:
        if not stage_valid(stage):
            return emit("error", [f"invalid GATE_STAGE={stage}"])
        rc = run_stage(stage, base)
        return emit("pass" if rc == 0 else "fail",
                    [] if rc == 0 else [f"stage {stage} rc={rc} (见日志FAIL/new行)"])
    head = run("git rev-parse HEAD", timeout=120, stage="head")["out"].strip()
    cmds = []
    build = run("go build ./...", timeout=600, stage="build"); cmds.append(build)
    # base 差分: worktree 跑同命令取基线
    # cand-first: vet/test/property 并行跑 cand, 有发现才补 base 差分
    with ThreadPoolExecutor(max_workers=2) as ex:
        f = {k: ex.submit(run, *a) for k, a in {
            "cand_vet": ("go vet ./...", ".", 600, "vet-cand"),
            "prop": ("go test -run 'Property|Rapid|Gopter' -count=1 ./...", ".", 600, "property"),
        }.items()}
        cand_vet, prop = f["cand_vet"].result(), f["prop"].result()
    # acp-remote timing测忌三路并行负载: 全量test独占runner串行跑
    cand_test = run("go test ./...", ".", 600, "test-cand")
    empty = {"out": "", "rc": 0, "cmd": "skipped-cand-clean", "dur_s": 0}
    base_vet = base_test = empty
    want_base = needs_base(vet_findings(cand_vet["out"])) or needs_base(test_fails(cand_test["out"]))
    if want_base:
        run(f"git fetch -q origin {base} || true", timeout=300, stage="base-fetch")
        run("git worktree remove --force /tmp/base-wt || true", timeout=120, stage="base-wt-clean")
        w = run(f"git worktree add -f /tmp/base-wt {base}", timeout=300, stage="base-worktree")
        if w["rc"] != 0 or not os.path.isdir("/tmp/base-wt"):
            print(f"[green-gate] base worktree failed rc={w['rc']} out={w['out'][-500:]}", flush=True)
            return emit("error", [f"base worktree rc={w['rc']}"])
        fv = run("go vet ./...", "/tmp/base-wt", 600, "vet-base")
        ft = run("go test ./...", "/tmp/base-wt", 600, "test-base")
        base_vet, base_test = fv, ft
    for _n,_c in (("cand_test",cand_test),("base_test",base_test),("property",prop)):
        _fl=fail_lines(_c["out"])
        if _fl: print(f"[green-gate] {_n} fail_lines={_fl}", flush=True)
    cmds += [cand_vet, cand_test]
    vet_new = [f for f in vet_findings(cand_vet["out"]) if f not in vet_findings(base_vet["out"])]
    test_new = [f for f in test_fails(cand_test["out"]) if f not in test_fails(base_test["out"])]
    cmds.append(prop)
    prop_status = property_status(prop["rc"], prop["out"])
    py, sc, td, bd = extra_gates(base, cmds)
    # 变异: gremlins 对改动包, 阈值门
    threshold = float(os.environ.get("MUTATION_THRESHOLD", "90"))
    explicit = [p for p in os.environ.get("MUTATION_PKGS", "").split(",") if p]
    pkgs = explicit or changed_pkgs(base)
    mut = {"pkgs": pkgs, "threshold": threshold, "score": None, "status": "skipped",
           "mode": "pkgs" if explicit else "diff"}
    if not mutation_enabled(os.environ.get("GATE_MODE")):
        mut["status"] = "skipped_fast"
    elif pkgs and build["rc"] == 0:
        run("go install github.com/go-gremlins/gremlins/cmd/gremlins@latest", timeout=300, stage="mutation-install")
        m = run(mutation_cmd(base, threshold, explicit, pkgs), timeout=900, stage="mutation")
        cmds.append(m)
        hit = re.search(r"[Ee]fficacy[^0-9]*([\d.]+)\s*%", m["out"])
        mut["score"] = float(hit.group(1)) if hit else None
        mut["status"] = mutation_status(m["rc"])
        mut["rc"] = m["rc"]; mut["out"] = m["out"][-2000:]
        print(f"[green-gate] mutation rc={m['rc']} status={mut['status']} score={mut['score']}\n{m['out'][-2000:]}", flush=True)
    env = {"schema_version": 2, "row_id": os.environ.get("ROW_ID", "ci"),
           "gate_mode": os.environ.get("GATE_MODE") or "full",
           "base_sha": base, "candidate_tree": head, "head_sha": head,
           "build_rc": build["rc"],
           "vet_delta": {"base_n": len(vet_findings(base_vet["out"])),
                         "cand_n": len(vet_findings(cand_vet["out"])), "new": vet_new},
           "test_delta": {"base_fail": test_fails(base_test["out"]),
                          "cand_fail": test_fails(cand_test["out"]), "new_fail": test_new,
                          "fail_context": cand_test.get("fail_context") or fail_context(cand_test["out"])},
           "property": {"status": prop_status, "rc": prop["rc"]},
           "mutation": mut, "python_tests": py, "skip_cover": sc,
           "trunk_gate_11": td, "bdd": bd, "wiring": _wiring(),
           "commands": [{k: c[k] for k in ("cmd", "rc", "dur_s")} for c in cmds],
           "ci": {"provider": "github-actions", "run_id": os.environ.get("GITHUB_RUN_ID"),
                  "repo": os.environ.get("GITHUB_REPOSITORY"), "head_sha": head}}
    failures = ([f"build rc={build['rc']}"] if build["rc"] else []) \
        + [f"vet new: {vet_new}"] * bool(vet_new) \
        + [f"test new_fail: {test_new}"] * bool(test_new) \
        + [f"property {prop_status}"] * (prop_status == "fail") \
        + [f"mutation {mut['status']} score={mut['score']}"] * (mut["status"] in ("fail", "timeout")) \
        + [f"python_tests {[t for t in py if t['rc']]}"] * any(t["rc"] for t in py) \
        + [f"skip_cover rc={sc['rc']}"] * bool(sc["rc"]) \
        + [f"trunk_gate_11 rc={td['rc']}"] * bool(td["rc"]) \
        + [f"bdd_gate scenario_count={bd.get('scenario_count')} drift={bd.get('drift')}"] * bool(bd["rc"])
    return emit("pass" if not failures else "fail", failures, extra=env)

if __name__ == "__main__":
    sys.exit(main())
