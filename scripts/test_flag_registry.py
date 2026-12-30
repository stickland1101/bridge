#!/usr/bin/env python3
"""trunk-gate-4 flag 注册表场景表 (Then 冻结, then_hash 锚定本表)
S1 Given 空注册表 When register(name,default,owner,expiry) Then get 返回四字段原样
S2 Given 已注册同名 flag When 再次 register 同名 Then 抛 DuplicateFlagError 且原值不变
S3 Given 过期/未过期/恰到期三 flag When cleanup_list(now) Then 只列 expiry<now 者, 按 expiry,name 排序, 含 owner/action=remove
S4 Given expiry 缺失的 flag When cleanup_list/summary Then 不入过期清单, 入 unknown 清单, summary.expired_count=UNKNOWN(不填0)
S5 Given 未注册名 When get/value Then 返回 UNKNOWN, 不是 0/False/None
S6 Given default=0 与 default=False 的 flag When value Then 分别原样 0/False, 与 UNKNOWN 可区分
S7 Given owner/default/expiry 缺失 When register Then 对应字段=UNKNOWN; name 空/空白 Then ValueError
S8 Given expiry 非法字符串 When register Then ValueError 且不入表
S9 Given JSON 文件含 flag 数组 When CLI main --now Then 输出 JSON 含 cleanup/unknown/summary, rc=0
S10 Given 同一注册表 When summary(now) 全已知 Then expired_count 为真实整数, total/active 正确
"""
import hashlib, io, json, os, sys, tempfile, unittest
from contextlib import redirect_stdout
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from flag_registry import UNKNOWN, DuplicateFlagError, FlagRegistry, main

THEN = [
 "S1 register四字段原样", "S2 重复注册拒绝且原值不变",
 "S3 cleanup只列expiry<now排序含owner/action",
 "S4 unknown-expiry不入过期清单且expired_count=UNKNOWN不填0",
 "S5 未注册get/value=UNKNOWN非0/False/None",
 "S6 default0/False原样与UNKNOWN可区分",
 "S7 缺失字段=UNKNOWN name空ValueError",
 "S8 expiry非法ValueError不入表",
 "S9 CLI JSON输出cleanup/unknown/summary rc0",
 "S10 summary全已知expired_count真实整数",
]
THEN_HASH = hashlib.sha256("\n".join(THEN).encode()).hexdigest()

class TestFlagRegistry(unittest.TestCase):
    def test_s1_register_fields(self):
        r = FlagRegistry(); f = r.register("new_ui", True, "alice", "2027-01-01")
        self.assertEqual((f.name, f.default, f.owner, f.expiry),
                         ("new_ui", True, "alice", "2027-01-01"))
        self.assertEqual(r.get("new_ui"), f)
    def test_s2_duplicate_rejected(self):
        r = FlagRegistry(); r.register("a", 1, "alice", "2027-01-01")
        with self.assertRaises(DuplicateFlagError):
            r.register("a", 2, "bob", "2028-01-01")
        self.assertEqual(r.value("a"), 1); self.assertEqual(r.get("a").owner, "alice")
    def test_s3_cleanup_list(self):
        r = FlagRegistry()
        r.register("old_b", False, "bob", "2026-01-02")
        r.register("old_a", False, "alice", "2026-01-01")
        r.register("live", True, "alice", "2027-01-01")
        r.register("due_today", True, "alice", "2026-06-01")
        got = r.cleanup_list("2026-06-01")
        self.assertEqual([x["name"] for x in got], ["old_a", "old_b"])
        self.assertEqual(got[0]["owner"], "alice")
        self.assertEqual(got[0]["action"], "remove")
        self.assertEqual(got[0]["expiry"], "2026-01-01")
    def test_s4_unknown_expiry_not_zero(self):
        r = FlagRegistry(); r.register("mystery", True, "alice", None)
        r.register("old", False, "bob", "2020-01-01")
        self.assertEqual([x["name"] for x in r.cleanup_list("2026-06-01")], ["old"])
        s = r.summary("2026-06-01")
        self.assertEqual(s["unknown_expiry"], ["mystery"])
        self.assertEqual(s["expired_count"], UNKNOWN)
        self.assertNotEqual(s["expired_count"], 0)
    def test_s5_unknown_name(self):
        r = FlagRegistry()
        self.assertEqual(r.get("nope"), UNKNOWN)
        self.assertEqual(r.value("nope"), UNKNOWN)
        self.assertIsNot(r.value("nope"), False); self.assertIsNotNone(r.value("nope"))
    def test_s6_falsy_defaults_preserved(self):
        r = FlagRegistry(); r.register("zero", 0, "a", "2027-01-01")
        r.register("off", False, "a", "2027-01-01")
        self.assertEqual(r.value("zero"), 0); self.assertIs(r.value("off"), False)
        self.assertNotEqual(r.value("zero"), UNKNOWN)
    def test_s7_missing_fields_and_empty_name(self):
        r = FlagRegistry(); f = r.register("bare")
        self.assertEqual((f.default, f.owner, f.expiry), (UNKNOWN, UNKNOWN, UNKNOWN))
        for bad in ("", "  ", None):
            with self.assertRaises(ValueError): r.register(bad, 1, "a", "2027-01-01")
    def test_s8_bad_expiry(self):
        r = FlagRegistry()
        with self.assertRaises(ValueError): r.register("x", 1, "a", "not-a-date")
        self.assertEqual(r.get("x"), UNKNOWN); self.assertEqual(len(r), 0)
    def test_s9_cli(self):
        data = [{"name": "old", "default": False, "owner": "bob", "expiry": "2020-01-01"},
                {"name": "mystery", "default": True, "owner": "alice"}]
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as fh:
            json.dump(data, fh); path = fh.name
        out = io.StringIO()
        try:
            with redirect_stdout(out):
                rc = main([path, "--now", "2026-06-01"])
        finally: os.unlink(path)
        self.assertEqual(rc, 0); doc = json.loads(out.getvalue())
        self.assertEqual([x["name"] for x in doc["cleanup"]], ["old"])
        self.assertEqual(doc["summary"]["unknown_expiry"], ["mystery"])
        self.assertEqual(doc["summary"]["expired_count"], UNKNOWN)
    def test_s10_summary_known(self):
        r = FlagRegistry(); r.register("old", 0, "a", "2020-01-01")
        r.register("live", 1, "a", "2027-01-01")
        s = r.summary("2026-06-01")
        self.assertEqual((s["total"], s["expired_count"], s["active_count"]), (2, 1, 1))
        self.assertEqual(s["unknown_expiry"], [])

if __name__ == "__main__":
    print(f"then_hash={THEN_HASH}")
    unittest.main(verbosity=2)
