"""bridge-tdd-5: 队列五套+ledger三套 -> task-table 单真相合并候选。
场景表(Given/When/Then):
- truth优先: task-table字段非空不被后源覆盖, 缺字段由后源补
- 状态冲突: 同id状态异 -> conflict记录, 保留truth
- done不复活: truth=done, 后源ready -> conflict且保持done
- 无id行拒绝: rejected计数, 不入表
- 未知状态: conflict, 保留truth状态
- 对账平衡: input = unique + duplicates + rejected
- 确定性: 输出按id排序, 同输入同输出
- 统计: stats按状态计数, UNKNOWN不填0冒充(缺状态计unknown)
"""
import unittest
from task_table_merge import merge_sources

class Merge(unittest.TestCase):
    def test_truth_wins_fill_missing(self):
        r = merge_sources([("task-table", [{"id":"a","state":"ready","owner":"o1"}]),
                           ("push-queue", [{"id":"a","state":"ready","owner":"o2","handle":"h1"}])])
        row = r["rows"][0]
        self.assertEqual(row["owner"], "o1"); self.assertEqual(row["handle"], "h1")
    def test_state_conflict_keeps_truth(self):
        r = merge_sources([("task-table", [{"id":"a","state":"blocked"}]),
                           ("ledger", [{"id":"a","state":"ready"}])])
        self.assertEqual(r["rows"][0]["state"], "blocked")
        self.assertTrue(any(c["id"]=="a" and c["field"]=="state" for c in r["conflicts"]))
    def test_done_not_resurrected(self):
        r = merge_sources([("task-table", [{"id":"a","state":"done"}]),
                           ("queue", [{"id":"a","state":"ready"}])])
        self.assertEqual(r["rows"][0]["state"], "done"); self.assertTrue(r["conflicts"])
    def test_missing_id_rejected(self):
        r = merge_sources([("task-table", [{"state":"ready"},{"id":"b","state":"ready"}])])
        self.assertEqual([x["id"] for x in r["rows"]], ["b"]); self.assertEqual(r["stats"]["rejected"], 1)
    def test_unknown_state_conflict(self):
        r = merge_sources([("task-table", [{"id":"a","state":"ready"}]),
                           ("ledger", [{"id":"a","state":"running"}])])
        self.assertEqual(r["rows"][0]["state"], "ready")
        self.assertTrue(any(c.get("reason")=="unknown_state" for c in r["conflicts"]))
    def test_reconciliation_balances(self):
        src = [("task-table", [{"id":"a","state":"ready"},{"id":"b","state":"绿"}]),
               ("q1", [{"id":"a","state":"ready"},{"state":"ready"}]),
               ("l1", [{"id":"c","state":"blocked"},{"id":"b","state":"绿"}])]
        r = merge_sources(src); s = r["stats"]
        self.assertEqual(s["input"], s["unique"] + s["duplicates"] + s["rejected"])
        self.assertEqual((s["input"], s["unique"]), (6, 3))
    def test_deterministic_sorted(self):
        src = [("t", [{"id":"z","state":"ready"},{"id":"a","state":"蓝"}])]
        self.assertEqual(merge_sources(src), merge_sources(src))
        self.assertEqual([x["id"] for x in merge_sources(src)["rows"]], ["a","z"])
    def test_stats_counts(self):
        r = merge_sources([("t", [{"id":"a","state":"ready"},{"id":"b"},{"id":"c","state":"done"}])])
        self.assertEqual(r["stats"]["by_state"].get("ready"), 1)
        self.assertEqual(r["stats"]["by_state"].get("unknown"), 1)
    def test_new_row_from_later_source_kept_with_provenance(self):
        r = merge_sources([("task-table", []), ("ledger", [{"id":"x","state":"红","owner":"o"}])])
        self.assertEqual(r["rows"][0]["_source"], "ledger")
    def test_empty_sources(self):
        r = merge_sources([])
        self.assertEqual(r["rows"], []); self.assertEqual(r["stats"]["input"], 0)

if __name__ == "__main__":
    unittest.main()
