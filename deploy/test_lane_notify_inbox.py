#!/usr/bin/python3
"""Tests for lane_notify (aggregator) + the lane inbox reader.

Run:  python3 deploy/test_lane_notify_inbox.py
  or: python3 -m unittest discover -s deploy -p 'test_lane_notify_inbox.py'

The three scenarios from the lane task book are covered end-to-end:
  1. a fake lane writes 3 events; dispatch + dedupe (same seq resend);
  2. delete one seq; gap warning;
  3. tamper tasks.jsonl; `done` is judged blocked, not done.
"""
import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

# Isolate HOME (STATE/log) before importing the aggregator under test.
_FAKE_HOME = tempfile.mkdtemp(prefix="lane-notify-test-home-")
os.environ["HOME"] = _FAKE_HOME
os.environ.pop("CODEG_LANE_ID", None)
os.environ.pop("CODEG_SESSION_ID", None)
os.environ.pop("BRIDGE_TRACE_ID", None)

_HERE = Path(__file__).resolve().parent


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, _HERE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


ws = _load("codeg_mcp_workspace", "codeg-mcp-workspace.py")
inbox = _load("lane_inbox", "lane_inbox.py")

LANE = "lane-notify-inbox-20261212"
EXT = "01a266af-0000-4000-8000-000000000001"
TRACE = "trace-20261212-01"


class LaneNotifyTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="lane-notify-")
        self.addCleanup(self._tmp.cleanup)
        self.root = os.path.join(self._tmp.name, "lane-inbox")
        self.tasks = os.path.join(self._tmp.name, "tasks.jsonl")
        self._prev_root = ws.LANE_INBOX_ROOT
        self._prev_rate = ws.LANE_RATE_PER_MIN
        ws.LANE_INBOX_ROOT = self.root
        # 旧用例聚焦格式/去重/限流，不建真 remote；done 远端硬门在
        # LaneNotifyRemoteGateTest 与 backfill 用例里单独覆盖。
        self._prev_gate = os.environ.get("LANE_NOTIFY_DONE_GATE")
        self._prev_gitdir = os.environ.get("LANE_NOTIFY_GIT_DIR")
        os.environ["LANE_NOTIFY_DONE_GATE"] = "shadow"
        os.environ["LANE_NOTIFY_GIT_DIR"] = ""
        self.addCleanup(self._restore)

    def _restore(self):
        ws.LANE_INBOX_ROOT = self._prev_root
        ws.LANE_RATE_PER_MIN = self._prev_rate
        for key, prev in (("LANE_NOTIFY_DONE_GATE", self._prev_gate),
                          ("LANE_NOTIFY_GIT_DIR", self._prev_gitdir)):
            if prev is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = prev

    def notify(self, kind, seq=None, external_id=EXT, summary="ok",
               branch="fix/lane-notify-inbox-20261212", commit="abc1234"):
        args = {
            "lane_id": LANE,
            "kind": kind,
            "external_id": external_id,
            "trace": TRACE,
            "summary": summary,
            "marker": "LANE-NOTIFY-INBOX-%s" % kind.upper(),
            "branch": branch,
            "commit": commit,
        }
        if seq is not None:
            args["seq"] = seq
        res = ws.handle_workspace_tool("lane_notify", args)
        self.assertFalse(res.get("isError"), res)
        return json.loads(res["content"][0]["text"])

    def write_tasks(self, row):
        Path(self.tasks).write_text(json.dumps(row) + "\n")

    def events(self):
        lane_dir = os.path.join(self.root, LANE)
        return sorted(n for n in os.listdir(lane_dir)
                      if n.endswith(".json") and not n.startswith("."))

    # 1) three events: dispatch + dedupe -----------------------------------
    def test_three_events_dispatch_and_dedupe(self):
        self.notify("start", summary="started")
        self.notify("milestone", summary="half way")
        self.notify("done", summary="finished")

        self.assertEqual(len(self.events()), 3)
        names = self.events()
        self.assertTrue(names[0].startswith("1-start-"), names)
        self.assertTrue(names[1].startswith("2-milestone-"), names)
        self.assertTrue(names[2].startswith("3-done-"), names)

        report = inbox.scan(self.root, tasks_path=self.tasks)
        self.assertEqual(report["lanes"][LANE]["count"], 3)
        self.assertEqual([u["seq"] for u in report["unseen"]], [1, 2, 3])
        self.assertEqual([u["decision"] for u in report["unseen"]],
                         ["board", "board", "done"])
        self.assertEqual(report["warnings"], [])

        # Same (lane, external_id, seq) resend: no new file, payload updated.
        again = self.notify("milestone", seq=2, summary="half way (retry)")
        self.assertTrue(again["dedup"], again)
        self.assertEqual(len(self.events()), 3, self.events())
        doc = json.loads((Path(self.root) / LANE / self.events()[1]).read_text())
        self.assertEqual(doc["summary"], "half way (retry)")

        # Cursor: first scan with --commit returns 3, second returns 0.
        first = inbox.scan(self.root, tasks_path=self.tasks, commit=True)
        self.assertEqual(len(first["unseen"]), 3)
        second = inbox.scan(self.root, tasks_path=self.tasks, commit=True)
        self.assertEqual(second["unseen"], [])
        self.assertTrue((Path(self.root) / LANE / inbox.SEEN_FILE).exists())

        # A resend after commit stays deduped and is still not reprocessed.
        self.notify("done", seq=3, summary="finished (retry)")
        third = inbox.scan(self.root, tasks_path=self.tasks, commit=True)
        self.assertEqual(third["unseen"], [])

    # 2) missing seq -> gap warning ----------------------------------------
    def test_missing_seq_warns(self):
        for kind in ("start", "milestone", "done"):
            self.notify(kind)
        os.unlink(os.path.join(self.root, LANE, self.events()[1]))
        report = inbox.scan(self.root, tasks_path=self.tasks)
        gaps = [w for w in report["warnings"] if w["type"] == "seq-gap"]
        self.assertEqual(len(gaps), 1, report["warnings"])
        self.assertEqual(gaps[0]["missing"], [2])
        self.assertEqual(report["lanes"][LANE]["count"], 2)

    # 3) tampered tasks.jsonl -> done downgraded to blocked -----------------
    def test_tampered_tasks_blocks_done(self):
        self.notify("done", summary="I am done")
        self.write_tasks({"phase": "end", "trace": TRACE, "exit_code": 0,
                          "error_code": "transport_abnormal_close"})
        report = inbox.scan(self.root, tasks_path=self.tasks)
        item = report["unseen"][0]
        self.assertEqual(item["decision"], "blocked", item)
        self.assertIn("error_code=transport_abnormal_close", item["reason"])

        # A clean tasks.jsonl row keeps the done claim (still verify facts).
        self.write_tasks({"phase": "end", "trace": TRACE, "exit_code": 0})
        self.assertEqual(
            inbox.scan(self.root, tasks_path=self.tasks)["unseen"][0]["decision"],
            "done")

        # A done without branch/commit never lands via the writer...
        res = ws.handle_workspace_tool("lane_notify", {
            "lane_id": LANE, "kind": "done", "external_id": EXT,
            "seq": 2, "branch": "", "commit": "", "marker": "M"})
        self.assertTrue(res.get("isError"), res)
        self.assertEqual(len(self.events()), 1)
        # ...and a legacy/manual file like that is unknown to the reader.
        (Path(self.root) / LANE / "2-done-20260101T000000Z.json").write_text(
            json.dumps({"lane_id": LANE, "external_id": EXT, "seq": 2,
                        "kind": "done", "branch": "", "commit": "",
                        "marker": "M", "summary": "legacy"}))
        item = [u for u in inbox.scan(self.root, tasks_path=self.tasks)["unseen"]
                if u["seq"] == 2][0]
        self.assertEqual(item["decision"], "unknown", item)
        self.assertIn("branch", item["reason"], item)
        self.assertIn("commit", item["reason"], item)

    # path/kind/rate hardening --------------------------------------------
    def test_rejects_bad_lane_id_and_kind(self):
        bad_id = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": "../evil", "kind": "start"})
        self.assertTrue(bad_id.get("isError"))
        bad_kind = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": LANE, "kind": "deploy"})
        self.assertTrue(bad_kind.get("isError"))
        missing = ws.handle_workspace_tool("lane_notify", {"kind": "start"})
        self.assertTrue(missing.get("isError"))
        self.assertFalse(os.path.exists(os.path.join(
            os.path.dirname(self.root), "evil")))

    def test_rate_limit(self):
        ws.LANE_RATE_PER_MIN = 2
        self.notify("start")
        self.notify("milestone")
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": LANE, "kind": "done",
                            "external_id": EXT, "marker": "DONE-MARKER",
                            "branch": "fix/lane-notify-inbox-20261212",
                            "commit": "abc1234"})
        self.assertTrue(res.get("isError"), res)
        self.assertIn("rate limited", res["content"][0]["text"])

    def test_seq_collision_other_external_id_gets_new_seq(self):
        self.notify("start", seq=1, external_id="ext-a")
        out = self.notify("start", seq=1, external_id="ext-b")
        self.assertFalse(out["dedup"], out)
        self.assertEqual(out["seq"], 2)
        self.assertEqual(len(self.events()), 2)
        report = inbox.scan(self.root, tasks_path=self.tasks)
        self.assertEqual([u["seq"] for u in report["unseen"]], [1, 2])

    def test_duplicate_seq_file_is_warned_not_double_processed(self):
        self.notify("milestone", seq=1)
        lane_dir = Path(self.root) / LANE
        # A fake/manual writer produced a second file with the same seq.
        (lane_dir / "1-milestone-20260101T000000Z.json").write_text(
            json.dumps({"lane_id": LANE, "external_id": "other", "seq": 1,
                        "kind": "milestone", "summary": "dup"}))
        report = inbox.scan(self.root, tasks_path=self.tasks)
        self.assertEqual(len(report["unseen"]), 1)
        dups = [w for w in report["warnings"] if w["type"] == "duplicate-seq"]
        self.assertEqual(len(dups), 1, report["warnings"])

    # done 门：缺字段拒写 / 合法落盘 / 同 lane 同 commit 去重 --------------
    FULL_SHA = "0123456789abcdef0123456789abcdef01234567"

    def done_call(self, **kw):
        args = {"lane_id": LANE, "kind": "done", "external_id": EXT,
                "trace": TRACE, "summary": "finished",
                "marker": "LANE-NOTIFY-DONE-GATE-DONE",
                "branch": "fix/lane-notify-done-gate-20261216",
                "commit": self.FULL_SHA}
        args.update(kw)
        return ws.handle_workspace_tool("lane_notify", args)

    def test_done_missing_fields_rejected_no_write(self):
        cases = [
            ({"branch": ""}, "branch"),
            ({"branch": "   "}, "branch"),
            ({"marker": ""}, "marker"),
            ({"marker": "  "}, "marker"),
            ({"commit": ""}, "commit"),
            ({"commit": "abc12"}, "commit"),          # 太短 (<7)
            ({"commit": "not-a-sha"}, "commit"),       # 非 hex
            ({"commit": "g" * 40}, "commit"),          # 40 位但非 hex
            ({"commit": "a" * 41}, "commit"),          # 太长 (>40)
            ({"branch": "", "marker": "", "commit": ""}, "branch"),
        ]
        for override, field in cases:
            res = self.done_call(**override)
            self.assertTrue(res.get("isError"), (override, res))
            text = res["content"][0]["text"]
            self.assertIn("done requires branch+commit+marker", text, text)
            self.assertIn(field, text, text)
            self.assertIn("nothing written", text, text)
        # 拒写一字未落：连事件文件都没有。
        lane_dir = os.path.join(self.root, LANE)
        leftovers = []
        if os.path.isdir(lane_dir):
            leftovers = self.events()
        self.assertEqual(leftovers, [], leftovers)
        # 非 done 不受此门影响（start 无 branch/commit/marker 仍可落）。
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": LANE, "kind": "start",
                            "external_id": EXT})
        self.assertFalse(res.get("isError"), res)

    def test_done_valid_full_sha_lands_and_classifies_done(self):
        res = self.done_call()
        self.assertFalse(res.get("isError"), res)
        out = json.loads(res["content"][0]["text"])
        self.assertFalse(out["dedup"], out)
        self.assertEqual(len(self.events()), 1)
        doc = json.loads((Path(self.root) / LANE / self.events()[0]).read_text())
        self.assertEqual(doc["kind"], "done")
        self.assertEqual(doc["commit"], self.FULL_SHA)
        self.assertEqual(doc["branch"], "fix/lane-notify-done-gate-20261216")
        self.assertEqual(doc["marker"], "LANE-NOTIFY-DONE-GATE-DONE")
        item = inbox.scan(self.root, tasks_path=self.tasks)["unseen"][0]
        self.assertEqual(item["decision"], "done", item)

    def test_done_same_lane_same_commit_deduped(self):
        first = json.loads(self.done_call()["content"][0]["text"])
        # 无 seq、换 external_id 的结算补写：同 lane 同 commit 仍去重。
        res2 = self.done_call(external_id="settlement-backfill",
                              summary="backfilled at turn_end")
        self.assertFalse(res2.get("isError"), res2)
        second = json.loads(res2["content"][0]["text"])
        self.assertTrue(second["dedup"], second)
        self.assertIn("same lane+commit", second.get("dedup_reason", ""), second)
        self.assertEqual(second["seq"], first["seq"], second)
        self.assertEqual(len(self.events()), 1, self.events())
        # 大小写不敏感：大写 sha 也是同一个 commit。
        third = json.loads(self.done_call(
            commit=self.FULL_SHA.upper())["content"][0]["text"])
        self.assertTrue(third["dedup"], third)
        self.assertEqual(len(self.events()), 1)
        # 不同 commit 才是新 done。
        other = json.loads(self.done_call(commit="f" * 40)["content"][0]["text"])
        self.assertFalse(other["dedup"], other)
        self.assertEqual(len(self.events()), 2, self.events())

    def test_backfill_done_interface_idempotent_and_validated(self):
        # 缺字段：可读拒绝、一字未落。
        with self.assertRaises(ValueError) as ctx:
            inbox.write_done(self.root, lane_id=LANE, branch="",
                             commit="", marker="")
        self.assertIn("done requires branch+commit+marker", str(ctx.exception))
        self.assertFalse(os.path.exists(os.path.join(self.root, LANE)))
        # 合法补写落盘，读者判 done。
        out = inbox.write_done(self.root, lane_id=LANE,
                               branch="fix/lane-notify-done-gate-20261216",
                               commit=self.FULL_SHA,
                               marker="LANE-NOTIFY-DONE-GATE-DONE",
                               summary="backfilled", external_id="settlement",
                               trace=TRACE)
        self.assertFalse(out["dedup"], out)
        self.assertEqual(len(self.events()), 1)
        item = inbox.scan(self.root, tasks_path=self.tasks)["unseen"][0]
        self.assertEqual(item["decision"], "done", item)
        # 重复补写幂等：同一文件、dedup、不新增。
        again = inbox.write_done(self.root, lane_id=LANE,
                                 branch="fix/ignored-on-dedup",
                                 commit=self.FULL_SHA.upper(),
                                 marker="LANE-NOTIFY-DONE-GATE-DONE")
        self.assertTrue(again["dedup"], again)
        self.assertEqual(again["seq"], out["seq"], again)
        self.assertEqual(len(self.events()), 1, self.events())
        # CLI 入口同口径：坏 commit 退出码 2、无新增文件。
        self.assertEqual(inbox.main([
            "--root", self.root, "--backfill-done", "--lane", LANE,
            "--done-branch", "fix/x", "--done-commit", "nope",
            "--done-marker", "M"]), 2)
        self.assertEqual(len(self.events()), 1)

    def test_reader_downgrades_legacy_done_bad_marker_or_commit(self):
        lane_dir = Path(self.root) / LANE
        lane_dir.mkdir(parents=True)
        (lane_dir / "1-done-20260101T000000Z.json").write_text(json.dumps({
            "lane_id": LANE, "external_id": EXT, "seq": 1, "kind": "done",
            "branch": "fix/x", "commit": self.FULL_SHA, "marker": ""}))
        (lane_dir / "2-done-20260101T000001Z.json").write_text(json.dumps({
            "lane_id": LANE, "external_id": EXT, "seq": 2, "kind": "done",
            "branch": "fix/x", "commit": "notasha", "marker": "M"}))
        items = inbox.scan(self.root, tasks_path=self.tasks)["unseen"]
        self.assertEqual([i["decision"] for i in items],
                         ["unknown", "unknown"], items)
        self.assertIn("marker", items[0]["reason"], items[0])
        self.assertIn("commit", items[1]["reason"], items[1])

    # 注册与事件文件格式 ---------------------------------------------------
    def test_lane_notify_registered_in_lane_toolset(self):
        """lane_notify 必须出现在聚合器对外工具集里，三件套不得被放回来。"""
        names = [t["name"] for t in ws.WORKSPACE_TOOLS]
        self.assertIn("lane_notify", names)
        self.assertIn("lane_notify", ws.WORKSPACE_NAMES)
        tool = [t for t in ws.WORKSPACE_TOOLS if t["name"] == "lane_notify"][0]
        self.assertEqual(tool["inputSchema"]["properties"]["kind"]["enum"],
                         list(ws.LANE_KINDS))
        # 退役/封禁的工具不能因为本次注册被放回聚合器工具集。
        self.assertNotIn("workspace_bash", names)
        self.assertNotIn("workspace_sync", names)
        self.assertEqual(ws.RETIRED_WORKSPACE_TOOLS,
                         {"workspace_bash", "workspace_sync"})

    def test_event_file_name_and_payload_fields(self):
        out = self.notify("start", summary="started")
        lane_dir = Path(self.root) / LANE
        names = self.events()
        self.assertEqual(len(names), 1)
        self.assertRegex(names[0], r"^1-start-\d{8}T\d{6}Z\.json$")
        doc = json.loads((lane_dir / names[0]).read_text())
        self.assertEqual(doc["v"], 1)
        self.assertEqual(doc["lane_id"], LANE)
        self.assertEqual(doc["external_id"], EXT)
        self.assertEqual(doc["seq"], 1)
        self.assertEqual(doc["kind"], "start")
        self.assertEqual(doc["marker"], "LANE-NOTIFY-INBOX-START")
        self.assertEqual(doc["summary"], "started")
        self.assertFalse(doc["summary_truncated"])
        self.assertEqual(doc["trace"], TRACE)
        self.assertEqual(doc["branch"], "fix/lane-notify-inbox-20261212")
        self.assertEqual(doc["commit"], "abc1234")
        self.assertEqual(doc["ts_compact"] + ".json",
                         names[0].split("-", 2)[2])
        for key in ("ts", "host", "path"):
            if key == "path":
                continue
            self.assertTrue(doc.get(key), key)
        self.assertEqual(out["path"], str(lane_dir / names[0]))

    # 路径收紧：符号链接逃逸 -----------------------------------------------
    def test_symlink_lane_dir_escape_rejected(self):
        os.makedirs(self.root)
        outside = os.path.join(self._tmp.name, "outside")
        os.makedirs(outside)
        os.symlink(outside, os.path.join(self.root, "evil"))
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": "evil", "kind": "start",
                            "external_id": EXT})
        self.assertTrue(res.get("isError"), res)
        self.assertIn("escapes inbox root", res["content"][0]["text"])
        self.assertEqual(os.listdir(outside), [])

    def test_symlink_to_other_lane_rejected(self):
        self.notify("start")
        os.symlink(os.path.join(self.root, LANE),
                   os.path.join(self.root, "alias"))
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": "alias", "kind": "start",
                            "external_id": EXT})
        self.assertTrue(res.get("isError"), res)
        self.assertIn("escapes inbox root", res["content"][0]["text"])
        self.assertEqual(len(self.events()), 1)

    def test_symlink_lock_file_rejected(self):
        lane_dir = Path(self.root) / LANE
        lane_dir.mkdir(parents=True)
        outside = Path(self._tmp.name) / "outside-lock"
        outside.write_text("untouched")
        os.symlink(outside, lane_dir / ".lock")
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": LANE, "kind": "start",
                            "external_id": EXT})
        self.assertTrue(res.get("isError"), res)
        self.assertIn("unsafe lock file", res["content"][0]["text"])
        self.assertEqual(outside.read_text(), "untouched")
        self.assertEqual(self.events(), [])

    def test_symlink_rate_file_rejected(self):
        lane_dir = Path(self.root) / LANE
        lane_dir.mkdir(parents=True)
        (lane_dir / ".lock").touch()
        outside = Path(self._tmp.name) / "outside-rate"
        outside.write_text('{"ts": []}')
        os.symlink(outside, lane_dir / ".rate.json")
        res = ws.handle_workspace_tool(
            "lane_notify", {"lane_id": LANE, "kind": "start",
                            "external_id": EXT})
        self.assertTrue(res.get("isError"), res)
        self.assertIn("unsafe rate file", res["content"][0]["text"])
        self.assertEqual(outside.read_text(), '{"ts": []}')
        self.assertEqual(self.events(), [])

    def test_symlink_event_file_ignored(self):
        self.notify("start")
        lane_dir = Path(self.root) / LANE
        outside = Path(self._tmp.name) / "outside-event"
        outside.write_text(json.dumps({"external_id": EXT, "seq": 9}))
        os.symlink(outside, lane_dir / "9-start-20260101T000000Z.json")
        # 符号链接不算已有 seq：不读取、不删、也不让 seq 走错。
        out = self.notify("done")
        self.assertEqual(out["seq"], 2)
        self.assertTrue(outside.exists())

