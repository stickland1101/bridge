#!/usr/bin/python3
"""Unit tests for deploy/session-archive-retention.py (stdlib unittest)."""
import gzip
import importlib.util
import io
import json
import os
import shutil
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "session_archive_retention",
    os.path.join(HERE, "session-archive-retention.py"))
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


def write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text)


def age(path, days):
    ts = time.time() - days * 86400
    os.utime(path, (ts, ts))


def transcript(path, sid, kind, marker=None):
    lines = [json.dumps({"v": 1, "sessionId": sid, "lane_id": "lane-a"}),
             json.dumps({"k": "usage_update", "n": 1})]
    last = {"k": kind, "n": 2}
    if marker:
        last["marker"] = marker
    lines.append(json.dumps(last))
    write(path, "\n".join(lines) + "\n")


def pi_session(path, sid, final_record, extra=None):
    lines = [json.dumps({"type": "session", "id": sid, "version": 3,
                         "timestamp": "2026-01-01T00:00:00.000Z"}),
             json.dumps({"type": "message",
                         "message": {"role": "user", "content": "hi"}})]
    for rec in (extra or []):
        lines.append(json.dumps(rec))
    lines.append(json.dumps(final_record))
    write(path, "\n".join(lines) + "\n")


class SessionArchiveTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="session-archive-test-")
        self.tr = os.path.join(self.tmp, "transcripts")
        self.pi = os.path.join(self.tmp, "pi-sessions")
        self.idx = os.path.join(self.tmp, "state", "archive-index.jsonl")
        os.makedirs(self.tr)
        os.makedirs(self.pi)
        self.old_env = {k: os.environ.get(k) for k in (
            MOD.ENV_DISABLED, MOD.ENV_DAYS, MOD.ENV_SETTLE)}
        for k in self.old_env:
            os.environ.pop(k, None)

    def tearDown(self):
        for k, v in self.old_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        shutil.rmtree(self.tmp, ignore_errors=True)

    def run_main(self, *extra):
        lines = []
        rc = MOD.main(["--transcripts-root", self.tr, "--pi-root", self.pi,
                       "--index", self.idx, "--settle-seconds", "0"]
                      + list(extra), out=lines.append)
        return rc, "\n".join(lines)

    def test_defaults_and_config_floor(self):
        cfg = MOD.resolve_config(None, None, env={})
        self.assertEqual(cfg["archive_after_days"], 14)
        cfg = MOD.resolve_config("3", "0", env={})
        self.assertEqual(cfg["archive_after_days"], 7)
        self.assertTrue(any("recent guard" in w for w in cfg["warnings"]))
        cfg = MOD.resolve_config("bogus", None, env={})
        self.assertEqual(cfg["archive_after_days"], 14)
        self.assertTrue(cfg["warnings"])

    def test_apply_archives_only_old_settled_and_keeps_index(self):
        old_ok = os.path.join(self.tr, "agent-a", "conv-old.jsonl")
        transcript(old_ok, "conv-old", "turn_end", "OLD-CONV-DONE")
        age(old_ok, 20)
        old_inflight = os.path.join(self.tr, "agent-a", "conv-live.jsonl")
        transcript(old_inflight, "conv-live", "usage_update")
        age(old_inflight, 20)
        recent = os.path.join(self.tr, "agent-a", "conv-recent.jsonl")
        transcript(recent, "conv-recent", "turn_end")
        age(recent, 5)
        old_pi = os.path.join(self.pi, "pi-old.jsonl")
        pi_session(old_pi, "pi-old",
                   {"type": "message",
                    "message": {"role": "assistant", "stopReason": "stop"}},
                   extra=[{"type": "message",
                           "message": {"role": "assistant",
                                       "stopReason": "toolUse"}},
                          {"type": "session_info", "name": "x"}])
        age(old_pi, 21)
        old_pi_live = os.path.join(self.pi, "pi-live.jsonl")
        pi_session(old_pi_live, "pi-live",
                   {"type": "message",
                    "message": {"role": "assistant",
                                "stopReason": "toolUse"}})
        age(old_pi_live, 21)
        old_pi_partial = os.path.join(self.pi, "pi-partial.jsonl")
        write(old_pi_partial,
              '{"type":"session","id":"pi-partial"}\n{"type":"message",')
        age(old_pi_partial, 21)
        old_sibling = os.path.join(self.tr, "agent-a", "conv-already.jsonl")
        transcript(old_sibling, "conv-already", "turn_end")
        write(old_sibling + ".gz", "placeholder")
        age(old_sibling, 30)
        with open(old_ok, "rb") as fh:
            original = fh.read()
        old_mtime_ns = os.stat(old_ok).st_mtime_ns
        rc, text = self.run_main("--apply")
        self.assertEqual(rc, 0, text)
        self.assertFalse(os.path.exists(old_ok))
        self.assertTrue(os.path.exists(old_ok + ".gz"))
        with gzip.open(old_ok + ".gz", "rb") as fh:
            self.assertEqual(fh.read(), original)
        self.assertEqual(os.stat(old_ok + ".gz").st_mtime_ns,
                         old_mtime_ns)
        self.assertTrue(os.path.exists(old_inflight))
        self.assertTrue(os.path.exists(recent))
        self.assertFalse(os.path.exists(old_pi))
        self.assertTrue(os.path.exists(old_pi + ".gz"))
        self.assertTrue(os.path.exists(old_pi_live))
        self.assertTrue(os.path.exists(old_pi_partial))
        self.assertTrue(os.path.exists(old_sibling))
        self.assertFalse(os.path.exists(old_sibling + ".gz.tmp"))
        with open(self.idx, "r", encoding="utf-8") as fh:
            recs = [json.loads(line) for line in fh if line.strip()]
        self.assertEqual(len(recs), 2)
        by_path = {r["original_path"]: r for r in recs}
        rec = by_path[old_ok]
        self.assertEqual(rec["action"], "archive")
        self.assertEqual(rec["conversation_id"], "conv-old")
        self.assertEqual(rec["lane_id"], "lane-a")
        self.assertEqual(rec["marker"], "OLD-CONV-DONE")
        self.assertEqual(rec["archive_path"], old_ok + ".gz")
        self.assertEqual(rec["bytes_in"], len(original))
        self.assertEqual(rec["bytes_out"], os.path.getsize(old_ok + ".gz"))
        self.assertEqual(rec["last_kind"], "turn_end")
        self.assertEqual(by_path[old_pi]["conversation_id"], "pi-old")
        self.assertEqual(by_path[old_pi]["last_kind"],
                         "pi:message:assistant:stop")
        self.assertIn("archived=2 deleted=0", text)

    def test_delete_mode_and_recent_guard(self):
        old = os.path.join(self.tr, "agent-a", "conv-del.jsonl")
        transcript(old, "conv-del", "turn_end")
        age(old, 18)
        five = os.path.join(self.tr, "agent-a", "conv-five.jsonl")
        transcript(five, "conv-five", "turn_end")
        age(five, 5)
        rc, text = self.run_main("--mode", "delete", "--apply",
                                 "--archive-after-days", "3")
        self.assertEqual(rc, 0, text)
        self.assertFalse(os.path.exists(old))
        self.assertTrue(os.path.exists(five))
        with open(self.idx, "r", encoding="utf-8") as fh:
            recs = [json.loads(line) for line in fh if line.strip()]
        self.assertEqual(len(recs), 1)
        self.assertEqual(recs[0]["action"], "delete")
        self.assertIsNone(recs[0]["archive_path"])
        self.assertEqual(recs[0]["bytes_saved"], recs[0]["bytes_in"])

    def test_default_dry_run_writes_nothing(self):
        old = os.path.join(self.tr, "agent-a", "conv-dry.jsonl")
        transcript(old, "conv-dry", "turn_end")
        age(old, 20)
        rc, text = self.run_main()
        self.assertEqual(rc, 0, text)
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(old + ".gz"))
        self.assertFalse(os.path.exists(self.idx))
        self.assertIn("would-archive", text)
        self.assertIn("disabled=false", text)

    def test_escape_switch_zero_actions(self):
        old = os.path.join(self.tr, "agent-a", "conv-esc.jsonl")
        transcript(old, "conv-esc", "turn_end")
        age(old, 20)
        before = sorted(os.listdir(self.tr))
        os.environ[MOD.ENV_DISABLED] = "1"
        rc, text = self.run_main("--apply")
        self.assertEqual(rc, 0)
        self.assertIn("disabled=true", text)
        self.assertIn("archived=0 deleted=0", text)
        self.assertEqual(sorted(os.listdir(self.tr)), before)
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(os.path.dirname(self.idx)))


if __name__ == "__main__":
    unittest.main(verbosity=2)
