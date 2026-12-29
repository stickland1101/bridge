import importlib.util, os, pathlib, subprocess, sys, unittest
HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
spec = importlib.util.spec_from_file_location("green_gate_ci", ROOT/".github/scripts/green_gate_ci.py")
gg = importlib.util.module_from_spec(spec); spec.loader.exec_module(gg)
class T(unittest.TestCase):
    def test_acceptance_drills_via_caller(self):
        old = os.getcwd(); os.chdir(ROOT)
        try: r = gg.trunk_drills_gate()
        finally: os.chdir(old)
        self.assertEqual(r["rc"], 0)
        for marker in ("rollback_verified", "conflict_kicked_red", "content_restored", "overall=PASS"):
            self.assertIn(marker, r["out"])
    def test_acceptance_prod_plan(self):
        r = subprocess.run([sys.executable, str(HERE/"runner.py"), "--prod"], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0)
        for s in ("8.221.108.244", "bad-image", "bad-combination", "revert", "budget"):
            self.assertIn(s, r.stdout)
    def test_acceptance_trunk_gate_workflow_caller(self):
        yml = (ROOT/".github/workflows/trunk-gate.yml").read_text()
        self.assertIn("scripts/trunk-gate-11/runner.py all", yml)
if __name__ == "__main__": unittest.main()
