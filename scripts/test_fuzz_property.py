#!/usr/bin/env python3
"""Frozen red tests for tdd-rigor-4-fuzz-property (SCENARIOS S1-S8).
Run: python3 -m unittest test_fuzz_property -v  (stdlib only)"""
import json, os, tempfile, unittest

import fuzz_property as fp
import properties as props

HERE = os.path.dirname(os.path.abspath(__file__))
RUNS = 300


class FuzzProperty(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.writer, cls.judge = props.load_targets(os.path.join(HERE, "targets"))
        cls.suite = {p.name: p for p in props.build_properties(cls.writer, cls.judge)}

    def run_one(self, name):
        rep = fp.run_properties([self.suite[name]], runs=RUNS, seed=20261228)
        self.assertEqual(rep["verdict"], "PASS", rep)
        self.assertEqual(rep["results"][0]["runs"], RUNS)

    def test_s1_parse_ts(self):
        self.run_one("s1_parse_ts")

    def test_s2_read_frames_out(self):
        self.run_one("s2_read_frames_out")

    def test_s3_external_re(self):
        self.run_one("s3_external_re")

    def test_s4_scan_transcript(self):
        self.run_one("s4_scan_transcript")

    def test_s5_judge_no_crash(self):
        self.run_one("s5_judge_no_crash")

    def test_s6_judge_corruption_never_pass(self):
        self.run_one("s6_judge_corruption")

    def test_s7_determinism_corpus_shrink(self):
        toy = fp.Property("toy",
                          lambda rng: {"a": rng.randint(0, 5),
                                       "b": [rng.randint(0, 5) for _ in range(4)],
                                       "c": "x" * rng.randint(0, 6)},
                          lambda case: (_ for _ in ()).throw(
                              AssertionError("boom")) if case["a"] >= 3 else True)
        with tempfile.TemporaryDirectory() as d1, tempfile.TemporaryDirectory() as d2:
            r1 = fp.run_properties([toy], runs=200, seed=7, corpus_dir=d1)
            r2 = fp.run_properties([toy], runs=200, seed=7, corpus_dir=d2)
            self.assertEqual(r1["verdict"], "FAIL")
            self.assertEqual(r1["results"], r2["results"])  # same seed same case
            files = os.listdir(d1)
            self.assertEqual(len(files), 1)
            saved = json.load(open(os.path.join(d1, files[0])))
            self.assertEqual(saved["property"], "toy")
            self.assertEqual(saved["seed"], 7)
            shrunk = r1["results"][0]["shrunk"]
            self.assertLess(len(json.dumps(shrunk)), len(json.dumps(saved["case"])))
            with self.assertRaises(AssertionError):
                toy.check(shrunk)  # shrunk still fails

    def test_s8_gate(self):
        ok = fp.Property("ok", lambda rng: rng.randint(0, 9), lambda c: True)
        bad = fp.Property("bad", lambda rng: 1,
                          lambda c: (_ for _ in ()).throw(AssertionError("no")))
        self.assertEqual(fp.run_properties([], runs=300)["verdict"], "UNKNOWN")
        self.assertEqual(fp.run_properties([], runs=300)["rc_enforce"], 3)
        low = fp.run_properties([ok], runs=10, min_runs=100)
        self.assertEqual((low["verdict"], low["rc_enforce"]), ("UNKNOWN", 3))
        fail = fp.run_properties([bad], runs=200)
        self.assertEqual((fail["verdict"], fail["rc_enforce"], fail["rc_shadow"]),
                         ("FAIL", 1, 0))
        good = fp.run_properties([ok], runs=200)
        self.assertEqual((good["verdict"], good["rc_enforce"], good["rc_shadow"]),
                         ("PASS", 0, 0))


if __name__ == "__main__":
    unittest.main()
