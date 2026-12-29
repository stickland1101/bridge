import json, pathlib, subprocess, sys, tempfile, unittest
HERE = pathlib.Path(__file__).resolve().parent
GOOD = {"host": "8.221.108.244",
        "budget": {"traffic_gb": 2.6, "disk_pct": 36},
        "drills": {"bad-image": {"marker": "rollback_verified", "rc": 0, "rollback": True},
                   "bad-combination": {"marker": "conflict_kicked_red", "rc": 0, "rollback": True},
                   "revert": {"marker": "content_restored", "rc": 0, "rollback": True}}}
def check(ev):
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
        json.dump(ev, f); p = f.name
    return subprocess.run([sys.executable, str(HERE/"runner.py"), "--prod-check", p],
                          capture_output=True, text=True)
class T(unittest.TestCase):
    def test_prod_check_good_evidence_pass(self):
        r = check(GOOD); self.assertEqual(r.returncode, 0, r.stdout); self.assertIn("overall=PASS", r.stdout)
    def test_prod_check_missing_rollback_red(self):
        ev = json.loads(json.dumps(GOOD)); ev["drills"]["revert"]["rollback"] = False
        r = check(ev); self.assertEqual(r.returncode, 1); self.assertIn("revert", r.stdout)
    def test_prod_check_wrong_host_red(self):
        ev = json.loads(json.dumps(GOOD)); ev["host"] = "47.84.244.34"
        self.assertEqual(check(ev).returncode, 1)
    def test_prod_check_budget_over_red(self):
        ev = json.loads(json.dumps(GOOD)); ev["budget"]["traffic_gb"] = 11
        self.assertEqual(check(ev).returncode, 1)
    def test_prod_plan_has_rollback_checklist(self):
        r = subprocess.run([sys.executable, str(HERE/"runner.py"), "--prod"], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0)
        for s in ("rollback checklist", "--prod-check", "evidence.json"):
            self.assertIn(s, r.stdout)
if __name__ == "__main__": unittest.main()
