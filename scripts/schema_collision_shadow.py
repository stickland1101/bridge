#!/usr/bin/env python3
"""trunk-gate-8 R5: schema collision gate 接线 shadow (观测, 默认不 enforce).

trunk-gate.yml plan 步调用: 收集 base(main) + 各候选树内
.trunk/schema-fragments.json ({"schemas":[...], "entries":[...]}, 片段格式见
schema_collision_gate.py), 合并喂 gate.judge 判定. 相同片段 (候选未改
base 片段文件) 按内容去重, 不重复计数.
shadow (缺省): verdict 只落 artifact/summary 观测, rc 恒 0 不拦整班;
--enforce (successor 才开): FAIL rc1, UNKNOWN rc2.
无任何片段 = UNKNOWN/no_schema_fragments, 源不可达/片段结构坏 = UNKNOWN,
缺失不填 0, 绝不假 PASS.
"""
import argparse, json, os, subprocess, sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import schema_collision_gate as gate

FRAGMENT_PATH = ".trunk/schema-fragments.json"
_ENFORCE_RC = {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}


def judge_sources(sources, enforce=False):
    """sources: [{owner, sha, doc|None, error|None}] -> (rc, verdict dict)."""
    verdict = {"mode": "enforce" if enforce else "shadow", "schemas": 0,
               "entries": 0, "violations": [], "owners": [],
               "sources": [{"owner": s["owner"], "sha": s.get("sha"),
                            "present": s.get("doc") is not None} for s in sources]}

    def done(name, **kw):
        verdict.update(verdict=name, **kw)
        return (_ENFORCE_RC[name] if enforce else 0), verdict

    if bad := next((s for s in sources if s.get("error")), None):
        return done("UNKNOWN", reason=f"source_error:{bad['owner']}:{bad['error']}")
    docs = [s for s in sources if s.get("doc") is not None]
    if not docs:
        return done("UNKNOWN", reason="no_schema_fragments")
    schemas, entries, seen = [], [], set()

    def fresh(item):
        key = json.dumps(item, sort_keys=True)
        return key not in seen and not seen.add(key)

    for s in docs:
        if err := gate._structural_error(s["doc"]):
            return done("UNKNOWN", reason=f"fragment_malformed:{s['owner']}:{err}")
        schemas.extend(f for f in ({**f, "owner": f.get("owner") or s["owner"]}
                                   for f in s["doc"]["schemas"]) if fresh(f))
        entries.extend(e for e in s["doc"].get("entries", []) if fresh(e))
    name, violations, merged = gate.judge({"schemas": schemas, "entries": entries})
    return done(name, schemas=len(merged), entries=len(entries),
                violations=violations,
                owners=sorted({f["owner"] for f in schemas}))


def read_source(repo, owner, sha, path):
    """读 ref 树内片段文件; 文件缺失 doc=None, ref 不可达/JSON 坏 error."""
    def git(*a):
        return subprocess.run(["git", "-C", repo, *a], capture_output=True, text=True)
    src = {"owner": owner, "sha": sha, "doc": None, "error": None}
    if git("cat-file", "-e", f"{sha}^{{commit}}").returncode != 0:
        return {**src, "error": "candidate_unreachable"}
    p = git("show", f"{sha}:{path}")
    if p.returncode != 0:
        return src
    try:
        return {**src, "doc": json.loads(p.stdout)}
    except Exception as e:
        return {**src, "error": f"fragment_unparseable:{e}"}


def verdict_line(verdict):
    """单行可 grep 判词 (trunk-gate-8 真行关键词): schema_collision VERDICT=..."""
    sources = verdict.get("sources") or []
    fields = [("VERDICT", verdict.get("verdict")), ("mode", verdict.get("mode")),
              ("schemas", verdict.get("schemas", 0)),
              ("entries", verdict.get("entries", 0)),
              ("violations", len(verdict.get("violations") or [])),
              ("sources_present",
               f"{sum(1 for s in sources if s.get('present'))}/{len(sources)}")]
    if verdict.get("reason"):
        fields.append(("reason", "_".join(str(verdict["reason"]).split())))
    return "schema_collision " + " ".join(f"{k}={v}" for k, v in fields)


def _summary(verdict):
    present = sum(s["present"] for s in verdict["sources"])
    lines = [f"## schema collision gate ({verdict['mode']}): {verdict['verdict']}",
             f"- fragments present {present}/{len(verdict['sources'])} sources, "
             f"schemas={verdict['schemas']} entries={verdict['entries']} "
             f"violations={len(verdict['violations'])}"
             + (f" reason={verdict['reason']}" if "reason" in verdict else "")]
    return "\n".join(lines + [f"- violation {v}" for v in verdict["violations"]]) + "\n"


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--repo", default=".")
    ap.add_argument("--base-sha", required=True)
    ap.add_argument("--candidates-json", required=True,
                    help='[{"id":..., "sha":...}] (plan 步 candidates 输出)')
    ap.add_argument("--fragment-path", default=FRAGMENT_PATH)
    ap.add_argument("--out", help="verdict JSON 落盘路径 (artifact)")
    ap.add_argument("--enforce", action="store_true",
                    help="successor 开: FAIL rc1 / UNKNOWN rc2; 缺省 shadow rc 恒 0")
    a = ap.parse_args(argv)
    try:
        cands, parse_err = json.loads(a.candidates_json), None
    except Exception as e:
        cands, parse_err = [], str(e)
    sources = [read_source(a.repo, "main", a.base_sha, a.fragment_path),
               *(read_source(a.repo, c["id"], c["sha"], a.fragment_path) for c in cands)]
    if parse_err:
        sources.append({"owner": "plan", "sha": None, "doc": None,
                        "error": f"candidates_unparseable:{parse_err}"})
    rc, verdict = judge_sources(sources, enforce=a.enforce)
    verdict.update(base_sha=a.base_sha, fragment_path=a.fragment_path,
                   candidates=[c["id"] for c in cands])
    text = json.dumps(verdict, ensure_ascii=False, indent=2)
    print(verdict_line(verdict))
    print(text)
    if a.out:
        open(a.out, "w").write(text + "\n")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        open(summary, "a").write(_summary(verdict))
    return rc


if __name__ == "__main__":
    sys.exit(main())
