#!/usr/bin/env python3
"""ACP-FLAKE-ROOTFIX red: green-gate 只报 --- FAIL 行、丢断言行，
run 52677581826 无法从 artifact/日志定位具体断言。fail_context 必须
带上 FAIL 前的 _test.go 断言行，且有界、空输入为空。
then_hash=f8d93b077db3a61967c3da27ddec53f6f396d7b13b15d1d43eb7dc97980a1338
"""
import importlib.util, os, sys
ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
spec = importlib.util.spec_from_file_location(
    "green_gate_ci", os.path.join(ROOT, ".github", "scripts", "green_gate_ci.py"))
gg = importlib.util.module_from_spec(spec); spec.loader.exec_module(gg)

SAMPLE = """=== RUN TestX
    x_test.go:126: 恢复路径应应用 checkpoint: logs=[...]
--- FAIL: TestX (1.34s)
=== RUN TestY
--- PASS: TestY (0.01s)
FAIL\tgithub.com/stickland1101/bridge/cmd/acp-remote\t1.4s
"""

def test_fail_context_includes_assertion():
    ctx = gg.fail_context(SAMPLE)
    assert any("x_test.go:126" in l for l in ctx), ctx
    assert any(l.startswith("--- FAIL: TestX") for l in ctx), ctx
    assert not any("TestY" in l for l in ctx), ctx

def test_fail_context_boundary():
    assert gg.fail_context("") == []
    assert gg.fail_context("--- PASS: TestY (0.01s)\n") == []
    many = "".join(f"    a_test.go:{i}: boom\n--- FAIL: Test{i} (0s)\n" for i in range(100))
    assert len(gg.fail_context(many)) <= 80

if __name__ == "__main__":
    test_fail_context_includes_assertion(); test_fail_context_boundary()
    print("fail_context ok")
