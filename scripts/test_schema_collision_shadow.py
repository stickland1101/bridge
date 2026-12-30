#!/usr/bin/env python3
"""trunk-gate-8 R5 接线 shadow 红测 (change_kind=code, unit+regression 必需, integration 选跑).

场景表 (Given/When/Then, 冻结):
S1 Given base+候选均无 .trunk/schema-fragments.json
   When shadow 判定 Then verdict=UNKNOWN reason=no_schema_fragments, rc=0 (观测不拦),
   enforce rc=2; 绝不假 PASS.
S2 Given 两候选片段同名同版字段互补 + 合法 entry
   When 判定 Then PASS, shadow/enforce rc 均 0, schemas=1 entries=1.
S3 Given 两候选同字段不同型
   When shadow Then FAIL rc=0 (只观测); enforce rc=1, violation=field_type_collision.
S4 Given 片段结构坏 (schemas 非 list / 片段缺 fields)
   When 判定 Then UNKNOWN, shadow rc=0, enforce rc=2, 永不 PASS.
S5 Given 一候选源不可达 (error) 而另一候选干净
   When 判定 Then UNKNOWN (缺失不填 0), enforce rc=2.
S6 Given 片段未写 owner When 判定 Then owner 缺省为来源 owner, verdict.owners 含之.
S7 Given trunk-gate.yml plan 步
   When 查接线 Then Schema guard 后有 schema collision shadow 步跑
   scripts/schema_collision_shadow.py, 上传 schema-collision-verdict artifact,
   该步不带 --enforce (shadow 默认关 enforce/只观测).
S8 Given 真 git 仓 base 与候选分支各带片段且碰撞 (integration)
   When CLI shadow 跑 Then rc=0, verdict 文件 FAIL mode=shadow, sources present 标记齐;
   候选无片段文件时 verdict=UNKNOWN rc=0.
"""
import importlib.util, json, os, subprocess, sys, tempfile, unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
SHADOW = os.path.join(HERE, "schema_collision_shadow.py")
FRAG_PATH = ".trunk/schema-fragments.json"


def load():
    spec = importlib.util.spec_from_file_location("schema_collision_shadow", SHADOW)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def frag(owner=None, version=2, fields=None, name="ci-envelope"):
    f = {"name": name, "schema_version": version,
         "fields": fields if fields is not None else {"ok": "bool"}}
    if owner is not None:
        f["owner"] = owner
    return f


def src(owner, doc=None, error=None, sha="a" * 40):
    return {"owner": owner, "sha": sha, "doc": doc, "error": error}


class Unit(unittest.TestCase):
    def test_s1_no_fragments_unknown_never_pass(self):
        m = load()
        sources = [src("main"), src("cand-a"), src("cand-b")]
        rc, o = m.judge_sources(sources)
        self.assertEqual((rc, o["verdict"], o["mode"]), (0, "UNKNOWN", "shadow"))
        self.assertEqual(o["reason"], "no_schema_fragments")
        self.assertEqual([s["present"] for s in o["sources"]], [False, False, False])
        rc, o = m.judge_sources(sources, enforce=True)
        self.assertEqual((rc, o["verdict"], o["mode"]), (2, "UNKNOWN", "enforce"))

    def test_s2_clean_merge_pass(self):
        m = load()
        sources = [src("main"),
                   src("cand-a", {"schemas": [frag(fields={"ok": "bool"})]}),
                   src("cand-b", {"schemas": [frag(fields={"run_id": "int"})],
                                  "entries": [{"schema": "ci-envelope", "schema_version": 2,
                                               "fields": {"ok": True, "run_id": 7}}]})]
        for enforce in (False, True):
            rc, o = m.judge_sources(sources, enforce=enforce)
            self.assertEqual((rc, o["verdict"]), (0, "PASS"), o)
            self.assertEqual((o["schemas"], o["entries"]), (1, 1))

    def test_s3_collision_shadow_rc0_enforce_rc1(self):
        m = load()
        sources = [src("cand-a", {"schemas": [frag(fields={"ok": "bool"})]}),
                   src("cand-b", {"schemas": [frag(fields={"ok": "string"})]})]
        rc, o = m.judge_sources(sources)
        self.assertEqual((rc, o["verdict"]), (0, "FAIL"))
        self.assertIn("field_type_collision", {v["kind"] for v in o["violations"]})
        rc, o = m.judge_sources(sources, enforce=True)
        self.assertEqual((rc, o["verdict"]), (1, "FAIL"))

    def test_s4_malformed_unknown(self):
        m = load()
        for doc in ({"schemas": "nope"}, {"schemas": [{"name": "x"}]},
                    {"schemas": [frag()], "entries": [{"schema": "ci-envelope"}]}):
            rc, o = m.judge_sources([src("cand-a", doc)])
            self.assertEqual((rc, o["verdict"]), (0, "UNKNOWN"), doc)
            rc, o = m.judge_sources([src("cand-a", doc)], enforce=True)
            self.assertEqual(rc, 2, doc)

    def test_s5_unreachable_source_unknown_not_zero(self):
        m = load()
        sources = [src("cand-a", {"schemas": [frag()]}),
                   src("cand-b", error="candidate_unreachable")]
        rc, o = m.judge_sources(sources)
        self.assertEqual((rc, o["verdict"]), (0, "UNKNOWN"))
        rc, _ = m.judge_sources(sources, enforce=True)
        self.assertEqual(rc, 2)

    def test_s6_owner_defaults_to_source(self):
        m = load()
        rc, o = m.judge_sources([src("cand-a", {"schemas": [frag()]})])
        self.assertEqual(o["verdict"], "PASS")
        self.assertEqual(o["owners"], ["cand-a"])


