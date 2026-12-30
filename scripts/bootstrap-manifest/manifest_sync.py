#!/usr/bin/env python3
"""relay-multi-2-manifest: 一 manifest 同步 executor/skills/mcp.
S1 校验(pin禁latest/sha256/kind闭集/密钥不进manifest/mcp只许cred://)
S2 增量plan只列缺失 S3 apply校验后原子切current+回执
S4 篡改/fetch失败不半装 S5 回滚上一版 S6 hash平台无关+platform过滤.
布局 <root>/blobs/<sha256> 内容寻址, versions/<hash>.json, current.json 原子指针.
change_kind=infra 必需类 集成/验收/回归.
"""
import hashlib, json, os, re, shutil, sys, tempfile
from pathlib import Path
from urllib.parse import urlparse

KINDS = {"executor", "skills", "mcp"}
SECRET_KEYS = {"api_key", "apikey", "token", "secret", "password", "passwd",
               "private_key", "access_key", "auth", "credential", "credentials"}
SHA_RE = re.compile(r"^[0-9a-f]{64}$")

def _sha256(data):
    return hashlib.sha256(data).hexdigest()

class ManifestError(Exception):
    pass

def _scan_secrets(obj, path=""):
    if isinstance(obj, dict):
        for k, v in obj.items():
            if k.lower() in SECRET_KEYS and isinstance(v, str) and v \
                    and not v.startswith("cred://"):
                raise ManifestError(f"secret plaintext at {path}{k}: use cred://")
            _scan_secrets(v, path + k + ".")
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            _scan_secrets(v, f"{path}{i}.")

def validate(m):
    if not isinstance(m, dict) or m.get("version") != 1:
        raise ManifestError("manifest version must be 1")
    arts = m.get("artifacts")
    if not isinstance(arts, list) or not arts:
        raise ManifestError("artifacts must be non-empty list")
    seen = set()
    for a in arts:
        if not isinstance(a, dict):
            raise ManifestError("artifact must be object")
        for f in ("name", "kind", "version", "sha256", "size", "url"):
            if f not in a:
                raise ManifestError(f"artifact missing {f}: {a.get('name')}")
        if a["kind"] not in KINDS:
            raise ManifestError(f"kind not in {sorted(KINDS)}: {a['kind']}")
        if not a["version"] or str(a["version"]).lower() == "latest":
            raise ManifestError(f"version must pin, not latest: {a['name']}")
        if not SHA_RE.match(str(a["sha256"])):
            raise ManifestError(f"sha256 malformed: {a['name']}")
        if not isinstance(a["size"], int) or a["size"] < 0:
            raise ManifestError(f"size malformed: {a['name']}")
        u = urlparse(str(a["url"]))
        if u.username or u.password:
            raise ManifestError(f"url carries credentials: {a['name']}")
        key = (a["name"], a.get("platform"))
        if key in seen:
            raise ManifestError(f"duplicate artifact: {key}")
        seen.add(key)
    _scan_secrets(m)
    return m

def manifest_hash(m):
    validate(m)
    canon = json.dumps(m, sort_keys=True, separators=(",", ":"),
                       ensure_ascii=False).encode()
    return _sha256(canon)

def _selected(m, platform):
    sel = [a for a in m["artifacts"]
           if not platform or not a.get("platform") or a["platform"] == platform]
    return sel, len(m["artifacts"]) - len(sel)

def plan(m, root, platform=None):
    validate(m)
    sel, skipped = _selected(m, platform)
    missing, present = [], []
    for a in sel:
        p = Path(root) / "blobs" / a["sha256"]
        if p.exists() and p.stat().st_size == a["size"] and \
                _sha256(p.read_bytes()) == a["sha256"]:
            present.append(a["name"])
        else:
            missing.append(a)
    return {"missing": missing, "present": present,
            "skipped_platform": skipped, "manifest_hash": manifest_hash(m)}

def _atomic_write_json(path, obj):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=str(path.parent), suffix=".tmp")
    try:
        with os.fdopen(fd, "w") as f:
            json.dump(obj, f, sort_keys=True, ensure_ascii=False)
            f.flush(); os.fsync(f.fileno())
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)

