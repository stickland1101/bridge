"""seed owner 具名校验 + CAS 落位计划（本地纯函数，禁 SSH/force/伪造 owner）。"""
import argparse, copy, hashlib, json, re, sys
from pathlib import Path

# owner 格式单正则即唯一判据：占位名与无冒号的 *-session 都不匹配
# session:/person: 前缀，无需再维护占位表与额外分支。
OWNER_RE = re.compile(r"^(session|person):[A-Za-z0-9][A-Za-z0-9._-]{1,}$")
DEADLINE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2})?([+-]\d{2}:?\d{2}|Z)?)?$")

_CHECKS = (
    ("owner_not_named", lambda a: not OWNER_RE.match(str(a.get("owner") or "").strip())),
    ("deadline_missing_or_bad", lambda a: not DEADLINE_RE.match(str(a.get("deadline") or ""))),
)

_READY_TAIL = (
    "apply patched seed (placeholder_owners=0) into candidate tree, per-file patch only",
    "land_beta.py FF CAS push beta with verify=test_gate4+test_registry+package tests; conflict exit3 back to author, never force",
    "GitHub Actions build GHCR, deploy digest pin to 8.221.108.244, enable claim +30min, canary L2+L3",
)


def validate_owners(seed, assignments):
    assignments = assignments or {}
    missing = []
    for row in seed:
        a = assignments.get(row["name"]) or {}
        reasons = [name for name, bad in _CHECKS if bad(a)]
        if reasons:
            missing.append({"name": row["name"], "reasons": reasons})
    return {"status": "READY" if not missing else "BLOCKED",
            "missing": missing, "placeholder_owners": len(missing)}


def apply_owners(seed, assignments):
    v = validate_owners(seed, assignments)
    if v["status"] != "READY":
        raise ValueError(json.dumps(v, ensure_ascii=False))
    out = copy.deepcopy(seed)
    for row in out:
        row["owner"] = assignments[row["name"]]["owner"]
    return out


def _file_blocked(pkg):
    for f in pkg.get("files", []):
        path = Path(f["path"])
        if not path.exists():
            yield {"gate": "file_missing", "row": pkg["row"], "path": f["path"]}
        elif f.get("sha256") and hashlib.sha256(path.read_bytes()).hexdigest() != f["sha256"]:
            yield {"gate": "sha_mismatch", "row": pkg["row"], "path": f["path"]}


def build_cas_plan(packages, assignments, seed, traffic_used_gb, traffic_cap_gb,
                   pull_estimate_gb, has_git_cred):
    remaining = round(traffic_cap_gb - traffic_used_gb, 3)
    v = validate_owners(seed, assignments)
    blocked = []
    if v["status"] != "READY":
        blocked.append({"gate": "seed_owners", "missing": v["missing"]})
    if not has_git_cred:
        blocked.append({"gate": "git_cred",
                        "reason": "no credentialed session; land_beta cannot fetch/push"})
    if pull_estimate_gb > remaining:
        blocked.append({"gate": "traffic", "remaining_gb": remaining,
                        "pull_estimate_gb": pull_estimate_gb})
    blocked += [b for pkg in packages for b in _file_blocked(pkg)]
    steps = [] if blocked else [
        f"budget traffic {traffic_used_gb}/{traffic_cap_gb}G remaining {remaining}G "
        f"pull_estimate {pull_estimate_gb}G: calculate-before-pull",
        *_READY_TAIL,
    ]
    return {"status": "READY" if not blocked else "BLOCKED", "blocked": blocked,
            "steps": steps, "rows": [p["row"] for p in packages],
            "traffic_remaining_gb": remaining}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--seed", required=True)
    ap.add_argument("--assignments")
    ap.add_argument("--patched-out")
    a = ap.parse_args()
    seed = json.loads(Path(a.seed).read_text())
    assignments = json.loads(Path(a.assignments).read_text()) if a.assignments else {}
    v = validate_owners(seed, assignments)
    print(json.dumps(v, ensure_ascii=False))
    if v["status"] != "READY":
        return 2
    if a.patched_out:
        Path(a.patched_out).write_text(
            json.dumps(apply_owners(seed, assignments), ensure_ascii=False, indent=1))
    return 0


if __name__ == "__main__":
    sys.exit(main())
