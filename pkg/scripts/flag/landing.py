"""seed owner 具名校验 + CAS 落位计划（本地纯函数，禁 SSH/force/伪造 owner）。"""
import argparse, copy, hashlib, json, os, re, sys
PLACEHOLDERS={"main-session","keeper","tbd","unknown","owner",""}
OWNER_RE=re.compile(r"^(session|person):[A-Za-z0-9][A-Za-z0-9._-]{1,}$")
DEADLINE_RE=re.compile(r"^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2})?([+-]\d{2}:?\d{2}|Z)?)?$")
def _bad(owner):
    return (not owner) or owner.strip().lower() in PLACEHOLDERS or owner.endswith("-session") and ":" not in owner or not OWNER_RE.match(owner.strip())
def validate_owners(seed, assignments):
    missing=[]
    for row in seed:
        a=(assignments or {}).get(row["name"]) or {}
        reasons=[]
        if _bad(str(a.get("owner") or "")): reasons.append("owner_not_named")
        if not DEADLINE_RE.match(str(a.get("deadline") or "")): reasons.append("deadline_missing_or_bad")
        if reasons: missing.append({"name":row["name"],"reasons":reasons})
    return {"status":"READY" if not missing else "BLOCKED","missing":missing,"placeholder_owners":len(missing)}
def apply_owners(seed, assignments):
    v=validate_owners(seed,assignments)
    if v["status"]!="READY": raise ValueError(json.dumps(v,ensure_ascii=False))
    out=copy.deepcopy(seed)
    for row in out: row["owner"]=assignments[row["name"]]["owner"]
    return out
def build_cas_plan(packages, assignments, seed, traffic_used_gb, traffic_cap_gb, pull_estimate_gb, has_git_cred):
    blocked=[]
    v=validate_owners(seed,assignments)
    if v["status"]!="READY": blocked.append({"gate":"seed_owners","missing":v["missing"]})
    if not has_git_cred: blocked.append({"gate":"git_cred","reason":"no credentialed session; land_beta cannot fetch/push"})
    remaining=round(traffic_cap_gb-traffic_used_gb,3)
    if pull_estimate_gb>remaining: blocked.append({"gate":"traffic","remaining_gb":remaining,"pull_estimate_gb":pull_estimate_gb})
    for pkg in packages:
        for f in pkg.get("files",[]):
            if not os.path.exists(f["path"]): blocked.append({"gate":"file_missing","row":pkg["row"],"path":f["path"]}); continue
            if f.get("sha256"):
                h=hashlib.sha256(open(f["path"],"rb").read()).hexdigest()
                if h!=f["sha256"]: blocked.append({"gate":"sha_mismatch","row":pkg["row"],"path":f["path"]})
    steps=[]
    if not blocked:
        steps=[f"budget traffic {traffic_used_gb}/{traffic_cap_gb}G remaining {remaining}G pull_estimate {pull_estimate_gb}G: calculate-before-pull",
               "apply patched seed (placeholder_owners=0) into candidate tree, per-file patch only",
               "land_beta.py FF CAS push beta with verify=test_gate4+test_registry+package tests; conflict exit3 back to author, never force",
               "GitHub Actions build GHCR, deploy digest pin to 8.221.108.244, enable claim +30min, canary L2+L3"]
    return {"status":"READY" if not blocked else "BLOCKED","blocked":blocked,"steps":steps,"rows":[p["row"] for p in packages],"traffic_remaining_gb":remaining}
def main():
    ap=argparse.ArgumentParser(); ap.add_argument("--seed",required=True); ap.add_argument("--assignments"); ap.add_argument("--patched-out")
    a=ap.parse_args(); seed=json.load(open(a.seed)); assignments=json.load(open(a.assignments)) if a.assignments else {}
    v=validate_owners(seed,assignments); print(json.dumps(v,ensure_ascii=False))
    if v["status"]!="READY": return 2
    if a.patched_out: json.dump(apply_owners(seed,assignments),open(a.patched_out,"w"),ensure_ascii=False,indent=1)
    return 0
if __name__=="__main__": sys.exit(main())