def current(root):
    p = Path(root) / "current.json"
    return json.loads(p.read_text()) if p.exists() else None

def apply(m, root, fetch, platform=None):
    """fetch(artifact)->bytes; 全校验过才切指针, 失败 current 不变."""
    validate(m)
    root = Path(root)
    p = plan(m, root, platform)
    staging = root / "staging"
    shutil.rmtree(staging, ignore_errors=True)  # 中断残留不半装
    staging.mkdir(parents=True)
    fetched = 0
    try:
        for a in p["missing"]:
            data = fetch(a)
            if len(data) != a["size"] or \
                    _sha256(data) != a["sha256"]:
                raise ManifestError(f"blob tampered/size mismatch: {a['name']}")
            (staging / a["sha256"]).write_bytes(data)
            fetched += 1
        (root / "blobs").mkdir(parents=True, exist_ok=True)
        for f in staging.iterdir():
            os.replace(f, root / "blobs" / f.name)
    finally:
        shutil.rmtree(staging, ignore_errors=True)
    sel, skipped = _selected(m, platform)
    prev = current(root)
    receipt = {"ok": True, "manifest_hash": p["manifest_hash"],
               "channel": m.get("channel"), "platform": platform,
               "artifacts": {a["name"]: {"kind": a["kind"],
                                          "version": a["version"],
                                          "sha256": a["sha256"]} for a in sel},
               "fetched": fetched, "present": p["present"],
               "skipped_platform": skipped,
               "previous": prev["manifest_hash"] if prev else None}
    _atomic_write_json(root / "versions" / f"{p['manifest_hash']}.json", receipt)
    _atomic_write_json(root / "current.json", receipt)
    return receipt

def rollback(root):
    cur = current(root)
    if not cur or not cur.get("previous"):
        raise ManifestError("no previous version to roll back")
    prev_file = Path(root) / "versions" / f"{cur['previous']}.json"
    if not prev_file.exists():
        raise ManifestError("previous version receipt missing")
    prev = json.loads(prev_file.read_text())
    prev["previous"] = cur["manifest_hash"]
    _atomic_write_json(Path(root) / "current.json", prev)
    return {"ok": True, "manifest_hash": prev["manifest_hash"],
            "rolled_back_from": cur["manifest_hash"]}

def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("cmd", choices=["validate", "plan", "apply", "rollback", "smoke"])
    ap.add_argument("--manifest"); ap.add_argument("--root", required=True)
    ap.add_argument("--blob-dir"); ap.add_argument("--platform")
    a = ap.parse_args(argv)
    try:
        if a.cmd == "rollback":
            print(json.dumps(rollback(a.root), ensure_ascii=False)); return 0
        if a.cmd == "smoke":
            cur = current(a.root)
            print(json.dumps({"ok": cur is not None, "current": cur},
                             ensure_ascii=False))
            return 0 if cur else 1
        m = json.loads(Path(a.manifest).read_text())
        if a.cmd == "validate":
            print(json.dumps({"ok": True, "manifest_hash": manifest_hash(m)}))
        elif a.cmd == "plan":
            p = plan(m, a.root, a.platform)
            print(json.dumps({"ok": True, "manifest_hash": p["manifest_hash"],
                              "missing": [x["name"] for x in p["missing"]],
                              "present": p["present"],
                              "skipped_platform": p["skipped_platform"]},
                             ensure_ascii=False))
        else:
            if not a.blob_dir:
                raise ManifestError("apply needs --blob-dir")
            fetch = lambda art: (Path(a.blob_dir) / art["sha256"]).read_bytes()
            print(json.dumps(apply(m, a.root, fetch, a.platform),
                             ensure_ascii=False))
        return 0
    except (ManifestError, OSError, ValueError) as e:
        print(json.dumps({"ok": False, "error": str(e)}, ensure_ascii=False))
        return 1

if __name__ == "__main__":
    sys.exit(main())
