import json, subprocess, sys, tempfile, os, unittest
HERE=os.path.dirname(os.path.abspath(__file__)); V=os.path.join(HERE,"skip_cover.py")
def run(diff, cov=None, extra=()):
    with tempfile.TemporaryDirectory() as d:
        dp=os.path.join(d,"d.patch"); open(dp,"w").write(diff)
        args=[sys.executable,V,"--diff",dp]+list(extra)
        if cov is not None:
            cp=os.path.join(d,"c.json"); open(cp,"w").write(json.dumps(cov)); args+=["--coverage",cp]
        r=subprocess.run(args,capture_output=True,text=True)
        return r.returncode, json.loads(r.stdout) if r.stdout.strip() else {}
def diff(path, lines):
    body="\n".join("+"+l for l in lines)
    return f"diff --git a/{path} b/{path}\n--- a/{path}\n+++ b/{path}\n@@ -0,0 +1,{len(lines)} @@\n{body}\n"
class T(unittest.TestCase):
    def test_s1_skip_no_reason_red(self):
        rc,o=run(diff("a_test.go",['t.Skip("")'])); self.assertIn("skip_no_reason",[x["kind"] for x in o["violations"]])
    def test_s2_skip_reason_ok(self):
        rc,o=run(diff("a_test.go",['t.Skip("flaky owner=x expiry=2027-01-10")'])); self.assertEqual(o["violations"],[])
    def test_s3_budget(self):
        rc,o=run(diff("a_test.go",['t.Skip("a owner=x expiry=2027-01-10")','t.Skip("b owner=x expiry=2027-01-10")']),extra=["--skip-budget","1"])
        self.assertIn("skip_budget_exceeded",[x["kind"] for x in o["violations"]])
    def test_s4_uncovered_red(self):
        rc,o=run(diff("internal/x.go",["func F(){}"]),cov={}); self.assertIn("diff_uncovered",[x["kind"] for x in o["violations"]])
    def test_s5_covered_ok(self):
        rc,o=run(diff("internal/x.go",["func F(){}"]),cov={"internal/x.go":[1]}); self.assertEqual(o["violations"],[])
    def test_s6_shadow_vs_enforce(self):
        d=diff("a_test.go",['t.Skip("")']); rc,_=run(d); self.assertEqual(rc,0)
        rc,_=run(d,extra=["--enforce"]); self.assertEqual(rc,1)
    def test_s7_warn_no_owner(self):
        rc,o=run(diff("a_test.go",['t.Skip("flaky")'])); self.assertTrue(o["warnings"]); self.assertEqual(o["violations"],[])
    def test_s8_fixture_string_exempt(self):
        rc,o=run(diff("scripts/x/test_fixture.py",['d=diff("a_test.go",[\'t.Skip("")\'])']))
        self.assertEqual(o["violations"],[]); self.assertEqual(o["skips"],0)
    def test_s9_real_py_skip_still_red(self):
        rc,o=run(diff("scripts/x/test_real.py",['pytest.skip("")']))
        self.assertIn("skip_no_reason",[x["kind"] for x in o["violations"]]); self.assertEqual(o["skips"],1)
    def test_s10_doc_skip_mention_exempt(self):
        rc,o=run(diff("docs/x.md",['example t.Skip("") is red']))
        self.assertEqual(o["violations"],[]); self.assertEqual(o["skips"],0)
    def test_s11_exit_not_xit(self):
        rc,o=run(diff("scripts/x/tool.py",["sys.exit(main())"]))
        self.assertEqual(o["violations"],[]); self.assertEqual(o["skips"],0)
    def test_s12_coverage_unknown_explicit(self):
        rc,o=run(diff("internal/x.go",["func F(){}"])); self.assertEqual(o.get("coverage"),"UNKNOWN")
    def test_s13_coverage_judged_explicit(self):
        rc,o=run(diff("internal/x.go",["func F(){}"]),cov={"internal/x.go":[1]}); self.assertEqual(o.get("coverage"),"judged")
if __name__=="__main__": unittest.main()
