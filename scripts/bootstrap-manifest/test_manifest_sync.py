#!/usr/bin/env python3
"""relay-multi-2-manifest 红测: 一 manifest 同步 executor/skills/mcp.
change_kind=infra 必需类 集成/验收/回归. 场景 S1-S6 见 manifest_sync.py 头.
"""
import hashlib, json, sys, tempfile, unittest
from pathlib import Path
sys.path.insert(0, str(Path(__file__).parent))
import manifest_sync as ms

def art(name, kind, data, version="abc1234", platform=None, **kw):
    a = {"name": name, "kind": kind, "version": version,
         "sha256": hashlib.sha256(data).hexdigest(), "size": len(data),
         "url": f"blob://{hashlib.sha256(data).hexdigest()}"}
    if platform: a["platform"] = platform
    a.update(kw); return a

def manifest(*arts): return {"version": 1, "channel": "stable", "artifacts": list(arts)}

class T(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp()); self.root = self.d / "root"
        self.blobs = self.d / "blobs"; self.blobs.mkdir()
    def put(self, data):
        (self.blobs / hashlib.sha256(data).hexdigest()).write_bytes(data)
    def fetch(self, a):
        return (self.blobs / a["sha256"]).read_bytes()

    # S1 校验
    def test_latest_rejected(self):
        with self.assertRaises(ms.ManifestError):
            ms.validate(manifest(art("pi", "executor", b"x", version="latest")))
    def test_bad_sha_and_kind_rejected(self):
        with self.assertRaises(ms.ManifestError):
            ms.validate(manifest(art("pi", "executor", b"x", sha256="zz")))
        with self.assertRaises(ms.ManifestError):
            ms.validate(manifest(art("pi", "widget", b"x")))
    def test_secret_in_manifest_rejected(self):
        with self.assertRaises(ms.ManifestError):
            ms.validate(manifest(art("mcp", "mcp", b"{}", api_key="sk-123")))
        with self.assertRaises(ms.ManifestError):
            ms.validate(manifest(art("pi", "executor", b"x",
                                     url="https://user:pass@example.com/pi")))
    def test_mcp_plaintext_secret_rejected_cred_ref_ok(self):
        bad = manifest(art("mcp", "mcp", b'{"token":"abc"}',
                           config={"token": "abc"}))
        with self.assertRaises(ms.ManifestError): ms.validate(bad)
        ok = manifest(art("mcp", "mcp", b'{}', config={"token": "cred://mcp/token"}))
        ms.validate(ok)  # 不抛

    # S2 增量 plan
    def test_plan_only_missing(self):
        a, b = art("pi", "executor", b"aaa"), art("skills", "skills", b"bbb")
        self.put(b"aaa")  # 本地已有 a 的 blob
        ms.apply(manifest(a), self.root, self.fetch)  # 先装 a 入本地 store
        p = ms.plan(manifest(a, b), self.root)
        self.assertEqual([x["name"] for x in p["missing"]], ["skills"])
        self.assertEqual(p["present"], ["pi"])

    # S3 apply + 冒烟回执
    def test_apply_atomic_and_receipt(self):
        a, b = art("pi", "executor", b"aaa"), art("skills", "skills", b"bbb")
        self.put(b"aaa"); self.put(b"bbb")
        r = ms.apply(manifest(a, b), self.root, self.fetch)
        self.assertTrue(r["ok"]); self.assertEqual(r["fetched"], 2)
        self.assertEqual(r["manifest_hash"], ms.manifest_hash(manifest(a, b)))
        cur = ms.current(self.root)
        self.assertEqual(cur["manifest_hash"], r["manifest_hash"])
        self.assertEqual(sorted(cur["artifacts"]), ["pi", "skills"])
        # 二次 apply 全命中增量: fetched=0
        r2 = ms.apply(manifest(a, b), self.root, self.fetch)
        self.assertEqual(r2["fetched"], 0)

    # S4 篡改/中断不半装
    def test_tampered_blob_rejected_current_unchanged(self):
        a = art("pi", "executor", b"aaa"); self.put(b"aaa")
        ms.apply(manifest(a), self.root, self.fetch)
        before = ms.current(self.root)["manifest_hash"]
        b = art("skills", "skills", b"bbb")
        (self.blobs / b["sha256"]).write_bytes(b"EVIL")  # 篡改
        with self.assertRaises(ms.ManifestError):
            ms.apply(manifest(a, b), self.root, self.fetch)
        self.assertEqual(ms.current(self.root)["manifest_hash"], before)
    def test_fetch_failure_no_half_install(self):
        a = art("pi", "executor", b"aaa")  # blob 源缺失 -> fetch 抛
        with self.assertRaises(Exception):
            ms.apply(manifest(a), self.root, self.fetch)
        self.assertIsNone(ms.current(self.root))

    # S5 回滚
    def test_rollback_previous(self):
        a = art("pi", "executor", b"aaa"); self.put(b"aaa")
        b = art("pi", "executor", b"ccc", version="def5678"); self.put(b"ccc")
        ms.apply(manifest(a), self.root, self.fetch)
        ms.apply(manifest(b), self.root, self.fetch)
        r = ms.rollback(self.root)
        self.assertTrue(r["ok"])
        self.assertEqual(ms.current(self.root)["manifest_hash"],
                         ms.manifest_hash(manifest(a)))

    # S6 四端同哈希 + platform 过滤
    def test_hash_platform_independent_and_filter(self):
        win = art("pi", "executor", b"win", platform="win-x64")
        lin = art("pi", "executor", b"lin", platform="linux-x64")
        sk = art("skills", "skills", b"bbb")
        m = manifest(win, lin, sk)
        self.assertEqual(ms.manifest_hash(m), ms.manifest_hash(json.loads(json.dumps(m))))
        self.put(b"lin"); self.put(b"bbb")
        r = ms.apply(m, self.root, self.fetch, platform="linux-x64")
        self.assertEqual(sorted(ms.current(self.root)["artifacts"]), ["pi", "skills"])
        self.assertEqual(r["skipped_platform"], 1)

if __name__ == "__main__":
    unittest.main(verbosity=2)
