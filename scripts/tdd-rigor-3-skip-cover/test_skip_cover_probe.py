import importlib.util, pathlib, unittest
HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
spec = importlib.util.spec_from_file_location("green_gate_ci", ROOT/".github/scripts/green_gate_ci.py")
gg = importlib.util.module_from_spec(spec); spec.loader.exec_module(gg)
class T(unittest.TestCase):
    def test_probe_parses_ok(self):
        p = gg.skip_cover_probe('{"verdict":"OK","mode":"enforce","skips":1,"coverage":"UNKNOWN","violations":[],"warnings":[{"kind":"x"}]}')
        self.assertEqual(p["verdict"], "OK"); self.assertEqual(p["mode"], "enforce")
        self.assertEqual(p["skips"], 1); self.assertEqual(p["coverage"], "UNKNOWN")
        self.assertEqual(p["violations_n"], 0); self.assertEqual(p["warnings_n"], 1)
        self.assertIn("skip_cover_probe verdict=OK", p["keyword"])
    def test_probe_unparseable_unknown_not_zero(self):
        p = gg.skip_cover_probe("not json")
        self.assertEqual(p["verdict"], "UNKNOWN"); self.assertIsNone(p["skips"])
        self.assertIn("skip_cover_probe verdict=UNKNOWN", p["keyword"])
    def test_probe_red_counts(self):
        p = gg.skip_cover_probe('noise\n{"verdict":"RED","mode":"shadow","skips":4,"coverage":"judged","violations":[{"kind":"a"},{"kind":"b"}],"warnings":[]}\n')
        self.assertEqual((p["verdict"], p["skips"], p["violations_n"]), ("RED", 4, 2))
if __name__ == "__main__": unittest.main()
