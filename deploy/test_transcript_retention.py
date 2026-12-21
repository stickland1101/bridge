#!/usr/bin/python3
"""Tests for deploy/transcript-retention.py (transcript retention governor).

Run:  python3 deploy/test_transcript_retention.py
  or: python3 -m unittest discover -s deploy -p 'test_transcript_retention.py'

Covers the governance contract:
  * active / growing transcripts are never touched (mtime+size double judge);
  * settled expired transcripts gzip on --apply, dry-run writes nothing;
  * deletion candidates are .jsonl.gz past the delete window only, and
    need the separate --apply-delete flag;
  * invalid config falls back to 7/30 days instead of failing;
  * keeper compat: .jsonl.gz exists => archived/settled.
"""
import gzip
import importlib.util
import json
import os
import tempfile
import time
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, _HERE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tr = _load("transcript_retention", "transcript-retention.py")

NOW = 1_800_000_000.0
SETTLED = ['{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-1"}}',
           '{"k":"turn_end","p":{"stopReason":"end_turn"}}']
MID_TURN = ['{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}']


def _write(path, lines, age_days, now=NOW):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("".join(line + "\n" for line in lines))
    ts = now - age_days * 86400
    os.utime(path, (ts, ts))
    return path


def _write_gz(path, payload, age_days, now=NOW):
    path.parent.mkdir(parents=True, exist_ok=True)
    ts = now - age_days * 86400
    with gzip.GzipFile(filename=str(path), mode="wb", mtime=int(ts)) as f:
        f.write(payload.encode())
    os.utime(path, (ts, ts))
    return path


class RetentionTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name) / "acp-transcripts"
        self.agent = self.root / "pi-remote"
        self.agent.mkdir(parents=True)
        self.cfg = tr.Config(7, 30, 0.0, [])

    def run_tool(self, apply=False, apply_delete=False, cfg=None, **kw):
        lines = []
        summary = tr.run(str(self.root), cfg or self.cfg, apply=apply,
                         apply_delete=apply_delete, out=lines.append,
                         now=NOW, **kw)
        return summary, "\n".join(lines)

    # --- active never touched -------------------------------------------
    def test_recent_settled_not_touched_even_on_apply(self):
        p = _write(self.agent / "fresh.jsonl", SETTLED, age_days=1)
        summary, out = self.run_tool(apply=True)
        self.assertTrue(p.exists())
        self.assertFalse(Path(str(p) + ".gz").exists())
        self.assertEqual(summary["compressed"], 0)
        self.assertIn("skip-active-recent", out)

    def test_growing_file_skipped_by_double_stat(self):
        p = _write(self.agent / "growing.jsonl", SETTLED, age_days=10)

        def grow(_seconds):
            with open(p, "a") as f:
                f.write('{"k":"update","p":{}}\n')

        cfg = tr.Config(7, 30, 0.5, [])
        summary, out = self.run_tool(apply=True, cfg=cfg, sleep_fn=grow)
        self.assertFalse(Path(str(p) + ".gz").exists())
        self.assertEqual(summary["compressed"], 0)
        self.assertIn('"p":{}', p.read_text())
        self.assertIn("skip-changed-during-settle", out)

    def test_unsettled_tail_never_compressed(self):
        p = _write(self.agent / "mid.jsonl", MID_TURN, age_days=10)
        summary, out = self.run_tool(apply=True)
        self.assertTrue(p.exists())
        self.assertFalse(Path(str(p) + ".gz").exists())
        self.assertIn("skip-unsettled", out)
        # Even past the delete window a never-finished transcript is kept.
        p2 = _write(self.agent / "mid-old.jsonl", MID_TURN, age_days=40)
        summary, out = self.run_tool(apply=True)
        self.assertTrue(p2.exists())
        self.assertEqual(summary["compressed"], 0)

    # --- expired settled compresses --------------------------------------
    def test_expired_settled_compresses_on_apply(self):
        p = _write(self.agent / "old.jsonl", SETTLED * 50, age_days=10)
        original = p.read_bytes()
        mtime = p.stat().st_mtime
        summary, out = self.run_tool(apply=True)
        gz = Path(str(p) + ".gz")
        self.assertFalse(p.exists())
        self.assertTrue(gz.exists())
        self.assertEqual(gzip.decompress(gz.read_bytes()), original)
        # Archive ages by last activity, not by compression date.
        self.assertAlmostEqual(gz.stat().st_mtime, mtime, delta=2)
        self.assertEqual(summary["compressed"], 1)
        self.assertIn("compressed ", out)

    def test_settled_by_age_with_completed_turn_compresses(self):
        lines = SETTLED + MID_TURN  # completed a turn, trailing update since
        p = _write(self.agent / "abandoned.jsonl", lines, age_days=31)
        summary, _ = self.run_tool(apply=True)
        self.assertFalse(p.exists())
        self.assertTrue(Path(str(p) + ".gz").exists())
        self.assertEqual(summary["compressed"], 1)

    def test_trailing_update_young_settled_file_kept(self):
        p = _write(self.agent / "trailing.jsonl", SETTLED + MID_TURN,
                   age_days=10)
        summary, out = self.run_tool(apply=True)
        self.assertTrue(p.exists())
        self.assertIn("skip-unsettled", out)

    # --- dry-run writes nothing ------------------------------------------
    def test_dry_run_writes_nothing(self):
        p = _write(self.agent / "old.jsonl", SETTLED, age_days=10)
        gz = _write_gz(self.agent / "older.jsonl.gz", "x\n", age_days=40)
        summary, out = self.run_tool()  # dry-run defaults
        self.assertTrue(p.exists())
        self.assertFalse(Path(str(p) + ".gz").exists())
        self.assertTrue(gz.exists())
        self.assertEqual([n for n in os.listdir(self.agent)
                          if ".tmp-" in n], [])
        self.assertIn("would-compress", out)
        self.assertIn("delete-candidate", out)
        self.assertEqual(summary["compressed"], 0)
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(summary["compress_candidates"], 1)
        self.assertEqual(summary["delete_candidates"], 1)

    # --- deletion governance ---------------------------------------------
    def test_delete_needs_apply_delete_and_only_expired_gz(self):
        young_gz = _write_gz(self.agent / "young.jsonl.gz", "y\n", age_days=10)
        old_gz = _write_gz(self.agent / "old.jsonl.gz", "o\n", age_days=31)
        # --apply (compress) alone must not delete anything.
        self.run_tool(apply=True)
        self.assertTrue(old_gz.exists())
        summary, out = self.run_tool(apply=True, apply_delete=True)
        self.assertFalse(old_gz.exists())
        self.assertTrue(young_gz.exists())
        self.assertEqual(summary["deleted"], 1)
        self.assertIn("keep-archived", out)

    def test_plain_sibling_blocks_both_directions(self):
        p = _write(self.agent / "resumed.jsonl", SETTLED, age_days=40)
        gz = _write_gz(self.agent / "resumed.jsonl.gz", "z\n", age_days=40)
        summary, out = self.run_tool(apply=True, apply_delete=True)
        self.assertTrue(p.exists())
        self.assertTrue(gz.exists())
        self.assertEqual(summary["compressed"], 0)
        self.assertEqual(summary["deleted"], 0)
        self.assertIn("skip-archived-sibling", out)

    def test_symlink_skipped(self):
        target = _write(self.agent / "real.jsonl", SETTLED, age_days=10)
        link = self.agent / "link.jsonl"
        os.symlink(target, link)
        summary, out = self.run_tool(apply=True)
        self.assertTrue(target.exists() is False)  # real one compressed
        self.assertTrue(link.is_symlink())
        self.assertIn("skip-not-regular", out)

    # --- config ------------------------------------------------------------
    def test_invalid_config_falls_back_to_defaults(self):
        for comp, dele in [("abc", "30"), ("7", "-1"), ("0", "30"),
                           ("30", "7"), ("7", "7"), ("7", "99999")]:
            cfg = tr.resolve_config(comp, dele, None, env={})
            self.assertEqual((cfg.compress_days, cfg.delete_days), (7, 30),
                             (comp, dele))
            self.assertTrue(cfg.warnings, (comp, dele))

    def test_invalid_env_falls_back(self):
        cfg = tr.resolve_config(None, None, None,
                                env={tr.ENV_COMPRESS: "soon",
                                     tr.ENV_DELETE: "later"})
        self.assertEqual((cfg.compress_days, cfg.delete_days), (7, 30))
        self.assertTrue(cfg.warnings)

    def test_valid_custom_config_respected(self):
        cfg = tr.resolve_config("3", "9", "0", env={})
        self.assertEqual((cfg.compress_days, cfg.delete_days,
                          cfg.settle_seconds), (3, 9, 0.0))
        self.assertEqual(cfg.warnings, [])
        cfg = tr.resolve_config(None, None, None,
                                env={tr.ENV_COMPRESS: "5",
                                     tr.ENV_DELETE: "20"})
        self.assertEqual((cfg.compress_days, cfg.delete_days), (5, 20))

    def test_invalid_settle_falls_back(self):
        cfg = tr.resolve_config("7", "30", "-5", env={})
        self.assertEqual(cfg.settle_seconds, tr.DEFAULT_SETTLE_SECONDS)
        self.assertTrue(cfg.warnings)

    # --- keeper compat -----------------------------------------------------
    def test_check_states(self):
        p = _write(self.agent / "s1.jsonl", SETTLED, age_days=1)
        self.assertEqual(tr.transcript_state(str(p)), "plain")
        self.assertEqual(tr.transcript_state(str(p)[:-6]), "plain")
        gz = _write_gz(self.agent / "s2.jsonl.gz", "q\n", age_days=9)
        self.assertEqual(tr.transcript_state(str(gz)[:-3]), "archived")
        self.assertTrue(tr.is_archived_transcript(str(gz)))
        missing = self.agent / "nope.jsonl"
        self.assertEqual(tr.transcript_state(str(missing)), "missing")
        self.assertEqual(tr.main(["--check", str(missing)]), 1)
        self.assertEqual(tr.main(["--check", str(gz)[:-3]]), 0)

    def test_bad_root_refused(self):
        self.assertEqual(tr.main(["--root", "/"]), 2)
        self.assertEqual(tr.main(["--root", str(self.root / "missing")]), 2)


if __name__ == "__main__":
    unittest.main(verbosity=2)
