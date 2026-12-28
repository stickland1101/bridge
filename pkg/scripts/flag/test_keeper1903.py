import json, subprocess, sys, tempfile, os
sys.path.insert(0, os.path.dirname(__file__))
from landing import validate_owners, apply_owners, build_cas_plan
seed=[{"name":n,"owner":"main-session","state":"shadow"} for n in ["a","b"]]
r=validate_owners(seed,{}); assert r["status"]=="BLOCKED" and len(r["missing"])==2, r
bad={"a":{"owner":"keeper-session","deadline":"2026-12-29"},"b":{"owner":"session:x1"}}
r=validate_owners(seed,bad); assert r["status"]=="BLOCKED" and len(r["missing"])==2, r
good={"a":{"owner":"session:abc123","deadline":"2026-12-29T12:00:00+08:00"},"b":{"owner":"person:Kobayashi","deadline":"2026-12-29"}}
p=apply_owners(seed,good); assert [x["owner"] for x in p]==["session:abc123","person:Kobayashi"] and p[0]["state"]=="shadow"
assert seed[0]["owner"]=="main-session"
pkgs=[{"row":"trunk-gate-4","files":[]},{"row":"plan-5e89ab08","files":[]},{"row":"plan-6a5cd1cf","files":[]}]
plan=build_cas_plan(pkgs,good,seed,traffic_used_gb=2.580,traffic_cap_gb=10,pull_estimate_gb=0.8,has_git_cred=True)
assert plan["status"]=="READY" and any("land_beta" in s for s in plan["steps"]) and not any("--force" in s for s in plan["steps"]), plan
plan=build_cas_plan(pkgs,{},seed,traffic_used_gb=2.580,traffic_cap_gb=10,pull_estimate_gb=99,has_git_cred=False)
assert plan["status"]=="BLOCKED" and len(plan["blocked"])>=3, plan
print("PASS keeper1903 6/6")
