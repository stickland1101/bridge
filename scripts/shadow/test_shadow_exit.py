"""S1 happy: 4 shadow surfaces registered with exit condition+deadline.
S2 boundary: unknown surface -> violation. S3 error: missing exit_condition -> violation.
S4 wiring: CLI caller --check prints verdict JSON rc0. S5 regression: laneqshadow not dropped."""
import json, subprocess, sys, os
sys.path.insert(0, os.path.dirname(__file__))
import shadow_exit as se

def test_s1_four_surfaces():
    names = {s["name"] for s in se.SURFACES}
    assert names == {"caller", "instabox", "trunk", "laneqshadow"}, names
    for s in se.SURFACES:
        assert s["exit_condition"] and s["deadline"] and s["paths"], s

def test_s2_unknown_surface_violation():
    assert se.violations([{"name": "nope", "exit_condition": "x", "deadline": "2027-01-01", "paths": ["a"]}])

def test_s3_missing_exit_condition_violation():
    bad = [dict(s, exit_condition="") for s in se.SURFACES]
    assert se.violations(bad)

def test_s4_cli_caller():
    r = subprocess.run([sys.executable, os.path.join(os.path.dirname(__file__), "shadow_exit.py"), "--check"],
                       capture_output=True, text=True)
    assert r.returncode == 0, r.stderr
    assert json.loads(r.stdout)["ok"] is True

def test_s5_laneqshadow_registered():
    assert any("laneqshadow" in p for s in se.SURFACES for p in s["paths"])

if __name__ == "__main__":
    for n, f in sorted(globals().items()):
        if n.startswith("test_"): f(); print("ok", n)
