#!/usr/bin/env python3
"""candidate_gate 差分 (plan-67a69318): base+test 应红(符号缺失=compile红),
+impl 符号齐。base=integrated internal/bridgedb, impl=v2包 gate_reachability.go。
诚实口径: 符号级差分 L4, 非整树回放; 整树回放归 CAS session。"""
import pathlib, re, sys
base = pathlib.Path.home()/"workspace/tmp-task13/integrated/internal/bridgedb"
impl = pathlib.Path("/tmp/redready/p67/internal/bridgedb/gate_reachability.go").read_text()
test = pathlib.Path("/tmp/redready/p67/internal/bridgedb/gate_reachability_test.go").read_text()
syms = sorted(set(re.findall(r'\b(ApplyGateReachability|GateReachabilityResult)\b', test)))
base_text = "\n".join(p.read_text(errors="ignore") for p in base.glob("*.go") if not p.name.endswith("_test.go"))
missing_base = [s for s in syms if s not in base_text]
missing_impl = [s for s in syms if s not in impl]
print(f"symbols={syms} base_missing={missing_base} impl_missing={missing_impl}")
ok = bool(missing_base) and not missing_impl
print("candidate_gate", "PASS base+test=compile-red, +impl symbols complete" if ok else "FAIL")
sys.exit(0 if ok else 1)
