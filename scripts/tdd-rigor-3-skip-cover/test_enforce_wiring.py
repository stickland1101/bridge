import importlib.util, os, pathlib, shutil, subprocess, tempfile, unittest
HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
spec = importlib.util.spec_from_file_location("green_gate_ci", ROOT/".github/scripts/green_gate_ci.py")
gg = importlib.util.module_from_spec(spec); spec.loader.exec_module(gg)
def sh(cwd, *a): subprocess.run(a, cwd=cwd, check=True, capture_output=True, text=True)
class T(unittest.TestCase):
    def test_workflow_beta_trigger_and_enforce_env(self):
        y = (ROOT/".github/workflows/green-gate.yml").read_text()
        self.assertIn('"beta"', y.split("branches:")[1].splitlines()[0])
        self.assertIn('SKIP_COVER_ENFORCE: "1"', y)
        self.assertIn('SKIP_COVER_BUDGET: "3"', y)
    def test_budget_env_respected(self):
        with tempfile.TemporaryDirectory() as d:
            sh(d,"git","init","-q"); sh(d,"git","config","user.email","d@d"); sh(d,"git","config","user.name","d")
            pathlib.Path(d,"a.txt").write_text("x\n"); sh(d,"git","add","."); sh(d,"git","commit","-qm","base")
            base = subprocess.run(["git","rev-parse","HEAD"],cwd=d,capture_output=True,text=True).stdout.strip()
            dst = pathlib.Path(d,"scripts/tdd-rigor-3-skip-cover"); dst.mkdir(parents=True)
            shutil.copy(HERE/"skip_cover.py", dst/"skip_cover.py")
            pathlib.Path(d,"a_test.go").write_text('package a\nfunc T(){ t.Skip("owner=x expiry=2027-01-02") }\n')
            sh(d,"git","add","."); sh(d,"git","commit","-qm","cand")
            old=os.getcwd(); os.chdir(d)
            saved={k:os.environ.get(k) for k in ("SKIP_COVER_ENFORCE","SKIP_COVER_BUDGET")}
            try:
                os.environ["SKIP_COVER_ENFORCE"]="1"; os.environ["SKIP_COVER_BUDGET"]="0"
                r=gg.skip_cover_gate(base)
                self.assertEqual(r["rc"],1); self.assertIn("skip_budget_exceeded", r["out"])
                os.environ["SKIP_COVER_BUDGET"]="3"
                r=gg.skip_cover_gate(base)
                self.assertEqual(r["rc"],0); self.assertIn('"skips": 1', r["out"])
            finally:
                os.chdir(old)
                for k,v in saved.items():
                    if v is None: os.environ.pop(k,None)
                    else: os.environ[k]=v
if __name__=="__main__": unittest.main()