class Wiring(unittest.TestCase):
    def test_s7_plan_step_wired_shadow_no_enforce(self):
        yml = open(os.path.join(ROOT, ".github", "workflows", "trunk-gate.yml")).read()
        guard = yml.index("Upload schema verdict")
        step = yml.index("Schema collision gate (shadow")
        verdict = yml.index("name: verdict (silent CI)", step)
        self.assertLess(guard, step)
        self.assertLess(step, verdict)
        block = yml[step:verdict]
        self.assertIn("scripts/schema_collision_shadow.py", block)
        self.assertIn("schema-collision-verdict", block)
        self.assertNotIn("--enforce", block)


def git(repo, *args):
    env = dict(os.environ, GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@t",
               GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@t")
    r = subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, env=env)
    assert r.returncode == 0, (args, r.stderr)
    return r.stdout.strip()


class Integration(unittest.TestCase):
    def make_repo(self, d, base_doc, cand_doc):
        repo = os.path.join(d, "repo")
        os.makedirs(repo)
        git(repo, "init", "-q", "-b", "main")
        def commit(doc, msg):
            if doc is not None:
                p = os.path.join(repo, FRAG_PATH)
                os.makedirs(os.path.dirname(p), exist_ok=True)
                json.dump(doc, open(p, "w"))
            else:
                open(os.path.join(repo, "README"), "w").write(msg)
            git(repo, "add", "-A")
            git(repo, "commit", "-q", "-m", msg)
            return git(repo, "rev-parse", "HEAD")
        base = commit(base_doc, "base")
        git(repo, "checkout", "-q", "-b", "cand")
        cand = commit(cand_doc, "cand")
        git(repo, "checkout", "-q", "main")
        return repo, base, cand

    def run_cli(self, repo, base, cand, d):
        out = os.path.join(d, "verdict.json")
        cands = json.dumps([{"id": "cand-a", "sha": cand}])
        r = subprocess.run([sys.executable, SHADOW, "--repo", repo, "--base-sha", base,
                            "--candidates-json", cands, "--out", out],
                           capture_output=True, text=True)
        return r, json.load(open(out)) if os.path.exists(out) else {}

    def test_s8_cli_collision_shadow_and_missing_unknown(self):
        with tempfile.TemporaryDirectory() as d:
            repo, base, cand = self.make_repo(
                d, {"schemas": [frag(fields={"ok": "bool"})]},
                {"schemas": [frag(fields={"ok": "string"})]})
            r, o = self.run_cli(repo, base, cand, d)
            self.assertEqual(r.returncode, 0, r.stderr)  # shadow 不拦
            self.assertEqual((o["verdict"], o["mode"]), ("FAIL", "shadow"))
            self.assertEqual([s["present"] for s in o["sources"]], [True, True])
        with tempfile.TemporaryDirectory() as d:
            repo, base, cand = self.make_repo(d, None, None)
            r, o = self.run_cli(repo, base, cand, d)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(o["verdict"], "UNKNOWN")
            self.assertEqual(o["reason"], "no_schema_fragments")


if __name__ == "__main__":
    unittest.main()