class LaneNotifyRemoteGateTest(unittest.TestCase):
    """done 远端硬门：任务支远端头存在才收，缺失/不符拒写。"""

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="lane-remote-gate-")
        self.addCleanup(self._tmp.cleanup)
        self.root = os.path.join(self._tmp.name, "lane-inbox")
        self.repo = os.path.join(self._tmp.name, "work")
        self.remote = os.path.join(self._tmp.name, "origin.git")
        self._prev_root = ws.LANE_INBOX_ROOT
        self._prev = {k: os.environ.get(k) for k in
                      ("LANE_NOTIFY_GIT_DIR", "LANE_NOTIFY_DONE_GATE")}
        ws.LANE_INBOX_ROOT = self.root
        subprocess.run(["git", "init", "-q", "--bare", self.remote], check=True)
        os.makedirs(self.repo)
        self.git("init", "-q")
        self.git("config", "user.email", "t@t")
        self.git("config", "user.name", "t")
        Path(self.repo, "a.txt").write_text("base\n")
        self.git("add", "-A")
        self.git("commit", "-qm", "base")
        self.git("remote", "add", "origin", self.remote)
        self.branch = "fix/remote-gate"
        self.git("push", "-q", "origin", "HEAD:refs/heads/" + self.branch)
        self.head = self.git("rev-parse", "HEAD")
        os.environ["LANE_NOTIFY_GIT_DIR"] = self.repo
        os.environ["LANE_NOTIFY_DONE_GATE"] = "enforce"

    def tearDown(self):
        ws.LANE_INBOX_ROOT = self._prev_root
        for k, v in self._prev.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v

    def git(self, *args):
        return subprocess.run(["git", "-C", self.repo] + list(args),
                              check=True, stdout=subprocess.PIPE,
                              universal_newlines=True).stdout.strip()

    def events(self):
        lane_dir = os.path.join(self.root, LANE)
        if not os.path.isdir(lane_dir):
            return []
        return sorted(n for n in os.listdir(lane_dir)
                      if n.endswith(".json") and not n.startswith("."))

    def done(self, **kw):
        args = {"lane_id": LANE, "kind": "done", "external_id": EXT,
                "marker": "REMOTE-GATE-DONE", "branch": self.branch,
                "commit": self.head}
        args.update(kw)
        return ws.handle_workspace_tool("lane_notify", args)

    def test_unpushed_done_refused_then_pushed_accepted(self):
        res = self.done(branch="fix/never-pushed")
        self.assertTrue(res.get("isError"), res)
        self.assertIn("does not exist on origin", res["content"][0]["text"])
        self.assertEqual(self.events(), [])
        # 推了同一任务支（7 位短 sha 也接受）才落盘。
        res = self.done(commit=self.head[:12])
        self.assertFalse(res.get("isError"), res)
        out = json.loads(res["content"][0]["text"])
        self.assertEqual(out["done_gate"], "verified", out)
        doc = json.loads((Path(self.root) / LANE / self.events()[0]).read_text())
        self.assertEqual(doc["done_gate"], "verified")
        self.assertEqual(doc["report_only"], False)

    def test_head_mismatch_and_wip_branch_refused(self):
        res = self.done(commit="0" * 40)
        self.assertTrue(res.get("isError"), res)
        self.assertIn("head is", res["content"][0]["text"])
        self.git("push", "-q", "origin", "HEAD:refs/heads/" + self.branch + "-wip")
        res = self.done(branch=self.branch + "-wip")
        self.assertTrue(res.get("isError"), res)
        self.assertIn("WIP checkpoint", res["content"][0]["text"])
        self.assertEqual(self.events(), [])

    def test_report_only_exemption_and_shadow_exit(self):
        res = self.done(branch="", commit="", report_only=True)
        self.assertFalse(res.get("isError"), res)
        doc = json.loads((Path(self.root) / LANE / self.events()[0]).read_text())
        self.assertEqual(doc["done_gate"], "report-exempt")
        self.assertTrue(doc["report_only"])
        # shadow 出口：不假装 PASS，标注未核实后落盘。
        os.environ["LANE_NOTIFY_DONE_GATE"] = "shadow"
        os.environ["LANE_NOTIFY_GIT_DIR"] = ""
        res = self.done(branch="fix/shadow-unverified", commit="abc1234",
                        external_id="shadow-ext")
        self.assertFalse(res.get("isError"), res)
        out = json.loads(res["content"][0]["text"])
        self.assertEqual(out["done_gate"], "shadow-unverified", out)
        self.assertIn("warning", out, out)

    def test_backfill_remote_gate_and_report_only(self):
        with self.assertRaises(ValueError) as ctx:
            inbox.write_done(self.root, lane_id=LANE,
                             branch="fix/never-pushed", commit=self.head,
                             marker="M")
        self.assertIn("done refused", str(ctx.exception))
        out = inbox.write_done(self.root, lane_id=LANE, branch=self.branch,
                               commit=self.head, marker="M")
        doc = json.loads(Path(out["path"]).read_text())
        self.assertEqual(doc["done_gate"], "verified")
        out2 = inbox.write_done(self.root, lane_id=LANE, marker="M",
                                report_only=True)
        doc2 = json.loads(Path(out2["path"]).read_text())
        self.assertEqual(doc2["done_gate"], "report-exempt")
        # 读侧认可显式 report-only 豁免。
        item = [u for u in inbox.scan(self.root)["unseen"]
                if u["seq"] == out2["seq"]][0]
        self.assertEqual(item["decision"], "done", item)
        self.assertIn("report-only", item["reason"])



if __name__ == "__main__":
    unittest.main(verbosity=2)
